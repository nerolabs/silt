package node

import (
	"errors"
	"fmt"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// THE FLOOR BOX'S ENTRY POINT — a validator that holds no tree, judging one block by proof.
//
// WHAT IT DOES, stated narrowly because the narrowness is the honest part. It takes a block from
// a peer, judges it against the committed state root of a parent the OPERATOR pinned, and reports
// the verdict — Accept and Reject exactly as a tree-holding node decides them, or a stall where it
// cannot see. It does not follow the chain: a box never adopts the block it just judged and never
// advances its own head. Signing, head advance and pin adoption are separate work, so "judge the
// block above the pin" is the whole of what a floor box does, and this function is exactly that.
//
// WHY THE PARENT IS A PIN AND NOT A FETCH. Everything else the box reads is checked against a root
// it already holds, so it may take it from a stranger. The parent is the one thing that is not:
// it IS the root everything else is checked against. A box that accepted whatever parent a peer
// served would be auditing the peer's history rather than the network's. So the parent arrives as
// the operator's weak-subjectivity pin — the same trust class the daemon's -ws-checkpoint already
// carries — and a served block that does not hash to it is refused.

var (
	// ErrFloorBoxPinNotServed means no source served a block at the pinned height that hashes to
	// the pinned hash. It is NOT a verdict about any block: the box has not begun.
	ErrFloorBoxPinNotServed = errors.New("node: floor box — no source served the pinned parent block")
	// ErrFloorBoxNothingAbovePin means the sources are at or below the pin, so there is nothing to
	// audit yet. A benign not-yet, named so an operator can tell it from a refusal.
	ErrFloorBoxNothingAbovePin = errors.New("node: floor box — nothing has been committed above the pin yet")
	// ErrFloorBoxIssuerKeysPending means the block's tokens fell short of the quorum while the box
	// still lacked the issuer key of one or more of their signers. A key the box does not hold yet
	// makes the block one it cannot judge yet, never an invalid one: the signature it could not
	// check may be the one that meets the quorum. The box is fetching the keys (MissingKeys).
	ErrFloorBoxIssuerKeysPending = errors.New("node: floor box — waiting for token signers' issuer keys")
	// ErrFloorBoxIssuerKeysUndecidable is ErrFloorBoxIssuerKeysPending past floorBoxIssuerKeyWait:
	// the box still cannot check the token, and says so instead of refusing. It keeps fetching, so
	// a key that arrives later still yields a verdict.
	ErrFloorBoxIssuerKeysUndecidable = errors.New("node: floor box — cannot check the block's tokens: a signer's issuer key is unavailable")
)

// floorBoxIssuerKeyWait is how long a floor box reports WAITING for a token signer's issuer key
// before it reports the block UNDECIDABLE. A key request to a reachable signer answers within
// seconds; two minutes covers several request budgets (about 22 s each on a daemon) to a signer
// that is briefly unreachable.
const floorBoxIssuerKeyWait = 120 * ports.Second

// maxFloorBoxKeyFetches bounds the issuer-key requests one audit starts. A committed block's
// tokens name at most the network's validators, but the box has not judged the block yet, so it
// does not trust that; signers past the bound are fetched on later audits.
const maxFloorBoxKeyFetches = 64

// FloorBoxPin is the operator's trust anchor: the block the box judges from, and the network it
// judges under. The chain id is the genesis hash, which a box holding no blocks cannot derive.
type FloorBoxPin struct {
	Height  uint64
	Hash    ports.Hash
	ChainID ports.Hash
}

// FloorBoxVerdict is one audit's result. Outcome is the box's, verbatim; Err names the stall when
// there is one. Height is the block judged.
type FloorBoxVerdict struct {
	Height  uint64
	Outcome chain.FloorBoxOutcome
	Err     error
	// Hash is the judged block's hash, set when a block was reached. On Accept it is what a
	// following box advances its pin to.
	Hash ports.Hash
	// MissingKeys names the token signers whose issuer keys the box lacked, when Err is
	// ErrFloorBoxIssuerKeysPending or ErrFloorBoxIssuerKeysUndecidable.
	MissingKeys []ports.NodeID
}

// WitnessHead asks the providers which committed head they will answer witness requests from, and
// reports where that head sits. It is the box's first act on a cold start, and it does two things
// at once: it tells the box what to pin on, and — because the answering node builds the snapshot
// to answer — it leaves that node holding the state the box is about to ask about.
//
// The request names NO head, which is the one case a server answers from wherever it is. Every
// later request of a validation names the head this one returned, so no two answers in one
// judgement can come from two states.
func (n *Node) WitnessHead(providers []ports.NodeID, done func(head ports.Hash, height uint64, err error)) {
	if len(providers) == 0 {
		done(ports.Hash{}, 0, fmt.Errorf("%w: no witness providers configured", ErrWitnessUnreachable))
		return
	}
	raw, err := cbor.Marshal(witnessReq{Call: witnessCallAncestors, K: 1})
	if err != nil {
		done(ports.Hash{}, 0, fmt.Errorf("node: encode head probe: %w", err))
		return
	}
	var walk func(i int)
	walk = func(i int) {
		if i >= len(providers) {
			done(ports.Hash{}, 0, fmt.Errorf("%w: %d provider(s) tried, none reported a head", ErrWitnessUnreachable, len(providers)))
			return
		}
		n.request(providers[i], ports.Message{Kind: ports.MsgGetWitness, Data: raw},
			func(resp ports.Message, rErr error) {
				if rErr != nil || !resp.OK {
					walk(i + 1)
					return
				}
				r, dErr := decodeWitnessResp(resp.Data, ports.Hash{})
				if dErr != nil || !r.OK || r.Head == (ports.Hash{}) || r.NextHeight == 0 {
					walk(i + 1)
					return
				}
				done(r.Head, r.NextHeight-1, nil)
			})
	}
	walk(0)
}

// AuditAbovePin fetches the block above the pin from `sources`, builds a box over `cold` — a
// config-bearing chain that holds no blocks — anchored on the pinned parent, and judges it against
// witnesses pulled from `providers`. done is called exactly once.
//
// sources and providers are separate lists and may overlap or not. Neither is trusted: a source
// that serves the wrong parent is refused by the pin, and a provider that lies is caught by the
// roots the box already holds.
func (n *Node) AuditAbovePin(cold *chain.Chain, pin FloorBoxPin, budgetBytes int,
	sources, providers []ports.NodeID, done func(FloorBoxVerdict)) {
	if cold == nil {
		done(FloorBoxVerdict{Height: pin.Height + 1, Outcome: chain.IndeterminateTrustlessly,
			Err: errors.New("node: floor box — no config-bearing chain")})
		return
	}
	if len(sources) == 0 {
		done(FloorBoxVerdict{Height: pin.Height + 1, Outcome: chain.IndeterminateTrustlessly,
			Err: fmt.Errorf("%w: no sources configured", ErrFloorBoxPinNotServed)})
		return
	}
	n.fetchAbovePin(sources, 0, pin, func(parent, child *chain.Block, err error) {
		if err != nil {
			if errors.Is(err, ErrFloorBoxNothingAbovePin) {
				n.holdPinAtProviders(pin, providers)
			}
			done(FloorBoxVerdict{Height: pin.Height + 1, Outcome: chain.IndeterminateTrustlessly, Err: err})
			return
		}
		if n.floorBoxKeys == nil {
			n.floorBoxKeys = chain.NewFrozenKeyCache()
		}
		mkBox := func(src chain.WitnessSource) (*chain.Box, error) {
			return chain.NewBox(cold, *parent, chain.BoxConfig{BudgetBytes: budgetBytes, ChainID: pin.ChainID, KeyCache: n.floorBoxKeys}, src)
		}
		n.judgeAbovePin(mkBox, child, providers, pin.Hash, done)
	})
}

// fetchAbovePin walks the source list for a window at the pinned height, returning the pinned
// parent and the block above it. A source that cannot be reached, cannot be decoded, or serves a
// block at the pinned height that does not hash to the pin is stepped past — the pin is what makes
// "the wrong history" a detectable answer rather than a silent substitution.
func (n *Node) fetchAbovePin(sources []ports.NodeID, i int, pin FloorBoxPin,
	done func(parent, child *chain.Block, err error)) {
	if i >= len(sources) {
		done(nil, nil, fmt.Errorf("%w: %d source(s) tried at height %d", ErrFloorBoxPinNotServed, len(sources), pin.Height))
		return
	}
	next := func() { n.fetchAbovePin(sources, i+1, pin, done) }
	n.request(sources[i], ports.Message{Kind: ports.MsgGetChain, Height: pin.Height},
		func(resp ports.Message, err error) {
			if err != nil || !resp.OK {
				next()
				return
			}
			window, dErr := chain.DecodeBlocks(resp.Data)
			if dErr != nil {
				n.noteUndecodable(sources[i], "witness-fetch", dErr)
				next()
				return
			}
			var parent, child *chain.Block
			for j := range window {
				b := window[j]
				switch {
				case b.Height == pin.Height && verifiedHashIs(b, pin.Hash):
					parent = &b
				case b.Height == pin.Height+1 && b.Prev == pin.Hash:
					child = &b
				}
			}
			if parent == nil {
				next() // this source is on another history, or has pruned past the pin
				return
			}
			if child == nil {
				// The pin is served and nothing stands above it. That is a state of the network,
				// not a property of this source, so it ends the walk rather than continuing it.
				done(nil, nil, fmt.Errorf("%w: the pin at height %d is the head", ErrFloorBoxNothingAbovePin, pin.Height))
				return
			}
			done(parent, child, nil)
		})
}

// holdPinAtProviders asks each provider one cheap question naming the pinned head while the pin is
// still its head. A provider keeps witness snapshots only for heads it has been asked about (its
// current one and the one before), so a pin nobody asked about is gone the moment the next block
// commits — and that block is the one the box is waiting to judge. Asking now, while nothing is
// committed above the pin, makes each provider hold the pinned state when it is needed. The answer
// is not read: nothing the box decides rests on it.
func (n *Node) holdPinAtProviders(pin FloorBoxPin, providers []ports.NodeID) {
	raw, err := cbor.Marshal(witnessReq{Call: witnessCallAncestors, Head: pin.Hash, K: 1})
	if err != nil {
		return
	}
	for _, p := range providers {
		n.request(p, ports.Message{Kind: ports.MsgGetWitness, Data: raw}, func(ports.Message, error) {})
	}
}

// verifiedHashIs reports whether a served block's body hashes to want. A block marked pruned
// declares its hash and never matches: the box would otherwise take a body of the server's choosing
// as its trusted parent (NewBox refuses a pruned parent too; this keeps the pin honest by itself).
func verifiedHashIs(b chain.Block, want ports.Hash) bool {
	h, err := b.VerifiedHash()
	return err == nil && h == want
}

// judgeAbovePin judges child against witnesses from providers, over the parent pinned at
// parentHash, and reports the verdict with the issuer-key rule applied: a token shortfall while
// the box lacked a signer's issuer key is a not-yet (ErrFloorBoxIssuerKeysPending), never a
// Reject.
func (n *Node) judgeAbovePin(mkBox func(chain.WitnessSource) (*chain.Box, error), child *chain.Block,
	providers []ports.NodeID, parentHash ports.Hash, done func(FloorBoxVerdict)) {
	// The token check counts only the signatures whose issuer key this node holds, and
	// fetches an unknown one without waiting. So the box notes which keys it lacks BEFORE it
	// judges, and starts its own fetches for them.
	missing := n.floorBoxMissingIssuerKeys(child)
	n.fetchFloorBoxIssuerKeys(missing)
	hash := child.Hash()
	n.ValidateWithWitnesses(mkBox, *child, providers, parentHash,
		func(out chain.FloorBoxOutcome, vErr error) {
			v := FloorBoxVerdict{Height: child.Height, Outcome: out, Err: vErr, Hash: hash}
			// A shortfall with keys missing is not a refusal: REFUSED means the block breaks
			// a rule given every input. Every other verdict stands, an Accept included (the
			// keys it lacked did not matter), and so does a refusal with every key held.
			var se *publishtoken.SigError
			switch {
			case out == chain.Reject && len(missing) > 0 && errors.Is(vErr, publishtoken.ErrInsufficientSigs):
				v = n.floorBoxKeysPending(v, hash, missing)
			case out == chain.Reject && errors.As(vErr, &se) && n.floorBoxRecheckKey(se.Validator):
				// A signature failed under a key the box FETCHED: the signer may have replaced it
				// since. Until the box has re-asked, the block is one it cannot judge yet.
				v = n.floorBoxKeysPending(v, hash, []ports.NodeID{se.Validator})
			case n.floorBoxPending.hash == hash:
				n.floorBoxPending.hash = ports.Hash{}
			}
			done(v)
		})
}

// floorBoxMissingIssuerKeys lists the distinct token signers in b whose issuer key this node does
// not hold, in the order the block names them. A network that pins its issuers' keys in the
// genesis never fetches one, so its blocks have none missing.
func (n *Node) floorBoxMissingIssuerKeys(b *chain.Block) []ports.NodeID {
	seen := map[ports.NodeID]bool{}
	var out []ports.NodeID
	note := func(tok *ports.PublishToken) {
		if tok == nil {
			return
		}
		for _, s := range tok.Sigs {
			if seen[s.Validator] {
				continue
			}
			seen[s.Validator] = true
			if n.IssuerKeyOf(s.Validator) == nil {
				out = append(out, s.Validator)
			}
		}
	}
	for i := range b.Entries {
		note(b.Entries[i].Token)
	}
	for i := range b.TakedownAuths {
		note(b.TakedownAuths[i].Token)
	}
	return out
}

// fetchFloorBoxIssuerKeys starts a fetch for each of ids not already in flight, up to
// maxFloorBoxKeyFetches at a time. It does not wait: the audit judges at once, and a verdict that
// needed a key still in flight is reported as pending (floorBoxKeysPending).
func (n *Node) fetchFloorBoxIssuerKeys(ids []ports.NodeID) {
	if n.floorBoxKeyFetching == nil {
		n.floorBoxKeyFetching = map[ports.NodeID]bool{}
	}
	for _, v := range ids {
		if len(n.floorBoxKeyFetching) >= maxFloorBoxKeyFetches {
			return
		}
		if n.floorBoxKeyFetching[v] {
			continue
		}
		n.floorBoxKeyFetching[v] = true
		n.FetchIssuerKey(v, func(error) { delete(n.floorBoxKeyFetching, v) })
	}
}

// floorBoxKeysPending turns a token shortfall the box could not settle into a not-yet:
// ErrFloorBoxIssuerKeysPending, or ErrFloorBoxIssuerKeysUndecidable once the same block has waited
// floorBoxIssuerKeyWait. It names the keys still missing, and is never a Reject.
func (n *Node) floorBoxKeysPending(v FloorBoxVerdict, hash ports.Hash, missingAtJudge []ports.NodeID) FloorBoxVerdict {
	now := n.clock.Now()
	if n.floorBoxPending.hash != hash {
		n.floorBoxPending.hash, n.floorBoxPending.since = hash, now
	}
	var still []ports.NodeID
	for _, id := range missingAtJudge {
		if n.IssuerKeyOf(id) == nil || n.floorBoxKeyFetching[id] {
			still = append(still, id) // not held, or being re-asked
		}
	}
	kind := ErrFloorBoxIssuerKeysPending
	if now >= n.floorBoxPending.since.Add(floorBoxIssuerKeyWait) {
		kind = ErrFloorBoxIssuerKeysUndecidable
	}
	v.Outcome = chain.IndeterminateTrustlessly
	v.MissingKeys = still
	if len(still) == 0 {
		// Every key arrived while the block was judged: the next audit decides it.
		v.Err = fmt.Errorf("%w: the keys arrived during the check; re-judging (%v)", kind, v.Err)
		return v
	}
	v.Err = fmt.Errorf("%w: %d signer(s), first %s (%v)", kind, len(still), still[0], v.Err)
	return v
}

// floorBoxKeyRecheckEvery is how often the floor box re-asks a signer for its issuer key after a
// signature failed under the key it fetched. Once a minute re-learns a replaced key quickly; a
// forgery under the current key is then refused after one re-check, not re-asked on every audit.
const floorBoxKeyRecheckEvery = 60 * ports.Second

// floorBoxRecheckKey re-asks v for its issuer key after a signature failed under the key the box
// fetched from it (FetchIssuerKey replaces the cached key when v serves a different one). It
// reports whether a re-check is in flight: started now or still running. Never for this node's
// own key or one it never fetched; a network that pins its issuers' keys in the genesis refuses
// with a plain error, never a SigError, so its keys are never re-asked.
func (n *Node) floorBoxRecheckKey(v ports.NodeID) bool {
	if v == n.id || n.peerIssuerKeys[v] == nil {
		return false
	}
	if n.floorBoxKeyFetching[v] {
		return true
	}
	now := n.clock.Now()
	if n.floorBoxKeyRechecked == nil {
		n.floorBoxKeyRechecked = map[ports.NodeID]ports.Time{}
	}
	if at, ok := n.floorBoxKeyRechecked[v]; ok && now < at.Add(floorBoxKeyRecheckEvery) {
		return false
	}
	if len(n.floorBoxKeyRechecked) >= maxIssuerKeyAsked {
		for id, at := range n.floorBoxKeyRechecked {
			if now >= at.Add(floorBoxKeyRecheckEvery) {
				delete(n.floorBoxKeyRechecked, id)
			}
		}
		if len(n.floorBoxKeyRechecked) >= maxIssuerKeyAsked {
			return false
		}
	}
	n.floorBoxKeyRechecked[v] = now
	n.fetchFloorBoxIssuerKeys([]ports.NodeID{v})
	return n.floorBoxKeyFetching[v]
}
