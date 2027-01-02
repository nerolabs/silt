package main

// The embedded web UI (M13): one Go binary, zero extra runtime. The
// daemon serves static pages (go:embed) plus a JSON API; all node-state
// reads post onto the daemon's event loop, and publish/fetch run
// through an in-process ephemeral swarm client so the daemon's storage
// pledge is never touched by UI operations.
//
// The local surface is LOCKED (Gate 1 / I1): the API used to send
// CORS `*`, so any web page the operator visited could enumerate or drive
// their node. Now every request must arrive with a localhost Host (no DNS
// rebinding), any cross-origin request from a non-localhost page is
// refused outright, and every state-changing call must carry the
// per-daemon bearer token minted on first run. Read-only localhost
// ergonomics are preserved, including the observatory aggregating several
// local daemons from one browser tab (localhost origins are reflected, not
// blanket-allowed). Traces to Don't #3 (access-unsurveilled), B4 (privacy
// by construction), and S4 (no seizable single point).

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nerolabs/silt/adapters/chainhost"
	"github.com/nerolabs/silt/core/advisory"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/dht"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nerolabs/silt/adapters/eventloop"
	"github.com/nerolabs/silt/adapters/linkbook"
	"github.com/nerolabs/silt/adapters/tcpnet"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/ports"
)

//go:embed ui
var uiFiles embed.FS

type uiServer struct {
	loop *eventloop.Loop
	nd   *node.Node
	// network is the identity a chainless node learned from a peer (setNetwork); a node with a
	// chain reports its own.
	network   atomic.Value // string
	networkID atomic.Value // ports.Hash
	// registryValidators are the validators behind -registry, asked for the network's publish
	// requirements by a daemon that holds no chain of its own.
	registryValidators []ports.NodeID
	// forwardPeers, on a validator hosting the registry, lists the validators to hand a UI
	// publish to and their addresses ("id@addr,…") to seed the ephemeral client with.
	forwardPeers  func() ([]ports.NodeID, string)
	reg           ports.Registry // may be nil (no registry configured)
	capRep        ports.CapacityReporter
	selfPeer      string // "id@addr" for the ephemeral clients
	validator     bool
	floorBox      *floorBoxState // nil unless this daemon runs -floor-box
	started       time.Time
	peerCount     func() int
	links         *linkbook.Book                       // nil on a daemon without -library
	carePublished bool                                 // daemon repairs content published through its own UI
	careList      *careList                            // with carePublished: where UI publishes' care links are saved (carelist.go)
	serveFetched  bool                                 // UI fetches are retained, hosted and announced (consumer==provider)
	token         string                               // per-daemon bearer token gating state-changing calls
	traffic       func() map[string]tcpnet.KindTraffic // the transport's meter; nil when there is none
	writesRefused func() int64                         // -writers' refusal count; nil when anyone may write
	webOrigins    []string                             // extra web origins allowed to draw content (e.g. https://app.example.com); off by default. Lets a hosted resolver surface render from this local node.
	addressCap    addressCapConfig                     // The configured observed-address cap, reported with series A/B/E
	// statusExtra, when non-nil, fills the one optional extra block on GET
	// /api/status. IT IS NIL IN EVERY DEFAULT BUILD AND NOTHING CAN SET IT: the only
	// implementation is the B_bootstrap renderer in bbootstrap.go, which
	// compiles under the `bbootstrap` build tag, and even there it is wired only
	// when -bbootstrap is set. Untagged, statusExtras is an empty struct
	// (bbootstrap_off.go) and this hook has no possible target.
	statusExtra func(*statusExtras)

	// privacy is the -privacy process flag:
	// true (the compiled default, "on") withholds the node-wide serve counters and the
	// library link keys from a reader that has not authenticated; false ("off") publishes
	// them to any reader the guard admits, and every response then carries privacy.mode
	// "off" so the pages can label the node as publishing pre-release information. See
	// readerView for the clauses and the predicate rule.
	privacy bool

	// The /api/status snapshot cache. Guarded by its own mutex, not
	// by the event loop: the whole point is that a request that hits a fresh cache
	// never reaches the loop at all.
	//
	// THE CACHE ADDS NO CENSUS DEPENDENCY TO A DEFAULT BUILD. statusDoc holds the whole
	// document, and the document's optional tail is the embedded statusExtras — which
	// untagged is a zero-field struct, so a default binary caches no histogram, reaches
	// no ledger account through this field, and cannot: statusExtra is nil, so
	// computeStatus never calls it. The cache exists for the two reasons in
	// statusSnapshotInterval, and the second of them (the O(R) + O(chunks) walk on the
	// event loop per unauthenticated GET) is true in BOTH builds.
	statusMu sync.Mutex
	// listing is the registry's entries for the library page (registryListing).
	listingMu    sync.Mutex
	listing      []ports.Entry
	listingTaken time.Time
	statusDoc    *statusInfo // nil until the first request; the FULL document, including the tokened detail
	statusTaken  time.Time   // when statusDoc was computed
	// flowRing is the escrow-delta ring (ui_economy.go), appended from
	// statusSnapshot under statusMu and read by /api/economy/flows and
	// /api/economy/g. Bounded at flowRingDepth samples x maxFlowRings
	// roots.
	flowRing []flowSample
	// now reads the wall clock the CACHE ages against. nil means time.Now, which is
	// what the daemon uses. A test injects it so it can poll across an interval
	// boundary without sleeping for statusSnapshotInterval — the alternative is a
	// sleeping test, and a sleeping test is how a 5 s constant becomes a 5 s unit
	// suite. It is not a second time source for anything measured: the B_bootstrap
	// ages come off the ledger's own injected clock, never this.
	now func() time.Time
}

func (s *uiServer) nowWall() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// statusSnapshotInterval is T, the fixed interval at which GET /api/status recomputes.
// Between recomputes every caller is served the same cached document.
//
// WHY A CACHE AT ALL, on two independent grounds.
//
// 1. PRIVACY. The B_bootstrap block's trajectory residual was disclosed as
// "bounded by the poll rate". The poll rate is the READER's choice and nothing here
// limits it, so that was not a bound. With a fixed T an observer gets at most
// floor(uptime/T) distinct ledger-derived documents however fast it asks, and
// every bin crossing inside one interval is unresolvable.
//
// THE BOUND COVERS EXACTLY THE TWO ENDPOINTS SERVED OFF THIS ONE SNAPSHOT:
// GET /api/status and GET /api/economy/self. Nothing counted moves inside an
// interval on either; snapshotAgeSec moves per serve by design (Don't #4). The
// other GET routes (/api/roots, /api/registry, /api/chain, /api/library) are not
// snapshotted and carry no ledger counter. As first shipped the bound covered
// /api/status ONLY: /api/economy/self recomputed per request and republished the
// same aggregates, measured by
// why it now reads the same snapshot (apiEconomySelf).
//
// T bounds the RATE. It does NOT close the F2 join on
// durability.objects[].funded; the token gate on the per-object detail and on the
// pooled selfFunding figures is what closes that (withheldDurability,
// withheldEconomySelf).
//
// 2. BUILD-IMMUTABLE #8. The handler walks the whole append-only, never-evicted
// account set (core/credit/bbootstrap.go) plus the whole chunk store, INSIDE the
// node's event loop, per unauthenticated GET. "An unbounded system on a small box is
// not inefficient, it is unsafe." Caching makes the per-request cost O(1) and the
// per-interval cost O(R), which caps the amplification of a GET flood at 1 per
// interval instead of at the attacker's request rate.
//
// The value is 5 seconds for now. It can always take user feedback later" — T bounds a
// disclosure rate, so it is a security parameter and not a tuning knob: a durability
// knob has twice also been a security parameter. Derived from shipped numbers, not
// taste, and bounded on both sides:
//
// - From above by the FIT: the narrowest positive-width age bucket is 60 s
// (bbAgeEdgeNanos[2]-[1]) and the candidate W values the edges bracket run from an
// hour to a week, so any T well inside 60 s is over-sampled by orders of magnitude
// and costs the estimate NOTHING.
// - From above by the OPERATOR: the shipped dashboard polls every 3,000 ms
// (cmd/silt/ui/index.html). Sitting just above that keeps the operator's view
// essentially live while making the recompute rate strictly lower than the request
// rate, so the amplification cap bites for the ordinary reader too.
// - From below by PRIVACY and COST: a larger T means fewer observations per identity
// And less loop work.
//
// 5 s is above the poll period and 12x inside the narrowest bucket. The trade
// TOOK, with the cost stated rather than buried: the privacy side wants T much LARGER —
// at 5 s an observer still gets 17,280 documents a day. The choice is explicitly
// REVISITABLE on operator feedback about dashboard liveness; raising T costs the
// estimate nothing until T approaches 60 s, so the privacy direction is cheap to take
// later and the liveness direction is not. One named site changes it.
const statusSnapshotInterval = 5 * time.Second

// addressCapConfig is the -dht-address-cap configuration as /api/status reports it.
type addressCapConfig struct {
	Mode      string `json:"mode"` // off | shadow | on
	Width     int    `json:"width"`
	CapDirect int    `json:"capDirect"`
	CapRelay  int    `json:"capRelay"`
	Reserve   int    `json:"reserve"`
}

// addressCapInfo is the shadow-run telemetry: series A (would- refuse per
// bucket/class under the (R, cap_relay) grid, labelled with the width), B (relay
// fan-in: counts and the top relay's share — never a relay's group) and E (the
// per-bucket group-density census). Aggregates only: no group value leaves the
// process.
type addressCapInfo struct {
	addressCapConfig
	WouldRefuse []wouldRefuseRow   `json:"wouldRefuse"`
	RelayFanIn  relayFanInInfo     `json:"relayFanIn"`
	GroupCensus []dht.BucketCensus `json:"groupCensus"`
}

type wouldRefuseRow struct {
	Bucket   int    `json:"bucket"`
	Class    string `json:"class"` // direct | relayed | unverified
	Reserve  int    `json:"reserve"`
	CapRelay int    `json:"capRelay"`
	Width    int    `json:"width"`
	Count    int    `json:"count"`
}

// relayFanInInfo is series B as seen from THIS node only (the series-B aggregation
// gap: the swarm-wide top-relay share is a harness-side join across nodes). LocalView is
// always true here so a reader cannot mistake it for the swarm figure.
type relayFanInInfo struct {
	LocalView bool    `json:"localView"`
	Relays    int     `json:"relays"`   // distinct relay groups with RELAYED entries
	Clients   int     `json:"clients"`  // RELAYED entries in the table
	TopShare  float64 `json:"topShare"` // the top relay's share of them (0 when none)
	PerRelay  []int   `json:"perRelay"` // clients per relay, descending, unnamed
}

type writersInfo struct {
	Restricted bool  `json:"restricted"`
	Refused    int64 `json:"refused"`
}

func className(c ports.PeerClass) string {
	switch c {
	case ports.ClassDirect:
		return "direct"
	case ports.ClassRelayed:
		return "relayed"
	}
	return "unverified"
}

func (s *uiServer) addressCapSnapshot() addressCapInfo {
	tab := s.nd.Table()
	info := addressCapInfo{addressCapConfig: s.addressCap, WouldRefuse: []wouldRefuseRow{}, GroupCensus: []dht.BucketCensus{}}
	for k, v := range tab.ShadowRefusals() {
		info.WouldRefuse = append(info.WouldRefuse, wouldRefuseRow{Bucket: k.Bucket, Class: className(k.Class),
			Reserve: k.Reserve, CapRelay: k.CapRelay, Width: s.addressCap.Width, Count: v})
	}
	sort.Slice(info.WouldRefuse, func(i, j int) bool {
		a, b := info.WouldRefuse[i], info.WouldRefuse[j]
		if a.Bucket != b.Bucket {
			return a.Bucket < b.Bucket
		}
		if a.Class != b.Class {
			return a.Class < b.Class
		}
		if a.Reserve != b.Reserve {
			return a.Reserve < b.Reserve
		}
		return a.CapRelay < b.CapRelay
	})
	per, top := tab.RelayFanIn()
	info.RelayFanIn = relayFanInInfo{LocalView: true, Relays: len(per), TopShare: top, PerRelay: []int{}}
	for _, n := range per {
		info.RelayFanIn.Clients += n
		info.RelayFanIn.PerRelay = append(info.RelayFanIn.PerRelay, n)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(info.RelayFanIn.PerRelay)))
	if rows := tab.GroupCensus(); rows != nil {
		info.GroupCensus = rows
	}
	return info
}

// errNodeBusy is what a request gets when the node's event loop did not reach it in time.
var errNodeBusy = errors.New("this node is busy; try again in a moment")

// uiLoopWait is how long a request waits for its turn on the event loop.
var uiLoopWait = 30 * time.Second // a variable for tests

// onLoop runs fn on the node's event loop, which owns the chain and the node's state, and waits
// for it. If fn never got its turn it is cancelled, so it cannot write to a caller that has gone,
// and the request ends as errNodeBusy (guard answers 503) instead of showing empty results as
// though they were the node's.
func (s *uiServer) onLoop(fn func()) {
	if !s.tryLoop(fn) {
		panic(errNodeBusy)
	}
}

// tryLoop is onLoop for a caller with something to finish either way. It reports whether fn ran.
func (s *uiServer) tryLoop(fn func()) bool {
	const waiting, running, cancelled = 0, 1, 2
	var state atomic.Int32
	done := make(chan struct{})
	s.loop.Post("ui", func() {
		if state.CompareAndSwap(waiting, running) {
			fn()
			close(done)
		}
	})
	select {
	case <-done:
		return true
	case <-time.After(uiLoopWait):
		if state.CompareAndSwap(waiting, cancelled) {
			return false
		}
		<-done // it had begun: its results are the caller's to read once it ends
		return true
	}
}

// apiRoutes is THE list of API routes, keyed by the ServeMux pattern. serve registers
// it, and the whole-surface privacy gate (TestNoUnauthenticatedResponseOnTheWholeSurfaceCarriesTheWithheldCounter) walks it, so a route cannot be added without being
// examined for what it republishes. The static file server is not in it: it serves
// embedded pages, never ledger state.
func (s *uiServer) apiRoutes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /api/status":                s.apiStatus,
		"GET /api/economy/self":          s.apiEconomySelf,
		"GET /api/economy/flows":         s.apiEconomyFlows,
		"GET /api/economy/g":             s.apiEconomyG,
		"GET /api/economy/concentration": s.apiEconomyConcentration,
		"GET /api/economy/network":       s.apiEconomyNetwork,
		"GET /api/roots":                 s.apiRoots,
		"GET /api/registry":              s.apiRegistry,
		"GET /api/chain":                 s.apiChain,
		"POST /api/publish":              s.apiPublish,
		"POST /api/fund":                 s.apiFund,
		"POST /api/advisory":             s.apiAdvisory,
		"GET /api/fetch":                 s.apiFetch,
		"GET /api/library":               s.apiLibrary,
		"POST /api/library/add":          s.apiLibraryAdd,
		"POST /api/library/remove":       s.apiLibraryRemove,
	}
}

func (s *uiServer) serve(addr string) (string, error) {
	mux := http.NewServeMux()
	static, _ := fs.Sub(uiFiles, "ui")
	mux.Handle("/", http.FileServer(http.FS(static)))
	for pattern, h := range s.apiRoutes() {
		mux.HandleFunc(pattern, h)
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	// No deadline on a whole request or response: a large file takes as long as it takes. A peer
	// that never finishes its headers, or leaves connections open, does not hold them for ever.
	srv := &http.Server{Handler: s.guard(mux), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	go srv.Serve(ln)
	return ln.Addr().String(), nil
}

// guard locks the local surface. Order matters: reject a non-local
// Host (DNS-rebinding) and a cross-origin drive-by before doing any work,
// answer CORS preflight, then require the bearer token on anything that
// changes state. Static file requests (no /api/ prefix) still pass the
// Host and Origin checks — a rebinding page must not read them either — but
// never need the token.
func (s *uiServer) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p != any(errNodeBusy) {
					panic(p)
				}
				httpError(w, http.StatusServiceUnavailable, errNodeBusy)
			}
		}()
		// The page's address carries the token, so no request it makes may pass that address on, and
		// no API answer stays in the browser's cache. /api/fetch is a file the user opened: a player
		// seeks in it, so the browser may keep it.
		w.Header().Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/fetch" {
			w.Header().Set("Cache-Control", "no-store")
		}
		// 1. Host allow-list: the browser echoes the host it was pointed at,
		// So a DNS-rebinding page (evil.com → 127.0.0.1) arrives with
		// a non-local Host and is refused here.
		if !isLocalHost(r.Host) {
			httpError(w, http.StatusForbidden, fmt.Errorf("non-local Host %q refused", r.Host))
			return
		}
		// 2. Origin allow-list, replacing CORS `*`. A same-origin GET sends
		// No Origin (skip). A cross-origin page (drive-by or observatory) sends
		// one: reflect localhost origins (so the observatory keeps working) plus
		// any operator-allow-listed web origin (-allow-web-origin, e.g.
		// https://app.example.com so a hosted resolver can render from this
		// node); refuse everything else.
		if origin := r.Header.Get("Origin"); origin != "" {
			local := isLocalOrigin(origin)
			if !local && !s.webOriginAllowed(origin) {
				httpError(w, http.StatusForbidden, fmt.Errorf("cross-origin request from %q refused", origin))
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			// Private Network Access: a hosted HTTPS page reaching this localhost
			// node needs this on the preflight (Chrome). Only for the explicitly
			// allow-listed web origins — never for the default local surface.
			if !local {
				w.Header().Set("Access-Control-Allow-Private-Network", "true")
			}
		}
		// A page elsewhere can also ask with no Origin, through an image tag or a link. The browser
		// marks those too. Answering one would make this node fetch what that page chose, under
		// its own identity.
		if r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == "cross-site" && strings.HasPrefix(r.URL.Path, "/api/") {
			httpError(w, http.StatusForbidden, fmt.Errorf("request from another site's page refused"))
			return
		}
		// 3. CORS preflight: answer after the checks, before the token gate.
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// 4. Token gate on state-changing methods only — reads keep their
		// No-token localhost ergonomics.
		if isMutating(r.Method) && !s.validToken(r) {
			httpError(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid API token"))
			return
		}
		h.ServeHTTP(w, r)
		// 5. A state change the operator just made invalidates the /api/status
		// snapshot, so the next read recomputes rather than serving a document taken
		// before the write. Without this, POST /api/fund debits the balance and the
		// dashboard shows the OLD balance for up to statusSnapshotInterval, which reads
		// as "the action failed" — a silent-loss shape (Don't #4), and a worse one than
		// ordinary polling staleness because the client knows it just wrote.
		//
		// IT DOES NOT REOPEN THE AMPLIFICATION THE CACHE CLOSES. This runs only after
		// the token gate above, so an unauthenticated reader cannot reach it; the
		// recompute rate an attacker controls is still one per interval. And the
		// operator's own mutations are rare and already cost more than an O(R) walk.
		if isMutating(r.Method) {
			s.invalidateStatus()
		}
	})
}

func isMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// validToken accepts the bearer token from the Authorization header or,
// for form-driven POSTs and download links that can't set headers, a
// `token` field/query param. Compared in constant time.
func (s *uiServer) validToken(r *http.Request) bool {
	if s.token == "" {
		return false // never allow mutation on a daemon with no token
	}
	got := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		got = strings.TrimPrefix(h, "Bearer ")
	} else if t := r.URL.Query().Get("token"); t != "" {
		got = t
	} else if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "application/x-www-form-urlencoded" {
		// Never a multipart body: that is an upload, and a request without the token must not make
		// this node read and store one to look for it.
		r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
		got = r.PostFormValue("token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

// isLocalHost reports whether the request's Host authority names the local
// machine (any port). Anything else — a rebinding page's real hostname —
// is refused.
func isLocalHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host // no port
	}
	switch h {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	// Any loopback literal (127.0.0.0/8,:1) counts.
	if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// isLocalOrigin reports whether an Origin header names a localhost page —
// the daemon's own UI or a sibling local daemon's observatory.
func isLocalOrigin(origin string) bool {
	rest, ok := strings.CutPrefix(origin, "http://")
	if !ok {
		rest, ok = strings.CutPrefix(origin, "https://")
	}
	if !ok {
		return false
	}
	return isLocalHost(rest)
}

// webOriginAllowed reports whether origin is in the operator's explicit
// -allow-web-origin list — opt-in, exact-match, never a wildcard. This is
// what lets a hosted resolver surface (e.g. https://app.example.com) draw content
// from this local node, while keeping the default surface localhost-only.
func (s *uiServer) webOriginAllowed(origin string) bool {
	for _, o := range s.webOrigins {
		if o == origin {
			return true
		}
	}
	return false
}

// parseWebOrigins splits a comma-separated -allow-web-origin value, trimming
// blanks. Empty input yields no allowed web origins (the secure default).
func parseWebOrigins(csv string) []string {
	var out []string
	for _, o := range strings.Split(csv, ",") {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// loadOrCreateUIToken returns the daemon's persistent UI bearer token,
// minting one on first run. Persisted 0600 in the store dir so it survives
// restarts and the same operator's browser keeps working.
func loadOrCreateUIToken(storeDir string) (string, error) {
	path := filepath.Join(storeDir, "ui-token")
	if b, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(b)); tok != "" {
			return tok, nil
		}
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw[:])
	if err := os.WriteFile(path, []byte(tok), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

type chainInfo struct {
	Height  int `json:"height"`
	Entries int `json:"entries"`
	// HeadVersion is the head block's rule era, and Era the whole era observable
	// — the block-version census plus the two era statuses freeze manifest item
	// 19). This is the programmatic half: the cloud sheet's
	// 13b-delivery-settlement row reads `.chain.era.era4.phase` to tell "era-4
	// dark" from "the issuer's keys are off-commitment", two worlds its SKIP
	// sentence has been covering with one clause because nothing distinguished
	// them.
	//
	// Unlike the offline `silt chain-status` path, this one holds a real chain.Chain,
	// so the readiness-tally latch IS visible here and `phase` can be "pending" — the
	// one-epoch-of-notice window in which the tally has locked in and no block of the
	// new era exists yet. See chain.EraPhase.
	//
	// NOT a pointer and NOT omitempty: `chain` itself is already omitempty, so an
	// absent `chain` key means "this node is not a validator". Making `era` optional
	// too would add a second, ambiguous absence, and an era block that renders
	// identically whether it was computed or forgotten is precisely the vacuity this
	// row exists to close.
	HeadVersion uint64         `json:"headVersion"`
	Era         chain.EraState `json:"era"`
	// ForeignFormat counts the blocks peers sent in a format this build does not
	// validate, with the latest one. A rising count under a head that holds still is
	// this node stalled at an era boundary it has not been upgraded for. Always
	// present, so a zero count reads as "none seen", not "not computed".
	ForeignFormat node.ForeignFormat `json:"foreignFormat"`
	// OtherValidator is another validator a trusted validator has refused blocks from: a trusted
	// network runs one validator, so a non-zero count means a second one is running. Always present.
	OtherValidator node.OtherValidator `json:"otherValidator"`
	// Following is true on a non-voting replica (a repair judge that is not a
	// validator). SelfBonded is whether this replica shows this node's own bond
	// committed at the bond floor and unslashed: the bond a false repair claim it made
	// would be slashed from, and without which judges refuse its claims.
	Following  bool `json:"following"`
	SelfBonded bool `json:"selfBonded"`
	// VersionFloor is the maintainers' version-floor advisory in force and this node's release
	// against it; absent until one is committed.
	VersionFloor *node.VersionFloorStatus `json:"versionFloor,omitempty"`
	// Publishing is whether this network takes a publish yet: the issuer signatures a publish
	// token needs and how many validators can issue so far. Always present; needed 0 means
	// publishes carry no token.
	Publishing node.PublishingReadiness `json:"publishing"`
}

// statusInfo is the GET /api/status document. It is a NAMED type because it is cached:
// see statusSnapshotInterval for why, and computeStatus/apiStatus for how.
type statusInfo struct {
	RegistryConfigured *bool `json:"registryConfigured,omitempty"`
	// NetworkIdentity is the network this node is on, "name [tag] (genesis hash)" (the name never
	// without its tag): from its own chain, or, for a node that holds none, from a peer's genesis.
	NetworkIdentity string `json:"networkIdentity,omitempty"`
	ID              string `json:"id"`
	Peer            string `json:"peer"`
	UptimeSec       int64  `json:"uptimeSec"`
	CapUsed         int64  `json:"capUsed"`
	CapTotal        int64  `json:"capTotal"`
	Chunks          int    `json:"chunks"`
	Peers           int    `json:"peers"`
	// Stats is the WHOLE node.Stats block, or absent with countersWithheld when the
	// privacy clause fires for an unauthenticated reader. The whole block, on purpose,
	// and this over-withholds relative to's letter ("stats.bytesServed"): node.Stats
	// carries no JSON tags, so every counter is public by its Go name, and on a one-root
	// node ChunksServed × chunk size reconstructs BytesServed to within one chunk, while
	// Repairs / ShardsRebuilt / Dispersals are per-object activity signals of the same
	// root. Withholding one leaf and publishing its reconstruction closes nothing. What
	// the withheld reader loses that is NOT a serve signal — QueriesSent, Timeouts,
	// Probes, RepairFailures, BlocksCommitted — has no consumer on any page.
	Stats        *node.Stats      `json:"stats,omitempty"`
	Network      node.NetEstimate `json:"network"`
	Validator    bool             `json:"validator"`
	FloorBox     *floorBoxInfo    `json:"floorBox,omitempty"` // a -floor-box daemon's audit progress
	Reachability string           `json:"reachability"`
	Chain        *chainInfo       `json:"chain,omitempty"`
	Durability   *durabilityInfo  `json:"durability,omitempty"`
	AddressCap   addressCapInfo   `json:"addressCap"` // series A/B/E (shadow-run telemetry)
	// Faucet is the rate-limit telemetry (credit.FaucetStats): configured or not,
	// the bucket's policy and level, and the grant counters. The COUNTERS are
	// node-wide arrival-adjacent numbers, so the whole block is withheld with
	// `stats` under the privacy clause. It is NOT the arrival series (it counts
	// spenders, not fetchers) and must not be read as one.
	Faucet *faucetInfo `json:"faucet,omitempty"`
	// ServeMint is the serve-mint telemetry: node-wide aggregates of what the
	// unwitnessed lane minted against what it served. Withheld with the
	// counters under the privacy clause, like Stats.
	ServeMint *serveMintInfo `json:"serveMint,omitempty"`
	// ServeMintWithheld is the marker for the block above: it is served to the TOKEN
	// holder only. Its skim counter is the sum of every object's funded skim, which
	// on a one-object node IS that object's per-object figure 's reconstruction
	// shape, so it rides with the per-object detail, never the unauthenticated wire.
	ServeMintWithheld bool `json:"serveMintWithheld,omitempty"`
	// DeliverySettlement is the session-lane telemetry: settlements, the remainder's
	// three destinations (deposit released / pending / genuinely burned) and the guard
	// entries restored at the last boot (an upper bound on deposits lost to a
	// restart). Node-wide aggregates, no identity axis; withheld with the counters
	// like ServeMint.
	DeliverySettlement *deliverySettlementInfo `json:"deliverySettlement,omitempty"`
	// CountersWithheld is the privacy clause's marker on THIS document. It covers exactly
	// four absences: the whole `stats` block above, `durability.balance`, the whole
	// `faucet` block, and the `serveMint` block (which additionally carries its own
	// F2 marker). A marker that named less than it covers would be a false fact in the
	// other direction, so the set is enumerated here and the name is the set (S7).
	CountersWithheld bool `json:"countersWithheld,omitempty"`
	// Traffic is the transport's meter: frames and bytes sent and received per
	// message kind since start (tcpnet.Transport.Traffic). Node-wide, no peer
	// identities; served to the token holder only, like the delivery telemetry.
	Traffic map[string]tcpnet.KindTraffic `json:"traffic,omitempty"`
	// Writers is present when -writers limits who may write: the node is open to read and
	// serve, closed to writes from anyone else, and Refused counts what it turned away.
	Writers *writersInfo `json:"writers,omitempty"`
	// Privacy reports the -privacy posture on every response, tokened or not: mode is the
	// flag in force, default is the compiled default. A page renders the pre-release
	// banner when mode is "off"; a fleet observer can tell "withheld by policy" from
	// "withheld because you are not the operator" without guessing.
	Privacy privacyInfo `json:"privacy"`
	// statusExtras is EMPTY in a default build and contributes no key at all
	// (measured: the emitted JSON is byte-identical to a build with no such field).
	// Under the `bbootstrap` build tag it declares one optional pointer, `bBootstrap`,
	// which is ABSENT unless -bbootstrap is set — absent and empty stay different
	// objects, so a reader that sees no key knows the instrument is off and a reader
	// that sees the key with zero requesters knows it is on and the ledger is idle.
	//
	// It is an EMBEDDED STRUCT rather than an `any` field so that a default binary
	// contains no JSON key name for it either: encoding/json promotes an embedded
	// unexported struct's exported fields, and an empty one promotes nothing.
	//
	// IT IS CACHED BY VALUE with the rest of the document, and apiStatus's
	// shallow copy carries it verbatim: nothing below rewrites it, so two reads
	// inside one interval return the same block, which is what this gate asserts.
	// Untagged there is nothing to carry.
	statusExtras

	// THE SNAPSHOT IS NOT LIVE, AND SAYING SO IS PART OF THE MECHANISM. A
	// cache that quietly serves an old number is a silent-loss failure shape (Don't
	// #4), so every response carries its own provenance.
	//
	// snapshotTakenAtUnix is FIXED for the life of one snapshot, which is what
	// makes two reads inside one interval byte-identical everywhere it matters.
	// snapshotAgeSec is computed at SERVE time and is the one field that moves
	// between two such reads — deliberately, because it is the field that stops
	// a reader mistaking a cached value for a live one. snapshotIntervalSec
	// publishes T itself, beside the axis constants, so an analyst can price
	// the staleness without reading the source.
	SnapshotTakenAtUnix int64 `json:"snapshotTakenAtUnix"`
	SnapshotAgeSec      int64 `json:"snapshotAgeSec"`
	SnapshotIntervalSec int64 `json:"snapshotIntervalSec"`

	// economy is the node's own EconomySelf reading, taken in the SAME loop pass as
	// Durability above so that GET /api/economy/self is served from this snapshot and
	// not recomputed per request. It is unexported, so encoding/json never emits it on
	// /api/status: it is cached here, not published here.
	economy node.EconomySelf
}

// apiStatus serves the status document from a snapshot recomputed at most once per
// statusSnapshotInterval, then strips the per-object durability detail for a
// caller that presents no API token.
//
// ONE CACHE, NOT TWO. The cached document is the FULL one, and the withholding is
// applied to a copy at serve time. Keying the cache on "did this caller authenticate"
// would double the recompute rate and hand an unauthenticated attacker its own private
// cache line to drive, which is the amplification the cache exists to cap.
func (s *uiServer) apiStatus(w http.ResponseWriter, r *http.Request) {
	now := s.nowWall()
	doc, takenAt := s.statusSnapshot(now)
	out := s.readerView(doc, r)
	out.SnapshotAgeSec = int64(now.Sub(takenAt).Seconds())
	writeJSON(w, out)
}

// ---- THE COMPOSITION POINT for every serve-time withhold on the UI's read surface ----
//
// Three documents, three view functions, ONE readerAuth: readerView (GET /api/status),
// economyView (GET /api/economy/self) and libraryView (GET /api/library) are declared
// together here and every handler routes its FULL document through its view function.
// A withhold is a clause inside one of these three; never a rewrite inside a handler.
//
// THE MARKER CONVENTION. A withheld field is ABSENT, never a zero, and every absence class
// has a sibling marker whose name is the set it covers: detailWithheld (the F2 per-object
// detail), countersWithheld (the node-wide serve counters — enumerated on each field),
// linksWithheld (the library link keys), bBootstrapWithheld (the census). Absent and empty
// stay different objects on the wire.
//
// THE PREDICATE RULE, so nobody re-derives it: a NODE-WIDE AGGREGATE takes readerAuth.token
// (any accepted route — header, query or form; the same predicate as the finer per-object
// detail beside it); a PER-REQUEST CAPABILITY or PER-IDENTITY RECORD takes
// readerAuth.tokenHeader (Authorization header only — a URL secret lands in logs, and a
// capability leaked once is leaked for good). That is why the census block and the library
// link keys key on tokenHeader while the counters key on token.
//
// THE PRIVACY CLAUSE (-privacy). With the flag on (the compiled default) an unauthenticated
// reader is denied the node-wide counters and the link keys; the operator's own tokened
// reads are unchanged; -privacy=off publishes them and labels the node. Every privacy
// withhold is an ALLOW-LIST — a fresh struct naming what it KEEPS — so a field added to a
// document later ships withheld until someone decides otherwise. The opposite spelling,
// nil-ing named fields, is how the pooled selfFunding figures once shipped open (see
// withheldEconomySelf).

// readerAuth is what the node can establish about the caller of one request. It is
// computed once per request and handed to every withhold, so no clause re-derives it.
type readerAuth struct {
	// token: the API token arrived by ANY accepted route — Authorization header, ?token=
	// query, or form field. This is what mutations require and what the F2 per-object
	// durability withhold keys on.
	token bool
	// tokenHeader: the API token arrived in the Authorization header ONLY. A query
	// or form token does not count. This is the operator predicate the B_bootstrap
	// block keys on: a URL secret lands in access logs, proxy logs, Referer
	// headers and browser history, so a credential that can ride the URL cannot be
	// the thing that establishes "the reader is the operator". The dashboard
	// already sends the header (cmd/silt/ui/app.js), so nothing the operator uses
	// loses access.
	tokenHeader bool
	// privacy: the -privacy process flag is ON for this node. Not a fact about the
	// caller, but every privacy clause needs it beside the two token facts, and reading
	// it here keeps the clauses free of server state.
	privacy bool
}

// readerAuthFor computes the reader's authorisation state once for a request.
func (s *uiServer) readerAuthFor(r *http.Request) readerAuth {
	return readerAuth{token: s.validToken(r), tokenHeader: s.validTokenHeader(r), privacy: s.privacy}
}

// readerView is THE ONE COMPOSITION POINT for every serve-time withhold on GET /api/status.
// It takes the cached FULL document and the request, copies the document, and applies each
// withhold as one clause on the copy. Every withhold this surface will ever carry belongs
// here as another clause — the per-object detail (token), the B_bootstrap block
// (header token, tag-split), and's node-wide counters (a process flag, build owed) when
// they land — so one document never grows N ad-hoc rewrites with N marker conventions. The
// document's correctness argument everywhere is "absent and empty are different objects";
// keeping the withholds in one function is what keeps that argument checkable.
//
// THE CACHE IS NEVER MUTATED. out is a shallow copy; every clause ASSIGNS a new value or
// nil into the copy and never writes through a pointer the cached document also holds
// (withheldDurability returns a new struct for exactly this reason). A clause that
// cleared *doc.X in place would withhold it from the operator's next read too.
func (s *uiServer) readerView(doc *statusInfo, r *http.Request) *statusInfo {
	out := *doc
	auth := s.readerAuthFor(r)
	if auth.token {
		configured := s.reg != nil
		out.RegistryConfigured = &configured
	}
	if !auth.token {
		out.Durability = withheldDurability(doc.Durability) //
		out.ServeMint = nil                                 // F2: its skim sum reconstructs a lone object's funded figure
		out.ServeMintWithheld = true
		out.DeliverySettlement = nil // token holders only, with the counters (the same shape one lane over)
		out.Traffic = nil            // token holders only: what this node spends its bandwidth on
	}
	if auth.privacy && !auth.token {
		// The node-wide serve counters. Assign, never mutate — the Stats
		// pointer and the Balance pointer are shared with the cached
		// document.
		out.Stats = nil
		out.ServeMint = nil
		out.DeliverySettlement = nil
		out.Faucet = nil
		out.Durability = privacyWithheldDurability(out.Durability)
		out.CountersWithheld = true
	}
	withholdBBootstrap(&out.statusExtras, auth.tokenHeader) // a no-op in a default build
	return &out
}

// privacyWithheldDurability is the privacy clause's ALLOW-LIST for the durability block:
// it keeps bountyOn and the F2 marker and nothing else. No balance (covered by
// countersWithheld), and the per-object detail is already gone because the clause only
// fires for a reader without a token.
func privacyWithheldDurability(di *durabilityInfo) *durabilityInfo {
	if di == nil {
		return nil
	}
	return &durabilityInfo{BountyOn: di.BountyOn, DetailWithheld: di.DetailWithheld}
}

// economyView is the composition point for GET /api/economy/self. Two ALLOW-LISTS compose:
// withheldEconomySelf for a reader without a token (F2), then privacyWithheldEconomySelf
// when the privacy clause fires. Each returns a fresh struct naming what it keeps.
func (s *uiServer) economyView(full economySelf, auth readerAuth) economySelf {
	out := full
	if !auth.token {
		out = withheldEconomySelf(out)
	}
	if auth.privacy && !auth.token {
		out = privacyWithheldEconomySelf(out)
	}
	return out
}

// privacyWithheldEconomySelf is the privacy clause's ALLOW-LIST for the self document: the
// tier label, the two markers and the provenance stamps. revenue, margin and wash are all
// covered by countersWithheld — wash is a RATIO of the two withheld byte counts and would
// leak their quotient, so it goes with them (S7: the marker names the whole covered set).
func privacyWithheldEconomySelf(full economySelf) economySelf {
	return economySelf{
		Tier:                full.Tier,
		DetailWithheld:      full.DetailWithheld,
		CountersWithheld:    true,
		SnapshotTakenAtUnix: full.SnapshotTakenAtUnix,
		SnapshotAgeSec:      full.SnapshotAgeSec,
		SnapshotIntervalSec: full.SnapshotIntervalSec,
	}
}

// libraryView is the composition point for GET /api/library. A link is a permanent
// retrieve-and-decrypt capability (core/link), and a label is the operator's own note about a file,
// so the rows go only to a reader that presented the token in the Authorization header. That is so
// whatever -privacy says: that flag governs the node's counters, not the operator's files. Any
// other reader learns whether this node keeps links and how many files the network lists.
func (s *uiServer) libraryView(doc libraryDoc, auth readerAuth) libraryDoc {
	if auth.tokenHeader {
		return doc
	}
	// OpaqueToYou stays zero: against NetworkFiles it would count the saved links.
	return libraryDoc{Library: []libraryRow{}, ListingKnown: doc.ListingKnown, NetworkFiles: doc.NetworkFiles,
		LinksWithheld: true, KeepsLinks: doc.KeepsLinks}
}

// faucetInfo is the wire form of credit.FaucetStats. Configured false means the
// faucet is unlimited and every counter is zero and meaningless; the block is present so
// "unlimited" and "withheld" stay different objects on the wire.
// serveMintInfo mirrors credit.ServeMintStats on the wire.
type deliverySettlementInfo struct {
	Settlements            int64 `json:"settlements"`
	SettledCredits         int64 `json:"settledCredits"`
	SettledIncrements      int64 `json:"settledIncrements"`
	SessionsClosed         int64 `json:"sessionsClosed"`
	RefundedCredits        int64 `json:"refundedCredits"`
	PendingRefundCredits   int64 `json:"pendingRefundCredits"`
	BurnedCredits          int64 `json:"burnedCredits"`
	RefundsBurnedNoAccount int64 `json:"refundsBurnedNoAccount"`
	RefundsBurnedAtCap     int64 `json:"refundsBurnedAtCap"`
	RestoredGuardEntries   int64 `json:"restoredGuardEntries"`
	GuardFullRefusals      int64 `json:"guardFullRefusals"` // delivery-lane opens/funds refused at a guard full of live entries
}

type serveMintInfo struct {
	BytesPerCredit          int64 `json:"bytesPerCredit"`
	ServedBytes             int64 `json:"servedBytes"`
	MintedCredits           int64 `json:"mintedCredits"`  // gross of reversal
	SkimmedCredits          int64 `json:"skimmedCredits"` // gross of reversal
	ReversedCredits         int64 `json:"reversedCredits"`
	ZeroMintServes          int64 `json:"zeroMintServes"`
	RemainderBytesServerLeg int64 `json:"remainderBytesServerLeg"`
	RemainderBytesEscrowLeg int64 `json:"remainderBytesEscrowLeg"`
	// A2 supersede-suppression. Three stored counters, one live-lane sum and three
	// DERIVED numbers, all node-wide with no identity axis. They ride the block's
	// existing serveMintWithheld + countersWithheld markers rather than adding a
	// fourth: on a one-root node these are that root's served bytes split by whether
	// a fetch was paid, which is the F2 join with a payment axis added.
	ServeBytesObjectAware  int64 `json:"serveBytesObjectAware"`
	ServeBytesWitnessed    int64 `json:"serveBytesWitnessed"`
	ServeBytesLaneEvicted  int64 `json:"serveBytesLaneEvicted"` // the pony's wage confiscated at the lane cap
	ServeBytesInFlight     int64 `json:"serveBytesInFlight"`
	ServedBytesUnwitnessed int64 `json:"servedBytesUnwitnessed"`
	// ServedBytesUnwitnessable is the plain-path floor (manifest chunks have no root),
	// never a suppression signal.
	ServedBytesUnwitnessable int64 `json:"servedBytesUnwitnessable"`
	// LaneOn is whether this node ACCEPTS paid delivery sessions
	// (-accept-delivery-receipts). It is the third disambiguator of a zero coverage and
	// the most common one: with the lane off SettleDelivery is never called, so an
	// entirely honest node prints receiptCoverage 0 beside a large serveBytesObjectAware,
	// and the RC ships default-OFF. Same shape and same reason as
	// economySelfFunding.bountyOn does for the -economy flag.
	LaneOn bool `json:"laneOn"`
	// ReceiptCoverage is witnessed / object-aware. A zero means one of THREE things and
	// the block carries all three disambiguators: laneOn false (not accepting receipts at
	// all), serveBytesObjectAware zero (nothing witnessable served yet), or a real
	// suppression. Read it beside both.
	//
	// IT IS A LOWER BOUND, NOT A RATE. In-flight and evicted bytes sit in the denominator
	// and never in the numerator, so a node with open unsettled sessions — or one losing
	// lanes at the cap — reads below 1 with zero suppression. Read the BAND
	// [witnessed, witnessed+inFlight] / objectAware, both ends computable from fields
	// published right here, and fire a coverage abort only on the UPPER end. Between the
	// ends the window is too short, not the network too poor.
	ReceiptCoverage float64 `json:"receiptCoverage"`
}

type faucetInfo struct {
	Configured     bool  `json:"configured"`
	Capacity       int64 `json:"capacity,omitempty"`
	PerInterval    int64 `json:"perInterval,omitempty"`
	IntervalSec    int64 `json:"intervalSec,omitempty"`
	DenyFloor      int64 `json:"denyFloor,omitempty"`
	Level          int64 `json:"level"`
	GrantsIssued   int64 `json:"grantsIssued"`
	GrantsDegraded int64 `json:"grantsDegraded"`
	GrantsDenied   int64 `json:"grantsDenied"`  // distinct identities refused at a spend gate — the counter that moves on a denial
	GrantsPending  int64 `json:"grantsPending"` // registrations awaiting a spend; NOT denials
	// The affordability floor (build-immutable #4). Refusals at the spend
	// gates for want of CREDIT — not for want of a faucet token — so they are reported
	// whether or not a bucket is configured. FLOOR DETECTOR ONLY: a non-zero value
	// proves honest demand is being refused somewhere and can abort a canary; a zero
	// value proves nothing, because an adversary inflates the number at will with
	// underfunded identities. The note ships beside the numbers so no reader can quote
	// them without the caveat.
	SpendRefusedInsufficientCredit int64  `json:"spendRefusedInsufficientCredit"`
	SpendRefusersDistinct          int64  `json:"spendRefusersDistinct"`
	SpendRefusalNote               string `json:"spendRefusalNote"`
}

// spendRefusalNote is the honest limit that ships with the affordability floor.
const spendRefusalNote = "FLOOR detector only: non-zero proves honest demand is being refused somewhere; zero proves NOTHING (an adversary inflates this at will with underfunded identities)"

// privacyInfo is the -privacy posture published on every GET /api/status response.
type privacyInfo struct {
	Mode    string `json:"mode"`    // "on" | "off" — the flag in force on this node
	Default string `json:"default"` // the compiled default, so a reader can tell a chosen posture from an inherited one
}

// privacyDefaultWithheld is the compiled default of -privacy: WITHHELD in every build. There
// is no beta/release flip in code: a default that a human must remember to flip at release
// is a default that will one day ship wrong, and the guarantee sentence — "this data
// is not exposed in production without the explicit -privacy=off flag" — is honoured
// literally by having no flip. Beta nodes that want the counters published run
// -privacy=off and are labelled as such. .github/workflows/release.yml asserts this
// default on the built artifact.
const privacyDefaultWithheld = true

func privacyModeName(withheld bool) string {
	if withheld {
		return "on"
	}
	return "off"
}

// parsePrivacyFlag turns the -privacy string into the posture, refusing anything but the
// two accepted values. A bool flag would reject the literal syntax -privacy=off at
// parse time, and a silent fallback on a typo would be either a silent-loss shape
// (-privacy=false meaning "on") or a privacy failure (-privacy=0 meaning "off"), so the
// only accepted spellings are "on" and "off" and everything else refuses to start.
func parsePrivacyFlag(v string) (withheld bool, err error) {
	switch v {
	case "on":
		return true, nil
	case "off":
		return false, nil
	}
	return false, fmt.Errorf("-privacy %q refused: use on (the default: what this node has served and earned is shown only with the UI's token) or off (any reader on this computer sees it)", v)
}

// validTokenHeader is validToken restricted to the Authorization header: no query
// token, no form token. See readerAuth.tokenHeader for why the block needs the narrower
// predicate. Same constant-time comparison, same refusal on a tokenless daemon.
func (s *uiServer) validTokenHeader(r *http.Request) bool {
	if s.token == "" {
		return false
	}
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(h, "Bearer ")), []byte(s.token)) == 1
}

// statusSnapshot returns the cached document, recomputing it if it is older than
// statusSnapshotInterval. It returns the instant the document was taken so the caller
// can publish its age.
func (s *uiServer) statusSnapshot(now time.Time) (*statusInfo, time.Time) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.statusDoc != nil && now.Sub(s.statusTaken) < statusSnapshotInterval {
		return s.statusDoc, s.statusTaken
	}
	s.statusDoc = s.computeStatus(now)
	s.statusTaken = now
	// The flow ring rides THIS recompute (ui_economy.go): one sample lands per
	// flowSampleInterval, off the document just computed, so /api/economy/flows and
	// /api/economy/g difference the same accounting /api/status published rather
	// than a second read of the ledger taken at a different instant. No timer, no
	// goroutine.
	s.noteFlowSample(now, s.statusDoc)
	return s.statusDoc, s.statusTaken
}

// invalidateStatus drops the cached document so the next read recomputes. Called after
// a token-gated mutation completes; see guard step 5.
func (s *uiServer) invalidateStatus() {
	s.statusMu.Lock()
	s.statusDoc = nil
	s.statusMu.Unlock()
}

// computeStatus does the O(R) + O(chunks) work: the whole account census, the whole
// chunk store, the routing table. This is the body that used to run on the event loop
// once per request.
func (s *uiServer) computeStatus(now time.Time) *statusInfo {
	out := &statusInfo{}
	if v, ok := s.network.Load().(string); ok {
		out.NetworkIdentity = v
	}
	out.ID = s.nd.ID().String()
	out.Peer = s.selfPeer
	uptime := now.Sub(s.started)
	out.UptimeSec = int64(uptime.Seconds())
	out.Validator = s.validator
	out.FloorBox = s.floorBox.info()
	out.Peers = s.peerCount()
	out.SnapshotTakenAtUnix = now.Unix()
	out.SnapshotIntervalSec = int64(statusSnapshotInterval / time.Second)
	out.Privacy = privacyInfo{Mode: privacyModeName(s.privacy), Default: privacyModeName(privacyDefaultWithheld)}
	s.onLoop(func() {
		if ch := s.nd.Chain(); ch != nil && ch.Len() > 0 {
			out.NetworkIdentity = ch.NetworkIdentity()
		}
		out.Reachability = s.nd.Reachability().String()
		if s.capRep != nil {
			out.CapUsed, out.CapTotal = s.capRep.Capacity()
		}
		if ids, err := s.nd.Store().List(context.Background()); err == nil {
			out.Chunks = len(ids)
		}
		st := s.nd.Stats
		out.Stats = &st
		if s.traffic != nil {
			out.Traffic = s.traffic()
		}
		out.Network = s.nd.EstimateNetwork()
		if s.writesRefused != nil {
			out.Writers = &writersInfo{Restricted: true, Refused: s.writesRefused()}
		}
		if ch := s.nd.Chain(); ch != nil {
			era := ch.EraState()
			out.Chain = &chainInfo{Height: ch.Len(), Entries: ch.EntryCount(),
				HeadVersion: era.Census.HeadVersion, Era: era, ForeignFormat: s.nd.ForeignFormat(), OtherValidator: s.nd.OtherValidator(),
				Following: s.nd.ChainFollower(), SelfBonded: ch.BondQualified(s.nd.ID())}
			out.Chain.Publishing, _ = s.nd.PublishingReadiness()
			if vf, ok := s.nd.VersionFloor(); ok {
				out.Chain.VersionFloor = &vf
			}
		}
		out.Durability = s.durabilitySnapshot(uptime)
		if fs := s.nd.FaucetStats(); fs.Configured {
			out.Faucet = &faucetInfo{Configured: true, Capacity: fs.Capacity, PerInterval: fs.Refill, IntervalSec: fs.IntervalNanos / 1e9,
				DenyFloor: fs.DenyFloor, Level: fs.Level, GrantsIssued: fs.GrantsIssued, GrantsDegraded: fs.GrantsDegraded, GrantsDenied: fs.GrantsDenied, GrantsPending: fs.GrantsPending,
				SpendRefusedInsufficientCredit: fs.SpendRefusedInsufficientCredit, SpendRefusersDistinct: fs.SpendRefusersDistinct, SpendRefusalNote: spendRefusalNote}
		} else {
			// Unlimited faucet: every faucet number is meaningless, but a spend gate can
			// still refuse for want of credit, so the floor counters ship here too.
			out.Faucet = &faucetInfo{SpendRefusedInsufficientCredit: fs.SpendRefusedInsufficientCredit,
				SpendRefusersDistinct: fs.SpendRefusersDistinct, SpendRefusalNote: spendRefusalNote}
		}
		sm := s.nd.ServeMintStats()
		out.ServeMint = &serveMintInfo{BytesPerCredit: sm.BytesPerCredit, ServedBytes: sm.ServedBytes, MintedCredits: sm.MintedCredits,
			SkimmedCredits: sm.SkimmedCredits, ReversedCredits: sm.ReversedCredits, ZeroMintServes: sm.ZeroMintServes,
			RemainderBytesServerLeg: sm.RemainderBytesServerLeg, RemainderBytesEscrowLeg: sm.RemainderBytesEscrowLeg,
			ServeBytesObjectAware: sm.ObjectAwareBytes, ServeBytesWitnessed: sm.WitnessedBytes,
			ServeBytesLaneEvicted: sm.LaneEvictedBytes, ServeBytesInFlight: sm.InFlightBytes,
			ServedBytesUnwitnessed: sm.UnwitnessedBytes, ServedBytesUnwitnessable: sm.UnwitnessableBytes,
			LaneOn: s.nd.DeliveryLaneOn(), ReceiptCoverage: sm.ReceiptCoverage}
		ds := s.nd.DeliverySettlementStats()
		out.DeliverySettlement = &deliverySettlementInfo{Settlements: ds.Settlements, SettledCredits: ds.SettledCredits, SettledIncrements: ds.SettledIncrements,
			SessionsClosed: ds.SessionsClosed, RefundedCredits: ds.RefundedCredits, PendingRefundCredits: ds.PendingRefundCredits, BurnedCredits: ds.BurnedCredits,
			RefundsBurnedNoAccount: ds.RefundsBurnedNoAccount, RefundsBurnedAtCap: ds.RefundsBurnedAtCap, RestoredGuardEntries: ds.RestoredGuardEntries,
			GuardFullRefusals: ds.GuardFullRefusals}
		out.economy = s.nd.EconomySelf()
		out.AddressCap = s.addressCapSnapshot()
		if s.statusExtra != nil {
			s.statusExtra(&out.statusExtras)
		}
	})
	return out
}

// withheldDurability returns the durability block an UNAUTHENTICATED reader gets: the
// aggregates, and no per-object array.
//
// THE LEAK. RecordServeToObject adds ⌊Σbytes/(SkimDen·Dλ)⌋ to an object's funded reserve
// (core/credit/escrow.go; the skim is one credit per 8·Dλ = 3,145,728
// bytes served on a lane, and before it one credit per 8 bytes), so `delta funded × 8 × Dλ`
// recovers the byte count served of a NAMED content root to within 3.1 MiB — the leak the
// old arithmetic exposed exactly is now coarsened 3,145,728×, but a delta of one is still
// "≥ 3 MiB of this root went to someone", and the per-object join is the harm, not the
// resolution. Joined to the B_bootstrap
// block's per-identity decomposition that is who-fetched-what verbatim, it needs no flag
// and no token. Don't #3 is a bright line.
//
// WHY A TOKEN AND NOT LESS PRECISION. Rounding a CUMULATIVE counter does not stop delta
// extraction: an observer polling across the rounding boundary still recovers the
// increments, and the increments are the leak. Same trap as adding noise per request to
// a cumulative cell. The cache above bounds the extraction RATE and leaves the join
// intact at low traffic, where one interval routinely holds one fetch.
//
// WHY THE TOKEN IS SOUND HERE, against the own F9 critique of tokens. F9's objections
// all turn on the secret having to TRAVEL to a remote analyst: printed to stdout,
// carried in a URL, doubling as a write capability. The consumer of this block is the
// operator's OWN node — the embedded UI already attaches the bearer token to every
// same-origin /api/ call (cmd/silt/ui/app.js) and cloudtest already reads `funded` with
// an Authorization header — so the secret never travels and the holder already has write
// control. F9's remaining point was that tokening the histogram would not close F2
// because `funded` stayed open. This is that half.
//
// WITHHELD IS NOT EMPTY. objects is ABSENT, never []: an empty array means "this node
// caretakes nothing", a missing key means "withheld". Same absent-vs-empty discipline as
// the minimum-requester floor.
//
// WHAT STAYS OPEN, AND WHAT THAT LEAVES. bountyOn and the node's own balance carry no root.
// But "names no root" is a property of the SURFACE, not of a field: GET /api/roots publishes
// every held root unauthenticated, so on a node holding ONE root every node-wide counter —
// balance here, stats.BytesServed above, revenue.* on the sibling endpoint — is that root's
// counter. That was; since those counters are withheld from unauthenticated readers by
// default (readerView's privacy clause) and published only under
// -privacy=off, labelled. Under -privacy=off it is bounded to floor(uptime/T) observations by
// The shared snapshot and NOT closed by this gate. Closing it means gating stats.BytesServed,
// which the cross-origin observatory reads with no token by design; that trade is deliberate,
// the appended correction.
func withheldDurability(di *durabilityInfo) *durabilityInfo {
	if di == nil {
		return nil
	}
	return &durabilityInfo{
		BountyOn:       di.BountyOn,
		BountyBaseZero: di.BountyBaseZero,
		Balance:        di.Balance,
		DetailWithheld: true,
	}
}

// durabilityInfo makes the built-but-previously-invisible S7 repair economy
// observable: the node's credit balance (what serving earned) and, per
// object it caretakes, the funded reserve, lifetime skim/pay, and the projected
// funded horizon. `bountyOn` reports whether repair bounties actually PAY on this
// node (the -economy switch) — an economy whose escrows fill but never disburse
// reads very differently from one that is live. Standing is never in this block
// (Invariant A: credits fund durability, never consensus weight).
type durabilityInfo struct {
	BountyOn bool `json:"bountyOn"`
	// BountyBaseZero counts repair releases whose bounty base was ZERO for the
	// object's geometry shardBytes below one credit of fetch; it was
	// k·shardBytes until the F1 re-pricing, which is why the zero class widened
	// 10.008×) — a bounty silently OFF, surfaced where the
	// -economy operator looks. A node-wide count that
	// names no root; withheld with the counters under the privacy clause.
	BountyBaseZero int `json:"bountyBaseZero"`
	// Balance is a POINTER so the privacy clause can omit it: an int64 with omitempty
	// would omit a legitimate zero balance, which is a false absence (S7). Present, it
	// may legitimately be 0.
	Balance *int64 `json:"balance,omitempty"`
	// Objects is TOKEN-GATED and ABSENT without one; see withheldDurability for the
	// mechanism and the reasoning. detailWithheld tells the two absences apart:
	// `objects: []` means this node caretakes nothing, `detailWithheld: true` with
	// no objects key means the caller did not authenticate.
	Objects        []objDurability `json:"objects,omitempty"`
	DetailWithheld bool            `json:"detailWithheld"`
}

type objDurability struct {
	Root    string `json:"root"`
	Reserve int64  `json:"reserve"`
	Funded  int64  `json:"funded"`
	// the two legs of Funded. The wash loop's recoverable money is the
	// SKIM; a combined figure leaves "escrow recovered by self-repair" with no
	// denominator. Rides this block's existing token gate + detailWithheld (F2).
	FundedPrepay int64 `json:"fundedPrepay"`
	FundedSkim   int64 `json:"fundedSkim"`
	Paid         int64 `json:"paid"`
	Repairs      int64 `json:"repairs"`
	HorizonSec   int64 `json:"horizonSec"` // -1 = not yet measurable (no burn observed); >=0 = projected
	// Finite is credit.Horizon's own second return: true only when a real burn has
	// been observed (Paid>0) so the horizon is measurable. false renders as "horizon
	// not yet measurable", NEVER as "perpetual" (instruments.go) — never fake
	// precision. Cliff is the solvency early-warning: the
	// reserve has a measurable, finite horizon within the warning window, i.e. the
	// object's funded durability runs out soon at the observed burn rate.
	Finite bool `json:"finite"`
	Cliff  bool `json:"cliff"`
}

// durabilitySnapshot builds the durability block from the node's cared objects.
// Loop-only (CaredDurability reads n.care); called inside apiStatus's onLoop.
// The funded horizon is projected over `uptime` — the node's observation window
// for the burn rate — matching credit.Horizon's semantics.
func (s *uiServer) durabilitySnapshot(uptime time.Duration) *durabilityInfo {
	cared := s.nd.CaredDurability()
	di := &durabilityInfo{
		BountyOn:       s.nd.RepairBountyEnabled(),
		BountyBaseZero: s.nd.Stats.BountyBaseZero,
		Balance:        new(int64),
		Objects:        make([]objDurability, 0, len(cared)),
	}
	*di.Balance = s.nd.CreditBalance()
	for _, rd := range cared {
		hs := int64(-1)
		finite := false
		cliff := false
		if h, ok := credit.Horizon(rd.Snapshot, ports.Duration(uptime)); ok {
			finite = true
			hs = int64(h / ports.Duration(time.Second))
			// Cliff: a measurable horizon at or below the warning window is the
			// funding-cliff early-warning (Panel 1). A depleted reserve (horizon 0)
			// is the sharpest cliff. Not-yet-measurable (finite==false) is never a
			// cliff — an unmeasured burn is not a proven-safe one, so it is surfaced
			// as "not yet measurable", not as green.
			cliff = h <= horizonWarningWindow
		}
		di.Objects = append(di.Objects, objDurability{
			Root:         rd.Root.String(),
			Reserve:      rd.Snapshot.Balance,
			Funded:       rd.Snapshot.Funded,
			FundedPrepay: rd.Snapshot.FundedPrepay,
			FundedSkim:   rd.Snapshot.FundedSkim,
			Paid:         rd.Snapshot.Paid,
			Repairs:      rd.Snapshot.Repairs,
			HorizonSec:   hs,
			Finite:       finite,
			Cliff:        cliff,
		})
	}
	return di
}

// horizonWarningWindow is how close to the funded horizon running out an object's
// reserve must be before Panel 1 flags a cliff. It is a presentation threshold
// (evolving-tier), not a mechanism: it changes no validity, disbursement, or
// standing rule — it only decides when the dashboard turns a bar red. 30 days is a
// conservative re-endowment lead time for an operator watching cold data. Local to
// the read path; no network number is invented here.
const horizonWarningWindow = ports.Duration(30 * 24 * time.Hour)

// apiEconomySelf serves the economy-observability SELF panels: the four LOCAL-EXACT panels an operator reads to see their own
// economy's health from ONE node, with no aggregator and no network estimation.
// Every field is read from this node's own Ledger/care state, so every number is
// local-exact. It ships cert-free and economy-OFF: with the repair economy off the
// escrows still fill (the auto-skim), so the accounting is real; only the bounty
// disbursement is dormant, which `bountyOn` reports. Read-only GET; reading moves
// nothing (the gate lets read-only localhost through without a token).
//
// Knowability tier is stamped per block: everything here is "local-exact" except
// the wash AUTHENTICITY, which is "not-knowable" (Douceur — a node cannot prove
// another identity is a Sybil), so the wash block is a SHAPE self-check labeled
// "suspected", never "detected", and is never a slashing input.
func (s *uiServer) apiEconomySelf(w http.ResponseWriter, r *http.Request) {
	// Panel 2 margin: revenue is local-exact; operator cost is off-ledger and
	// private, so it is an OPTIONAL query parameter (?cost=N credits/observation
	// window), never a persisted flag. Absent, the margin is "cost not supplied"
	// and only revenue renders — the panel never asserts a margin it cannot ground.
	costGiven := false
	var cost int64
	if c := r.URL.Query().Get("cost"); c != "" {
		if v, err := strconv.ParseInt(c, 10, 64); err == nil {
			cost = v
			costGiven = true
		}
	}

	// ONE SNAPSHOT, TWO DOCUMENTS. This endpoint republishes the ledger
	// aggregates /api/status carries (balance, bytes served, the escrow sums),
	// so it reads the SAME cached document, taken at the same instant and
	// recomputed at most once per statusSnapshotInterval. As first shipped it
	// recomputed per request:it step in selfFunding.skimIn — 131,104 bytes of a
	// root /api/roots had named — with no token and at the reader's own rate,
	// the exact defect this gate was to close on the sibling. A second cache
	// would double the recompute an unauthenticated flood can drive; a separate
	// interval would let the two documents be diffed against each other. So
	// there is one.
	now := s.nowWall()
	doc, takenAt := s.statusSnapshot(now)
	self := doc.economy
	di := doc.Durability
	if di == nil {
		di = &durabilityInfo{}
	}

	// Panel 3 (is durability self-funding): skim-in vs bounty-out. funded is the
	// lifetime skim-in (prepay + auto-skim); paid is the lifetime bounty-out. A
	// persistent paid>funded is the drain signal. Pooled + per-object.
	var poolFunded, poolPrepay, poolSkim, poolPaid int64
	objects := make([]economyObject, 0, len(di.Objects))
	for _, o := range di.Objects {
		poolFunded += o.Funded
		poolPrepay += o.FundedPrepay
		poolSkim += o.FundedSkim
		poolPaid += o.Paid
		objects = append(objects, economyObject{
			Root:       o.Root,
			Reserve:    o.Reserve,
			SkimIn:     o.Funded,
			PrepayIn:   o.FundedPrepay,
			AutoSkimIn: o.FundedSkim,
			BountyOut:  o.Paid,
			Net:        o.Funded - o.Paid,
			Repairs:    o.Repairs,
			HorizonSec: o.HorizonSec,
			Finite:     o.Finite,
			Cliff:      o.Cliff,
		})
	}

	// Panel 4 (wash self-check): the SHAPE only. Serve/fetch byte symmetry near 1.0
	// plus net-negative churn is the wash signature — but authenticity is
	// not-knowable, so this is a self-check that lets an HONEST operator SEE their
	// own shape and show they are not the cluster. Never authenticity, never a
	// slash input. Symmetry = min/max so it is in [0,1] and undefined (0) when the
	// node has neither served nor fetched.
	symmetry := 0.0
	if self.ServedBytes > 0 || self.FetchedBytes > 0 {
		lo, hi := self.ServedBytes, self.FetchedBytes
		if lo > hi {
			lo, hi = hi, lo
		}
		if hi > 0 {
			symmetry = float64(lo) / float64(hi)
		}
	}
	// "suspected" only: symmetric byte flow (near 1:1 serve:fetch) AND a
	// non-positive balance (churn that nets to nothing or debt) is the shape a wash
	// pair leaves. An honest hot server has high symmetry but a POSITIVE balance;
	// an honest leech has low symmetry. The conjunction is what narrows it.
	washSuspected := symmetry >= washSymmetryThreshold && self.Balance <= 0

	out := economySelf{
		Tier: "local-exact",
		Revenue: &economyRevenue{
			Balance:      self.Balance,
			ServedBytes:  self.ServedBytes,
			FetchedBytes: self.FetchedBytes,
			RepairsDone:  self.RepairsDone,
			BountyEarned: self.BountyEarned,
			// Serve revenue is what the balance holds net of repair revenue; it is a
			// derived split for the panel, not a second accumulator. It can be
			// negative if the node has spent (funded escrows, publish fees) more than
			// it earned serving — that is real and honestly shown.
			ServeRevenue: self.Balance - self.BountyEarned,
			// the wash SHAPE, carried with its honest limit on the wire so no
			// reader can quote the number without the caveat.
			BountyPaidToPriorFetcherPayments: self.BountyToPriorFetcherPayments,
			BountyPaidToPriorFetcherCredits:  self.BountyToPriorFetcherCredits,
			BountyPaidToPriorFetcherNote:     "SHAPE only: a repairer may legitimately have fetched survivor shards from this judge. Read beside wash.symmetry; never a slashing or disbursement input",
		},
		Margin: &economyMargin{
			CostGiven: costGiven,
			Cost:      cost,
			Margin:    self.Balance - cost,
			Note:      "revenue is local-exact; cost is operator-supplied (?cost=N), so margin is exact GIVEN your cost number",
		},
		SelfFunding: &economySelfFunding{
			SkimIn:     poolFunded,
			PrepayIn:   poolPrepay,
			AutoSkimIn: poolSkim,
			BountyOut:  poolPaid,
			Net:        poolFunded - poolPaid,
			BountyOn:   di.BountyOn,
		},
		Wash: &economyWash{
			Symmetry:             symmetry,
			BalanceNonPositive:   self.Balance <= 0,
			Suspected:            washSuspected,
			AuthenticityKnowable: false,
			Note:                 "SHAPE self-check only. Authenticity is not-knowable (Douceur); this is 'suspected', never 'detected', and never a slashing input",
		},
		Objects:             objects,
		SnapshotTakenAtUnix: doc.SnapshotTakenAtUnix,
		SnapshotAgeSec:      int64(now.Sub(takenAt).Seconds()),
		SnapshotIntervalSec: doc.SnapshotIntervalSec,
	}
	out = s.economyView(out, s.readerAuthFor(r))
	writeJSON(w, &out)
}

// withheldEconomySelf returns the SELF document an UNAUTHENTICATED reader gets. It is
// an ALLOW-LIST: a fresh struct carrying only the fields named here, so a field added
// to economySelf later ships withheld until someone decides otherwise — the same shape
// as withheldDurability, and the opposite of nil-ing one named field, which is how the
// pooled selfFunding figures shipped open in the first place.
//
// selfFunding IS WITHHELD, not just objects. skimIn is the sum of objects[].funded, and
// on a node caretaking ONE object — every node from its first published object to its
// second — the sum IS the withheld per-object counter, bit for bit, while /api/roots
// names the root. Withholding the array and publishing its one-term sum closed nothing.
//
// What stays open: revenue (the node-wide balance and byte totals), margin and wash (derived
// from them), the provenance stamps. These are the same node-wide aggregates /api/status
// publishes and the observatory reads; on a node holding one root they are that root's counters
// (closed by default: withheld from unauthenticated readers
// unless the operator runs -privacy=off; see readerView).
//
// REVENUE IS REBUILT, not passed through. The allow-list is at the economySelf
// field level, so a field added to economyRevenue would ship OPEN — the exact shape
// this comment warns about, one level down. bountyPaidToPriorFetcher* is a bounty-out
// figure: on a node caretaking ONE root it IS that root's withheld objects[].bountyOut
// while /api/roots names the root. So the withheld document carries a fresh
// economyRevenue with those two fields dropped and the note replaced.
//
// It COPIES rather than writing through the pointer, and the reason is not the cache:
// apiEconomySelf allocates a fresh &economyRevenue per request off a value copy of the
// snapshot, so there is no shared Revenue to corrupt today. The copy is here so that
// stays true if a caller ever hands this function a shared block — a withhold clause
// that mutates its input is one caller away from withholding a field from the operator's
// next read too (the readerView rule, stated there against a cache that DOES exist).
func withheldEconomySelf(full economySelf) economySelf {
	rev := full.Revenue
	if rev != nil {
		open := *rev
		open.BountyPaidToPriorFetcherPayments, open.BountyPaidToPriorFetcherCredits = 0, 0
		open.BountyPaidToPriorFetcherNote = "withheld: token-gated (F2)"
		rev = &open
	}
	return economySelf{
		Tier:                full.Tier,
		Revenue:             rev,
		Margin:              full.Margin,
		Wash:                full.Wash,
		DetailWithheld:      true,
		SnapshotTakenAtUnix: full.SnapshotTakenAtUnix,
		SnapshotAgeSec:      full.SnapshotAgeSec,
		SnapshotIntervalSec: full.SnapshotIntervalSec,
	}
}

// washSymmetryThreshold is how close serve:fetch byte flow must be to 1:1 before
// the wash self-check calls the shape "suspected". Presentation threshold
// (evolving-tier), not a mechanism: it gates a dashboard label, never a slash. A
// wash pair ping-pongs bytes, so its serve and fetch totals track each other;
// 0.9 catches near-symmetric flow while leaving an honest hot server (serves far
// more than it fetches below it.
const washSymmetryThreshold = 0.9

// economySelf is the SELF-panel response (GET /api/economy/self). One flat object
// carrying the four local-exact panels: Revenue+Margin (Panel 2 am-I-profitable),
// SelfFunding (Panel 3 is-durability-self-funding), Wash (Panel 4 wash self-check),
// and Objects (Panel 1 my-solvency, per cared object with its cliff flag).
type economySelf struct {
	Tier string `json:"tier"` // "local-exact" — every field here is read from this node's own ledger
	// Revenue, Margin and Wash are POINTERS so the privacy clause can omit them; present,
	// they are always all three present. countersWithheld covers exactly these three
	// (wash is a ratio of the two withheld byte totals).
	Revenue          *economyRevenue `json:"revenue,omitempty"`
	Margin           *economyMargin  `json:"margin,omitempty"`
	CountersWithheld bool            `json:"countersWithheld,omitempty"`
	// SelfFunding and Objects are TOKEN-GATED and ABSENT without one; see
	// withheldEconomySelf. This endpoint republishes the same per-root
	// skimIn/bountyOut that /api/status withholds, and the pooled selfFunding sum
	// equals the per-object term whenever the node caretakes one object, so gating
	// one and leaving the other open would close nothing. detailWithheld tells the
	// two absences apart: `objects: []` with a selfFunding block means this node
	// caretakes nothing; `detailWithheld: true` with neither key means the caller did
	// not authenticate.
	SelfFunding    *economySelfFunding `json:"selfFunding,omitempty"`
	Wash           *economyWash        `json:"wash,omitempty"`
	Objects        []economyObject     `json:"objects,omitempty"`
	DetailWithheld bool                `json:"detailWithheld"`
	// The provenance of the snapshot this document was served from — the same stamps,
	// with the same meaning, as on /api/status (statusInfo): both documents come off
	// ONE snapshot, and a cached number that cannot be told from a live one is the
	// silent-loss shape Don't #4 forbids.
	SnapshotTakenAtUnix int64 `json:"snapshotTakenAtUnix"`
	SnapshotAgeSec      int64 `json:"snapshotAgeSec"`
	SnapshotIntervalSec int64 `json:"snapshotIntervalSec"`
}

type economyRevenue struct {
	Balance      int64 `json:"balance"`
	ServedBytes  int64 `json:"servedBytes"`
	FetchedBytes int64 `json:"fetchedBytes"`
	RepairsDone  int64 `json:"repairsDone"`
	BountyEarned int64 `json:"bountyEarned"`
	ServeRevenue int64 `json:"serveRevenue"` // balance − bountyEarned (derived split)
	// bounties this node RELEASED to a repairer that had already fetched
	// bytes from it. A SHAPE, not a detection — a repairer may legitimately have
	// fetched survivor shards from this judge. One-sided-informative: a high ratio of
	// these to bountyOut alongside a high wash.symmetry is the round-trip signature.
	// Never a slashing or disbursement input (authenticityKnowable is false, as on wash).
	BountyPaidToPriorFetcherPayments int64  `json:"bountyPaidToPriorFetcherPayments"`
	BountyPaidToPriorFetcherCredits  int64  `json:"bountyPaidToPriorFetcherCredits"`
	BountyPaidToPriorFetcherNote     string `json:"bountyPaidToPriorFetcherNote"`
}

type economyMargin struct {
	CostGiven bool   `json:"costGiven"` // false: cost not supplied, margin is balance-only
	Cost      int64  `json:"cost"`
	Margin    int64  `json:"margin"` // balance − cost (exact given the operator's cost)
	Note      string `json:"note"`
}

type economySelfFunding struct {
	SkimIn     int64 `json:"skimIn"`     // pooled lifetime funded (prepay + auto-skim) = prepayIn + autoSkimIn
	PrepayIn   int64 `json:"prepayIn"`   // the pooled operator-deposited leg (never clawed back)
	AutoSkimIn int64 `json:"autoSkimIn"` // the pooled serve auto-skim leg (the leg a reversal claws back)
	BountyOut  int64 `json:"bountyOut"`  // pooled lifetime paid (repair bounties)
	Net        int64 `json:"net"`        // skimIn − bountyOut; persistently negative = drain
	BountyOn   bool  `json:"bountyOn"`   // does repair actually disburse on this node (-economy)
}

type economyWash struct {
	Symmetry             float64 `json:"symmetry"`             // min(serve,fetch)/max(serve,fetch), in [0,1]
	BalanceNonPositive   bool    `json:"balanceNonPositive"`   // net-negative/zero churn
	Suspected            bool    `json:"suspected"`            // shape matches a wash pair (NOT a detection)
	AuthenticityKnowable bool    `json:"authenticityKnowable"` // always false: Douceur
	Note                 string  `json:"note"`
}

type economyObject struct {
	Root    string `json:"root"`
	Reserve int64  `json:"reserve"`
	// SkimIn is the COMBINED lifetime inflow (prepay + auto-skim) — the name it has
	// always had on this surface. PrepayIn and AutoSkimIn are its two legs;
	// SkimIn == PrepayIn + AutoSkimIn.
	SkimIn     int64 `json:"skimIn"`
	PrepayIn   int64 `json:"prepayIn"`
	AutoSkimIn int64 `json:"autoSkimIn"`
	BountyOut  int64 `json:"bountyOut"`
	Net        int64 `json:"net"`
	Repairs    int64 `json:"repairs"`
	HorizonSec int64 `json:"horizonSec"`
	Finite     bool  `json:"finite"`
	Cliff      bool  `json:"cliff"`
}

const (
	defaultRootsPage = 50
	maxRootsPage     = 500
)

type rootRow struct {
	Root   string `json:"root"`
	Shards int    `json:"shards"`
}

func (s *uiServer) apiRoots(w http.ResponseWriter, r *http.Request) {
	var rows []rootRow
	s.onLoop(func() {
		for root, count := range s.nd.HeldRoots() {
			rows = append(rows, rootRow{Root: root.String(), Shards: count})
		}
	})
	page, total := paginateRoots(rows,
		atoiOr(r.URL.Query().Get("limit"), defaultRootsPage),
		atoiOr(r.URL.Query().Get("offset"), 0))
	writeJSON(w, map[string]any{"total": total, "rows": page})
}

// paginateRoots sorts rows by shard count (desc — most-hosted first), then
// root for a stable order, and returns the [offset, offset+limit window
// plus the total. A limit <= 0 uses the default page and is capped at
// maxRootsPage; offset is clamped, so out-of-range paging yields an empty
// page rather than a panic.
func paginateRoots(rows []rootRow, limit, offset int) (page []rootRow, total int) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Shards != rows[j].Shards {
			return rows[i].Shards > rows[j].Shards
		}
		return rows[i].Root < rows[j].Root
	})
	total = len(rows)
	switch {
	case limit <= 0:
		limit = defaultRootsPage
	case limit > maxRootsPage:
		limit = maxRootsPage
	}
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return rows[offset:end], total
}

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

func (s *uiServer) apiRegistry(w http.ResponseWriter, r *http.Request) {
	if s.reg == nil {
		writeJSON(w, []any{})
		return
	}
	entries, err := s.reg.All(r.Context())
	if err != nil {
		// A remote public registry no longer serves a bulk /all dump, so a UI
		// pointed at one degrades to an empty list rather than erroring. An operator's
		// OWN registry (-serve-registry) is read in-process and lists fully.
		writeJSON(w, []any{})
		return
	}
	type row struct {
		Root           string `json:"root"`
		FileSize       int64  `json:"fileSize"`
		ManifestChunks int    `json:"manifestChunks"`
	}
	rows := make([]row, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, row{Root: e.Root.String(), FileSize: e.FileSize, ManifestChunks: len(e.ManifestChunks)})
	}
	writeJSON(w, rows)
}

// uiChainBlocks is how many of the most recent blocks the chain page lists.
const uiChainBlocks = 500

func (s *uiServer) apiChain(w http.ResponseWriter, _ *http.Request) {
	type row struct {
		Height   uint64 `json:"height"`
		Hash     string `json:"hash"`
		Entries  int    `json:"entries"`
		Proposer string `json:"proposer"`
		Atts     int    `json:"atts"`
	}
	rows := []row{}
	s.onLoop(func() {
		ch := s.nd.Chain()
		if ch == nil {
			return
		}
		// The most recent blocks only: older ones live in the chain log, not in
		// memory, and a page of every block would read the whole log per request.
		from := uint64(0)
		if n := uint64(ch.Len()); n > uiChainBlocks {
			from = n - uiChainBlocks
		}
		for _, b := range ch.Blocks(from) {
			rows = append(rows, row{
				Height: b.Height, Hash: b.Hash().String(),
				Entries: len(b.Entries), Proposer: b.ProposerID().String(), Atts: len(b.Atts),
			})
		}
	})
	writeJSON(w, rows)
}

// apiPublish: multipart upload → chunk, encrypt, scatter, register —
// through an ephemeral client, exactly like `silt swarm add`.
func (s *uiServer) apiPublish(w http.ResponseWriter, r *http.Request) {
	if s.reg == nil {
		httpError(w, 400, fmt.Errorf("this daemon has no registry configured"))
		return
	}
	// 32 MB of an upload in memory; the rest spills to a temporary file. It was 512 MB, which
	// a 2 GB floor box cannot spare beside a publish — and Stage now streams, so a large file
	// costs disk, not RAM, end to end.
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		httpError(w, 400, err)
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		httpError(w, 400, err)
		return
	}
	defer f.Close()
	if hdr.Size == 0 {
		httpError(w, 400, errEmptyFile)
		return
	}
	mode := crypto.Private // H6: private by default — convergent must be opted into explicitly
	if r.FormValue("mode") == "convergent" {
		mode = crypto.Convergent
	}

	// On a validator that hosts the registry, the publish is handed to the validators from
	// the ephemeral client's throwaway identity, so the client is seeded with their
	// addresses too (forwardPeers).
	seeds, validators := s.selfPeer, []ports.NodeID(nil)
	host, selfHosted := s.reg.(*chainhost.Host)
	if selfHosted && s.forwardPeers != nil {
		var extra string
		validators, extra = s.forwardPeers()
		if extra != "" {
			seeds += "," + extra
		}
	}
	e, run, err := joinSwarm(seeds, 0)
	if err != nil {
		httpError(w, 502, err)
		return
	}
	defer e.close()
	if err := s.learnNetwork(e, run); err != nil {
		httpError(w, 502, err)
		return
	}

	// The network's publish token, when it requires one, acquired by the throwaway client
	// before the content is staged: the entry then carries the token and no identity.
	tok, terr := s.publishToken(e, run)
	if terr != nil {
		httpError(w, 502, fmt.Errorf("publish token: %w", terr))
		return
	}

	var h link.Handle
	var placed int
	var opErr, distErr error
	var staged ports.Entry
	rerr := run(func(done func()) {
		var aerr error
		var entry ports.Entry
		// No Publisher: a UI publish is the default user path and must be
		// unlinkable (M0). A durable Publisher→root record is permanent
		// on the chain; the UI never opts into it.
		//
		// Stage (not Add): store the content, register only after a confirmed
		// scatter, so a placement failure never leaves a dangling entry.
		h, entry, aerr = pipeline.Stage(context.Background(), e.nd.Store(), f, pipeline.Options{
			Mode: mode, Rand: rand.Reader, Token: tok,
		})
		if aerr != nil {
			opErr = aerr
			done()
			return
		}
		m, merr := pipeline.LoadFull(context.Background(), e.nd.Store(), entry, h)
		if merr != nil {
			opErr = merr
			done()
			return
		}
		distribute := func(entry ports.Entry) {
			e.nd.DistributeFrom(e.nd.Store(), entry, m, func(p int, derr error) {
				placed, distErr, staged = p, derr, entry
				done()
			})
		}
		// A closed-publishing network takes the entry only with k of its pinned issuers'
		// endorsements; k is the token's quorum, which the token was gathered for.
		issuers, chainID, closed := genesisEndorsers(e)
		if !closed || tok == nil {
			distribute(entry)
			return
		}
		e.nd.AcquireEndorsements(entry, chainID, issuers, len(tok.Sigs), func(endorsed ports.Entry, eerr error) {
			if eerr != nil {
				opErr = fmt.Errorf("issuer endorsements: %w", eerr)
				done()
				return
			}
			distribute(endorsed)
		})
	})
	if rerr != nil {
		httpError(w, 504, rerr)
		return
	}
	// Register only on a confirmed scatter, so a failed one leaves no dangling entry. It runs
	// off the ephemeral client's loop: a validator's own publish forwards the entry FROM that
	// client (ForwardEntry), which must be able to send while the commit is awaited.
	if opErr == nil {
		reg := s.reg
		if selfHosted && len(validators) > 0 {
			reg = host.Via(func(entry ports.Entry) error {
				return run(func(done func()) { e.nd.ForwardEntry(entry, validators); done() })
			})
		}
		placed, opErr = pipeline.RegisterAfterDistribute(context.Background(), reg, staged, placed, distErr)
	}
	if opErr != nil {
		if distErr == nil && staged.Root == h.Root && h.Root != (ports.Hash{}) {
			// The pieces are stored and the entry was offered to the validators, so it may still
			// commit. This link holds the only key to the file: hand it over with the error.
			if id, ok := s.currentNetworkID(); ok {
				h.Network = link.NetworkTag(id)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": opErr.Error(), "unconfirmed": true,
				"name": hdr.Filename, "link": h.String(), "careLink": h.Care().String()})
			return
		}
		httpError(w, 502, opErr)
		return
	}
	// Caretaking our own content is opt-in (-care-published). Care announces this
	// node's durable identity as the root's caretaker, and doing that seconds after
	// the commit names this node as the publisher to anyone watching the announces.
	// Without a caretaker a file's redundancy decays as nodes churn, so the response
	// says so and hands back the care link for another node to run.
	// careSaved is false only when care started but its link could not be saved, so this node
	// stops caring for the file at its next restart; the page says so rather than implying it.
	cared, careSaved := false, false
	if s.carePublished && s.reg != nil {
		ch := h.Care()
		careSaved = s.careForPublished(ch) // saved, so a restart cares for it again
		cared = true
	}
	if id, ok := s.currentNetworkID(); ok {
		h.Network = link.NetworkTag(id) // the link names the network it was published on
	}
	writeJSON(w, map[string]any{
		"name":      hdr.Filename,
		"link":      h.String(),
		"careLink":  h.Care().String(),
		"placed":    placed,
		"caretaker": cared,
		"careSaved": careSaved,
	})
}

// apiFund prepays an object's durability reserve from THIS node's own credit
// balance (the publisher/operator endowment path over
// FundDurability). A publisher endows a repair budget so their content outlives
// churn before it is popular enough to self-fund via the serve auto-skim; the
// credits come from what this daemon EARNED by serving, and standing is untouched
// (Invariant A). Token-gated (mutating). Body: root (a silt:/siltcare: link or a
// bare root hash) + amount (credits, > 0).
func (s *uiServer) apiFund(w http.ResponseWriter, r *http.Request) {
	root, err := parseRootArg(r.FormValue("root"))
	if err != nil {
		httpError(w, 400, err)
		return
	}
	amount, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("amount")), 10, 64)
	if err != nil || amount <= 0 {
		httpError(w, 400, fmt.Errorf("amount must be a positive integer (credits), got %q", r.FormValue("amount")))
		return
	}
	var fundErr error
	var reserve, balance int64
	s.onLoop(func() {
		fundErr = s.nd.FundDurability(root, amount)
		if fundErr == nil {
			reserve = s.nd.DurabilityReserve(root)
			balance = s.nd.CreditBalance()
		}
	})
	if fundErr != nil {
		// Insufficient balance is a client-correctable condition, not a server
		// fault — 402 (the daemon has nothing wrong; the caller lacks credit).
		if errors.Is(fundErr, ports.ErrInsufficientCredit) {
			httpError(w, 402, fundErr)
			return
		}
		httpError(w, 400, fundErr)
		return
	}
	writeJSON(w, map[string]any{
		"root":    root.String(),
		"funded":  amount,
		"reserve": reserve, // the object's escrow after this endowment
		"balance": balance, // this node's remaining credit balance
	})
}

// parseRootArg accepts either a full silt:/siltcare: link (returning its root) or
// a bare 32-byte root hash, so a publisher can fund straight from the link they hold.
func parseRootArg(s string) (ports.Hash, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return ports.Hash{}, fmt.Errorf("root required (a silt: link or a root hash)")
	}
	if h, err := link.Parse(s); err == nil {
		return h.Root, nil
	}
	if c, err := link.ParseAnyCare(s); err == nil {
		return c.Root, nil
	}
	if h, err := ports.ParseHash(s); err == nil {
		return h, nil
	}
	return ports.Hash{}, fmt.Errorf("not a silt: link or a 32-byte root hash: %q", s)
}

// apiFetch: ?link=silt:v1:… → the decrypted file, verified end to end.
func (s *uiServer) apiFetch(w http.ResponseWriter, r *http.Request) {
	if s.reg == nil {
		httpError(w, 400, fmt.Errorf("this daemon has no registry configured"))
		return
	}
	h, err := link.Parse(r.URL.Query().Get("link"))
	if err != nil {
		httpError(w, 400, err)
		return
	}
	if id, ok := s.currentNetworkID(); ok && !h.OnNetwork(id) {
		httpError(w, 400, fmt.Errorf("this link is from the network tagged [%s], not the one this node is on [%s]", h.Network, link.NetworkTag(id)))
		return
	}
	w.Header().Set("Accept-Ranges", "bytes")
	spec := r.Header.Get("Range")
	if q := r.URL.Query(); q.Get("length") != "" {
		// The same range as query parameters, for a browser page whose Range header would
		// cost a CORS preflight to a local node: ?offset=O&length=N is bytes=O-(O+N-1).
		off, oerr := strconv.ParseInt(q.Get("offset"), 10, 64)
		n, nerr := strconv.ParseInt(q.Get("length"), 10, 64)
		if q.Get("offset") == "" {
			off, oerr = 0, nil
		}
		if oerr != nil || nerr != nil || off < 0 || n <= 0 {
			httpError(w, 400, fmt.Errorf("offset and length must be a non-negative offset and a positive length"))
			return
		}
		spec = fmt.Sprintf("bytes=%d-%d", off, off+n-1)
	}
	if spec != "" {
		s.streamFile(w, r, h, spec)
		return
	}

	if !s.serveFetched {
		s.streamFile(w, r, h, "")
		return
	}

	// Swarm fetch on the MAIN node — not a throwaway ephemeral node, which kept
	// nothing and leaked a 127.0.0.1 address-book entry on every fetch.
	//
	// By default a fetch is streamFile: the pulled shards are a working set,
	// dropped as the file goes out, so the fetch leaves no record on this
	// node's disk and announces nothing. With -serve-fetched it is the
	// consumer==provider path, NetGetRetain: the shards are kept as real hosting
	// with storage proofs minted from the link's layout key, registered under
	// their placement keys, and ANNOUNCED. That announcement is under this
	// node's durable identity at keys derived from the root, and a provider
	// that is not one of the placement-chosen holders is visibly a fetcher, so
	// retaining is the publication of a (fetcher, content) pair and is opt-in.
	// Retaining silently instead — bytes kept but not announced — is refused:
	// it would hold pledge capacity no fetcher can discover.
	var buf bytes.Buffer
	var opErr error
	fetchDone := make(chan struct{})
	s.loop.Post("api-fetch", func() {
		s.nd.NetGetRetain(s.reg, h, &buf, func(err error) { opErr = err; close(fetchDone) })
	})
	if err := awaitWithProgress(fetchDone, 5*time.Minute, progressPoll, s.piecesPulled); err != nil {
		httpError(w, 504, err)
		return
	}
	if opErr != nil {
		httpError(w, 502, opErr)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=%q", h.Root.String()[:16]+".bin"))
	io.Copy(w, &buf)
}

// streamWindow is how much of a file streamFile holds at once.
const streamWindow = 4 << 20

// piecesPulled is the node's download progress, read on its loop; -1 when the loop is busy.
func (s *uiServer) piecesPulled() int64 {
	got := make(chan int64, 1)
	s.loop.Post("api-progress", func() { got <- s.nd.Stats.PiecesPulled })
	select {
	case v := <-got:
		return v
	case <-time.After(progressPoll):
		return -1
	}
}

// streamFile sends the file h names, or with spec one HTTP byte range of it (RFC 9110 §14): 200 with
// the whole file, 206 with Content-Range, or 416 when the range is unsatisfiable. It reads a window
// at a time (NetGetRange: pieces this node holds come from its own store, the rest from the
// network) and sends each as it arrives, so a file of any size costs one window of memory and no
// deadline covers the whole of it. Only a single range is served; a multi-range or malformed header
// is answered 416 rather than ignored, because ignoring it means sending the whole file.
//
// The first window is read before the status goes out, so a file the network can't supply is an
// error response. A later failure cuts the connection: the length is already promised, and a reader
// must see a broken transfer, never a short file that looks complete.
func (s *uiServer) streamFile(w http.ResponseWriter, r *http.Request, h link.Handle, spec string) {
	onLoop := func(name string, fn func(done func())) error {
		fin := make(chan struct{})
		s.loop.Post(name, func() { fn(func() { close(fin) }) })
		if err := awaitWithProgress(fin, 2*time.Minute, progressPoll, s.piecesPulled); err != nil {
			return fmt.Errorf("swarm fetch timed out")
		}
		return nil
	}
	var size int64
	var serr error
	if err := onLoop("api-fetch-size", func(done func()) {
		s.nd.NetFileSize(s.reg, h, func(n int64, err error) { size, serr = n, err; done() })
	}); err != nil {
		httpError(w, 504, err)
		return
	}
	if serr != nil {
		httpError(w, 502, serr)
		return
	}
	off, n, status := int64(0), size, http.StatusOK
	if spec != "" {
		var err error
		if off, n, err = parseByteRange(spec, size); err != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			httpError(w, http.StatusRequestedRangeNotSatisfiable, err)
			return
		}
		status = http.StatusPartialContent
	}
	started := false
	start := func() {
		started = true
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
		if status == http.StatusPartialContent {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, size))
		} else {
			w.Header().Set("Content-Disposition",
				fmt.Sprintf("attachment; filename=%q", h.Root.String()[:16]+".bin"))
		}
		w.WriteHeader(status)
	}
	for at, end := off, off+n; at < end; {
		if r.Context().Err() != nil {
			return // the reader left
		}
		step := min(streamWindow, end-at)
		var buf bytes.Buffer
		var gerr error
		err := onLoop("api-fetch-range", func(done func()) {
			s.nd.NetGetRange(s.reg, h, at, step, &buf, func(err error) { gerr = err; done() })
		})
		code := 504
		if err == nil && gerr == nil && int64(buf.Len()) != step {
			gerr = fmt.Errorf("the network gave %d bytes of %d", buf.Len(), step)
		}
		if err == nil && gerr != nil {
			err, code = gerr, 502
		}
		if err != nil {
			if started {
				panic(http.ErrAbortHandler)
			}
			httpError(w, code, err)
			return
		}
		if !started {
			start()
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return // the reader left
		}
		at += step
	}
	if !started {
		start() // an empty file
	}
}

// parseByteRange resolves one RFC 9110 byte range ("bytes=a-b", "bytes=a-", "bytes=-n")
// against a file of size bytes, returning the offset and length, the end clamped to the
// file. A multi-range set, a malformed spec or a range wholly past the end is an error.
func parseByteRange(spec string, size int64) (off, n int64, err error) {
	unit, set, ok := strings.Cut(strings.TrimSpace(spec), "=")
	if !ok || strings.TrimSpace(unit) != "bytes" || strings.Contains(set, ",") {
		return 0, 0, fmt.Errorf("only a single bytes range is served: %q", spec)
	}
	a, b, ok := strings.Cut(strings.TrimSpace(set), "-")
	if !ok {
		return 0, 0, fmt.Errorf("malformed range %q", spec)
	}
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == "" && b == "":
		return 0, 0, fmt.Errorf("malformed range %q", spec)
	case a == "": // suffix: the last b bytes
		k, perr := strconv.ParseInt(b, 10, 64)
		if perr != nil || k <= 0 || size == 0 {
			return 0, 0, fmt.Errorf("unsatisfiable range %q of %d bytes", spec, size)
		}
		k = min(k, size)
		return size - k, k, nil
	}
	first, perr := strconv.ParseInt(a, 10, 64)
	if perr != nil || first < 0 || first >= size {
		return 0, 0, fmt.Errorf("unsatisfiable range %q of %d bytes", spec, size)
	}
	last := size - 1
	if b != "" {
		l, perr := strconv.ParseInt(b, 10, 64)
		if perr != nil || l < first {
			return 0, 0, fmt.Errorf("malformed range %q", spec)
		}
		last = min(l, size-1)
	}
	return first, last - first + 1, nil
}

// apiLibrary lists the user's saved links (files they hold keys for),
// each annotated with what the network/chain currently knows about that
// root — so the library distinguishes "yours and available" from "yours
// but the network seems to have lost it".
// libraryRow is one saved link on GET /api/library, served only to the token's holder. Link is the full silt:v1: handle —
// the retrieve-and-decrypt capability — and is absent with libraryDoc.LinksWithheld when
// the privacy clause fires (libraryView).
type libraryRow struct {
	Root     string `json:"root"`
	Link     string `json:"link,omitempty"`
	Label    string `json:"label"`
	Added    int64  `json:"added"`
	OnChain  bool   `json:"onChain"`
	FileSize int64  `json:"fileSize"`
}

// libraryDoc is the GET /api/library document. Typed, so the view function's allow-list
// discipline has a type to hold it to (an untyped map cannot carry one).
type libraryDoc struct {
	// When the public registry omits bulk listing, absence from the index
	// tells us nothing. Never poll individual saved roots on refresh.
	ListingKnown  bool         `json:"listingKnown"`
	Library       []libraryRow `json:"library"`
	NetworkFiles  int          `json:"networkFiles"`
	OpaqueToYou   int          `json:"opaqueToYou"`
	LinksWithheld bool         `json:"linksWithheld,omitempty"`
	// KeepsLinks is false on a node that saves no links, so the page says so and offers no form.
	KeepsLinks bool `json:"keepsLinks"`
}

func (s *uiServer) apiLibrary(w http.ResponseWriter, r *http.Request) {
	rows := []libraryRow{}
	items := []linkbook.Item{}
	auth := s.readerAuthFor(r)
	if s.links != nil && auth.tokenHeader {
		items = s.links.Items()
	}
	// Build a root→entry index from the registry once.
	index := map[string]ports.Entry{}
	entries, listingKnown := s.registryListing(r.Context())
	networkTotal := len(entries)
	for _, e := range entries {
		index[e.Root.String()] = e
	}
	held := map[string]bool{}
	for _, it := range items {
		h, err := link.Parse(it.Link)
		if err != nil {
			continue
		}
		rootHex := h.Root.String()
		held[rootHex] = true
		e, on := index[rootHex]
		rows = append(rows, libraryRow{
			Root: rootHex, Link: it.Link, Label: it.Label, Added: it.Added,
			OnChain: on, FileSize: e.FileSize,
		})
	}
	// How many identifiers the network hosts that the user has NO key for.
	opaque := 0
	for root := range index {
		if !held[root] {
			opaque++
		}
	}
	doc := s.libraryView(libraryDoc{Library: rows, ListingKnown: listingKnown, NetworkFiles: networkTotal, OpaqueToYou: opaque, KeepsLinks: s.links != nil}, auth)
	writeJSON(w, &doc)
}

// registryListingAge is how old the library page's registry listing may be. The page asks every few
// seconds, and on a validator each listing reads the whole chain on the loop consensus runs on.
const registryListingAge = 30 * time.Second

// registryListing returns every registered entry and whether the registry lists them at all, at
// most registryListingAge old. One request at a time refreshes it.
func (s *uiServer) registryListing(ctx context.Context) ([]ports.Entry, bool) {
	if s.reg == nil {
		return nil, false
	}
	s.listingMu.Lock()
	defer s.listingMu.Unlock()
	if s.listingTaken.IsZero() || time.Since(s.listingTaken) >= registryListingAge {
		entries, err := s.reg.All(ctx)
		if err != nil {
			return nil, false
		}
		s.listing, s.listingTaken = entries, time.Now()
	}
	return s.listing, true
}

var errNoLibrary = errors.New("this node doesn't save links; restart it with -library to keep a library here")

func (s *uiServer) apiLibraryAdd(w http.ResponseWriter, r *http.Request) {
	if s.links == nil {
		httpError(w, 400, errNoLibrary)
		return
	}
	root, err := s.links.Add(r.FormValue("link"), r.FormValue("label"))
	if err != nil {
		httpError(w, 400, err)
		return
	}
	writeJSON(w, map[string]string{"root": root})
}

func (s *uiServer) apiLibraryRemove(w http.ResponseWriter, r *http.Request) {
	if s.links == nil {
		httpError(w, 400, errNoLibrary)
		return
	}
	if err := s.links.Remove(r.FormValue("root")); err != nil {
		httpError(w, 400, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// apiAdvisory takes a maintainers' signed version-floor advisory (hex canonical CBOR in the
// `advisory` form field) and hands it to the validators. The token gate on POST applies; the
// advisory's own signatures are what make it count, checked here against this node's chain.
func (s *uiServer) apiAdvisory(w http.ResponseWriter, r *http.Request) {
	raw, err := hex.DecodeString(strings.TrimSpace(r.FormValue("advisory")))
	if err != nil {
		httpError(w, 400, fmt.Errorf("advisory: want hex canonical CBOR: %v", err))
		return
	}
	adv, err := advisory.Unmarshal(raw)
	if err != nil {
		httpError(w, 400, err)
		return
	}
	var subErr error
	s.onLoop(func() { subErr = s.nd.SubmitAdvisory(&adv) })
	if subErr != nil {
		httpError(w, 400, subErr)
		return
	}
	writeJSON(w, map[string]any{"queued": true, "seq": adv.Advisory.Seq, "floor": adv.Advisory.Floor})
}

// learnNetwork gives the publish client e the network's genesis when this node could not. The client
// joins through this node, and one that keeps no chain (a storage node, or silt client) serves no
// genesis, so without this it could bind no publish token and collect no endorsement. The validators
// behind -registry are asked instead. An answer for another network than the one this node is on is
// refused.
func (s *uiServer) learnNetwork(e *ephemeral, run func(fn func(done func())) error) error {
	if e.networkOK || len(s.registryValidators) == 0 {
		return nil
	}
	if err := run(func(done func()) {
		locatePeers(e.nd, s.registryValidators, func() { // known only by ID, as in silt swarm add
			e.nd.FetchNetworkIdentity(s.registryValidators, func(pn node.PeerNetwork, err error) {
				if err == nil {
					e.network, e.networkOK = pn, true
				}
				done()
			})
		})
	}); err != nil {
		return err
	}
	mine, known := s.currentNetworkID()
	if known && !e.networkOK {
		return fmt.Errorf("could not check that the registry is on this node's network (genesis %x): none of its validators answered with their genesis; try again", mine[:6])
	}
	if known && e.network.ID != mine {
		return fmt.Errorf("the registry is on another network (%s) than this node (genesis %x)", e.network.Display, mine[:6])
	}
	return nil
}

// publishToken acquires, through the publish client e, the publish token the network requires,
// or returns nil when it requires none. A daemon holding the chain reads the quorum and the
// canonical signers from it; one that does not asks the validators behind its registry.
func (s *uiServer) publishToken(e *ephemeral, run func(fn func(done func())) error) (*ports.PublishToken, error) {
	k := 0
	follower, holdsChain := false, false
	var signers []ports.NodeID
	s.onLoop(func() {
		if ch := s.nd.Chain(); ch != nil {
			holdsChain = true
			k, follower = ch.TokenQuorum(), s.nd.ChainFollower()
			if k > 0 && !follower {
				signers = ch.CanonicalIssuers(canonicalIssuers)
			}
		}
	})
	// The quorum is committed in the genesis, so every chain replica knows it, an -economy follower
	// included. A follower still asks the network for the signers: it votes in no round, so it
	// holds no route to the validators it would name, and the validators behind its registry are
	// the ones its publish client can reach. A node with no chain asks for the quorum too.
	if (k == 0 || follower) && len(s.registryValidators) > 0 {
		own := k
		var ferr error
		if err := run(func(done func()) {
			locatePeers(e.nd, s.registryValidators, func() {
				e.nd.FetchPublishRequirementsFromAny(s.registryValidators, func(canon []ports.NodeID, q int, err error) {
					if ferr = err; err == nil {
						k, signers = q, canon
					}
					done()
				})
			})
		}); err != nil {
			return nil, err
		}
		// Unanswered, the requirement is unknown, not zero, unless this node's own chain says it. A
		// registry host that answers "I hold no chain" did answer: its network asks for no token.
		if ferr != nil && !holdsChain && !node.IsNoChainAnswer(ferr) {
			return nil, fmt.Errorf("could not learn this network's publish requirements from the registry's validators (%w); try again", ferr)
		}
		if follower {
			k = own // this node's own committed quorum, never a peer's claim
		}
		// On a closed-publishing network this node's own chain names the signers, from its genesis;
		// a peer's list never replaces it.
		s.onLoop(func() {
			if ch := s.nd.Chain(); ch != nil && ch.PublishingClosed() {
				signers = ch.CanonicalIssuers(canonicalIssuers)
			}
		})
	}
	if k == 0 {
		return nil, nil
	}
	// The publish client is chainless, so it is told which network to bind the token to: this
	// node's own chain when it holds one, else the genesis the peers serve. With neither it blinds
	// nothing (node.ErrNoNetworkIdentity).
	var own ports.Hash
	s.onLoop(func() {
		if ch := s.nd.Chain(); ch != nil {
			own = ch.ChainID()
		}
	})
	netID, known := own, own != (ports.Hash{})
	if !known && e.networkOK {
		netID, known = e.network.ID, true
	}
	if err := declareNetworkIdentity(run, e.nd, netID, known); err != nil {
		return nil, err
	}
	var tok *ports.PublishToken
	var aerr error
	if err := run(func(done func()) {
		acquirePublishToken(e.nd, signers, k, func(string) {}, func(t *ports.PublishToken, err error) {
			tok, aerr = t, err
			done()
		})
	}); err != nil {
		return nil, err
	}
	return tok, aerr
}

// canonicalIssuers caps the canonical issuer list a UI publish ranks its token signers from.
const canonicalIssuers = 32

// setNetwork records the network a chainless node learned from a peer: its display, for the
// status document and the page header, and its genesis hash, for the links it mints and checks.
func (s *uiServer) setNetwork(display string, id ports.Hash) {
	s.networkID.Store(id)
	s.network.Store(display)
}

// currentNetworkID is the genesis hash of the network this node is on: its own chain's, else the
// one a peer served, else none known.
func (s *uiServer) currentNetworkID() (ports.Hash, bool) {
	var id ports.Hash
	var ok bool
	// A network's genesis never changes, so one read on the loop is kept. Without it a publish that
	// has just succeeded would wait on a busy loop to tag its link.
	if id, ok = s.networkID.Load().(ports.Hash); ok {
		return id, true
	}
	s.tryLoop(func() {
		if ch := s.nd.Chain(); ch != nil && ch.Len() > 0 {
			id, ok = ch.ChainID(), true
		}
	})
	if ok {
		s.networkID.Store(id)
	}
	return id, ok
}
