// Package httpregistry puts the registry on the network: a Server that
// exposes any ports.Registry over plain HTTP/JSON, and a Client that
// implements ports.Registry against such a server. This is what lets
// separate PROCESSES share the v1 "single honest instance" — one daemon
// hosts it, everyone else dials it. The interface stays the seam: a
// chain-backed registry would replace the server, and no client would
// know.
//
// No TLS, no auth — same trusted-network stance as tcpnet, stated out
// loud.
package httpregistry

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"syscall"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/ports"
)

// entryJSON is the wire form (hex strings, greppable), mirroring
// fileregistry's on-disk format.
type tokenSigJSON struct {
	Validator string `json:"validator"`
	Sig       string `json:"sig"` // base64
}

type tokenJSON struct {
	Serial string         `json:"serial"` // base64
	Sigs   []tokenSigJSON `json:"sigs"`
}

type entryJSON struct {
	Root           string     `json:"root"`
	ManifestChunks []string   `json:"manifest_chunks"`
	FileSize       int64      `json:"file_size"`
	Publisher      string     `json:"publisher,omitempty"`
	Token          *tokenJSON `json:"token,omitempty"`
	// Endorsements are a closed-publishing network's issuer endorsements, in the entry's order.
	Endorsements []endorsementJSON `json:"endorsements,omitempty"`
}

type endorsementJSON struct {
	Issuer    string `json:"issuer"`
	HybridPub string `json:"hybrid_pub"`
	Sig       string `json:"sig"`
}

func toJSON(e ports.Entry) entryJSON {
	ej := entryJSON{Root: e.Root.String(), FileSize: e.FileSize}
	for _, id := range e.ManifestChunks {
		ej.ManifestChunks = append(ej.ManifestChunks, id.String())
	}
	if e.Publisher != (ports.NodeID{}) {
		ej.Publisher = e.Publisher.String()
	}
	if e.Token != nil {
		tj := &tokenJSON{Serial: base64.StdEncoding.EncodeToString(e.Token.Serial)}
		for _, s := range e.Token.Sigs {
			tj.Sigs = append(tj.Sigs, tokenSigJSON{
				Validator: s.Validator.String(),
				Sig:       base64.StdEncoding.EncodeToString(s.Sig),
			})
		}
		ej.Token = tj
	}
	for _, en := range e.Endorsements {
		ej.Endorsements = append(ej.Endorsements, endorsementJSON{Issuer: ports.Hash(en.IssuerID).String(),
			HybridPub: base64.StdEncoding.EncodeToString(en.HybridPub), Sig: base64.StdEncoding.EncodeToString(en.Sig)})
	}
	return ej
}

func fromJSON(ej entryJSON) (ports.Entry, error) {
	root, err := ports.ParseHash(ej.Root)
	if err != nil {
		return ports.Entry{}, err
	}
	e := ports.Entry{Root: root, FileSize: ej.FileSize}
	for _, s := range ej.ManifestChunks {
		id, err := ports.ParseHash(s)
		if err != nil {
			return ports.Entry{}, err
		}
		e.ManifestChunks = append(e.ManifestChunks, id)
	}
	if ej.Publisher != "" {
		if e.Publisher, err = ports.ParseHash(ej.Publisher); err != nil {
			return ports.Entry{}, err
		}
	}
	if ej.Token != nil {
		serial, err := base64.StdEncoding.DecodeString(ej.Token.Serial)
		if err != nil {
			return ports.Entry{}, err
		}
		tok := &ports.PublishToken{Serial: serial}
		for _, s := range ej.Token.Sigs {
			v, err := ports.ParseHash(s.Validator)
			if err != nil {
				return ports.Entry{}, err
			}
			sig, err := base64.StdEncoding.DecodeString(s.Sig)
			if err != nil {
				return ports.Entry{}, err
			}
			tok.Sigs = append(tok.Sigs, ports.TokenSig{Validator: v, Sig: sig})
		}
		e.Token = tok
	}
	for _, ejn := range ej.Endorsements {
		id, err := ports.ParseHash(ejn.Issuer)
		if err != nil {
			return ports.Entry{}, err
		}
		pub, err := base64.StdEncoding.DecodeString(ejn.HybridPub)
		if err != nil {
			return ports.Entry{}, err
		}
		sig, err := base64.StdEncoding.DecodeString(ejn.Sig)
		if err != nil {
			return ports.Entry{}, err
		}
		e.Endorsements = append(e.Endorsements, ports.Endorsement{IssuerID: ports.NodeID(id), HybridPub: pub, Sig: sig})
	}
	return e, nil
}

// Serve exposes reg on addr over plain HTTP (tests, trusted loopback).
func Serve(addr string, reg ports.Registry, opts ...ServeOption) (boundAddr string, shutdown func(), err error) {
	return serve(addr, reg, nil, opts...)
}

// ServeOption adjusts how a registry is served.
type ServeOption func(*serveConfig)

type serveConfig struct {
	ratePerSec, burst float64
	publishers        []*net.IPNet       // nil: anyone may POST /publish
	ident             *identity.Identity // set by ServeTLS: serves the session proof
}

// WithPublishers limits POST /publish to clients connecting from nets; lookups stay open to
// everyone. It is the registry's half of -writers: a network that lets anyone join to read
// must not let them publish through its registry. The address is the TCP peer's — no
// forwarded-for header is trusted.
func WithPublishers(nets []*net.IPNet) ServeOption {
	return func(c *serveConfig) { c.publishers = nets }
}

func publisherAllowed(nets []*net.IPNet, remoteAddr string) bool {
	if nets == nil {
		return true
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	for _, n := range nets {
		if ip != nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

// WithClientRate sets the sustained requests per second the registry serves to one
// client IP, with a burst of twice that. The default suits a registry whose clients
// each have their own address. Many clients behind one address (a carrier or office
// NAT) share one budget, and a registry serving them needs more; so does a load test
// whose few generator machines stand in for many publishers.
func WithClientRate(perSec float64) ServeOption {
	return func(c *serveConfig) {
		if perSec > 0 {
			c.ratePerSec, c.burst = perSec, 2*perSec
		}
	}
}

// ServeTLS exposes reg over TLS with the daemon's identity certificate;
// clients pin the daemon's NodeID (NewPinnedClient) — same
// key-is-identity scheme as tcpnet, no CA anywhere.
func ServeTLS(addr string, ident *identity.Identity, reg ports.Registry, opts ...ServeOption) (boundAddr string, shutdown func(), err error) {
	cert, err := ident.Certificate()
	if err != nil {
		return "", nil, err
	}
	return serve(addr, reg, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	}, append(opts, func(c *serveConfig) { c.ident = ident })...)
}

// asyncPublisher is an optional Registry capability (chainhost.Host implements it; a plain
// fileregistry does not). PublishAsync validates SYNCHRONOUSLY — so refusals (token /
// durable-Publisher / double-spend / dup) surface at once — but commits ASYNC: the handler
// replies 202 and the client polls PublishStatus until the entry commits OR the gather
// reaches a terminal failure. This removes the flat 10s-client / 30s-server deadlines that
// guillotined a ~1.5 MB genesis gather WITHOUT holding a connection open for
// the whole gather (no slowloris). PublishStatus is what lets the client fast-fail on a
// no-quorum round — so a publish-retry-until-standing caller retries promptly — instead of
// polling out the full budget. A registry that commits instantly (fileregistry) implements
// neither, so the sync Publish is used.
type asyncPublisher interface {
	PublishAsync(context.Context, ports.Entry) error
	// PublishStatus reports (committed, failErr): committed=true when the entry is on the
	// chain; failErr!=nil when the gather terminally failed this round; (false, nil) = pending.
	PublishStatus(context.Context, ports.Hash) (bool, error)
}

// publishStatusJSON is the wire form of an async publish's terminal state.
type publishStatusJSON struct {
	State string `json:"state"` // "committed" | "failed" | "pending"
	Error string `json:"error,omitempty"`
}

// Poll knobs are vars (not consts) only so the regression tests can shrink them;
// production never mutates them.
var (
	publishPollInterval = 1 * time.Second
	// Accept→commit budget, re-derived 2026-08-17 for the synchronizer
	// round durations (the prior 180 s was genesis-era and sat BELOW the
	// in-spec per-height worst case): one escape-round height is bounded
	// by H_ESCAPE = 220 s (integration/cloudtest/scenarios.sh
	// derivation), plus one re-submit cadence of drop-recovery headroom —
	// 360 s, converging with the harness's PUBLISH_RETRY_S bound (same
	// derivation, one number). A client window below the chain's own
	// in-spec height cost manufactures failure verdicts for healthy
	// commits (run the field run's durability-turnover GAP; the
	// discrimination oracles in
	// core/node/modelcheck_publish_bound_test.go). M1 note: this bound
	// shrinks by shrinking the round durations (batching) — never by the
	// client under-reporting them.
	publishPollTimeout = 360 * time.Second
	// How often the poll loop RE-SUBMITS the same entry while pending. The
	// design puts drop-recovery on the client's retry loop — but the
	// submit broadcast is fire-and-forget (core/node/entrypool.go), so a
	// lost burst strands the entry in the accepting validator's mempool
	// until the designee rotation reaches it (~|eligible| heights ≈ tens
	// of minutes in the field — measured by the rotation-wait oracle).
	// Re-submitting is a mempool-dedup no-op on the happy path and the
	// recovery lever on the lossy one, so it must fire INSIDE the poll
	// window, not once per outer attempt.
	publishResubmitEvery = 30 * time.Second
	// How long to wait before offering the entry again when every registry answered that it could not
	// take it yet (errBusy). The servers' Retry-After names the same time.
	publishBusyWait = 10 * time.Second
)

// PublishCommitBudget is how long a publish waits for its entry to COMMIT before
// giving up with a terminal, named failure. It is exported because any caller
// that wraps a publish in a cap of its own must size that cap ABOVE this one:
// a client window below the chain's in-spec height cost manufactures failure
// verdicts for healthy commits, and it also swallows the specific diagnosis this
// budget produces ("accepted but not committed") in favour of whatever generic message the outer cap carries.
func PublishCommitBudget() time.Duration { return publishPollTimeout }

func serve(addr string, reg ports.Registry, tlsCfg *tls.Config, opts ...ServeOption) (boundAddr string, shutdown func(), err error) {
	cfg := serveConfig{ratePerSec: defaultRatePerSec, burst: defaultBurst}
	for _, o := range opts {
		o(&cfg)
	}
	// Read-cost bounding: a per-IP rate limit + server timeouts keep a public
	// registry cheap to run and hard to exhaust (slowloris, lookup floods).
	lim := newIPRateLimiter(cfg.ratePerSec, cfg.burst)
	mux := http.NewServeMux()

	mux.HandleFunc("POST /publish", func(w http.ResponseWriter, r *http.Request) {
		if !publisherAllowed(cfg.publishers, r.RemoteAddr) {
			http.Error(w, "this registry accepts publishes only from its operator's listed addresses", http.StatusForbidden)
			return
		}
		var ej entryJSON
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&ej); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		e, err := fromJSON(ej)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Async path (chainhost): validate synchronously (refusals below map to their
		// status codes), then 202 Accepted — the commit gather runs in the background and
		// the client polls Lookup. A sync registry (fileregistry) falls through to Publish.
		if ap, ok := reg.(asyncPublisher); ok {
			switch err := ap.PublishAsync(r.Context(), e); {
			case err == nil:
				w.WriteHeader(http.StatusAccepted) // 202 — accepted; poll /lookup for commit
			case errors.Is(err, ports.ErrDupPublish):
				http.Error(w, err.Error(), http.StatusConflict)
			case errors.Is(err, ports.ErrInsufficientCredit):
				http.Error(w, err.Error(), http.StatusPaymentRequired)
			case errors.Is(err, ports.ErrPublisherRequired):
				http.Error(w, err.Error(), http.StatusBadRequest)
			case errors.Is(err, ports.ErrEntryRetryLater):
				retryLater(w, err)
			case errors.Is(err, ports.ErrEntryRefused):
				http.Error(w, err.Error(), http.StatusUnprocessableEntity) // a reason, not unavailability
			default:
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		switch err := reg.Publish(r.Context(), e); {
		case err == nil:
			w.WriteHeader(http.StatusOK)
		case errors.Is(err, ports.ErrDupPublish):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, ports.ErrInsufficientCredit):
			http.Error(w, err.Error(), http.StatusPaymentRequired)
		case errors.Is(err, ports.ErrPublisherRequired):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, ports.ErrEntryRetryLater):
			retryLater(w, err)
		case errors.Is(err, ports.ErrEntryRefused):
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})

	// The registry's proof of its hybrid identity over the asking session. Clients are anonymous,
	// so only the registry proves; a pinned client fetches this first on every connection.
	mux.HandleFunc("GET "+sessionProofPath, func(w http.ResponseWriter, r *http.Request) {
		if cfg.ident == nil || r.TLS == nil {
			http.NotFound(w, r)
			return
		}
		proof, err := identity.SessionProof(*r.TLS, cfg.ident)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(proof)
	})
	mux.HandleFunc("GET /lookup", func(w http.ResponseWriter, r *http.Request) {
		root, err := ports.ParseHash(r.URL.Query().Get("root"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		e, ok, err := reg.Lookup(r.Context(), root)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(toJSON(e))
	})

	// GET /publish-status?root= reports the terminal state of an async publish (202) so the
	// client stops polling the instant the gather resolves either way — committed or a
	// terminal no-quorum failure — instead of waiting out the accept→commit budget. A sync
	// registry (fileregistry) commits inline and serves no status: 404, and its clients never
	// hit the 202 path anyway.
	mux.HandleFunc("GET /publish-status", func(w http.ResponseWriter, r *http.Request) {
		ap, ok := reg.(asyncPublisher)
		if !ok {
			http.NotFound(w, r)
			return
		}
		root, err := ports.ParseHash(r.URL.Query().Get("root"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		committed, failErr := ap.PublishStatus(r.Context(), root)
		st := publishStatusJSON{State: "pending"}
		switch {
		case committed:
			st.State = "committed"
		case failErr != nil:
			st.State = "failed"
			st.Error = failErr.Error()
		}
		json.NewEncoder(w).Encode(st)
	})

	// GET /all is DELIBERATELY NOT SERVED on the public mux. It serialized the whole
	// registry O(N) with no pagination, an unbounded per-request cost that an interim
	// work-pricing bounded only per-SOURCE — a distributed dump (one request per
	// source IP) no per-IP counter can touch. It is used only by an operator's OWN
	// CLI/UI, which reads the registry IN-PROCESS (the daemon's local
	// chainhost/fileregistry), never over this wire. Removing it deletes the
	// amplification and the distributed variant outright. A client asking for /all
	// over HTTP now gets 404 by design; the operator UI degrades gracefully. If a
	// public bulk-read is ever wanted, add it back paginated (cursor + hard page cap)
	// + priced.

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", nil, err
	}
	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}
	// Server timeouts round out the read-cost bounding against slowloris and slow
	// reads/writes (the per-IP limiter `lim` is created above; /all is priced by work).
	srv := &http.Server{
		Handler:           lim.limit(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       serverIdleTimeout,
	}
	go srv.Serve(ln)
	return ln.Addr().String(), func() { lim.close(); srv.Close() }, nil
}

// Client implements ports.Registry against a Serve endpoint.
type Client struct {
	base     string
	hc       *http.Client
	accepted func(base string)
	debugLog func(event string, kv ...any)
}

// SetDebugLog has fn hear, at debug level, how each publish used its connection (debugPublish).
func (c *Client) SetDebugLog(fn func(event string, kv ...any)) { c.debugLog = fn }

// clientIdleConnTimeout is how long a client keeps an idle connection to a registry for reuse. It is
// half the server's idle timeout (serverIdleTimeout), so the client stops reusing a connection well before
// the server can be closing it: reusing one the server is closing at that moment sends a request
// down a dead connection, and a POST that dies that way before any response is not retried (Go
// replays only idempotent requests), so the publish fails with EOF.
var clientIdleConnTimeout = serverIdleTimeout / 2 // a var only so a test can scale it

// serverIdleTimeout is how long a registry server keeps an idle client connection open.
const serverIdleTimeout = 60 * time.Second

// OnAccepted registers fn to run once per Publish, when the registry has taken the
// entry (200 or 202) and before the client waits on its commit. It splits a
// publish's registry time into submission and the wait for a block. fn receives
// the registry's base URL, so a publisher can say which registry took its entry.
func (c *Client) OnAccepted(fn func(base string)) { c.accepted = fn }

var _ ports.Registry = (*Client)(nil)

// Base is the registry's base URL, as the client dials it.
func (c *Client) Base() string { return c.base }

// sessionProofPath is where a TLS registry serves its proof of identity over the asking session
// (identity.SessionProof).
const sessionProofPath = "/session-proof"

func NewClient(baseURL string) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.IdleConnTimeout = clientIdleConnTimeout
	return &Client{base: baseURL, hc: &http.Client{Timeout: 10 * time.Second, Transport: tr}}
}

// NewPinnedClient talks https to a registry hosted by the daemon whose
// NodeID is expect; any other key at that address fails the handshake.
//
// Every connection the client opens is proved before any request rides it: the registry must sign
// this session's exporter value with the hybrid key its certificate binds (dialProved). The
// certificate's binding alone is static, so a host able to forge the handshake's Ed25519 signature
// could otherwise pass for the registry with a certificate it had seen.
func NewPinnedClient(baseURL string, expect ports.NodeID) *Client {
	cfg := &tls.Config{
		InsecureSkipVerify:    true, // replaced by pinning, not skipped
		VerifyPeerCertificate: identity.VerifyExpected(expect),
		MinVersion:            tls.VersionTLS13,
	}
	return &Client{base: baseURL, hc: &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialProved(ctx, network, addr, cfg, expect)
			},
			IdleConnTimeout: clientIdleConnTimeout,
		},
	}}
}

// dialProved opens a pinned TLS connection to a registry and has it prove its identity over that
// session before handing the connection to HTTP: one GET of the session proof, answered on the same
// connection, verified against the certificate's key and this session's exporter value.
func dialProved(ctx context.Context, network, addr string, cfg *tls.Config, expect ports.NodeID) (net.Conn, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: cfg}
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	conn := c.(*tls.Conn)
	fail := func(err error) (net.Conn, error) {
		conn.Close()
		return nil, fmt.Errorf("httpregistry %s: session proof: %w", addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	} else {
		conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	req, _ := http.NewRequest("GET", "https://"+addr+sessionProofPath, nil)
	if err := req.Write(conn); err != nil {
		return fail(err)
	}
	br := bufio.NewReaderSize(conn, identity.SessionProofSize+1024)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return fail(err)
	}
	proof, err := io.ReadAll(io.LimitReader(resp.Body, identity.SessionProofSize+1))
	resp.Body.Close()
	if err != nil {
		return fail(err)
	}
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Errorf("the registry served no proof (%s)", resp.Status))
	}
	if resp.Close || br.Buffered() > 0 {
		return fail(errors.New("the registry's proof reply left the connection unusable"))
	}
	id, err := identity.VerifySessionProof(conn.ConnectionState(), proof)
	if err != nil {
		return fail(err)
	}
	if id != expect {
		return fail(fmt.Errorf("proved %s, want %s", id, expect))
	}
	conn.SetDeadline(time.Time{})
	return conn, nil
}

// Publish sends e and waits until the network has committed it. A registry that can't take the entry
// yet is asked again until PublishCommitBudget runs out.
func (c *Client) Publish(ctx context.Context, e ports.Entry) error {
	return whileBusy(ctx, func() error { return c.publishOnce(ctx, e) })
}

// whileBusy repeats once while it answers errBusy, within the publish budget.
func whileBusy(ctx context.Context, once func() error) error {
	deadline := time.Now().Add(publishPollTimeout)
	for {
		err := once()
		if !errors.Is(err, errBusy) || time.Now().Add(publishBusyWait).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (%w)", err, ctx.Err())
		case <-time.After(publishBusyWait):
		}
	}
}

func (c *Client) publishOnce(ctx context.Context, e ports.Entry) error {
	body, err := json.Marshal(toJSON(e))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/publish", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.doTraced(req)
	if err != nil {
		return fmt.Errorf("httpregistry publish: %w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if c.accepted != nil && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted) {
		c.accepted(c.base)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusAccepted:
		// Async accept: the commit gather runs on the server; poll
		// /publish-status until it resolves — committed, or a terminal no-quorum failure —
		// or the budget elapses. Each poll is a fast, fresh request (no held connection → no
		// flat 10s guillotine on the commit, no slowloris). Publish still BLOCKS the caller
		// until committed, so sequencing (e.g. a double-spend replay seeing the first token
		// spent) is preserved exactly as the sync path. Surfacing the terminal failure is
		// what lets a publish-retry-until-standing caller retry promptly rather than poll out
		// the whole budget on a round that will never commit.
		deadline := time.Now().Add(publishPollTimeout)
		if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		nextResubmit := time.Now().Add(publishResubmitEvery)
		for {
			committed, failMsg, serr := c.publishStatus(ctx, e.Root)
			if serr == nil {
				if committed {
					return nil
				}
				if failMsg != "" {
					return fmt.Errorf("httpregistry publish: %s", failMsg)
				}
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("httpregistry publish: accepted but not committed within %s (root %s) — no block has carried it yet, and one still may; see the validators' -log debug", publishPollTimeout, e.Root)
			}
			if time.Now().After(nextResubmit) {
				// Same body, same entry, same token serial: a dedup no-op for any
				// mempool that already holds it, a fresh broadcast for any proposer
				// that lost the original fire-and-forget burst. Only a 200 (the sync
				// path confirming the commit) short-circuits; every other outcome —
				// including a 409 for a root that committed between polls — is left
				// to the status poll to decide.
				if req, rerr := http.NewRequestWithContext(ctx, "POST", c.base+"/publish", bytes.NewReader(body)); rerr == nil {
					req.Header.Set("Content-Type", "application/json")
					if resp, derr := c.hc.Do(req); derr == nil {
						resp.Body.Close()
						if resp.StatusCode == http.StatusOK {
							return nil
						}
					}
				}
				nextResubmit = time.Now().Add(publishResubmitEvery)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(publishPollInterval):
			}
		}
	case http.StatusConflict:
		return ports.ErrDupPublish
	case http.StatusPaymentRequired:
		return ports.ErrInsufficientCredit
	default:
		msg := bytes.TrimSpace(mustRead(resp.Body))
		// The classic first-run mistake: http:// against a pinned HTTPS
		// registry. The server says so; translate it into the fix.
		if bytes.Contains(msg, []byte("HTTP request to an HTTPS server")) {
			return fmt.Errorf("httpregistry publish: this registry is key-pinned HTTPS — use the ID@https://host:port ref the daemon prints, not http://")
		}
		if resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") != "" {
			return fmt.Errorf("httpregistry publish: %w: %w: %s: %s", ErrUnavailable, errBusy, resp.Status, msg)
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return fmt.Errorf("httpregistry publish: %w: %s: %s", ErrUnavailable, resp.Status, msg)
		}
		return fmt.Errorf("httpregistry publish: %s: %s", resp.Status, msg)
	}
}

// ErrUnavailable marks a publish the registry never took: the request did not reach
// it, it was rate-limited, or it failed on the server. The same entry can go to
// another registry. A refusal with a reason is not unavailability, because every
// honest registry would give the same answer.
var ErrUnavailable = errors.New("registry unavailable")

// errBusy marks the unavailability a registry says will pass: its publish queue is full, or it is
// still fetching a key it needs to check the entry.
var errBusy = errors.New("the registry can't take it yet")

func mustRead(r io.Reader) []byte {
	b, _ := io.ReadAll(io.LimitReader(r, 4096))
	return b
}

const (
	// getRetries / getRetryBackoff: a bounded, exponential-backoff retry for the
	// client's idempotent GET reads. This is the one client path NOT behind the
	// consensus layer's retry, so a single dropped packet used to fail a swarm-get /
	// root resolution outright — the durable-WAN discipline is to ride out transient
	// loss, not decide on one sample (immutable #5 "modest initial + retry", §2). GET
	// only: the request has no body, so it is safely reissued. POST /publish is NOT
	// retried here (it has side effects; its commit durability comes from the async 202
	// + poll instead).
	getRetries      = 2 // 3 attempts total
	getRetryBackoff = 200 * time.Millisecond
)

// doGetRetry issues an idempotent GET with bounded exponential backoff on TRANSIENT
// failures (a network error or a 5xx). A definitive response (2xx/3xx/4xx) returns at
// once — a 404 or other 4xx is an answer, not a blip. Respects the request context.
func (c *Client) doGetRetry(req *http.Request) (*http.Response, error) {
	backoff := getRetryBackoff
	var lastErr error
	for attempt := 0; ; attempt++ {
		resp, err := c.hc.Do(req)
		if err == nil && resp.StatusCode < 500 {
			return resp, nil
		}
		if err != nil {
			lastErr = err
		} else {
			resp.Body.Close()
			lastErr = fmt.Errorf("%s", resp.Status)
		}
		if attempt >= getRetries {
			return nil, lastErr
		}
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
}

// LookupAsync is the ports.AsyncRegistry capability: the blocking HTTP
// round-trip runs on its own goroutine so a core event loop that needs a
// registry read never holds its single thread for a network RTT. done is
// called from that goroutine; the caller marshals back onto its loop.
func (c *Client) LookupAsync(ctx context.Context, root ports.Hash, done func(ports.Entry, bool, error)) {
	go func() {
		e, ok, err := c.Lookup(ctx, root)
		done(e, ok, err)
	}()
}

func (c *Client) Lookup(ctx context.Context, root ports.Hash) (ports.Entry, bool, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/lookup?root="+root.String(), nil)
	if err != nil {
		return ports.Entry{}, false, err
	}
	resp, err := c.doGetRetry(req)
	if err != nil {
		return ports.Entry{}, false, fmt.Errorf("httpregistry lookup: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ports.Entry{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return ports.Entry{}, false, fmt.Errorf("httpregistry lookup: %s", resp.Status)
	}
	var ej entryJSON
	if err := json.NewDecoder(resp.Body).Decode(&ej); err != nil {
		return ports.Entry{}, false, err
	}
	e, err := fromJSON(ej)
	return e, err == nil, err
}

// publishStatus polls an async publish's terminal state (see the /publish-status handler).
// Returns (committed, failMsg, err): committed=true once the entry is on the chain; a
// non-empty failMsg is a terminal gather failure to surface now; both zero = still pending.
// A registry without the async status endpoint answers 404 → treated as pending so the
// caller keeps polling (it will hit its budget only if the commit truly never lands).
func (c *Client) publishStatus(ctx context.Context, root ports.Hash) (committed bool, failMsg string, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/publish-status?root="+root.String(), nil)
	if err != nil {
		return false, "", err
	}
	resp, err := c.doGetRetry(req)
	if err != nil {
		return false, "", fmt.Errorf("httpregistry publish-status: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, "", nil // no async status endpoint — treat as pending
	}
	if resp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("httpregistry publish-status: %s", resp.Status)
	}
	var st publishStatusJSON
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return false, "", err
	}
	return st.State == "committed", st.Error, nil
}

// ErrAllNotServed is returned by a remote client's All: a registry no longer serves
// a bulk /all dump on its public mux. A caller should degrade (list nothing /
// use /lookup), not treat it as a hard error. An operator listing its OWN registry
// reads it in-process, not through this client, so is unaffected.
var ErrAllNotServed = errors.New("httpregistry: /all is not served on the public registry mux (use per-root lookup)")

func (c *Client) All(ctx context.Context) ([]ports.Entry, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/all", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.doGetRetry(req)
	if err != nil {
		return nil, fmt.Errorf("httpregistry all: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrAllNotServed
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("httpregistry all: %s", resp.Status)
	}
	var ejs []entryJSON
	if err := json.NewDecoder(resp.Body).Decode(&ejs); err != nil {
		return nil, err
	}
	entries := make([]ports.Entry, 0, len(ejs))
	for _, ej := range ejs {
		e, err := fromJSON(ej)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// retryLater answers an entry the validator could not check yet (ports.ErrEntryRetryLater): 503
// with a Retry-After, which the publish client reads as unavailability and retries, never the 422
// of a refusal with a reason.
func retryLater(w http.ResponseWriter, err error) {
	w.Header().Set("Retry-After", "10")
	http.Error(w, err.Error(), http.StatusServiceUnavailable)
}

// doTraced sends a publish, and with a debug log set says how it used its connection: whether the
// connection was reused and how long it had been idle, whether the request was fully written, and,
// on failure, which side ended the exchange. That is the evidence a publish that fails on EOF needs:
// a reused connection the server had closed reads as "server closed", with the request written or
// not.
func (c *Client) doTraced(req *http.Request) (*http.Response, error) {
	if c.debugLog == nil {
		return c.hc.Do(req)
	}
	var reused, wasIdle, wrote bool
	var idle time.Duration
	var writeErr error
	trace := &httptrace.ClientTrace{
		GotConn:      func(i httptrace.GotConnInfo) { reused, wasIdle, idle = i.Reused, i.WasIdle, i.IdleTime },
		WroteRequest: func(i httptrace.WroteRequestInfo) { wrote, writeErr = i.Err == nil, i.Err },
	}
	start := time.Now()
	resp, err := c.hc.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	kv := []any{"registry", c.base, "reused", reused, "was_idle", wasIdle, "idle", idle.Round(time.Millisecond),
		"request_written", wrote, "elapsed", time.Since(start).Round(time.Millisecond)}
	if writeErr != nil {
		kv = append(kv, "write_err", writeErr)
	}
	if err != nil {
		c.debugLog("registry publish failed", append(kv, "closed_by", closedBy(err), "err", err)...)
		return nil, err
	}
	c.debugLog("registry publish answered", append(kv, "status", resp.StatusCode)...)
	return resp, nil
}

// closedBy names the side that ended a failed exchange, as far as the error says: the server
// closing the connection (EOF, a reset) or this client (its deadline or context).
func closedBy(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "client (deadline or cancel)"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return "server (connection closed)"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "client (timeout)"
	}
	return "unknown"
}
