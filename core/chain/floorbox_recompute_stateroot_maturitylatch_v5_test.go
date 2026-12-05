package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// Tests for the CLASS-M everMature maturity latch state-root recompute
// (floorbox_recompute_stateroot_maturitylatch_v5.go) — the BOUNDARY-INDEPENDENT single owner of the
// tagEverMature leaf write.
//
// THE GAP THIS CLOSES:
//
// apply latches everMature false→true on ANY block where !everMature && Mature
// (chain.go), BEFORE the boundary gate. reproduced it ONLY inside class P
// (boundary-gated), so the GENERIC OFF-boundary maturity crossing (h % EpochBlocks != 0) had no
// reproducer → the recompute folded no tagEverMature op → root mismatch → STALL. These tests seat a
// network YOUNG at genesis and mature it at an OFF-boundary height, driving the REAL entry
// (recomputeStateRootEntriesRevocations). The existing …AgreesWithApply fixtures are all
// mature-from-genesis, so this path was unexercised until now.

// offBoundaryMaturityFixture builds a v5 chain YOUNG at genesis that matures at an OFF-boundary
// height. EpochBlocks is large (no boundary fires at the test heights), MatureValidators=2. The
// network stays young until three distinct validators are seated into validatorsSeen; the seating
// block is an ORDINARY (non-boundary) block, so the everMature latch flips off-boundary.
type offBoundaryMaturityFixture struct {
	c        *Chain
	prevRoot ports.Hash
	prover   *statehash.Prover
	proposer *hybridsig.PrivateKey
	att1     *hybridsig.PrivateKey
	att2     *hybridsig.PrivateKey
	att3     *hybridsig.PrivateKey
}

func buildOffBoundaryMaturityFixture(t *testing.T) offBoundaryMaturityFixture {
	t.Helper()
	// EpochBlocks=1024 ⇒ no boundary at the test heights (h=1,2). MatureValidators=2: the Nakamoto
	// coefficient over THREE equal unset-domain bonds is 2 (one bond = total/3, not >), so the bar first
	// clears only once THREE distinct validators are seated — which happens at an ordinary block.
	cfg := Config{Quorum: 1, MinBond: era4MinBond, MinBondBytes: era4MinBond, ByzantineQuorum: true,
		EpochBlocks: 1024, MatureValidators: 2, BondTTLBlocks: 64}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)

	prop := key(57001)
	att1 := key(57002)
	att2 := key(57003)
	att3 := key(57004)
	// Genesis: bond proposer + three attesters (equal weight, distinct unset-domain groups). NO atts, so
	// validatorsSeen is EMPTY ⇒ coefficient 0 ⇒ the network is YOUNG (everMature=false).
	g := &Block{Version: BlockVersionWitnessable, Height: 0}
	g.BondRegs = append(g.BondRegs,
		bondRegFull(prop, ports.HashBytes(pubOf(prop)), 8<<20, ports.Hash{}, 5, 1),
		bondRegFull(att1, ports.HashBytes(pubOf(att1)), 8<<20, ports.Hash{}, 5, 2),
		bondRegFull(att2, ports.HashBytes(pubOf(att2)), 8<<20, ports.Hash{}, 5, 3),
		bondRegFull(att3, ports.HashBytes(pubOf(att3)), 8<<20, ports.Hash{}, 5, 4),
	)
	Sign(g, prop)
	c.apply(*g)
	if c.everMature {
		t.Fatalf("fixture: network must be YOUNG at genesis (everMature=false), got true")
	}

	// h=1: a plain E/R block, NO seating atts — validatorsSeen stays empty, network stays young. This
	// advances the head to h=2, an ordinary (OFF-boundary) height (2 % 1024 != 0).
	prev, _ := c.Head()
	b1 := Block{Version: BlockVersionWitnessable, Height: 1, Prev: prev, Entries: []ports.Entry{entry(71)}}
	Sign(&b1, prop)
	c.apply(b1)
	if c.everMature {
		t.Fatalf("fixture: network must still be young at h=1, got everMature=true")
	}
	_, h := c.Head()
	if h != 2 {
		t.Fatalf("fixture: expected head h=2, got %d", h)
	}
	if h%cfg.EpochBlocks == 0 {
		t.Fatalf("fixture: h=%d must be OFF-boundary for this fixture", h)
	}

	leaves := c.stateRootLeavesV5()
	prover, err := statehash.NewProver(leaves)
	if err != nil {
		t.Fatalf("NewProver: %v", err)
	}
	prevRoot := prover.Root()
	sr, err := c.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatalf("StateRootForVersion: %v", err)
	}
	if sr != prevRoot {
		t.Fatalf("fixture pre-root mismatch")
	}
	return offBoundaryMaturityFixture{c: c, prevRoot: prevRoot, prover: prover, proposer: prop, att1: att1, att2: att2, att3: att3}
}

// crossingBlock builds the OFF-boundary h=2 block carrying non-proposer atts from att1+att2+att3 (the
// seating that crosses the maturity bar) plus an E/R entry. apply seats them, then the class-M latch
// flips everMature false→true — all at an ordinary height, NO rotation.
func (f offBoundaryMaturityFixture) crossingBlock() Block {
	prev, h := f.c.Head()
	b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(88)}}
	b.LastCommit = append(b.LastCommit, carrierEntry(f.c, f.att1), carrierEntry(f.c, f.att2), carrierEntry(f.c, f.att3))
	Sign(&b, f.proposer)
	return b
}

func (f offBoundaryMaturityFixture) preValue(key []byte) []byte {
	for _, lf := range f.c.stateRootLeavesV5() {
		if string(lf.Key) == string(key) {
			return lf.Value
		}
	}
	return nil
}

func (f offBoundaryMaturityFixture) prove(t *testing.T, key []byte) statehash.Witness {
	t.Helper()
	wit, err := f.prover.Prove(key)
	if err != nil {
		t.Fatalf("Prove(%x): %v", key, err)
	}
	return wit
}

func (f offBoundaryMaturityFixture) sortedSeenIDs() []ports.NodeID {
	out := make([]ports.NodeID, 0, len(f.c.validatorsSeen))
	for id := range f.c.validatorsSeen {
		out = append(out, id)
	}
	return sortIDs(out)
}

func (f offBoundaryMaturityFixture) applied(b Block) *Chain {
	clone := f.c.cloneForDryRun()
	clone.apply(b)
	return clone
}

func (f offBoundaryMaturityFixture) committedRoot(t *testing.T, b Block) ports.Hash {
	t.Helper()
	sr, err := f.applied(b).StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatalf("clone StateRootForVersion: %v", err)
	}
	return sr
}

// seenWitnessPost builds the SeenSetWitness the box feeds recomputeMatureNow for the crossing decision,
// witnessed against the POST-apply committed root (the latch reads the post-block seen/bonded set).
func (f offBoundaryMaturityFixture) seenWitnessPost(t *testing.T, applied *Chain) SeenSetWitness {
	t.Helper()
	postProver, err := statehash.NewProver(applied.stateRootLeavesV5())
	if err != nil {
		t.Fatalf("NewProver(post): %v", err)
	}
	rootVal := nodeSetMTHFromBool(applied.validatorsSeen)
	rootProof, err := postProver.Prove(statehash.Key(tagValidatorsSeenRoot, nil))
	if err != nil {
		t.Fatalf("Prove(validatorsSeenRoot post): %v", err)
	}
	ids := make([]ports.NodeID, 0, len(applied.validatorsSeen))
	members := make(map[ports.NodeID]MemberStateWitness, len(applied.validatorsSeen))
	for id := range applied.validatorsSeen {
		ids = append(ids, id)
		mw := MemberStateWitness{}
		sp, err := postProver.Prove(statehash.Key(tagSlashed, id[:]))
		if err != nil {
			t.Fatalf("Prove(slashed): %v", err)
		}
		mw.Slashed = applied.slashed[id]
		mw.SlashedProof = sp
		bp, err := postProver.Prove(statehash.Key(tagBonded, id[:]))
		if err != nil {
			t.Fatalf("Prove(bonded): %v", err)
		}
		mw.Bonded = applied.bonded[id]
		mw.BondedProof = bp
		dp, err := postProver.Prove(statehash.Key(tagBondDomain, id[:]))
		if err != nil {
			t.Fatalf("Prove(bondDomain): %v", err)
		}
		d, present := applied.bondDomain[id]
		mw.Domain = d
		mw.DomainPresent = present
		mw.DomainProof = dp
		members[id] = mw
	}
	return SeenSetWitness{IDs: ids, SeenRootWitness: rootProof, SeenRootValue: rootVal, Members: members}
}

// witnessForCrossing builds the full compound (E/R + A + M) witness for the OFF-boundary crossing
// block: the E/R changed leaves, the class-A validatorsSeen ADDs + digest, and the class-M maturity
// witness (the pre-latch everMature scalar proof + the POST-apply SeenSet). NO class-P witness — the
// block is not a boundary.
func (f offBoundaryMaturityFixture) witnessForCrossing(t *testing.T, b Block) StateRootWitness {
	t.Helper()
	var w StateRootWitness

	// E/R changed leaves.
	for _, wr := range applyEntriesRevocationsWriteSet(b) {
		w.ChangedLeaves = append(w.ChangedLeaves, StateRootChangedLeafWitness{
			Key: wr.key, OldValue: f.preValue(wr.key), Proof: f.prove(t, wr.key),
		})
	}

	applied := f.applied(b)

	// Class A: validatorsSeen ADDs + the validatorsSeenRoot digest. Screen each carried signer
	// from the fixture's committed pre-state.
	preSeen := idSet(f.sortedSeenIDs())
	screens := map[ports.NodeID]StateRootAttScreen{}
	parentProposer, _ := f.c.headProposerID()
	for i := range b.LastCommit {
		id := b.LastCommit[i].AttesterID()
		if id == parentProposer {
			continue
		}
		sz, bp := f.c.bonded[id]
		esVal, inES := f.c.epochSet[id]
		sc := StateRootAttScreen{Attester: id, Slashed: f.c.slashed[id], InEpochSet: inES, BondedSize: sz, BondedPresent: bp,
			SlashedProof:  mustProve(f.prover, statehash.Key(tagSlashed, id[:])),
			EpochSetProof: mustProve(f.prover, statehash.Key(tagEpochSet, id[:])),
			BondedProof:   mustProve(f.prover, statehash.Key(tagBonded, id[:]))}
		if inES {
			sc.EpochSetValue = statehash.EncodeInt64(esVal)
		}
		screens[id] = sc
		w.AttScreens = append(w.AttScreens, sc)
	}
	aWrites, _, err := f.c.stateRootAttWriteSet(f.prevRoot, b, preSeen, screens, livePreForProbe(f.c), parentProposer)
	if err != nil {
		t.Fatalf("stateRootAttWriteSet: %v", err)
	}
	for _, wr := range aWrites {
		w.ChangedLeaves = append(w.ChangedLeaves, StateRootChangedLeafWitness{
			Key: wr.key, OldValue: f.preValue(wr.key), Proof: f.prove(t, wr.key),
		})
	}
	w.DigestPreSets = append(w.DigestPreSets,
		StateRootDigestWitness{Tag: tagValidatorsSeenRoot, PreIDs: f.sortedSeenIDs(), Proof: f.prove(t, statehash.Key(tagValidatorsSeenRoot, nil))},
	)

	// Class M maturity witness: the pre-latch everMature scalar proof (pre=false ⇒ the crossing) + the
	// POST-apply SeenSet the box feeds recomputeMatureNow.
	w.Maturity = &StateRootMaturityWitness{
		EverMature:  StateRootRotateScalar{OldValue: f.preValue(statehash.Key(tagEverMature, nil)), Proof: f.prove(t, statehash.Key(tagEverMature, nil))},
		MatureEpoch: StateRootRotateScalar{OldValue: f.preValue(statehash.Key(tagMatureEpoch, nil)), Proof: f.prove(t, statehash.Key(tagMatureEpoch, nil))},
		MatureSince: StateRootRotateScalar{OldValue: f.preValue(statehash.Key(tagMatureSince, nil)), Proof: f.prove(t, statehash.Key(tagMatureSince, nil))},
		SeenSet:     f.seenWitnessPost(t, applied),
	}

	// dueBucket scope-gate proof (non-membership at b.Height).
	var hk [8]byte
	putUint64BE(hk[:], b.Height)
	w.DueBucketProof = f.prove(t, statehash.Key(tagDueBucket, hk[:]))
	return withKeyLeaves(t, f.c, f.prover, b, w)
}

// --- OFF-boundary crossing POSITIVE: the box AGREES with real apply over an OFF-boundary maturity
// crossing. This is the exact gap the class-M reproducer closes — it MUST fail against the pre-fix
// (P-only) recompute, verified by the ablation below. ---
func TestRecomputeStateRootClassMOffBoundaryCrossingAgreesWithApply(t *testing.T) {
	f := buildOffBoundaryMaturityFixture(t)
	b := f.crossingBlock()

	// Precondition: the block IS the crossing and is OFF-boundary.
	applied := f.applied(b)
	if !applied.everMature {
		t.Fatalf("fixture: the crossing block must latch everMature true; got false")
	}
	if b.Height%f.c.cfg.EpochBlocks == 0 {
		t.Fatalf("fixture: the crossing block must be OFF-boundary")
	}

	committed := f.committedRoot(t, b)
	w := f.witnessForCrossing(t, b)

	if err := recomputeViaHead(f.c, f.prevRoot, committed, b, w); err != nil {
		t.Fatalf("off-boundary crossing recompute should AGREE with real apply() but stalled: %v", err)
	}
}

// --- OFF-boundary crossing ABLATION (the PRE-FIX gap, RED→GREEN): model the pre-fix recompute that
// had NO class-M reproducer off-boundary. Fold the honest E/R + A ops WITHOUT the tagEverMature op; the
// recomputed root must DIVERGE from the honest committed root (the pre-fix box would STALL). Then the
// FIXED entry AGREES. This proves the class-M write is load-bearing at the exact boundary the gap lives
// on. ---
func TestRecomputeStateRootClassMOffBoundaryAblationNoClassM(t *testing.T) {
	f := buildOffBoundaryMaturityFixture(t)
	b := f.crossingBlock()
	committed := f.committedRoot(t, b)
	w := f.witnessForCrossing(t, b)

	// Reproduce the PRE-FIX behavior: assemble the ops WITHOUT class M (no maturity witness). The
	// pre-fix off-boundary recompute folded only E/R + A, omitting the tagEverMature false→true write.
	noM := w
	noM.Maturity = nil
	// The entry now REQUIRES a class-M witness, so it stalls loud on nil (never silently skips). Model the
	// pre-fix fold directly: build the E/R + A ops and fold them, omitting the everMature op.
	ops := f.nonMaturityOps(t, b, w)
	buggyRoot, err := statehash.FoldChangedPaths(f.prevRoot, ops)
	if err != nil {
		t.Fatalf("fold (pre-fix, no class M): %v", err)
	}
	if buggyRoot == committed {
		t.Fatalf("ABLATION FAILED: omitting the class-M everMature write must diverge the root, but it matched")
	}

	// And the FIXED path AGREES (class M emits the everMature write) — the RED→GREEN pair on one fixture.
	if err := recomputeViaHead(f.c, f.prevRoot, committed, b, w); err != nil {
		t.Fatalf("the fixed (class-M) recompute should AGREE, got %v", err)
	}
}

// --- pre-state anchor, cross-class SUPPRESS gate (the class-P anchoring rule, §2 corollary; reopens
// Q4 on the suppression axis. A forged EverMature.OldValue=true makes maturityLatchOps return
// post=true with NO crossing recompute and NO leaf write — the identical scalar-suppression the class-P
// locks have. The attacker then commits a root that OMITS the everMature false→true write. The
// pre-state anchor (Resolve everMature.OldValue present against prevStateRoot) catches the forgery:
// the committed pre-value is false, so a forged =true fails IsProvenPresent ⇒ STALL. This gate forges
// the suppression and asserts the box STALLS (never wrong-accepts the lock-free / latch-free root). ---
func TestClassMEverMatureOldValueSuppressionStalls(t *testing.T) {
	f := buildOffBoundaryMaturityFixture(t)
	b := f.crossingBlock()

	// Baseline: the honest witness (EverMature.OldValue=false, the real crossing) AGREES with
	// apply.
	committed := f.committedRoot(t, b)
	w := f.witnessForCrossing(t, b)
	if err := recomputeViaHead(f.c, f.prevRoot, committed, b, w); err != nil {
		t.Fatalf("baseline must agree: %v", err)
	}

	// FORGE: claim everMature was ALREADY latched pre-state (OldValue=true). maturityLatchOps would
	// return post=true with no crossing recompute and no everMature write.
	fw := f.witnessForCrossing(t, b)
	fw.Maturity.EverMature.OldValue = statehash.EncodeBool(true)

	// The attacker commits the SUPPRESSED root: the post-apply state with everMature forced back to
	// false (the false→true write omitted).
	sup := f.applied(b)
	sup.everMature = false
	forgedRoot, err := sup.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatalf("forgedRoot: %v", err)
	}
	if forgedRoot == committed {
		t.Fatalf("GATE VACUOUS: forged suppressed root == honest committed root")
	}

	if rerr := recomputeViaHead(f.c, f.prevRoot, forgedRoot, b, fw); rerr == nil {
		t.Fatalf("ANCHOR REGRESSED: box WRONG-ACCEPTS a forged EverMature.OldValue=true suppression.\n"+
			"  the pre-state anchor (maturityLatchOps → Resolve everMature.OldValue present against prevStateRoot)\n"+
			"  must STALL a forged pre-latch value. forgedRoot=%x honest=%x", forgedRoot, committed)
	} else {
		t.Logf("ANCHOR HOLDS (pre-state anchor, cross-class): a forged EverMature.OldValue=true STALLS (%v) — "+
			"the everMature pre-state anchor catches the latch suppression.", rerr)
	}
}

// nonMaturityOps rebuilds the E/R + class-A FoldOps for the crossing block, WITHOUT the class-M
// everMature op — modelling the pre-fix off-boundary recompute so the ablation can fold them and show
// the root diverges.
func (f offBoundaryMaturityFixture) nonMaturityOps(t *testing.T, b Block, w StateRootWitness) []statehash.FoldOp {
	t.Helper()
	witByKey := map[string]*StateRootChangedLeafWitness{}
	for i := range w.ChangedLeaves {
		witByKey[string(w.ChangedLeaves[i].Key)] = &w.ChangedLeaves[i]
	}
	var ops []statehash.FoldOp
	aOps, aWrites, err := f.c.attOps(f.prevRoot, b, w, livePreForProbe(f.c), headProposerOrZero(f.c))
	if err != nil {
		t.Fatalf("attOps: %v", err)
	}
	ops = append(ops, aOps...)
	writeSet := applyEntriesRevocationsWriteSet(b)
	writeSet = append(writeSet, aWrites...)
	for _, wr := range writeSet {
		wit, ok := witByKey[string(wr.key)]
		if !ok || wit.Proof.IsNil() {
			t.Fatalf("no witness for derived key %x", wr.key)
		}
		ops = append(ops, statehash.FoldOp{
			Key: wr.key, OldValue: wit.OldValue, NewValue: wr.newValue, Proof: wit.Proof, DeleteSiblings: wit.DeleteSiblings,
		})
	}
	return ops
}

// ============================================================================================
// COVERAGE (b) + (c), via the REAL entry, on BOTH an OFF-boundary and an ON-boundary crossing.
// ============================================================================================

// crossingCase is one maturity-crossing scenario: a description, whether it lands on a boundary, and a
// builder that returns the fixture chain + prevRoot + the crossing block + the honest witness + the
// committed root. Both cases seat a network young→mature; the ON-boundary case reuses handoffFixture.
type crossingCase struct {
	name       string
	onBoundary bool
	build      func(t *testing.T) (c *Chain, prevRoot ports.Hash, b Block, w StateRootWitness, committed ports.Hash)
}

func crossingCases() []crossingCase {
	return []crossingCase{
		{
			name:       "off-boundary",
			onBoundary: false,
			build: func(t *testing.T) (*Chain, ports.Hash, Block, StateRootWitness, ports.Hash) {
				f := buildOffBoundaryMaturityFixture(t)
				b := f.crossingBlock()
				return f.c, f.prevRoot, b, f.witnessForCrossing(t, b), f.committedRoot(t, b)
			},
		},
		{
			name:       "on-boundary",
			onBoundary: true,
			build: func(t *testing.T) (*Chain, ports.Hash, Block, StateRootWitness, ports.Hash) {
				f := buildHandoffFixture(t)
				b := f.handoffBoundaryBlock()
				return f.c, f.prevRoot, b, f.witnessForHandoff(t, b), f.committedRoot(t, b)
			},
		},
	}
}

// (b) OMIT the tagEverMature write ⇒ stall. The committed root reflects the latch (everMature=true),
// but a recompute that does NOT fold the everMature write (modelled by forging the committed root to
// carry everMature=true while the box's maturity witness says the block does NOT cross) diverges ⇒
// stall. Here we drive the REAL entry: a committed root that reflects the latch, but a Maturity witness
// whose SeenSet does NOT reach the bar (so the box omits the write) ⇒ mismatch stall. We force the box
// to omit by supplying a SeenSet that reconstructs a coefficient BELOW the bar (drop a member), which
// makes recomputeMatureNow return not-mature — but the omitted member breaks the digest first, so the
// cleaner drive is: forge the committed root to commit everMature=true honestly, and supply a Maturity
// witness with pre=true (already-latched) so the box omits the write; the honest committed root
// reflects a FRESH latch (pre was false), so the roots diverge. That models "the write was omitted".
func TestRecomputeStateRootClassMOmittedWriteStalls(t *testing.T) {
	for _, tc := range crossingCases() {
		t.Run(tc.name, func(t *testing.T) {
			c, prevRoot, b, w, committed := tc.build(t)

			// The honest committed root reflects the everMature false→true latch this block performs.
			// Model a recompute that OMITS that write: claim the chain was ALREADY latched (pre=true), so
			// class M emits nothing. The box's recomputed root then commits everMature=? — but pre=true
			// means the fold never touches the everMature leaf, leaving the pre-state value (false) under
			// the recomputed root, while the committed root commits true ⇒ mismatch.
			w.Maturity = &StateRootMaturityWitness{
				EverMature:  StateRootRotateScalar{OldValue: statehash.EncodeBool(true), Proof: w.Maturity.EverMature.Proof},
				MatureEpoch: w.Maturity.MatureEpoch,
				MatureSince: w.Maturity.MatureSince,
			}

			err := recomputeViaHead(c, prevRoot, committed, b, w)
			if err == nil {
				t.Fatalf("ABLATION FAILED: omitting the everMature write (pre claimed already-latched) must stall, got nil")
			}
			// The forged pre=true scalar cannot verify against prevStateRoot (which commits false), so the
			// fold stalls; if the boundary freeze gate consumes the wrong post value it diverges the root.
			if !errors.Is(err, ErrRecomputeStateRootFold) && !errors.Is(err, ErrRecomputeStateRootMismatch) &&
				!errors.Is(err, ErrRecomputeStateRootMaturity) {
				t.Fatalf("expected a fold/mismatch/maturity stall for an omitted everMature write, got %v", err)
			}
		})
	}
}

// (c) FORGED maturity screen (per-member bonded/slashed) ⇒ stall. A forged per-member value in the
// class-M SeenSet cannot verify against the committed root ⇒ recomputeMatureNow stalls ⇒ the box
// stalls (ErrRecomputeStateRootMaturity). Driven via the REAL entry on both crossings.
func TestRecomputeStateRootClassMForgedMaturityScreenStalls(t *testing.T) {
	for _, tc := range crossingCases() {
		t.Run(tc.name, func(t *testing.T) {
			c, prevRoot, b, w, committed := tc.build(t)

			// AGREE first (honest) so the ablation is not vacuous.
			if err := recomputeViaHead(c, prevRoot, committed, b, w); err != nil {
				t.Fatalf("honest crossing must AGREE first, got %v", err)
			}

			// Forge one member's bonded weight in the class-M SeenSet: its inclusion proof no longer
			// verifies against the committed root ⇒ recomputeMatureNow stalls ⇒ the box stalls.
			if len(w.Maturity.SeenSet.IDs) == 0 {
				t.Fatalf("fixture: the crossing SeenSet must carry members")
			}
			victim := w.Maturity.SeenSet.IDs[0]
			mw := w.Maturity.SeenSet.Members[victim]
			mw.Bonded += 1 // a forged weight the committed root does not commit
			w.Maturity.SeenSet.Members[victim] = mw

			err := recomputeViaHead(c, prevRoot, committed, b, w)
			if !errors.Is(err, ErrRecomputeStateRootMaturity) {
				t.Fatalf("ABLATION FAILED: a forged maturity screen must stall with ErrRecomputeStateRootMaturity, got %v", err)
			}
		})
	}
}

// TestClassMMatureSinceOldValueSuppressionStalls: the maturity window's run start is anchored
// against prevStateRoot before the box decides the run. A witness that claims the run had already
// begun at this height (so the box would emit no matureSince write) must stall against a root that
// omits the write, never agree with it.
func TestClassMMatureSinceOldValueSuppressionStalls(t *testing.T) {
	f := buildOffBoundaryMaturityFixture(t)
	b := f.crossingBlock()
	committed := f.committedRoot(t, b)
	if err := recomputeViaHead(f.c, f.prevRoot, committed, b, f.witnessForCrossing(t, b)); err != nil {
		t.Fatalf("baseline must agree: %v", err)
	}
	fw := f.witnessForCrossing(t, b)
	fw.Maturity.MatureSince.OldValue = statehash.EncodeUint64(b.Height + 1)
	sup := f.applied(b)
	sup.matureSince = 0
	forgedRoot, err := sup.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatalf("forgedRoot: %v", err)
	}
	if forgedRoot == committed {
		t.Fatalf("GATE VACUOUS: the suppressed root equals the honest one")
	}
	if rerr := recomputeViaHead(f.c, f.prevRoot, forgedRoot, b, fw); rerr == nil {
		t.Fatalf("ANCHOR REGRESSED: the box agreed with a forged MatureSince.OldValue that suppressed the run-start write")
	}
}

// TestFloorBoxAgreesOnABlockThatStartsTheMaturityWindow: with a window longer than one block, the
// first mature block starts the run (matureSince) and does NOT latch. The box must reproduce exactly
// that — the run-start write and no everMature write — and agree with the node's root.
func TestFloorBoxAgreesOnABlockThatStartsTheMaturityWindow(t *testing.T) {
	f := buildOffBoundaryMaturityFixture(t)
	f.c.cfg.MatureWindowBlocks = 3
	b := f.crossingBlock()
	applied := f.applied(b)
	if applied.everMature || applied.matureSince != b.Height+1 {
		t.Fatalf("fixture: with a 3-block window the first mature block must start the run (since=%d, want %d) and not latch (everMature=%v)",
			applied.matureSince, b.Height+1, applied.everMature)
	}
	committed := f.committedRoot(t, b)
	if err := recomputeViaHead(f.c, f.prevRoot, committed, b, f.witnessForCrossing(t, b)); err != nil {
		t.Fatalf("the box must agree with the node on a run-starting block: %v", err)
	}
}
