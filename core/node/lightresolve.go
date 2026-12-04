package node

import (
	"errors"
	"fmt"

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
	// ErrLightConflict: two providers served valid, conflicting bindings.
	ErrLightConflict = errors.New("node: light verification: two committed heads disagree on the issuer's key (anchor double-signing)")
	// ErrLightNoProvider: no provider served a verifiable head.
	ErrLightNoProvider = errors.New("node: light verification: no provider served a head this client could verify")
)

// LightAnchor is what a chainless node trusts: the network's identity and the rules its genesis
// commits (authenticate them with chain.LightGenesisParams), and nothing a peer says.
type LightAnchor struct {
	ChainID ports.Hash
	Params  chain.ConsensusParams
	// LaunchTrustUntil, when non-zero, is the highest height this client accepts a launch-mode head
	// at (a release's deadline for its default network).
	LaunchTrustUntil uint64
	// Seen is what this client verified on earlier runs (the caller loads it), and Persist saves
	// it whenever it tightens (nil keeps it in memory). Losing it re-opens the long-range window
	// the hand-off bound closes, so a caller that cannot persist must say so.
	Seen    LightSeen
	Persist func(LightSeen) error
	// Providers are asked first; the issuer is asked last.
	Providers []ports.NodeID
}

// LightSeen is the monotonic state: it only ever tightens.
type LightSeen struct {
	MaxHeight   uint64 `cbor:"1,keyasint"`
	HandedOffBy uint64 `cbor:"2,keyasint"` // a committed head at this height had handed off (0 = none seen)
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
	st := n.light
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
		if err := st.admitHeight(h); err != nil {
			done(lightAnswer{}, err)
			return
		}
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
			root, verr := chain.VerifyLaunchCommittedHead(st.anchor.ChainID, st.anchor.Params, x, x.Atts)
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
					_ = st.save()
					done(lightAnswer{}, fmt.Errorf("%w (seen at height %d)", ErrLightHandedOff, h))
					return
				}
				if h > st.seen.MaxHeight {
					st.seen.MaxHeight = h
					if serr := st.save(); serr != nil {
						done(lightAnswer{}, fmt.Errorf("node: light verification: persist state: %w", serr))
						return
					}
				}
				n.lightFingerprints(peer, head, root, issuer, epochs, lightAnswer{height: h, fps: map[uint64]ports.Hash{}}, done)
			})
		})
	})
}

// admitHeight applies the bounds kept outside any head: a launch-mode head is never accepted at or
// above a height where this client saw the network had handed off, nor past the release's deadline.
func (st *lightState) admitHeight(h uint64) error {
	if st.seen.HandedOffBy > 0 && h >= st.seen.HandedOffBy {
		return fmt.Errorf("%w (this client saw it at height %d)", ErrLightHandedOff, st.seen.HandedOffBy)
	}
	if d := st.anchor.LaunchTrustUntil; d > 0 && h > d {
		return fmt.Errorf("%w: height %d is past this release's launch-trust deadline %d; update silt", ErrLightHandedOff, h, d)
	}
	return nil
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
