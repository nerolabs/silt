package node

import (
	"errors"
	"fmt"
	"slices"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// LIGHT RESOLUTION OF AN ISSUER'S DEMAND KEY (deploy/lightclient/DESIGN.md; field row 13b).
//
// A node with no chain replica (the `silt swarm receipt` client) must still hold an issuer's
// demand key only if it is the key consensus committed for (issuer, epoch): the anti-fingerprinting
// anchor pinDemandIssuerKey enforces. With a LightAnchor set, it establishes that itself:
//
//  1. Ask a provider for its head (MsgGetChainHead), then for that block (MsgGetChain).
//  2. Verify the block is committed under the launch rule of the network the anchor names, from the
//     precommits it carries (chain.VerifyLaunchCommittedHead). Nothing the provider says is trusted.
//  3. Read, against that block's state root, the hand-off leaf (anchors still govern) and the
//     issuer-key leaf for each epoch the issuer served (chain.LightIssuerKeyFingerprint).
//
// A provider can only stall this, never mislead it: a stale head lacks the binding and the client
// refuses. Two providers that both answer must agree, or the client refuses (two different
// fingerprints under valid certificates mean a majority of anchors signed two blocks).
//
// Launch-mode trust is bounded from outside the head as well, because anchors retired at the
// hand-off could sign a fork that claims never to have handed off: once a client has seen a
// committed head that is past the hand-off it never again accepts a launch-mode head at or above
// that height (persisted), and a release may carry a height past which it accepts none.

var (
	// ErrLightHandedOff: the network has handed off from its launch anchors, so launch-mode
	// verification no longer applies.
	ErrLightHandedOff = errors.New("node: light verification: the network has handed off from its launch anchors")
	// ErrLightLaunchExpired: this release no longer accepts launch-mode certificates, and the client
	// holds no verified set to continue from. It wraps ErrLightHandedOff, because a head the client
	// cannot place under launch trust is verified by the walk or not at all.
	ErrLightLaunchExpired = fmt.Errorf("%w: launch trust expired", ErrLightHandedOff)
	// ErrLightStale: the only verified set or checkpoint this client holds is too old to walk from.
	ErrLightStale = errors.New("node: light verification: verified state too old")
	// ErrLightConflict: two providers served valid, conflicting bindings.
	ErrLightConflict = errors.New("node: light verification: two committed heads disagree on the issuer's key (anchor double-signing)")
	// ErrLightNoProvider: no provider served a verifiable head.
	ErrLightNoProvider = errors.New("node: light verification: no provider served a head this client could verify")
	// ErrLightNotIssuer: the network's verified genesis names its only token issuers, and this
	// identity is not one of them, so no key it shows is an issuer key on this network.
	ErrLightNotIssuer = errors.New("node: light verification: this network's genesis does not name that identity as a token issuer")
)

// LightAnchor is what a chainless node trusts: the network's identity and the rules its genesis
// commits (authenticate them with chain.LightGenesisParams), and nothing a peer says.
type LightAnchor struct {
	ChainID ports.Hash
	Params  chain.ConsensusParams
	// LaunchTrustUntil, when non-zero, is the highest height this client accepts a launch-mode head
	// at (a release's deadline for its default network).
	LaunchTrustUntil uint64
	// LaunchTrustExpires, when set, is the wall-clock time after which this client accepts no
	// launch-mode certificate at all: no launch-mode head and no anchor-certified first walk record.
	// A release sets it from its own release date, so trust in the launch anchors cannot outlive the
	// release however long the anchors stay able to sign. Blocks carry no time, so only the client's
	// clock can bound it. After it the client continues from a verified set in Seen or from HandOff;
	// with neither it refuses and asks for an update. It can be stalled, never misled.
	LaunchTrustExpires ports.Time // Unix nanoseconds; 0: none
	// Now is the wall clock this client reads (nil: the node's clock).
	Now func() ports.Time
	// Seen is what this client verified on earlier runs (the caller loads it), and Persist saves
	// it whenever it tightens (nil keeps it in memory). Losing it re-opens the long-range window
	// the hand-off bound closes, so a caller that cannot persist must say so.
	Seen    LightSeen
	Persist func(LightSeen) error
	// Providers are asked first; the issuer is asked last.
	Providers []ports.NodeID
	// Checkpoint, when set, is a boundary past the hand-off that this client trusts without a walk:
	// one its release ships, or one the operator supplies (the same trust source as the network
	// identity). It is full trust, so it only narrows: a client with no usable verified set starts
	// its walk there, and a walk that passes its height must pass through its block. With a
	// checkpoint, launch-mode certificates are never accepted, at any height.
	Checkpoint *LightCheckpoint
	// SetStaleAfter, when set, is how long a verified set stays usable after the walk last
	// advanced from it, by this client's clock. A set's members can leave the bonded set; once
	// they have, signing a forged walk costs them nothing, exactly as for retired anchors. A
	// client holding only a stale set refuses until it is updated or given a newer checkpoint.
	SetStaleAfter ports.Duration
}

// LightCheckpoint is a trusted record of one epoch boundary past the hand-off.
type LightCheckpoint struct {
	Height uint64
	// Block is the boundary block's hash. It commits the state root, so it pins the frozen set's
	// members and their weights; the set digest alone would pin only the members.
	Block ports.Hash
	// At is when the checkpoint was trusted: the release date for a shipped one, the time it was
	// first adopted for an operator's. SetStaleAfter runs from it until the walk advances.
	At ports.Time // Unix nanoseconds
}

// LightSeen is the monotonic state: it only ever tightens.
type LightSeen struct {
	MaxHeight   uint64 `cbor:"1,keyasint"`
	HandedOffBy uint64 `cbor:"2,keyasint"` // a committed head at this height had handed off (0 = none seen)
	// SetHeight and Set are the last epoch boundary this client verified after the hand-off and
	// the weight set frozen there (0 and nil: none yet). The walk resumes from them.
	SetHeight uint64                 `cbor:"3,keyasint"`
	Set       map[ports.NodeID]int64 `cbor:"4,keyasint"`
	// SetBlock is the hash of the boundary block at SetHeight, so a checkpoint at that height can
	// be checked against what this client verified.
	SetBlock ports.Hash `cbor:"5,keyasint,omitempty"`
	// SetAt is when the walk last advanced, in Unix nanoseconds by this client's clock.
	SetAt ports.Time `cbor:"6,keyasint,omitempty"`
	// Keys are the frozen keys proven with Set, one per member: a head's certificate names its
	// frozen signers by id, and they resolve against these and nothing else.
	Keys map[ports.NodeID][]byte `cbor:"9,keyasint,omitempty"`
	// Clock is the latest time this client has read, in Unix nanoseconds. Its clock is never taken to
	// be earlier, so setting the clock back does not reopen trust that has expired.
	Clock ports.Time `cbor:"7,keyasint,omitempty"`
	// LaunchExpired latches once launch trust has expired, for the same reason.
	LaunchExpired bool `cbor:"8,keyasint,omitempty"`
}

type lightState struct {
	anchor   LightAnchor
	seen     LightSeen
	height   uint64                                 // the last verified head
	bindings map[ports.NodeID]map[uint64]ports.Hash // proven committed fingerprints
}

// lightAnswer is one provider's verified view.
type lightAnswer struct {
	height uint64
	fps    map[uint64]ports.Hash // epoch -> committed fingerprint (absent epochs omitted)
}

// lightBlockReplyBytes bounds the head block a provider may send: large enough for a block carrying
// bond registrations, small enough that a hostile provider cannot exhaust a client.
const lightBlockReplyBytes = 64 << 20

// SetLightAnchor makes this chainless node resolve issuer keys by light verification.
func (n *Node) SetLightAnchor(a LightAnchor) error {
	if a.ChainID == (ports.Hash{}) || len(a.Params.Anchors) == 0 {
		return fmt.Errorf("node: light anchor needs a network identity and a genesis that names launch anchors")
	}
	st := &lightState{anchor: a, seen: a.Seen, bindings: map[ports.NodeID]map[uint64]ports.Hash{}}
	if st.anchor.Now == nil && n.clock != nil {
		st.anchor.Now = n.clock.Now
	}
	if cp := a.Checkpoint; cp != nil {
		if a.Params.EpochBlocks == 0 || cp.Height == 0 || cp.Height%a.Params.EpochBlocks != 0 {
			return fmt.Errorf("node: light checkpoint: height %d is not an epoch boundary of this network", cp.Height)
		}
		// Narrow only: a checkpoint never moves a client back from, or sideways off, what it verified.
		if st.seen.Set != nil && cp.Height < st.seen.SetHeight {
			return fmt.Errorf("node: light checkpoint at %d is older than the boundary this client already verified (%d)", cp.Height, st.seen.SetHeight)
		}
		if st.seen.Set != nil && cp.Height == st.seen.SetHeight && st.seen.SetBlock != (ports.Hash{}) && cp.Block != st.seen.SetBlock {
			return fmt.Errorf("%w: the checkpoint at %d names block %s, this client verified %s", ErrLightConflict, cp.Height, cp.Block, st.seen.SetBlock)
		}
	}
	n.light = st
	return nil
}

func (st *lightState) save() error {
	if st.anchor.Persist == nil {
		return nil
	}
	return st.anchor.Persist(st.seen)
}

// lightBinding is the proven committed fingerprint for (issuer, epoch).
func (n *Node) lightBinding(issuer ports.NodeID, epoch uint64) (ports.Hash, bool) {
	if n.light == nil {
		return ports.Hash{}, false
	}
	fp, ok := n.light.bindings[issuer][epoch]
	return fp, ok
}

// lightResolve verifies the issuer's committed fingerprints for epochs, from up to two providers.
func (n *Node) lightResolve(issuer ports.NodeID, epochs []uint64, done func(error)) {
	st := n.light
	if ti := st.anchor.Params.TokenIssuers; len(ti) > 0 && !slices.Contains(ti, issuer) {
		// Checked against the genesis this client authenticated, before any peer is asked: on a
		// closed-publishing network a stranger's committed key is refused by the chain too, so
		// this only stops a client from spending effort, or trust, on one.
		done(fmt.Errorf("%w: %s", ErrLightNotIssuer, issuer))
		return
	}
	var order []ports.NodeID
	for _, p := range st.anchor.Providers {
		if p != issuer {
			order = append(order, p)
		}
	}
	order = append(order, issuer)
	var answers []lightAnswer
	var lastErr error
	var try func(i int)
	try = func(i int) {
		if i >= len(order) || len(answers) == 2 {
			n.lightSettle(issuer, answers, lastErr, done)
			return
		}
		n.lightVerifyAt(order[i], issuer, epochs, 2, func(a lightAnswer, err error) {
			if err != nil {
				lastErr = err
				if errors.Is(err, ErrLightHandedOff) {
					n.lightSettle(issuer, answers, err, done)
					return
				}
			} else {
				answers = append(answers, a)
			}
			try(i + 1)
		})
	}
	try(0)
}

func (n *Node) lightSettle(issuer ports.NodeID, answers []lightAnswer, lastErr error, done func(error)) {
	st := n.light
	if len(answers) == 0 {
		if lastErr == nil {
			lastErr = ErrLightNoProvider
		}
		done(lastErr)
		return
	}
	merged := map[uint64]ports.Hash{}
	var height uint64
	for _, a := range answers {
		for e, fp := range a.fps {
			if have, ok := merged[e]; ok && have != fp {
				done(fmt.Errorf("%w: epoch %d", ErrLightConflict, e))
				return
			}
			merged[e] = fp
		}
		if a.height > height {
			height = a.height
		}
	}
	st.bindings[issuer] = merged
	if height > st.height {
		st.height = height
	}
	done(nil)
}

// lightVerifyAt runs one provider's verification. retries covers a head that moves between the
// head query and the block or witness fetches.
func (n *Node) lightVerifyAt(peer, issuer ports.NodeID, epochs []uint64, retries int, done func(lightAnswer, error)) {
	again := func(cause error) {
		if retries > 0 {
			n.lightVerifyAt(peer, issuer, epochs, retries-1, done)
			return
		}
		done(lightAnswer{}, cause)
	}
	n.request(peer, ports.Message{Kind: ports.MsgGetChainHead}, func(hr ports.Message, err error) {
		if err != nil || !hr.OK || len(hr.Data) != len(ports.Hash{}) {
			done(lightAnswer{}, fmt.Errorf("node: light verification: %s served no head: %v", peer, err))
			return
		}
		var head ports.Hash
		copy(head[:], hr.Data)
		h := hr.Height
		n.request(peer, ports.Message{Kind: ports.MsgGetChain, Height: h, MaxReplyBytes: lightBlockReplyBytes}, func(br ports.Message, err error) {
			if err != nil || !br.OK {
				again(fmt.Errorf("node: light verification: %s served no block %d: %v", peer, h, err))
				return
			}
			blocks, derr := chain.DecodeBlocks(br.Data)
			if derr != nil || len(blocks) == 0 || blocks[0].Height != h {
				again(fmt.Errorf("node: light verification: %s served no decodable block %d", peer, h))
				return
			}
			x := blocks[0]
			if xh, herr := x.VerifiedHash(); herr != nil || xh != head {
				again(fmt.Errorf("node: light verification: %s's block %d is not the head it named", peer, h))
				return
			}
			n.lightVerifyHead(peer, issuer, epochs, x, head, again, done)
		})
	})
}

// lightVerifyHead verifies head x under whichever rule governs it, then reads the fingerprints.
// Launch mode is tried while this client may still accept it; a head the anchors did not commit,
// or one past the hand-off, is verified by walking the epoch records instead.
func (n *Node) lightVerifyHead(peer, issuer ports.NodeID, epochs []uint64, x chain.Block, head ports.Hash, again func(error), done func(lightAnswer, error)) {
	// Attester keys by id. A head past the hand-off is judged by the epoch record's set and the
	// frozen keys the same record proved (VerifyMatureCommittedHead resolves against those and
	// nothing else). A launch-mode head has no record: its anchors' keys are self-certifying, so
	// the peer is asked for each by-id signer's key and a key is taken only if it hashes to its id
	// (chain.LightResolveCert). That copy is used for the launch rule alone.
	launch := x
	ids := chain.LightBySignerIDs(x.Atts)
	if len(ids) == 0 || n.light.admitHeight(x.Height) != nil {
		n.lightVerifyResolvedHead(peer, issuer, epochs, x, launch, head, again, done)
		return
	}
	keys := make(map[ports.NodeID][]byte, len(ids))
	type source struct {
		at  ports.Hash
		key func(ports.NodeID) []byte
	}
	// In order: the frozen key at the parent (the set x was validated in), the frozen key at x,
	// then the live key at x.
	sources := []source{{x.Prev, chain.LightFrozenKeyKey}, {head, chain.LightFrozenKeyKey}, {head, chain.LightLiveKeyKey}}
	var fetch func(i, s int)
	fetch = func(i, s int) {
		if i == len(ids) {
			launch.Atts = chain.LightResolveCert(x.Atts, keys)
			n.lightVerifyResolvedHead(peer, issuer, epochs, x, launch, head, again, done)
			return
		}
		if s == len(sources) {
			fetch(i+1, 0) // no source holds it: the entry counts for nothing
			return
		}
		n.lightLeaf(peer, sources[s].at, sources[s].key(ids[i]), func(v, _ []byte, err error) {
			if err == nil && chain.LightKeyIs(v, ids[i]) {
				keys[ids[i]] = v
				fetch(i+1, 0)
				return
			}
			fetch(i, s+1)
		})
	}
	fetch(0, 0)
}

// lightVerifyResolvedHead is lightVerifyHead once the launch-rule copy of x's certificate is
// inline. x is the head as served, its certificate as the block carried it.
func (n *Node) lightVerifyResolvedHead(peer, issuer ports.NodeID, epochs []uint64, x, launch chain.Block, head ports.Hash, again func(error), done func(lightAnswer, error)) {
	st := n.light
	h := x.Height
	mature := func() {
		n.lightWalk(peer, h, func(set map[ports.NodeID]int64, werr error) {
			if werr != nil {
				done(lightAnswer{}, werr)
				return
			}
			root, verr := chain.VerifyMatureCommittedHead(st.anchor.ChainID, set, st.seen.Keys, x, x.Atts)
			if verr != nil {
				done(lightAnswer{}, verr)
				return
			}
			n.lightNoteHeight(h, done, func() {
				n.lightFingerprints(peer, head, root, issuer, epochs, lightAnswer{height: h, fps: map[uint64]ports.Hash{}}, done)
			})
		})
	}
	if st.admitHeight(h) != nil {
		mature()
		return
	}
	root, verr := chain.VerifyLaunchCommittedHead(st.anchor.ChainID, st.anchor.Params, launch, launch.Atts)
	if errors.Is(verr, chain.ErrLightQuorum) {
		mature() // the anchors did not commit it: after the hand-off, the frozen set does
		return
	}
	if verr != nil {
		done(lightAnswer{}, verr)
		return
	}
	n.lightLeaf(peer, head, chain.LightHandOffKey(st.anchor.Params), func(v []byte, w []byte, lerr error) {
		if lerr != nil {
			again(lerr)
			return
		}
		wit, werr := witnessFromProof(w)
		if werr != nil {
			done(lightAnswer{}, werr)
			return
		}
		handed, herr := chain.LightHandedOff(st.anchor.Params, root, v, wit)
		if herr != nil {
			done(lightAnswer{}, herr)
			return
		}
		if handed {
			if st.seen.HandedOffBy == 0 || h < st.seen.HandedOffBy {
				st.seen.HandedOffBy = h
			}
			if serr := st.save(); serr != nil {
				done(lightAnswer{}, fmt.Errorf("node: light verification: persist state: %w", serr))
				return
			}
			mature()
			return
		}
		n.lightNoteHeight(h, done, func() {
			n.lightFingerprints(peer, head, root, issuer, epochs, lightAnswer{height: h, fps: map[uint64]ports.Hash{}}, done)
		})
	})
}

// lightNoteHeight records the highest verified head, then continues.
func (n *Node) lightNoteHeight(h uint64, done func(lightAnswer, error), next func()) {
	st := n.light
	if h > st.seen.MaxHeight {
		st.seen.MaxHeight = h
		if serr := st.save(); serr != nil {
			done(lightAnswer{}, fmt.Errorf("node: light verification: persist state: %w", serr))
			return
		}
	}
	next()
}

// lightWalk establishes the weight set that governs a head at height h: the set frozen at the last
// epoch boundary below h. It resumes from the last boundary this client verified, and walks the
// provider's epoch records forward, one epoch at a time with no gap: the first under the launch
// rule, each later one under the set before it.
func (n *Node) lightWalk(peer ports.NodeID, h uint64, done func(map[ports.NodeID]int64, error)) {
	st := n.light
	eb := st.anchor.Params.EpochBlocks
	if eb == 0 || h == 0 {
		done(nil, fmt.Errorf("%w: the network has no epochs, so no frozen set governs its heads", ErrLightHandedOff))
		return
	}
	need := ((h - 1) / eb) * eb // the last boundary strictly below h
	from, serr := st.walkStart()
	if serr != nil {
		done(nil, serr)
		return
	}
	if st.seen.Set != nil && st.seen.Keys == nil {
		// Light state that verified a set but holds no frozen keys for it: written before keys
		// existed, or by an earlier format. Re-fetch the record at the verified boundary and prove
		// its keys before anything else; until then this client accepts no head (fail closed).
		n.lightRestoreKeys(peer, func(err error) {
			if err != nil {
				done(nil, err)
				return
			}
			n.lightWalk(peer, h, done)
		})
		return
	}
	if st.seen.Set != nil && st.seen.SetHeight == need {
		done(st.seen.Set, nil)
		return
	}
	if st.seen.Set != nil && st.seen.SetHeight > need {
		done(nil, fmt.Errorf("%w: head %d is older than the epoch this client already verified (%d)", ErrLightNoProvider, h, st.seen.SetHeight))
		return
	}
	raw, err := cbor.Marshal(witnessReq{Call: witnessCallEpochRecords, K: int(from)})
	if err != nil {
		done(nil, err)
		return
	}
	n.request(peer, ports.Message{Kind: ports.MsgGetWitness, Data: raw}, func(resp ports.Message, rerr error) {
		if rerr != nil {
			done(nil, rerr)
			return
		}
		r, derr := decodeWitnessResp(resp.Data, ports.Hash{})
		if derr != nil || !r.OK || len(r.Records) == 0 {
			done(nil, fmt.Errorf("%w: %s holds no epoch records from height %d", ErrLightNoProvider, peer, from))
			return
		}
		for _, rec := range r.Records {
			if err := n.lightApplyRecord(rec); err != nil {
				done(nil, err)
				return
			}
			if st.seen.SetHeight >= need {
				break
			}
		}
		if serr := st.save(); serr != nil {
			done(nil, fmt.Errorf("node: light verification: persist state: %w", serr))
			return
		}
		if st.seen.SetHeight < need {
			n.lightWalk(peer, h, done) // the reply was bounded: ask for the rest
			return
		}
		if st.seen.SetHeight != need {
			done(nil, fmt.Errorf("%w: walked to %d, the head at %d needs %d", ErrLightNoProvider, st.seen.SetHeight, h, need))
			return
		}
		done(st.seen.Set, nil)
	})
}

// lightIsHandOffBoundary checks that b is the first block past the hand-off: its parent (the block
// b.Prev names) proves the hand-off latch unset against its own state root.
func lightIsHandOffBoundary(p chain.ConsensusParams, b chain.Block, rec epochRecordWire) error {
	if len(rec.Parent) == 0 {
		return fmt.Errorf("%w: the first record carries no parent, so it cannot prove it is the hand-off boundary", chain.ErrLightSet)
	}
	parent, err := chain.DecodeIngress(rec.Parent)
	if err != nil {
		return fmt.Errorf("%w: %v", chain.ErrLightHead, err)
	}
	ph, err := parent.VerifiedHash()
	if err != nil || ph != b.Prev || parent.StateRoot == nil || parent.Height+1 != b.Height {
		return fmt.Errorf("%w: the record's parent is not the block its boundary extends", chain.ErrLightSet)
	}
	w, err := witnessFromProof(rec.ParentHandOff.Proof)
	if err != nil {
		return err
	}
	handed, err := chain.LightHandedOff(p, *parent.StateRoot, rec.ParentHandOff.Value, w)
	if err != nil {
		return err
	}
	if handed {
		return fmt.Errorf("%w: the network had already handed off before boundary %d, so the anchors could not commit it", chain.ErrLightSet, b.Height)
	}
	return nil
}

// lightApplyRecord verifies one epoch record and, if it is the next boundary, adopts its set.
func (n *Node) lightApplyRecord(raw []byte) error {
	st := n.light
	eb := st.anchor.Params.EpochBlocks
	var rec epochRecordWire
	if err := cbor.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("%w: undecodable epoch record", chain.ErrLightSet)
	}
	b, err := chain.DecodeIngress(rec.Block)
	if err != nil {
		return fmt.Errorf("%w: %v", chain.ErrLightHead, err)
	}
	bh := b.Height
	if bh%eb != 0 {
		return fmt.Errorf("%w: record at height %d is not an epoch boundary", chain.ErrLightSet, bh)
	}
	if st.seen.Set != nil && bh <= st.seen.SetHeight {
		return nil // already verified
	}
	var root ports.Hash
	cp := st.anchor.Checkpoint
	at := st.now()
	switch {
	case st.seen.Set == nil && cp != nil:
		// Started from the checkpoint: the block it names is trusted without a certificate, and
		// its committed state root carries the set.
		if bh != cp.Height {
			return fmt.Errorf("%w: the first record is at %d, the checkpoint at %d", chain.ErrLightSet, bh, cp.Height)
		}
		if bxh, herr := b.VerifiedHash(); herr != nil || bxh != cp.Block || b.StateRoot == nil {
			return fmt.Errorf("%w: the record at %d is not the checkpoint's block %s", ErrLightConflict, bh, cp.Block)
		}
		root, at = *b.StateRoot, cp.At
	case st.seen.Set == nil:
		// The first boundary after the hand-off: the anchors committed it. Bounded like every
		// launch-mode head, and required to BE the hand-off boundary: its parent's state, reached
		// by the boundary's own Prev, must prove the latch unset.
		if err := st.admitHeight(bh); err != nil {
			return err
		}
		if err := lightIsHandOffBoundary(st.anchor.Params, *b, rec); err != nil {
			return err
		}
		// Its certificate names its frozen signers by id against the PARENT's set; the record
		// proves their keys against the parent's root, which lightIsHandOffBoundary has just
		// authenticated through b.Prev.
		ck, cerr := lightCertKeys(rec)
		if cerr != nil {
			return cerr
		}
		cert := chain.LightResolveCert(b.Atts, ck)
		if root, err = chain.VerifyLaunchCommittedHead(st.anchor.ChainID, st.anchor.Params, *b, cert); err != nil {
			return err
		}
	default:
		if bh != st.seen.SetHeight+eb {
			return fmt.Errorf("%w: record at %d does not follow the verified boundary %d", chain.ErrLightSet, bh, st.seen.SetHeight)
		}
		if root, err = chain.VerifyMatureCommittedHead(st.anchor.ChainID, st.seen.Set, st.seen.Keys, *b, b.Atts); err != nil {
			return err
		}
		if cp != nil && bh == cp.Height {
			if bxh, _ := b.VerifiedHash(); bxh != cp.Block {
				return fmt.Errorf("%w: the walk reached %d at block %s, the checkpoint names %s", ErrLightConflict, bh, bxh, cp.Block)
			}
		}
	}
	hw, err := witnessFromProof(rec.HandOff.Proof)
	if err != nil {
		return err
	}
	handed, err := chain.LightHandedOff(st.anchor.Params, root, rec.HandOff.Value, hw)
	if err != nil {
		return err
	}
	if !handed {
		return fmt.Errorf("%w: record at %d is not past the hand-off", chain.ErrLightSet, bh)
	}
	dw, err := witnessFromProof(rec.Digest.Proof)
	if err != nil {
		return err
	}
	weights := make([]chain.ProvenLeaf, len(rec.Weights))
	for i, lw := range rec.Weights {
		w, werr := witnessFromProof(lw.Proof)
		if werr != nil {
			return werr
		}
		weights[i] = chain.ProvenLeaf{Value: lw.Value, W: w}
	}
	set, err := chain.LightEpochSet(root, rec.Members, chain.ProvenLeaf{Value: rec.Digest.Value, W: dw}, weights)
	if err != nil {
		return err
	}
	// The members' frozen keys, proven against the same root: the next epoch's certificates name
	// these signers by id, and resolve against these keys and nothing else.
	keyLeaves, err := provenLeaves(rec.Keys)
	if err != nil {
		return err
	}
	keys, err := chain.LightFrozenKeys(root, rec.Members, keyLeaves)
	if err != nil {
		return err
	}
	if st.seen.HandedOffBy == 0 || bh < st.seen.HandedOffBy {
		st.seen.HandedOffBy = bh
	}
	bxh, _ := b.VerifiedHash()
	st.seen.SetHeight, st.seen.Set, st.seen.SetBlock, st.seen.SetAt = bh, set, bxh, at
	st.seen.Keys = keys
	return nil
}

// provenLeaves decodes a record's leaves for the chain's light checks.
func provenLeaves(ls []leafWire) ([]chain.ProvenLeaf, error) {
	out := make([]chain.ProvenLeaf, len(ls))
	for i, lw := range ls {
		w, err := witnessFromProof(lw.Proof)
		if err != nil {
			return nil, err
		}
		out[i] = chain.ProvenLeaf{Value: lw.Value, W: w}
	}
	return out, nil
}

// lightCertKeys proves the keys a boundary's own certificate names by id against its parent's state
// root (rec.Parent, authenticated by lightIsHandOffBoundary). A signer the record does not prove a
// key for counts for nothing.
func lightCertKeys(rec epochRecordWire) (map[ports.NodeID][]byte, error) {
	if len(rec.CertSigners) == 0 {
		return nil, nil
	}
	parent, err := chain.DecodeIngress(rec.Parent)
	if err != nil || parent.StateRoot == nil {
		return nil, fmt.Errorf("%w: the record's certificate keys have no parent root to prove against", chain.ErrLightKeys)
	}
	leaves, err := provenLeaves(rec.CertKeys)
	if err != nil {
		return nil, err
	}
	return chain.LightFrozenKeys(*parent.StateRoot, rec.CertSigners, leaves)
}

// admitHeight applies the bounds kept outside any head: a launch-mode head is never accepted above a
// height where this client saw the network had handed off, nor past the release's deadline.
func (st *lightState) admitHeight(h uint64) error {
	if st.anchor.Checkpoint != nil {
		return fmt.Errorf("%w: this client starts from a checkpoint past the hand-off", ErrLightHandedOff)
	}
	// Strictly above: the head that first shows the hand-off can be the hand-off boundary itself,
	// which the anchors committed (its pre-state had not handed off). Every block above it is the
	// frozen set's to commit.
	if st.seen.HandedOffBy > 0 && h > st.seen.HandedOffBy {
		return fmt.Errorf("%w (this client saw it at height %d)", ErrLightHandedOff, st.seen.HandedOffBy)
	}
	if d := st.anchor.LaunchTrustUntil; d > 0 && h > d {
		return fmt.Errorf("%w: height %d is past this release's launch-trust deadline %d; update silt", ErrLightHandedOff, h, d)
	}
	if exp := st.anchor.LaunchTrustExpires; exp != 0 {
		if !st.seen.LaunchExpired && st.now() >= exp {
			st.seen.LaunchExpired = true
			if err := st.save(); err != nil {
				return fmt.Errorf("node: light verification: persist state: %w", err)
			}
		}
		if st.seen.LaunchExpired {
			return fmt.Errorf("%w: this release's trust in the launch validators has expired, even on networks that have not handed off; update silt", ErrLightLaunchExpired)
		}
	}
	return nil
}

// now is this client's clock, never earlier than the latest time it has read.
func (st *lightState) now() ports.Time {
	if st.anchor.Now == nil {
		return st.seen.Clock
	}
	t := st.anchor.Now()
	if t < st.seen.Clock {
		return st.seen.Clock
	}
	st.seen.Clock = t
	return t
}

// lightAge renders a duration in whole days for an error.
func lightAge(d ports.Duration) string {
	return fmt.Sprintf("%d days", int64(d/(24*60*60*ports.Second)))
}

// walkStart is the boundary the walk resumes after, or an error when this client holds nothing it
// may still walk from. A usable verified set resumes; otherwise a checkpoint newer than what the
// client holds starts the walk at the checkpoint; otherwise a fresh client starts at the hand-off,
// under launch trust.
func (st *lightState) walkStart() (from uint64, err error) {
	cp, stale := st.anchor.Checkpoint, st.anchor.SetStaleAfter
	age := func(at ports.Time) ports.Duration { return ports.Duration(st.now() - at) }
	fresh := func(at ports.Time) bool { return stale <= 0 || age(at) <= stale }
	if st.seen.Set != nil {
		if fresh(st.seen.SetAt) {
			return st.seen.SetHeight + 1, nil
		}
		if cp == nil || cp.Height <= st.seen.SetHeight {
			return 0, fmt.Errorf("%w: the validator set this client last verified is %s old, too old to trust; update silt or supply a newer checkpoint (a network that has made no new epoch boundary in that time also stops here: newer heads signed by an old set do not renew it, because keys that have left the set can sign those too)", ErrLightStale, lightAge(age(st.seen.SetAt)))
		}
		st.seen.SetHeight, st.seen.Set, st.seen.SetBlock, st.seen.SetAt = 0, nil, ports.Hash{}, 0
	}
	if cp != nil {
		if !fresh(cp.At) {
			return 0, fmt.Errorf("%w: this client's checkpoint is %s old, too old to trust; update silt or supply a newer checkpoint", ErrLightStale, lightAge(age(cp.At)))
		}
		return cp.Height, nil
	}
	return 0, nil
}

func (n *Node) lightFingerprints(peer ports.NodeID, head, root ports.Hash, issuer ports.NodeID, epochs []uint64, acc lightAnswer, done func(lightAnswer, error)) {
	if len(epochs) == 0 {
		done(acc, nil)
		return
	}
	e := epochs[0]
	n.lightLeaf(peer, head, chain.LightIssuerKeyKey(e), func(v []byte, w []byte, err error) {
		if err != nil {
			done(lightAnswer{}, err)
			return
		}
		wit, werr := witnessFromProof(w)
		if werr != nil {
			done(lightAnswer{}, werr)
			return
		}
		fp, ok, ferr := chain.LightIssuerKeyFingerprint(root, issuer, e, v, wit)
		if ferr != nil {
			done(lightAnswer{}, ferr)
			return
		}
		if ok {
			acc.fps[e] = fp
		}
		n.lightFingerprints(peer, head, root, issuer, epochs[1:], acc, done)
	})
}

// lightLeaf asks peer for one leaf and its proof at the named head. The answer is checked by the
// caller against the verified state root; a head that moved is an error the caller retries.
func (n *Node) lightLeaf(peer ports.NodeID, head ports.Hash, key []byte, done func(value, proof []byte, err error)) {
	raw, err := cbor.Marshal(witnessReq{Call: witnessCallLeaf, Head: head, Key: key})
	if err != nil {
		done(nil, nil, err)
		return
	}
	n.request(peer, ports.Message{Kind: ports.MsgGetWitness, Data: raw}, func(resp ports.Message, rerr error) {
		if rerr != nil {
			done(nil, nil, rerr)
			return
		}
		r, derr := decodeWitnessResp(resp.Data, head)
		if derr != nil {
			done(nil, nil, derr)
			return
		}
		if !r.OK {
			done(nil, nil, fmt.Errorf("node: light verification: %s served no witness at head %s", peer, head))
			return
		}
		done(r.Value, r.Proof, nil)
	})
}

// lightRestoreKeys re-fetches the epoch record at the boundary this client verified and proves its
// frozen keys (chain.LightRecheckRecord), for light state that holds a set but no keys.
func (n *Node) lightRestoreKeys(peer ports.NodeID, done func(error)) {
	st := n.light
	raw, err := cbor.Marshal(witnessReq{Call: witnessCallEpochRecords, K: int(st.seen.SetHeight)})
	if err != nil {
		done(err)
		return
	}
	n.request(peer, ports.Message{Kind: ports.MsgGetWitness, Data: raw}, func(resp ports.Message, rerr error) {
		if rerr != nil {
			done(rerr)
			return
		}
		r, derr := decodeWitnessResp(resp.Data, ports.Hash{})
		if derr != nil || !r.OK || len(r.Records) == 0 {
			done(fmt.Errorf("%w: %s holds no epoch record at the verified boundary %d", ErrLightNoProvider, peer, st.seen.SetHeight))
			return
		}
		if err := n.lightRestoreKeysFrom(r.Records[0]); err != nil {
			done(err)
			return
		}
		done(st.save())
	})
}

// lightRestoreKeysFrom proves one re-fetched record's keys against the boundary this client
// verified and keeps them.
func (n *Node) lightRestoreKeysFrom(raw []byte) error {
	st := n.light
	var rec epochRecordWire
	if err := cbor.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("%w: undecodable epoch record", chain.ErrLightRecheck)
	}
	b, err := chain.DecodeIngress(rec.Block)
	if err != nil {
		return fmt.Errorf("%w: %v", chain.ErrLightRecheck, err)
	}
	dw, err := witnessFromProof(rec.Digest.Proof)
	if err != nil {
		return err
	}
	weights, err := provenLeaves(rec.Weights)
	if err != nil {
		return err
	}
	keyLeaves, err := provenLeaves(rec.Keys)
	if err != nil {
		return err
	}
	keys, err := chain.LightRecheckRecord(st.seen.SetBlock, st.seen.Set, *b, rec.Members,
		chain.ProvenLeaf{Value: rec.Digest.Value, W: dw}, weights, keyLeaves)
	if err != nil {
		return err
	}
	st.seen.Keys = keys
	return nil
}
