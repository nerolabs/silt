package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/adapters/discovery"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/demand"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/ports"
)

// acquirePublishToken fetches the validators' token-issuer keys, then assembles
// an unlinkable publish token (T3) over the PREPAID-CREDIT path (M0 privacy F4):
// it mints one prepaid credit per validator — the fee is charged HERE, at mint —
// and then SPENDS those credits for the k blind signatures, so the publish itself
// records no per-publish fee debit tying it to the requester. The whole flow runs
// from the swarm client's ephemeral identity. Runs on the node's loop; cont fires
// once with the token or an error.
// rankByCanonical reorders the publisher's reachable validators by a
// network-canonical ordering (ledger-derived, heaviest bond first): the canonical
// entries the publisher can reach, in canonical order, and nothing else. A reachable
// peer that is not canonical — a storage node the publisher entered through — is never
// a signer: it cannot issue, and listing it would make the signer set depend on the
// publisher's entry point. So two publishers with overlapping reachable sets pick
// the SAME signer subset up to reachability — the subset is no longer an arbitrary
// per-publisher choice that leaks who published (R-3 /). Deterministic: same
// (reachable, canon) → same order, independent of the input peer order.
func rankByCanonical(reachable, canon []ports.NodeID) []ports.NodeID {
	reach := make(map[ports.NodeID]bool, len(reachable))
	for _, id := range reachable {
		reach[id] = true
	}
	out := make([]ports.NodeID, 0, len(reachable))
	seen := make(map[ports.NodeID]bool, len(reachable))
	for _, id := range canon { // canonical order first, but only what we can dial
		if reach[id] && !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	return out
}

// Each stage OVERLAPS its round-trips (research stamp 2026-08-13, A1): the key
// fetches fire concurrently (skipping already-cached keys), then the per-issuer
// credit mints fire concurrently, then the k blind-sign requests gather in
// parallel inside AcquireTokenWithCredits. Selection is untouched — every stage
// still addresses the same canonically-ranked validator list, and each stage
// waits for ALL its round-trips to resolve before the next, so nothing about
// timing picks the signers. This collapses the gather's wall-clock from
// ~(2·len(validators)+k) sequential WAN round-trips to ~3.
//
// mark, when non-nil, is called with "keys", "credits" and "sign" as each stage
// resolves, so a publisher can see which stage its gather time went to.
// issuersShortError is the publish refusal for a network that needs k issuer signatures and names
// only n issuers. It wraps node.ErrTokenAcquire, which callers match on.
func issuersShortError(k, n int) error {
	return fmt.Errorf("%w: this network needs %d issuer signatures; only %d validators can issue so far (a fresh network opens to publishing once enough anchors have registered their publish keys; try again later)", node.ErrTokenAcquire, k, n)
}

func acquirePublishToken(nd *node.Node, validators []ports.NodeID, k int, mark func(string), cont func(*ports.PublishToken, error)) {
	if mark == nil {
		mark = func(string) {}
	}
	// A network that names fewer issuers than a token needs signatures takes no publish yet (a fresh
	// network before its anchors bond, say). Say so before sending anything: asking would only come
	// back as a bare "could not gather enough signatures".
	if len(validators) < k {
		cont(nil, issuersShortError(k, len(validators)))
		return
	}
	// Stage 1: issuer keys, concurrent, best-effort; skip keys already cached. A signer is often
	// known only by ID — the canonical issuer list names validators, and a publisher that joined
	// through a storage node has never heard their addresses — so each one is first located
	// through the DHT, and only then asked for its key.
	fetchKeys := func(next func()) {
		pending := 0
		fired := false
		settle := func() {
			if fired && pending == 0 {
				next()
			}
		}
		for _, v := range validators {
			if nd.IssuerKeyOf(v) != nil {
				continue
			}
			pending++
			v := v
			locatePeers(nd, []ports.NodeID{v}, func() {
				nd.FetchIssuerKey(v, func(error) { pending--; settle() }) // best-effort
			})
		}
		fired = true
		settle()
	}
	// Stage 2: mint one credit per validator (charged at mint), concurrent.
	// A per-issuer mint failure stays best-effort — the spend handles a shortfall — but the FIRST
	// cause is kept. Without it the whole lane's only observable is a bare
	// ErrTokenAcquire: AcquireCredits reports its error here, acquireToken silently SKIPS an
	// issuer with no credit, and the operator debugging a refused publish is told the signatures
	// could not be gathered and never why. The error is a diagnosis, not a control flow — nothing
	// below branches on it.
	var mintErr error
	mintCredits := func(next func(map[ports.NodeID]ports.PublishCredit)) {
		credits := map[ports.NodeID]ports.PublishCredit{}
		pending := 0
		fired := false
		settle := func() {
			if fired && pending == 0 {
				next(credits)
			}
		}
		for _, v := range validators {
			v := v
			pending++
			nd.AcquireCredits(rand.Reader, v, 1, nd.IssuerKeyOf, func(cs []ports.PublishCredit, cerr error) {
				if len(cs) == 1 {
					credits[v] = cs[0] // best-effort per issuer; spend handles a shortfall
				} else if cerr != nil && mintErr == nil {
					mintErr = cerr
				}
				pending--
				settle()
			})
		}
		fired = true
		settle()
	}
	// Stage 3: spend the credits for the k blind signatures (no charge at spend).
	fetchKeys(func() {
		mark("keys")
		mintCredits(func(credits map[ports.NodeID]ports.PublishCredit) {
			mark("credits")
			serial, err := blindtoken.NewSerial(rand.Reader)
			if err != nil {
				cont(nil, err)
				return
			}
			nd.AcquireTokenWithCredits(rand.Reader, serial, validators, nd.IssuerKeyOf, credits, k,
				func(tok *ports.PublishToken, aerr error) {
					mark("sign")
					if aerr != nil && mintErr != nil {
						// BOTH are %w: the acquisition sentinel is what callers already match
						// on, and the mint cause is what an operator needs to match on next.
						// Wrapping the cause is also what makes "does this clause carry
						// information?" a checkable question rather than a string opinion.
						aerr = fmt.Errorf("%w (no prepaid publish credit from %d of %d validators; first cause: %w)",
							aerr, len(validators)-len(credits), len(validators), mintErr)
					}
					cont(tok, aerr)
				})
		})
	})
}

// cmdSwarm publishes to / retrieves from a running daemon swarm using a
// short-lived client node: join, do the thing, leave. The swarm keeps
// the data; the client keeps nothing.
func cmdSwarm(args []string) error {
	const use = "usage: silt swarm add|get|holders|announcers|receipt ... -peers ID@ADDR[,...] -registry REF (each has -h for its options)"
	if len(args) < 1 {
		return errors.New(use)
	}
	if isHelp(args[0]) {
		fmt.Println(use)
		return nil
	}
	switch args[0] {
	case "add":
		return swarmAdd(args[1:])
	case "get":
		return swarmGet(args[1:])
	case "holders":
		return swarmHolders(args[1:])
	case "announcers":
		return swarmAnnouncers(args[1:])
	case "receipt":
		return swarmReceipt(args[1:])
	default:
		return fmt.Errorf("unknown swarm command %q (add, get, holders, announcers, receipt)", args[0])
	}
}

// swarmHolders prints object root's shard placement: for each erasure column, the
// NodeIDs that claim to hold it (their DHT provider records). An operator uses it
// to see where an object lives; a harness uses it to force a controlled
// reconstruction (kill every holder of > RepairSlack columns → every stripe must
// rebuild). Read-only — it plants nothing and stores nothing.
func swarmHolders(args []string) error {
	fs := flag.NewFlagSet("swarm holders", flag.ExitOnError)
	peers := fs.String("peers", "", "bootstrap peers: ID@HOST:PORT[,...] (required)")
	regURL := fs.String("registry", "", "registry URL (required)")
	pos := parseFlexible(fs, args)
	if len(pos) != 1 || *peers == "" || *regURL == "" {
		return fmt.Errorf("usage: silt swarm holders <link> -peers ID@ADDR -registry URL")
	}
	h, err := link.Parse(pos[0])
	if err != nil {
		return err
	}
	e, run, err := joinSwarm(*peers, 0)
	if err != nil {
		return err
	}
	if lerr := checkLinkNetwork(h, e); lerr != nil {
		e.close()
		return lerr
	}
	defer e.close()
	reg, err := openRegistries(*regURL)
	if err != nil {
		return err
	}
	var holders map[int][]ports.NodeID
	var hErr error
	if rerr := run(func(done func()) {
		e.nd.ColumnHolders(reg, h, func(m map[int][]ports.NodeID, err error) { holders, hErr = m, err; done() })
	}); rerr != nil {
		return rerr
	}
	if hErr != nil {
		return hErr
	}
	cols := make([]int, 0, len(holders))
	for c := range holders {
		cols = append(cols, c)
	}
	sort.Ints(cols)
	for _, c := range cols {
		label := fmt.Sprintf("column %d", c)
		if c < 0 {
			label = "uncoded"
		}
		ids := holders[c]
		strs := make([]string, len(ids))
		for i, id := range ids {
			strs[i] = id.String()
		}
		fmt.Printf("%s: %s\n", label, strings.Join(strs, ","))
	}
	return nil
}

// swarmAnnouncers prints the object's root, then every node the DHT says announces
// something about it: the provider records under each manifest chunk ID and under the object's care key,
// which need only the root, and — when given a link rather than a bare root — the
// byte-confirmed holders of each erasure column too. It is the observer's view of who
// has put their name next to an object. Read-only — it plants nothing and stores
// nothing.
func swarmAnnouncers(args []string) error {
	fs := flag.NewFlagSet("swarm announcers", flag.ExitOnError)
	peers := fs.String("peers", "", "bootstrap peers: ID@HOST:PORT[,...] (required)")
	regURL := fs.String("registry", "", "registry URL (required)")
	pos := parseFlexible(fs, args)
	if len(pos) != 1 || *peers == "" || *regURL == "" {
		return fmt.Errorf("usage: silt swarm announcers <link|root> -peers ID@ADDR -registry URL")
	}
	var root ports.Hash
	h, linkErr := link.Parse(pos[0])
	if linkErr == nil {
		root = h.Root
	} else if r, err := ports.ParseHash(pos[0]); err == nil {
		root = r
	} else {
		return fmt.Errorf("announcers: %q is neither a link (%v) nor a root (%v)", pos[0], linkErr, err)
	}
	e, run, err := joinSwarm(*peers, 0)
	if err != nil {
		return err
	}
	if linkErr == nil {
		if lerr := checkLinkNetwork(h, e); lerr != nil {
			e.close()
			return lerr
		}
	}
	defer e.close()
	reg, err := openRegistries(*regURL)
	if err != nil {
		return err
	}
	var named map[string][]ports.NodeID
	var cols map[int][]ports.NodeID
	var opErr error
	if rerr := run(func(done func()) {
		e.nd.RootAnnouncers(reg, root, func(m map[string][]ports.NodeID, err error) {
			named, opErr = m, err
			if err != nil || linkErr != nil {
				done()
				return
			}
			e.nd.ColumnHolders(reg, h, func(m map[int][]ports.NodeID, err error) { cols, opErr = m, err; done() })
		})
	}); rerr != nil {
		return rerr
	}
	if opErr != nil {
		return opErr
	}
	ids := func(l []ports.NodeID) string {
		s := make([]string, len(l))
		for i, id := range l {
			s[i] = id.String()
		}
		return strings.Join(s, ",")
	}
	fmt.Printf("root %s\n", root)
	labels := make([]string, 0, len(named))
	for l := range named {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	for _, l := range labels {
		fmt.Printf("%s: %s\n", l, ids(named[l]))
	}
	colNums := make([]int, 0, len(cols))
	for c := range cols {
		colNums = append(colNums, c)
	}
	sort.Ints(colNums)
	for _, c := range colNums {
		fmt.Printf("column %d: %s\n", c, ids(cols[c]))
	}
	return nil
}

// parseDeclaredChainID reads `swarm add -chain-id`. Empty means NOT DECLARED, which is the shipped
// default and leaves this client's requester-side identity at the zero hash. A malformed value and
// an explicit zero hash are both refused HERE, before the client joins: a network identity that
// silently failed to take is the same silent shape as the discarded mint error one lane over, and
// the only symptom either produces is a publish that cannot gather signatures.
//
// The second return is DECLARED, and it is a return value rather than a `!= zero` test at the call
// site for the same reason (*Node).HasNetworkIdentity exists: the not-declared answer and a
// refused declaration are both the zero hash, so absent and zero have to be structurally
// distinguishable or the caller re-derives the ambiguity.
func parseDeclaredChainID(s string) (ports.Hash, bool, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return ports.Hash{}, false, nil
	}
	h, err := ports.ParseHash(s)
	if err != nil {
		return ports.Hash{}, false, fmt.Errorf("-chain-id %q: %w (want the 64-hex genesis block hash the daemon prints at start-up)", s, err)
	}
	if h == (ports.Hash{}) {
		return ports.Hash{}, false, fmt.Errorf("-chain-id: the all-zero hash is not a network identity — pass the genesis block hash the daemon prints at start-up")
	}
	return h, true, nil
}

// declareNetworkIdentity installs a parsed -chain-id on the client node `joinSwarm` built.
//
// IT RUNS ON THE NODE'S OWN LOOP, and that is the point of taking `run`. joinSwarm returns only
// after Bootstrap completes, so by the time swarmAdd holds the node the event loop is already
// processing inbound frames; the off-loop mutations this one resembles (SetSigner, SetEphemeral)
// all happen before any peer is added. Writing declaredChainID from the main goroutine is safe
// only while nothing reads it, and is the change that makes something read it — from a
// handler, on the loop. Posting the write gives the happens-before now, not after the race.
//
// It also OWNS THE GUARD. Whether a declaration was made is decided here, in a function a
// behavioural test can drive, because a guard that lives only in swarmAdd's body is reachable by
// no test on this branch: swarmAdd builds its client internally and exposes it to nobody, so a
// dead guard there is invisible (measured — blind-review ablation A9, recorded on the source gate
// below).
func declareNetworkIdentity(run func(fn func(done func())) error, nd *node.Node, id ports.Hash, declared bool) error {
	if !declared {
		return nil
	}
	var serr error
	if rerr := run(func(done func()) {
		serr = nd.SetNetworkIdentity(id)
		done()
	}); rerr != nil {
		return rerr
	}
	return serr
}

func swarmAdd(args []string) error {
	fs := flag.NewFlagSet("swarm add", flag.ExitOnError)
	peers := fs.String("peers", "", "bootstrap peers: ID@HOST:PORT[,...] (required)")
	regURL := fs.String("registry", "", "registry ref, or several comma-separated: the publish starts at a random one and moves to the next while one is down, rate-limiting or failing (required)")
	mode := fs.String("mode", "private", "encryption mode: private (default — random per-file key, unprobeable) or convergent (dedups identical content but is vulnerable to the guessed-plaintext confirmation attack; M0 H6, non-secret data only)")
	chunkSize := fs.Int("chunk-size", pipeline.DefaultChunkSize, "chunk size in bytes")
	tokenQuorum := fs.Int("token-quorum", -1, "publisher privacy: -1 (default) = acquire exactly the publish token the network requires, learned from its validators; N > 0 = acquire a token from this many validators; 0 = publish without a token. A token lets the publish carry no Publisher identity. The signers are chosen by a NETWORK-CANONICAL ordering (ranked by committed bond, fetched from a chain-holding peer), the SAME for every publisher, so the signer subset can't narrow the publisher's anonymity set (R-3); falls back to -peers order if no peer serves a chain")
	allowPublisher := fs.Bool("allow-publisher", false, "record this node's durable Publisher identity on the entry (permanent linkage; off by default for privacy — prefer -token-quorum or an ungated publish)")
	replication := fs.Int("replication", 0, "how many closest holders receive each chunk (0 = default). Parity across holders backstops copies, so even 1 is viable; a lower factor makes shard loss (and thus caretaker repair) reproducible on a small swarm")
	saveToken := fs.String("save-token", "", "after acquiring a -token-quorum publish token, write it (CBOR) to this file so it can be RE-PRESENTED later with -use-token. A publish-token serial is single-use, so this is the seam that lets a harness drive the DOUBLE-SPEND rejection over the wire ")
	chainIDHex := fs.String("chain-id", "", "the network's identity: its genesis hash, 64 hex characters, as 'silt chain-status' prints it. Tokens are bound to it. Normally this client reads it from its peers; set it to require a particular network")
	useToken := fs.String("use-token", "", "ADVERSARY / TEST-HARNESS: publish carrying a token previously saved by -save-token, instead of minting a fresh one. Presenting the same token a second time re-uses its already-committed serial, which the chain rejects (ErrTokenSpent, double-spend). Never mint-once/publish-twice on a real network")
	pos := parseFlexible(fs, args)
	if len(pos) != 1 || *peers == "" || *regURL == "" {
		return fmt.Errorf("usage: silt swarm add <file> -peers ID@ADDR -registry URL [flags]")
	}
	declaredChainID, chainIDDeclared, err := parseDeclaredChainID(*chainIDHex)
	if err != nil {
		return err
	}
	m, err := crypto.ParseMode(*mode)
	if err != nil {
		return err
	}
	if m == crypto.Convergent {
		fmt.Fprintln(os.Stderr, "warning: -mode convergent is deterministic — anyone who guesses your exact plaintext can confirm you stored it (confirmation attack). Non-secret/shared data only.")
	}
	f, err := os.Open(pos[0])
	if err != nil {
		return err
	}
	defer f.Close()
	if fileSizeOrUnknown(f) == 0 {
		return errEmptyFile
	}

	// Where the publish's time went, printed whether it succeeded or not: a slow
	// or failed publish is exactly the one whose legs need reading.
	legs := newPublishLegs(time.Now())
	recorded := false
	defer func() {
		if !recorded {
			legs.mark("unfinished") // the time that went into the leg that failed
		}
		fmt.Fprintf(os.Stderr, "publish elapsed: %s\n", legs)
	}()
	e, run, err := joinSwarm(*peers, *replication)
	if err != nil {
		return err
	}
	defer e.close()
	legs.mark("join")
	// A declared -chain-id must be the network these peers serve: a link or a publish meant for
	// one network must not quietly land on another with a different name and rules.
	if chainIDDeclared && e.networkOK && e.network.ID != declaredChainID {
		return fmt.Errorf("-chain-id %s is not the network these peers serve: %s", declaredChainID, e.network.Display)
	}
	if serr := declareNetworkIdentity(run, e.nd, declaredChainID, chainIDDeclared); serr != nil {
		return serr
	}
	reg, err := openRegistries(*regURL)
	if err != nil {
		return err
	}
	var acceptedBy string
	if hc, ok := reg.(interface{ OnAccepted(func(string)) }); ok {
		hc.OnAccepted(func(base string) { legs.mark("submit"); acceptedBy = base })
	}

	var validators []ports.NodeID
	if ps, perr := discovery.ParseList(*peers); perr == nil {
		for _, p := range ps {
			validators = append(validators, p.ID)
		}
	}
	// A chain-backed registry is named "ID@URL", and that ID is a validator. A publisher whose
	// -peers are storage nodes (which hold no chain) still learns the network's publish
	// requirements from it, rather than concluding that the network asks for no token.
	validators = appendRegistryValidators(validators, *regURL)

	var h link.Handle
	// endorseK is the network's token quorum once learned: on a closed-publishing network the entry
	// also carries that many issuer endorsements.
	endorseK := -1
	// Price the publish before it is staged: the shard a repair will pull is the
	// object's own bytes when it fits in one frame, so the SIZE is part of the price. A
	// file that cannot be stat'd prices the geometry alone.
	warnBountyPrice(*chunkSize, fileSizeOrUnknown(f), os.Stderr)
	var placed int
	unconfirmed := false // the pieces are stored, and the registry did not confirm the entry
	var staged ports.Entry
	var distErr error
	scattered := false
	err = nil
	if rerr := run(func(done func()) {
		publish := func(tok *ports.PublishToken) {
			opts := pipeline.Options{ChunkSize: *chunkSize, Mode: m, Rand: rand.Reader} // Rand needed for the private default (H6)
			opts.Token = tok                                                            // nil when the network requires none
			if *allowPublisher {
				// Opt-in: record the durable publisher, WITH the token the network requires. A default
				// chain refuses a publisher entry before it looks at the token (refuse-to-surveil); a
				// chain that allows publishers still requires the token. Before tokens became the
				// default the token branch won and silently dropped this request.
				opts.Publisher = e.nd.ID()
			}
			// Default (neither): publish carries no durable identity — M0-safe
			// on the chain; a credit-gated registry will refuse it, which is
			// the signal to pass -token-quorum or -allow-publisher.
			// Stage stores the chunks + manifest but does NOT register the
			// entry yet; we publish only after a confirmed scatter, so a
			// placement failure never leaves a dangling registry entry that
			// no link reaches (register-after-distribute).
			var aerr error
			var entry ports.Entry
			h, entry, aerr = pipeline.Stage(context.Background(), e.nd.Store(), f, opts)
			if aerr != nil {
				err = aerr
				done()
				return
			}
			mf, merr := pipeline.LoadFull(context.Background(), e.nd.Store(), entry, h)
			if merr != nil {
				err = merr
				done()
				return
			}
			legs.mark("stage")
			distribute := func(entry ports.Entry) {
				e.nd.Distribute(entry, mf, false, func(p int, derr error) {
					legs.mark("place")
					placed, staged, distErr, scattered = p, entry, derr, true
					done()
				})
			}
			// A closed-publishing network takes an entry only with k of its pinned issuers'
			// endorsements (chain endorse.go). Gather them before anything is placed.
			issuers, chainID, closed := genesisEndorsers(e)
			if !closed {
				distribute(entry)
				return
			}
			k := endorseK
			if k < 0 && tok != nil {
				k = len(tok.Sigs) // a re-presented token: it carries the quorum it was gathered for
			}
			e.nd.AcquireEndorsements(entry, chainID, issuers, k, func(endorsed ports.Entry, aerr error) {
				legs.mark("endorse")
				if aerr != nil {
					err = fmt.Errorf("%w: this network takes an entry only with %d of its %d token issuers' endorsements; publish from a host its issuers list in -writers", aerr, k, len(issuers))
					done()
					return
				}
				distribute(endorsed)
			})
		}
		if *useToken != "" {
			// Re-present a token saved by an earlier -save-token publish. Its serial
			// is already committed, so this SECOND publish is a double-spend the chain
			// must reject (ErrTokenSpent) — the wire seam for.
			raw, rerr := os.ReadFile(*useToken)
			if rerr != nil {
				err = rerr
				done()
				return
			}
			var tok ports.PublishToken
			if uerr := cbor.Unmarshal(raw, &tok); uerr != nil {
				err = fmt.Errorf("decode -use-token %q: %w", *useToken, uerr)
				done()
				return
			}
			publish(&tok)
		} else if *tokenQuorum != 0 {
			acquire := func(signers []ports.NodeID, k int) {
				acquirePublishToken(e.nd, signers, k, legs.mark, func(tok *ports.PublishToken, aerr error) {
					if aerr != nil {
						err = aerr
						done()
						return
					}
					if *saveToken != "" && tok != nil {
						if raw, merr := cbor.Marshal(tok); merr != nil {
							fmt.Fprintln(os.Stderr, "warning: could not encode token for -save-token:", merr)
						} else if werr := os.WriteFile(*saveToken, raw, 0o600); werr != nil {
							fmt.Fprintln(os.Stderr, "warning: could not write -save-token file:", werr)
						}
					}
					publish(tok)
				})
			}
			// R-3 /: pick the token signers by a NETWORK-CANONICAL ordering
			// (validators ranked by committed bond, fetched from a chain-holding peer)
			// rather than an arbitrary subset of -peers, so the signer subset stops
			// being a per-publisher quasi-identifier that can collapse the publisher
			// anonymity set. The same answer carries the token quorum the network
			// requires, which is what -token-quorum's default (-1) uses: a publisher
			// told nothing acquires exactly the tokens the network asks for. Fall back
			// to -peers if no peer serves a chain (with an honest warning).
			// Reachability caveat: a chainless publisher can only sign with validators
			// it can dial, so the ranking is applied to the reachable -peers.
			if len(validators) > 0 {
				// Try EVERY validator, not just validators[0]: the ranking is
				// deterministic, so any chain-holder answers the same. Each is located through
				// the DHT first: the registry's validator is known only by ID to a publisher
				// that joined through a storage node.
				locatePeers(e.nd, validators, func() {
					// Every token and credit is bound to its network. Undeclared (-chain-id), the client
					// takes the identity of the genesis its registry validators serve, the network that
					// will judge the token; failing that, the genesis its entry peers served. With
					// neither it blinds nothing and the publish is refused with the remedy
					// (node.ErrNoNetworkIdentity). A wrong genesis can only deny this client its token.
					bindNetworkFrom(e.nd, validators, e.network.ID, e.networkOK, func() {
						e.nd.FetchPublishRequirementsFromAny(validators, func(canon []ports.NodeID, q int, ferr error) {
							legs.mark("issuers")
							k := *tokenQuorum
							if k < 0 && ferr != nil && !node.IsNoChainAnswer(ferr) && len(appendRegistryValidators(nil, *regURL)) > 0 {
								// The registry's node was named and could not be reached, so this network's
								// requirement is unknown, not zero: publishing without a token might only be
								// refused. A peer that answered "I hold no chain" did answer — a plain registry
								// host on a token-free network — and the publish goes ahead without a token.
								err = fmt.Errorf("could not learn this network's publish requirements from any of %d peer(s) (%v); retry, or name a validator in -peers", len(validators), ferr)
								done()
								return
							}
							if k < 0 {
								k = q // learn the network's requirement
							}
							endorseK = q
							if k > 0 && ferr == nil && q > k {
								// A token with fewer signatures than the network requires is refused at commit, so
								// asking for fewer only manufactures a failure. Raise it, and say so.
								fmt.Fprintf(os.Stderr, "note: -token-quorum %d is below this network's requirement of %d; gathering %d\n", k, q, q)
								k = q
							}
							if k == 0 {
								publish(nil) // this network requires no token
								return
							}
							if ferr != nil || len(canon) == 0 {
								fmt.Fprintln(os.Stderr, "note: no canonical issuer set from peers; signing from -peers in given order — the signer subset may narrow the publisher anonymity set (connect to canonical validators for full privacy)")
								acquire(validators, k)
								return
							}
							if gi := genesisTokenIssuers(e); len(gi) > 0 {
								// Publishing is closed: the genesis this client verified names the only signers,
								// so no peer chooses them.
								canon = gi
								if k > len(gi) {
									err = fmt.Errorf("this network requires %d token signatures, but its genesis names only %d token issuers", k, len(gi))
									done()
									return
								}
							}
							signers := rankByCanonical(validators, canon)
							if len(signers) < k {
								// The network asks for more signatures than the named peers can give:
								// continue down the same canonical list, which every publisher shares,
								// so the signer set still says nothing about this publisher.
								have := map[ports.NodeID]bool{}
								for _, id := range signers {
									have[id] = true
								}
								for _, id := range canon {
									if !have[id] {
										signers = append(signers, id)
									}
								}
							}
							acquire(signers, k)
						})
					})
				})
			} else if *tokenQuorum > 0 {
				if !e.nd.HasNetworkIdentity() && e.networkOK {
					_ = e.nd.SetNetworkIdentity(e.network.ID) // the genesis its entry peers served
				}
				acquire(validators, *tokenQuorum)
			} else {
				publish(nil)
			}
		} else {
			publish(nil)
		}
	}); rerr != nil {
		return rerr
	}
	if err == nil && scattered {
		// Publish only on a confirmed scatter; a failed one leaves the registry untouched so no
		// dangling entry survives. It runs outside the operation above, whose ceiling could end it
		// while the entry was still on its way, and with it the only copy of the link.
		// From here the file can be recorded whatever becomes of this process, so a stop signal ends
		// the wait instead of the process, and the link is still printed.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err = waitForRecord(ctx, os.Stderr, publishWaitNotice, func(ctx context.Context) error {
			var rerr error
			placed, rerr = pipeline.RegisterAfterDistribute(ctx, reg, staged, placed, distErr)
			return rerr
		})
		stop()
		unconfirmed = distErr == nil && err != nil
		if err == nil {
			recorded = true
			legs.mark("commit")
		}
	}
	if e.networkOK {
		h.Network = link.NetworkTag(e.network.ID) // the link names the network it was published on
	}
	if unconfirmed {
		// The entry may have reached the validators and still commit, and this link holds the only
		// key to the file. It goes to stderr: stdout carries a link only when the publish succeeded.
		fmt.Fprintf(os.Stderr, "the pieces are stored, but the registration was not confirmed. If it completes, this link opens the file; keep it until you know:\n  %s\n", h)
	}
	if err != nil {
		return err
	}
	if acceptedBy != "" {
		fmt.Fprintf(os.Stderr, "publish accepted by registry %s\n", acceptedBy)
	}
	fmt.Fprintf(os.Stderr, "scattered %d chunk replicas into the swarm; client keeps nothing\n", placed)
	fmt.Fprintf(os.Stderr, "care link (repair rights, no decryption): %s\n", h.Care())
	fmt.Fprintln(os.Stderr, "note: no caretaker is running for this content yet — its redundancy will")
	fmt.Fprintln(os.Stderr, "decay as nodes churn. Run a daemon with -care <careLink> -registry <ref> to repair it")
	fmt.Fprintln(os.Stderr, "(a daemon started with -care-published also cares for what is published through its UI).")
	fmt.Println(h)
	return nil
}

func swarmGet(args []string) error {
	fs := flag.NewFlagSet("swarm get", flag.ExitOnError)
	peers := fs.String("peers", "", "bootstrap peers: ID@HOST:PORT[,...] (required)")
	regURL := fs.String("registry", "", "registry URL (required)")
	out := fs.String("o", "", "output file (required)")
	pos := parseFlexible(fs, args)
	if len(pos) != 1 || *peers == "" || *regURL == "" || *out == "" {
		return fmt.Errorf("usage: silt swarm get <link> -o <out> -peers ID@ADDR -registry URL")
	}
	h, err := link.Parse(pos[0])
	if err != nil {
		return err
	}
	e, run, err := joinSwarm(*peers, 0)
	if err != nil {
		return err
	}
	if lerr := checkLinkNetwork(h, e); lerr != nil {
		e.close()
		return lerr
	}
	defer e.close()
	reg, err := openRegistries(*regURL)
	if err != nil {
		return err
	}

	// Announce the deadline structure BEFORE going to the network, so it is on
	// the record whether the retrieval below succeeded or timed out. A failed
	// fetch otherwise reports only which chunk had no reachable provider, which
	// cannot distinguish a swarm that has lost the content from a path slower
	// than the deadlines this client is holding it to.
	posture := node.DeriveFetchPosture(node.SwarmClientConfig(), swarmClientCeiling())
	fmt.Fprintf(os.Stderr, "fetch posture: %s\n", posture)

	started := time.Now()
	if err := writeOut(*out, func(f *os.File) error {
		return downloadTo(e, run, reg, h, f)
	}); err != nil {
		return err
	}
	// What the retrieval actually cost, against the ceiling it was held to. The
	// pair is the point: an elapsed figure with no bound beside it grades
	// nothing, and a bound with no measurement beside it is a claim.
	fmt.Fprintf(os.Stderr, "fetch elapsed: %.3fs of a %.3fs operation ceiling\n",
		time.Since(started).Seconds(), swarmClientOperationCeiling().Seconds())
	return nil
}

// downloadWindow is how much of a file downloadTo has in hand at once.
const downloadWindow = 16 << 20

// downloadTo writes the file h names to f, a window at a time: each window's pieces are pulled,
// checked against the file's root, written out and dropped before the next is asked for. Pulling the
// whole file first and assembling it afterwards needed a second copy of it on disk, and read that
// copy back twice with nothing to show for it: on a 2 GB machine with a slow disk, a 1 GB film was
// given up as hung with every piece already there.
func downloadTo(e *ephemeral, run func(func(done func())) error, reg ports.Registry, h link.Handle, f io.Writer) error {
	var size int64
	var err error
	if rerr := run(func(done func()) {
		e.nd.NetFileSize(reg, h, func(n int64, serr error) { size, err = n, serr; done() })
	}); rerr != nil {
		return rerr
	}
	if err != nil {
		return err
	}
	for off := int64(0); off < size; off += downloadWindow {
		want := min(downloadWindow, size-off)
		var buf bytes.Buffer
		if rerr := run(func(done func()) {
			e.nd.NetGetRange(reg, h, off, want, &buf, func(gerr error) { err = gerr; done() })
		}); rerr != nil {
			return rerr
		}
		if err != nil {
			return err
		}
		if int64(buf.Len()) != want {
			return fmt.Errorf("the network gave %d bytes of %d at offset %d", buf.Len(), want, off)
		}
		if _, err := f.Write(buf.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// swarmReceipt is the fetcher half of the PoD neutral lane, verifies
// 2026-08-26: having received and content-verified an object's bytes from a
// server, the fetcher spends a blind-withdrawn retrieval token by signing a
// delivery receipt and submitting it. The server banks it and settles the
// conserved delivery credit — the fee this fetcher already paid at withdrawal,
// less the durability skim.
//
// The peer is BOTH issuer and server, which is the bilateral shape the
// settlement answer covers (per-node bookkeeping suffices for tit-for-tat; a
// credit a third operator must honor is a later, committed-state question).
//
// The receipt carries no possession proof, by design: an honest fetcher signs
// only after the fetch path re-verified the bytes against their content
// address, and forging one is unprofitable because the credit is conserved,
// not because possession is proven. So this command attests a delivery the
// caller performed; it does not fetch.
func swarmReceipt(args []string) error {
	fs := flag.NewFlagSet("swarm receipt", flag.ExitOnError)
	peers := fs.String("peers", "", "the serving peer, which also issues its retrieval tokens: ID@HOST:PORT (required)")
	chainIDHex := fs.String("chain-id", "", "the network's identity: its genesis hash, 64 hex characters, as 'silt chain-status' on any node you run prints it. With it, this client verifies the issuer's committed key from the network's genesis (light verification) instead of needing a chain. Never take it from the peer you are paying")
	lightCheckpoint := fs.String("light-checkpoint", "", "with -chain-id: HEIGHT:BLOCKHASH, an epoch boundary of the network past its hand-off, which this client then trusts WITHOUT checking it. Take it only from someone you trust as much as whoever gave you -chain-id, such as 'silt chain-status -at HEIGHT' on a node you run. Needed when this release has no checkpoint for the network and its launch trust has expired, or when this client has not verified anything for over 30 days. It cannot move a client back from what it has already verified")
	lightState := fs.String("light-state", "", "with -chain-id: the directory where this client remembers what it has verified (default: your user config directory, silt/light). Keep it: it is what stops a network's retired launch validators from showing this client a forged history")
	increments := fs.Int64("increments", 1, " how many 256 KiB increments of <root-hash> this client received and content-verified from the peer — the cumulative count the session receipt acknowledges (one credit each; the face funds up to 50,000)")
	pos := parseFlexible(fs, args)
	if len(pos) != 1 || *peers == "" {
		return fmt.Errorf("usage: silt swarm receipt <root-hash> -peers ID@ADDR [-increments N]")
	}
	if *increments <= 0 {
		return fmt.Errorf("-increments %d: must be positive", *increments)
	}
	root, err := ports.ParseHash(pos[0])
	if err != nil {
		return fmt.Errorf("root hash: %w", err)
	}
	ps, err := discovery.ParseList(*peers)
	if err != nil {
		return err
	}
	if len(ps) != 1 {
		return fmt.Errorf("swarm receipt takes exactly one -peers entry (the server that delivered), got %d", len(ps))
	}
	server := ps[0].ID

	e, run, err := joinSwarm(*peers, 0)
	if err != nil {
		return err
	}
	defer e.close()
	if *chainIDHex != "" {
		if err := armLightVerification(e, run, *chainIDHex, *lightState, *lightCheckpoint, server); err != nil {
			return fmt.Errorf("%s %s (no token was withdrawn, so nothing was spent): %w", notBankedMarker, server, err)
		}
	}

	// The withdrawal runs on the PINNED per-epoch demand lane, never the
	// publish-token lane. FetchDemandIssuerKeys holds a served key_E only if its
	// fingerprint equals the consensus-attested commitment for (server, E), so
	// this client never blinds against a key the network has not agreed on — an
	// issuer that serves this fetcher a private key gets a denial, not a tagged
	// token. It also means the client needs a chain: a swarm join with no
	// committed E ↦ key_E binding pins nothing and the withdrawal refuses rather
	// than buying a token the bank will never honour.
	var pinned int
	var keyErr error
	if rerr := run(func(done func()) {
		e.nd.FetchDemandIssuerKeys(server, func(n int, err error) { pinned, keyErr = n, err; done() })
	}); rerr != nil {
		return rerr
	}
	if err := demandKeyResolutionError(server, pinned, keyErr); err != nil {
		return err
	}

	// The demand token IS the session anchor, spent at session OPEN (not at redeem). This
	// command is STATELESS, so every invocation opens a fresh session with one fresh anchor
	// and settles one receipt on it; the session then closes on the server's idle window
	// and its unsettled remainder becomes a DEPOSIT, released to the fetcher's existing
	// account when the anchor leaves the guard window call 1', PR — it is NOT burned on
	// this lane; the relay lane keeps the burn. A second invocation inside the window from
	// the same identity is refused by the server's one-session-per-fetcher rule — the sim
	// and the e2e drive the multi-receipt, multi-object session through the node API.
	var tok demand.Token
	var tokErr error
	if rerr := run(func(done func()) {
		e.nd.AcquireDemandTokenInWindow(rand.Reader, server, func(t demand.Token, _ uint64, err error) {
			tok, tokErr = t, err
			done()
		})
	}); rerr != nil {
		return rerr
	}
	if tokErr != nil {
		return fmt.Errorf("acquire retrieval token: %w", tokErr)
	}

	var handle uint64
	var commitment []byte
	var openErr error
	if rerr := run(func(done func()) {
		e.nd.OpenDeliverySessionRemote(server, []demand.Token{tok}, func(h uint64, m []byte, err error) {
			handle, commitment, openErr = h, m, err
			done()
		})
	}); rerr != nil {
		return rerr
	}
	if openErr != nil {
		// The anchor is spent only on an ADMITTED open; a refused open records
		// nothing, so the token is still the caller's to present again.
		return fmt.Errorf("%s %s: session open refused: %v", notBankedMarker, server, openErr)
	}

	var settled int64
	var subErr error
	if rerr := run(func(done func()) {
		e.nd.SubmitDeliverySettle(server, handle, commitment, root, uint64(*increments), func(s int64, err error) {
			settled, subErr = s, err
			done()
		})
	}); rerr != nil {
		return rerr
	}
	if subErr != nil {
		// The session is open and its face spent; a refused receipt settles nothing and
		// the remainder is accounted at the server's idle close.
		return fmt.Errorf("%s %s: %v (the session's face is spent regardless; check that the server runs -accept-delivery-receipts)", notBankedMarker, server, subErr)
	}
	fmt.Printf("delivery receipt banked by %s for %s: session %d settled credit=%d for %d increments\n", server, root, handle, settled, *increments)
	return nil
}

// notBankedMarker is the ANNOUNCED marker for "your delivery receipt did not
// bank". An announced string is an observable contract, as the `freeload: ON`
// rename showed. e2e TestDeliveryReceiptRefusedWhenLaneOff asserts it, and every refusal
// on this command that leaves the receipt unbanked must carry it, so an operator
// greps one phrase rather than a taxonomy of causes. It is a const, not two
// literals, because the two sites that emit it must never drift apart.
const notBankedMarker = "delivery receipt was NOT banked by"

// errNoCommittedDemandKeyBinding is the pinned==0, no-transport-error case: the
// issuer answered, but not one key it served resolved against a committed
// E -> key_E binding.
var errNoCommittedDemandKeyBinding = errors.New(
	"the issuer served no key that resolves against a committed E->key binding — either it has " +
		"committed none (the binding needs an era-4/v5 chain: `silt chain-status` shows the block era) " +
		"or the keys it served are off-commitment")

// demandKeyResolutionError says WHY a per-epoch demand-key resolution produced
// nothing this client may withdraw against, or nil when it produced something.
//
// Two distinct outcomes reach the same refusal and they need distinct text. A
// transport/serving failure carries keyErr. A resolution failure does NOT: the
// request succeeded and pinned is simply 0, because nothing the issuer served
// matched the committed binding. Formatting the second case with %w printed the
// literal `%!w(<nil>)` to the operator, which names no cause at all — and this
// refusal is the one an operator is most likely to hit, since a chain with no
// committed E -> key_E binding pins nothing.
//
// The refusal itself is NOT softened here: with no committed binding there is no
// anti-fingerprinting anchor, and the research is explicit that withdrawing
// without the anchor is unsafe (core/node/demandkeys.go pinDemandIssuerKey). This
// function only makes the reason legible.
func demandKeyResolutionError(server ports.NodeID, pinned int, keyErr error) error {
	switch {
	case errors.Is(keyErr, node.ErrNoIssuerKey):
		// THE LANE-OFF CASE, and the one an operator hits first. A daemon
		// started without -accept-delivery-receipts opens no demand key store,
		// runs no rotation and arms no bank, so it serves NO issuer key and
		// this refusal is reached before a token is ever withdrawn. Carrying
		// the announced "NOT banked" marker here is the S5 fix: the marker used
		// to live only below the submit step, which this early return can never
		// reach, so the daemon refused correctly and the client said something
		// else.
		//
		// "The token is spent regardless" is deliberately NOT said: nothing was
		// withdrawn, so the fetcher paid no fee and loses nothing by retrying against
		// a server that runs the lane.
		return fmt.Errorf("%s %s (no token was withdrawn, so nothing was spent): that server serves no demand issuer key — it is not running -accept-delivery-receipts: %w",
			notBankedMarker, server, keyErr)
	case errors.Is(keyErr, node.ErrLightHandedOff), errors.Is(keyErr, node.ErrLightConflict),
		errors.Is(keyErr, node.ErrLightNoProvider), errors.Is(keyErr, chain.ErrLightQuorum),
		errors.Is(keyErr, chain.ErrLightHead), errors.Is(keyErr, chain.ErrLightProof):
		// Light verification ran and could not establish the committed key. Nothing was withdrawn.
		return fmt.Errorf("%s %s (no token was withdrawn, so nothing was spent): the issuer's key could not be verified against the committed E->key binding from the network's genesis: %w",
			notBankedMarker, server, keyErr)
	case errors.Is(keyErr, node.ErrNoChainToResolve):
		// The issuer runs the lane and served its keys; THIS process has no chain to
		// check them against. Nothing was withdrawn. The withdrawal needs a parent that
		// holds a chain replica to resolve the key (Node.ResolvedDemandIssuerKey).
		return fmt.Errorf("%s %s (no token was withdrawn, so nothing was spent): this client holds no chain replica, so no key the issuer served can be checked against the committed E->key binding; pass -chain-id <genesis hash> to verify it from the network's genesis: %w",
			notBankedMarker, server, keyErr)
	case keyErr != nil:
		return fmt.Errorf("resolve demand issuer keys from %s against the committed binding (pinned %d): %w",
			server, pinned, keyErr)
	case pinned == 0:
		return fmt.Errorf("resolve demand issuer keys from %s against the committed binding (pinned 0): %w",
			server, errNoCommittedDemandKeyBinding)
	default:
		return nil
	}
}

// locatePeers looks each id up through the DHT, concurrently, so the requests that follow can
// dial peers this node knows only by ID; next runs once every lookup has finished.
func locatePeers(nd *node.Node, ids []ports.NodeID, next func()) {
	pending := len(ids)
	if pending == 0 {
		next()
		return
	}
	for _, id := range ids {
		nd.IterativeFindNode(id, func([]ports.NodeID) {
			if pending--; pending == 0 {
				next()
			}
		})
	}
}

// appendRegistryValidators appends the validator IDs named by "ID@URL" registry references to ids,
// skipping any already present.
func appendRegistryValidators(ids []ports.NodeID, refs string) []ports.NodeID {
	have := map[ports.NodeID]bool{}
	for _, id := range ids {
		have[id] = true
	}
	for _, ref := range strings.Split(refs, ",") {
		ref = strings.TrimSpace(ref)
		at := strings.Index(ref, "@")
		if at <= 0 {
			continue
		}
		if id, err := ports.ParseHash(ref[:at]); err == nil && !have[id] {
			have[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// checkLinkNetwork refuses a link minted on another network than the one these peers serve, naming
// both, so a link from one silt network never quietly resolves against another. An untagged link,
// or peers that served no genesis, are not refused.
func checkLinkNetwork(h link.Handle, e *ephemeral) error {
	if !e.networkOK || h.OnNetwork(e.network.ID) {
		return nil
	}
	return fmt.Errorf("this link is from the network tagged [%s]; these peers serve %s", h.Network, e.network.Display)
}

// launchTrustUntil is this release's deadline for launch-mode trust, per network it ships for: the
// highest height at which a light client accepts a head certified by the genesis anchors alone. A
// release cut after a network hands off from its anchors sets it to the hand-off height, so a fresh
// install never trusts anchors that have since retired. Empty: no network ships with this build yet.
var launchTrustUntil = map[ports.Hash]uint64{}

// armLightVerification makes the ephemeral node verify issuer keys from the network's genesis. The
// identity comes from the operator (-chain-id); the genesis is fetched from the server and accepted
// only if its body hashes to that identity, so the peer being paid cannot choose the rules.
func armLightVerification(e *ephemeral, run func(fn func(done func())) error, chainIDHex, stateDir, checkpoint string, server ports.NodeID) error {
	id, err := ports.ParseHash(strings.TrimSpace(chainIDHex))
	if err != nil {
		return fmt.Errorf("-chain-id: %w (the full 64-hex genesis hash, not the 12-character tag)", err)
	}
	var pn node.PeerNetwork
	var fetchErr error
	if rerr := run(func(done func()) {
		e.nd.FetchNetworkIdentity([]ports.NodeID{server}, func(p node.PeerNetwork, err error) { pn, fetchErr = p, err; done() })
	}); rerr != nil {
		return rerr
	}
	if fetchErr != nil {
		return fmt.Errorf("fetch the network's genesis: %w", fetchErr)
	}
	params, err := chain.LightGenesisParams(id, pn.Genesis)
	if err != nil {
		return fmt.Errorf("the genesis served is not network %s: %w", id, err)
	}
	if stateDir == "" {
		dir, derr := os.UserConfigDir()
		if derr != nil {
			return fmt.Errorf("no -light-state directory and no user config directory: %w", derr)
		}
		stateDir = filepath.Join(dir, "silt", "light")
	}
	statePath := filepath.Join(stateDir, id.String()+".cbor")
	var seen node.LightSeen
	if raw, rerr := os.ReadFile(statePath); rerr == nil {
		if cbor.Unmarshal(raw, &seen) != nil {
			return fmt.Errorf("light state %s is unreadable; delete it only if you trust the network you point at", statePath)
		}
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return fmt.Errorf("light state: %w", rerr)
	}
	persist := func(s node.LightSeen) error {
		raw, merr := cbor.Marshal(s)
		if merr != nil {
			return merr
		}
		if merr := os.MkdirAll(filepath.Dir(statePath), 0o700); merr != nil {
			return merr
		}
		tmp := statePath + ".tmp"
		if merr := os.WriteFile(tmp, raw, 0o600); merr != nil {
			return merr
		}
		return os.Rename(tmp, statePath)
	}
	cp, err := lightCheckpointFor(id, checkpoint, time.Now())
	if err != nil {
		return err
	}
	return e.nd.SetLightAnchor(node.LightAnchor{
		ChainID: id, Params: params, Seen: seen, Persist: persist, LaunchTrustUntil: launchTrustUntil[id],
		LaunchTrustExpires: ports.Time(releaseDate.Add(launchTrustWindow).UnixNano()), SetStaleAfter: ports.Duration(lightSetStaleAfter),
		Checkpoint: cp,
	})
}

// genesisTokenIssuers is the token-issuer list in the genesis this client read and verified by
// hash, or nil when the network does not close publishing (or no genesis was read).
func genesisTokenIssuers(e *ephemeral) []ports.NodeID {
	if e == nil || !e.networkOK || e.network.Genesis.Params == nil {
		return nil
	}
	return e.network.Genesis.Params.TokenIssuers
}

// genesisEndorsers is what a publisher needs to gather endorsements on a closed-publishing network,
// read from the genesis it verified: the pinned issuers, the chain ID, and whether the network
// requires them at all.
func genesisEndorsers(e *ephemeral) (issuers []ports.NodeID, chainID ports.Hash, closed bool) {
	if e == nil || !e.networkOK || e.network.Genesis.Params == nil || len(e.network.Genesis.Params.TokenIssuerKeys) == 0 {
		return nil, ports.Hash{}, false
	}
	pinned := map[ports.NodeID]bool{}
	for _, k := range e.network.Genesis.Params.TokenIssuerKeys {
		pinned[k.ID] = len(k.Pub) > 0
	}
	for _, id := range e.network.Genesis.Params.TokenIssuers {
		if pinned[id] {
			issuers = append(issuers, id)
		}
	}
	return issuers, e.network.ID, true
}

// bindNetworkFrom gives a chainless client that knows no network the identity of the genesis the
// given chain-holders serve (node.FetchNetworkIdentity), else the fallback (the genesis its entry
// peers served), then continues. A client that already knows its network (-chain-id) keeps it.
func bindNetworkFrom(nd *node.Node, holders []ports.NodeID, fallback ports.Hash, fallbackOK bool, next func()) {
	if nd.HasNetworkIdentity() {
		next()
		return
	}
	nd.FetchNetworkIdentity(holders, func(pn node.PeerNetwork, err error) {
		switch {
		case err == nil:
			_ = nd.SetNetworkIdentity(pn.ID) // refuses only a zero hash or a chain-holder
		case fallbackOK:
			_ = nd.SetNetworkIdentity(fallback)
		}
		next()
	})
}
