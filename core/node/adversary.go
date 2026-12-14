package node

// ADVERSARY / TEST-HARNESS ONLY. This file holds DELIBERATELY BYZANTINE consensus
// behaviour a correct node NEVER performs — the double-sign that honest nodes refuse
// (handleChain / chainrole.go). It exists so the accountability property "a proven
// double-sign costs standing" (D2) can be exercised over the REAL WIRE, not only
// in the in-process sim, and so an external adversary can drive the same attack against
// a deployment to check the defence holds. It is reached only through the daemon's
// loudly-announced `-equivocate` flag; no honest path calls it.

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// advEntry is a synthetic registry entry an equivocating proposer puts in its
// conflicting blocks — distinct labels make the two same-height blocks genuinely
// different (so their hashes differ and the equivocation is provable).
func advEntry(label string) ports.Entry {
	return ports.Entry{
		Root:           ports.HashBytes([]byte("silt/adversary/" + label)),
		ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte("silt/adversary/" + label + "/m"))},
	}
}

// proposeAndCommitTo drives a single PRE-SIGNED block into ONE target's replica: it
// sends the proposal, takes the target's attestation, staples it on, and commits the
// block to that target — WITHOUT appending to this node's own chain. That is the
// primitive an equivocator needs and an honest proposer lacks: it lets one node place
// a conflicting fork onto a specific peer. Adding attestations does not change a
// block's hash (attesters sign the header hash), so a block signed once here keeps a
// stable identity across the propose→commit pair.
//
// done reports whether the target actually COMMITTED the block (committed=true only on
// a fresh MsgCommitAck OK). Two gates can delay a placement, and the caller must retry
// through BOTH — which is why committed, not merely "the round-trip finished", is the
// latch signal: (1) the PROPOSAL — a target that has not yet earned this node's
// standing refuses to attest; (2) the COMMIT — even after it attests, a target whose
// OWN attestation is not yet qualified from its local view cannot Append the block, so
// it acks not-OK. Under WAN delay these two warm-ups land at different times, so a leg
// routinely attests-but-doesn't-commit on one attempt and commits on a later one.
// Latching a leg "done" on the round-trip alone (the old best-effort commit) then
// stranded a fork whose next block could never extend an uncommitted parent — the
// second wedge. A transport error is fatal; a not-OK commit ack is a RETRY, not a
// success.
func (n *Node) proposeAndCommitTo(b *chain.Block, target ports.NodeID, done func(committed bool, err error)) {
	// Two-phase: the target speaks prepare→precommit now, so the drive-in
	// runs both phases at round 0 — prepare, staple the target's prepare
	// into a prepare-QC, collect its precommit, then commit. (The adversary
	// keeps no sign-marks and no locks — bypassing the honesty machinery is
	// the point of this primitive.) What it CANNOT bypass: the target's
	// ValidateCommit requires the AUTHOR's round-scoped prepare in the
	// certificate (chain.requireProposerPrepare), so the equivocator must
	// sign its own (h, r, prepare) over each fork — leaving exactly the
	// same-slot different-hash signature pair the era-2 slash rule catches.
	// That forced self-incrimination is the accountability working as
	// designed.
	raw := chain.Encode(b)
	envRaw, merr := cbor.Marshal(proposeEnv{Raw: raw, Round: 0})
	if merr != nil {
		done(false, merr)
		return
	}
	n.request(target, ports.Message{Kind: ports.MsgProposeBlock, Data: envRaw}, func(resp ports.Message, err error) {
		if err != nil {
			done(false, err)
			return
		}
		if !resp.OK {
			// NAME THE BLOCK, NEVER GUESS THE CAUSE. The reply is a bare OK=false, so
			// this side cannot know why. An earlier version of this line guessed "not
			// yet standing?" and a mint-era defect — every adversary block stamped at a
			// version the era rule forbids — wore that guess as its symptom for a whole
			// suite budget, because the guess was plausible and wrong. The target knows
			// the real reason and logs it at debug ("gather/prepare: REJECTED"), so say
			// what was offered and send the reader there.
			done(false, fmt.Errorf("target %s refused the proposal (height %d, v%d); the target logs the reason at -debug",
				target, b.Height, b.Version))
			return
		}
		prep, aerr := attDecode(resp.Data)
		if aerr != nil {
			done(false, fmt.Errorf("decode prepare: %w", aerr))
			return
		}
		qc := []chain.Attestation{chain.AttestAt(b, n.signer, 0, chain.PhasePrepare, n.chainID()), prep}
		qcRaw, qerr := cbor.Marshal(prepareQCEnv{Raw: raw, Round: 0, QC: qc})
		if qerr != nil {
			done(false, qerr)
			return
		}
		n.request(target, ports.Message{Kind: ports.MsgPrepareQC, Data: qcRaw}, func(resp2 ports.Message, err2 error) {
			if err2 != nil {
				done(false, err2)
				return
			}
			if !resp2.OK {
				done(false, fmt.Errorf("target %s refused to precommit at height %d", target, b.Height))
				return
			}
			pc, perr := attDecode(resp2.Data)
			if perr != nil {
				done(false, fmt.Errorf("decode precommit: %w", perr))
				return
			}
			b.CommitRound = 0
			b.PrepareQC = qc
			b.Atts = []chain.Attestation{chain.AttestAt(b, n.signer, 0, chain.PhasePrecommit, n.chainID()), pc}
			n.chain.CanonicalCertificate(b)
			n.request(target, ports.Message{Kind: ports.MsgCommitBlock, Data: chain.Encode(b)}, func(ack ports.Message, err3 error) {
				if err3 != nil {
					done(false, err3)
					return
				}
				done(ack.OK, nil) // OK=false ⇒ target attested but hasn't committed yet ⇒ caller retries
			})
		})
	})
}

// ProposeBadBlock sends ONE crafted proposal to an honest target and reports whether
// the target REFUSED it — how proves over the wire that honest validators reject a
// proposal that fails ValidateProposal before attesting. The block is built at the
// target's head with a valid entry, and a refusal counts only while the target's head is
// still that parent, so the ONLY thing wrong is the fault under test:
//
// - forge=true (forged-block→reject): the proposer signature is corrupted AFTER
// signing, so ValidateProposal's hybrid signature check fails — refused for a bad signature,
// regardless of this node's standing.
// - forge=false (low-bond→reject): the block is correctly signed and well-formed, so
// The only reason to refuse is that this node is not a qualified (sufficiently
// bonded) proposer — refused with ErrLowReputation.
//
// A correct node never proposes a forged block, and an honest under-bonded node's own
// pre-check stops it from proposing at all; this bypasses both so honest PEERS are the
// ones proving the defence. ADVERSARY / TEST-HARNESS ONLY — see the file header.
func (n *Node) ProposeBadBlock(target ports.NodeID, forge bool, done func(refused bool, err error)) {
	if n.chain == nil || n.signer == nil {
		done(false, ErrNoChain)
		return
	}
	n.atTargetHead(target, func(herr error) {
		if herr != nil {
			done(false, herr)
			return
		}
		prev, height := n.chain.Head()
		b, berr := n.mintAdversaryBlock(height, prev, "badproposal", true)
		if berr != nil {
			done(false, berr)
			return
		}
		if forge && len(b.ProposerSig) > 0 {
			b.ProposerSig[0] ^= 0xFF // corrupt the signature so ValidateProposal's verify fails
		}
		n.request(target, ports.Message{Kind: ports.MsgProposeBlock, Data: chain.Encode(b)}, func(resp ports.Message, err error) {
			if err != nil {
				done(false, err)
				return
			}
			if resp.OK {
				done(false, nil) // attested: the defence did NOT hold
				return
			}
			// A REFUSAL COUNTS ONLY AT THE HEAD THE BLOCK WAS BUILT ON. The target can
			// commit a block between the head check above and its judgement of this
			// proposal, and then it refuses the proposal for its parent. The reply is a bare
			// OK=false either way, so ask again: if the target's head is no longer prev, this
			// refusal says nothing about the fault under test, and the caller retries.
			n.atTargetHead(target, func(herr error) {
				if herr != nil {
					done(false, herr)
					return
				}
				if now, _ := n.chain.Head(); now != prev {
					done(false, ErrNotAtTargetHead)
					return
				}
				done(true, nil)
			})
		})
	})
}

// ErrNotAtTargetHead is returned by the proposal drills while this node's head differs from the
// target's. The caller retries; this node's chain sync closes the gap meanwhile.
var ErrNotAtTargetHead = errors.New("node: adversary drill: this node's head is not the target's yet")

// atTargetHead calls then(nil) once this node's head is the target's, so a drill's block is built
// at the target's head. A block built anywhere else is refused for its parent, which would let a
// drill pass on a refusal that has nothing to do with the fault under test.
func (n *Node) atTargetHead(target ports.NodeID, then func(error)) {
	n.request(target, ports.Message{Kind: ports.MsgGetChainHead}, func(resp ports.Message, err error) {
		if err != nil {
			then(err)
			return
		}
		var theirs ports.Hash
		if resp.Kind != ports.MsgChainHeadReply || !resp.OK || len(resp.Data) != len(theirs) {
			then(ErrNotAtTargetHead)
			return
		}
		copy(theirs[:], resp.Data)
		if ours, _ := n.chain.Head(); ours != theirs {
			then(ErrNotAtTargetHead)
			return
		}
		then(nil)
	})
}

// ProposeGoodBlock is the POSITIVE CONTROL for the ProposeBadBlock rejections: a
// WELL-FORMED, correctly-signed block from THIS (properly-bonded) proposer, sent to
// target. An honest, working target ATTESTS it (OK:true). Without this control, a
// target that refuses EVERY proposal (chain role wedged, head mismatch, etc.) is
// indistinguishable from one correctly rejecting a forged/under-bonded block — so
// the forged-block / low-bond reject tests could pass on a broken target. Callers
// gate those reject checks on this good proposal being ACCEPTED first, so a
// rejection is attributed to the real defence, not a dead node.
func (n *Node) ProposeGoodBlock(target ports.NodeID, done func(accepted bool, err error)) {
	if n.chain == nil || n.signer == nil {
		done(false, ErrNoChain)
		return
	}
	n.atTargetHead(target, func(herr error) {
		if herr != nil {
			done(false, herr)
			return
		}
		prev, height := n.chain.Head()
		b, berr := n.mintAdversaryBlock(height, prev, "goodproposal", true)
		if berr != nil {
			done(false, berr)
			return
		}
		n.request(target, ports.Message{Kind: ports.MsgProposeBlock, Data: chain.Encode(b)}, func(resp ports.Message, err error) {
			if err != nil {
				done(false, err)
				return
			}
			done(resp.OK, nil) // OK:true = attested = the target accepts a well-formed, bonded proposal
		})
	})
}

// mintAdversaryBlock builds a signed adversary block AT THE CHAIN'S OWN ERA.
//
// An honest proposer never picks a block version: it asks the chain, because MintVersion
// is a pure function of committed history and every honest proposer at one head therefore
// mints the identical version (I5). An adversary that hardcodes a version is not modelling
// a Byzantine validator — it is modelling a node running the wrong binary, and the era
// rule refuses it before any consensus property is reached. Since era-4 activates at
// height 1 (and the daemon refuses to start with any other activation height), a
// hardcoded pre-v5 block is refused at the FIRST height an adversary can ever propose:
// the drill never places anything, the refusal drills pass for a reason that has nothing
// to do with the property under test, and the equivocation drill cannot place its forks
// at all.
//
// WHY THIS WENT WRONG HERE AND NOWHERE ELSE. The honest mint-flip lives in
// proposeBlockAt, which every honest proposal routes through. These primitives send
// MsgProposeBlock directly, because bypassing the honesty machinery is the whole point of
// them — and in doing so they bypassed the mint-flip too. Block format is not honesty
// machinery: an adversary must be WELL-FORMED and dishonest, or the honest peer refuses it
// for the wrong reason and the drill proves nothing. So the era half of proposeBlockAt is
// reproduced here deliberately, and only the honesty half stays bypassed.
//
// The roots are populated exactly as the honest propose path populates them, and for the
// same reason: a v5 block commits its post-apply roots and its two-level digests, so a
// block that carries the right VERSION and the wrong ROOTS is refused just as absolutely,
// only with a less legible error. Signing is LAST — every field the preimage folds must
// already be in place. A caller that wants a FORGERY corrupts the signature after this
// returns, so the forgery is the only thing wrong with the block.
func (n *Node) mintAdversaryBlock(height uint64, prev ports.Hash, tag string, beacon bool) (*chain.Block, error) {
	b := &chain.Block{
		Version: n.chain.MintVersion(height),
		Height:  height,
		Prev:    prev,
		Entries: []ports.Entry{advEntry(tag)},
	}
	// The proposal drills carry the beacon fields an honest proposal carries (proposeBlockAt folds
	// them before the roots). Without them a drill block above the beacon's activation is refused
	// for its timestamp, and a drill would pass, or its positive control fail, for a reason the
	// drill is not about. The double-sign drill builds blocks off the live head (Z sits above a
	// fork block it never committed), so it keeps its blocks as they were.
	if beacon {
		n.foldBeacon(b)
		// The roots are computed over the block as applied, and the beacon fields apply under the
		// proposer (its onion) and the carried certificate seats its signers, so both are set
		// before the roots exactly as proposeBlockAt sets them.
		b.Proposer = append([]byte(nil), n.signer.Public()...)
		if b.Version >= chain.BlockVersionWitnessable {
			b.LastCommit = n.chain.HeadCarrier()
		}
	}
	switch {
	case b.Version >= chain.BlockVersionWitnessable:
		if err := n.chain.PopulateEra4Roots(b); err != nil {
			return nil, fmt.Errorf("populate era-4 roots at height %d: %w", height, err)
		}
	case b.Version >= chain.BlockVersionStateRoot:
		if err := n.chain.PopulateEra3Roots(b); err != nil {
			return nil, fmt.Errorf("populate era-3 roots at height %d: %w", height, err)
		}
	}
	chain.Sign(b, n.signer)
	return b, nil
}

// equivPlan is the RESUMABLE state for the double-sign drill. The three
// conflicting blocks are built ONCE against a pinned fork base and each leg's
// placement is latched, so a retry after a partial placement resumes only the
// un-placed legs. Height is the pinned double-sign height (for the log line).
type equivPlan struct {
	x, y, z             *chain.Block
	height              uint64
	xDone, yDone, zDone bool
}

// Equivocate makes this node DOUBLE-SIGN at a pinned height — the Byzantine act
// honest nodes refuse. It builds two DIFFERENT blocks at that height, both signed by
// this node as proposer, and places them on two different honest peers:
//
// - the heavier fork Y@height then its extension Z@height+1 land on honestYZ, so
// honestYZ = [g, Y, Z] with weight 2;
// - the conflicting block X@height lands on honestX (honestX = [g, X], weight 1).
//
// When honestX later syncs the heavier fork from honestYZ it reconciles across the two
// histories, and chain.FindEquivocations catches this node signing X and Y at the same
// height — a self-verifying equivocation proof — and slashes it (chainrole.go). The
// weight ordering is deterministic (fork-choice is summed qualified-attester weight),
// so the detection is not a race. Requires this node to already hold consensus standing
// with both peers (so its proposals are accepted); callers retry until that is true.
//
// RESUMABLE PLACEMENT. Three wedges under WAN-ish delay,
// each closed here:
//
// 1. ErrDupRoot re-placement. The two peers earn this node's standing at INDEPENDENT
// moments, so a first attempt routinely lands one leg and has the next refused. The
// old driver rebuilt the blocks at the LIVE head every retry; once a leg committed
// and this node synced it back (its head advanced), later attempts re-proposed the
// same deterministic root at a new height — refused forever (ErrDupRoot). Fix: PIN
// the fork base + blocks on the first call and LATCH each placed leg, so a committed
// root is never re-proposed. (The tip-targeting win is preserved: the base is
// the live tip AT PIN TIME, so the drill still double-signs live on an advanced
// chain — it just no longer chases the tip across retries.)
//
// 2. Attested-but-not-committed. A target attests on the PROPOSER's standing but commits
// On its OWN attestation's qualification, which warms up later — so a leg can attest
// and ack the commit not-OK. Latching on the round-trip alone stranded the next block
// chasing an uncommitted parent. Fix: latch a leg only on a CONFIRMED commit
// (proposeAndCommitTo's committed=true) and retry an attested-but-uncommitted one.
//
// 3. Detection disqualifies the proposer mid-drill. The moment an honest node holds BOTH
// forks it slashes this node — which removes it from that node's qualified proposer
// set, so any REMAINING placement on that node is refused "not yet standing" forever
// (the property firing wedges the drill). Fix: place the COMPLETE heavier fork [Y,Z]
// on honestYZ FIRST, then X on honestX LAST. No honest node can see both forks until
// the final X placement, so detection cannot disqualify this node before every leg is
// down; the slash then propagates asynchronously (honestX reconciles the heavier fork
// and slashes), which is the property under test.
func (n *Node) Equivocate(honestX, honestYZ ports.NodeID, done func(error)) {
	if n.chain == nil || n.signer == nil {
		done(ErrNoChain)
		return
	}
	// Pin the fork base + build the three blocks ONCE; reuse across retries.
	if n.equivPlan == nil {
		prev, height := n.chain.Head()
		if height == 0 {
			done(fmt.Errorf("equivocate: no genesis"))
			return
		}
		// X and Y are the double-sign: two DIFFERENT blocks at ONE height, both
		// extending the pinned base, so both are minted against the state this chain
		// holds now. Z is NOT built here — it extends Y, and Y's post-apply state does
		// not exist until Y is placed (see the zDone leg).
		x, xerr := n.mintAdversaryBlock(height, prev, "X", false)
		if xerr != nil {
			done(xerr)
			return
		}
		y, yerr := n.mintAdversaryBlock(height, prev, "Y", false)
		if yerr != nil {
			done(yerr)
			return
		}
		n.equivPlan = &equivPlan{x: x, y: y, height: height}
	}
	p := n.equivPlan

	// Place the heavier fork Y → Z on honestYZ FIRST, then X on honestX LAST (wedge #3).
	// A leg latches ONLY on a CONFIRMED commit (wedge #2); a latched leg is never
	// re-proposed, so a committed root is never re-placed (wedge #1). Retries drive only
	// the un-placed legs against the SAME pinned base.
	if !p.yDone {
		n.proposeAndCommitTo(p.y, honestYZ, func(committed bool, err error) {
			if err != nil {
				done(fmt.Errorf("place Y on %s: %w", honestYZ, err))
				return
			}
			if !committed {
				done(fmt.Errorf("place Y on %s: attested but not yet committed (target warming up)", honestYZ))
				return
			}
			p.yDone = true
			n.Equivocate(honestX, honestYZ, done) // resume: Z next
		})
		return
	}
	if !p.zDone {
		// Z EXTENDS Y, so it must commit the roots of the state that has Y IN IT — a
		// state this chain does not hold until it adopts Y itself. Placing Y returned it
		// fully certified (proposeAndCommitTo stamps the prepare-QC and the commit
		// attestations onto the very block it placed), so adopting it here is an ordinary
		// Append, and it is what a real equivocator does: it commits one of its own forks
		// and builds on it. X is already built and signed against the pinned base, so
		// moving this node's head does not disturb the leg still to be placed.
		if p.z == nil {
			if err := n.chain.Append(*p.y); err != nil {
				done(fmt.Errorf("adopt Y to build Z on: %w", err))
				return
			}
			prev, height := n.chain.Head()
			z, zerr := n.mintAdversaryBlock(height, prev, "Z", false)
			if zerr != nil {
				done(zerr)
				return
			}
			p.z = z
		}
		n.proposeAndCommitTo(p.z, honestYZ, func(committed bool, err error) {
			if err != nil {
				done(fmt.Errorf("extend Z on %s: %w", honestYZ, err))
				return
			}
			if !committed {
				done(fmt.Errorf("extend Z on %s: attested but not yet committed (target warming up)", honestYZ))
				return
			}
			p.zDone = true
			n.Equivocate(honestX, honestYZ, done) // resume: X last
		})
		return
	}
	if !p.xDone {
		n.proposeAndCommitTo(p.x, honestX, func(committed bool, err error) {
			if err != nil {
				done(fmt.Errorf("place X on %s: %w", honestX, err))
				return
			}
			if !committed {
				done(fmt.Errorf("place X on %s: attested but not yet committed (target warming up)", honestX))
				return
			}
			p.xDone = true
			done(nil)
		})
		return
	}
	done(nil)
}

// EquivocateHeight is the pinned double-sign height once a drill has started (0
// before). Lets the driver narrate the true height instead of a hardcoded "1".
func (n *Node) EquivocateHeight() uint64 {
	if n.equivPlan == nil {
		return 0
	}
	return n.equivPlan.height
}

// PlaceConflictingSigned is the OBJECTIVE-mode (3-of-4) equivocation primitive.
// Under a BFT commit floor a fork can NEVER be committed onto a target (a
// 2-attestation single-target commit is quorum-short, and a minority committing
// a conflicting fork is an I1 violation), so the legacy commit-based Equivocate
// cannot place a double-sign here. The faithful route is slash-on-DETECTION: the
// crime is SIGNING two conflicting blocks at one height, not committing two
// forks.
//
// This node must already be a consensus-set signer whose PREPARE for the honest
// block at its head is on-chain — i.e. it just proposed (or attested) the
// committed head block W@H, so W.PrepareQC carries this node's round-scoped
// self-prepare (requireProposerPrepare guarantees it for the proposer). We then:
//
// 1. build a CONFLICTING block L at the same height H (a different entry → a
// different hash;
// 2. sign a PREPARE over L at the SAME (H, CommitRound, prepare) slot this node
// used for W — the un-bypassable self-incrimination the era-2 slash rule
// catches (VerifyEquivocation: a shared (round, phase) consensus signature on
// two different blocks at one height);
// 3. SERVE the losing fork [g … W.parent, L] on GetChain (equivServedFork), so
// any honest peer that syncs this node fetches L, scans it against its own
// held W, and slashes this node on detection — pre-Reconcile, never adopting
// the invalid (quorum-short) fork.
//
// The Byzantine BROADCAST (serving a different signed block than the one it
// committed) IS the equivocating act; honest FindEquivocations does the detection
// and slash unaided. ADVERSARY / TEST-HARNESS ONLY. Returns the double-sign height
// and an error if this node has no committed head to fork.
func (n *Node) PlaceConflictingSigned() (uint64, error) {
	if n.chain == nil || n.signer == nil {
		return 0, ErrNoChain
	}
	blocks := n.chain.Blocks(0)
	if len(blocks) < 2 {
		return 0, fmt.Errorf("place-conflicting-signed: no committed block above genesis to fork")
	}
	selfPub := n.signer.Public()

	// Find the most recent committed block whose PrepareQC carries THIS node's
	// prepare (as proposer or attester) — the signature the detection matches
	// against. A node that has proposed or attested any committed block qualifies,
	// so the daemon can drive this without pinning the node to a specific height.
	for i := len(blocks) - 1; i >= 1; i-- {
		w := blocks[i]
		var slot *chain.Attestation
		// THE PREPARE IS IN W'S OWN ERA FORM (T-ERA-DISPATCH). Era 4 renames the two steps on
		// the wire (PhasePrepare -> PhasePrepareV5) and Era4ActivationHeight defaults to 1, so
		// every committed block above the genesis of a fresh network carries the v5 form.
		// Matching the canonical constant here found nothing, this function returned "not a
		// gathered signer" forever, and the harness never double-signed at all.
		wantPrep := chain.AttPhase(w.Version, chain.PhasePrepare)
		for j := range w.PrepareQC {
			att := w.PrepareQC[j]
			if att.Phase == wantPrep && bytes.Equal(att.PubKey, selfPub) {
				slot = &w.PrepareQC[j]
				break
			}
		}
		if slot == nil {
			continue
		}
		// The conflicting fork block L@H — different entry, same height/base as W,
		// so the hashes differ and the double-sign is provable — signed at the SAME
		// (H, round, prepare) slot this node used for W.
		// L IS MINTED IN W'S ERA, not a fixed one: the forged fork must be the block this
		// validator could plausibly have signed at that height, and AttestAt keys the signature
		// FORM on l.Version, so the two signatures land at the same canonical (round, step) slot
		// that CheckEquivocation matches on.
		l := &chain.Block{Version: w.Version, Height: w.Height, Prev: w.Prev, Entries: []ports.Entry{advEntry("conflict")}}
		l.PrepareQC = []chain.Attestation{chain.AttestAt(l, n.signer, slot.Round, chain.PhasePrepare, n.chainID())}
		if l.Hash() == w.Hash() {
			return 0, fmt.Errorf("place-conflicting-signed: L did not diverge from W at h%d", w.Height)
		}
		fork := append([]chain.Block{}, blocks[:i]...)
		n.equivServedFork = append(fork, *l)
		return w.Height, nil
	}
	return 0, fmt.Errorf("place-conflicting-signed: this node has no prepare in any committed block yet (not a gathered signer) — attest or propose first")
}
