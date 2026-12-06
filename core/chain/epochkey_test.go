package chain

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// Attester keys by NodeID, step (b1): the state layout.
//
// Two keyspaces: validatorKey, the live registry a seated registration writes and a lapse or an
// eviction removes, and epochKey, its copy frozen at every epoch boundary. Attestations do not
// read either yet. These tests pin the layout: what each keyspace holds at each height, that a
// replay and a snapshot reach the same keys and root, and that the floor box reproduces every
// write from a production bundle and refuses a bundle that lies about them.
//
// The schedule, on a network with EpochBlocks 4 and BondTTLBlocks 6. keys[0] and keys[1] are the
// anchors; keys[0..4] bond at genesis.
//
//	h=2  keys[0..3] renew (due again at 9); keys[4] does not, so it lapses at 7
//	h=4  boundary: the frozen set is keys[0..4], as frozen at genesis
//	h=5  keys[5] registers mid-epoch: live, not frozen
//	h=6  keys[0..3] renew again, so nothing else lapses in the run
//	h=7  keys[4] lapses mid-epoch: gone from the live registry, still frozen
//	h=8  boundary: keys[4] leaves the frozen set and keys[5] joins it
//	h=9  an ordinary block on the new frozen set

const (
	keyFixtureEpoch = 4
	keyFixtureTTL   = 6
	keyLapser       = 4
	keyNewcomer     = 5
)

// buildKeyFixture builds the genesis of the schedule. matureValidators 0 latches maturity at
// genesis, so the epoch set is frozen from the first boundary; a large value keeps the network
// before the hand-off for the whole run, with the anchors governing.
func buildKeyFixture(t *testing.T, matureValidators int) structFixture {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 7)
	for i := range keys {
		keys[i] = key(int64(79100 + i))
	}
	anchors := map[ports.NodeID]bool{idOf(keys[0]): true, idOf(keys[1]): true}
	c := New(withMaintainers(Config{
		Quorum: 1, MinBond: 1 << 20, MinBondBytes: 1 << 20, ByzantineQuorum: true,
		Anchors: anchors, AnchorQuorum: 1, MatureValidators: matureValidators,
		EpochBlocks: keyFixtureEpoch, BondTTLBlocks: keyFixtureTTL,
	}), func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for i := 0; i <= keyLapser; i++ {
		g.BondRegs = append(g.BondRegs, bondReg(keys[i], twoMiB, ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	return structFixture{c: c, keys: keys}
}

// keyScheduleBlock builds the block the schedule puts at the fixture's next height.
func (f structFixture) keyScheduleBlock(t *testing.T) Block {
	t.Helper()
	prev, h := f.c.Head()
	return f.mkBlock(t, func(b *Block) {
		switch h {
		case 2, 6:
			for i := 0; i < keyLapser; i++ {
				b.BondRegs = append(b.BondRegs, bondReg(f.keys[i], twoMiB, prev))
			}
		case 5:
			b.BondRegs = append(b.BondRegs, bondReg(f.keys[keyNewcomer], 3*capMiB, prev))
		}
	})
}

// runKeySchedule commits the schedule through height `to`, each block through a floor box fed
// the production bundle and then through the node, and calls check after each commit.
func runKeySchedule(t *testing.T, f structFixture, to uint64, check func(h uint64)) {
	t.Helper()
	for {
		_, next := f.c.Head()
		if next > to {
			return
		}
		b := f.keyScheduleBlock(t)
		if next == 1 {
			// A box holds a committed v5 parent; height 1's parent is the declared genesis, so the
			// node alone commits it, as every struct fixture does.
			if err := f.c.Append(b); err != nil {
				t.Fatalf("h=1 must commit: %v", err)
			}
		} else {
			commitAndBox(t, f, b)
		}
		if check != nil {
			check(next)
		}
	}
}

func liveKey(c *Chain, k *hybridsig.PrivateKey) ([]byte, bool) {
	v, ok := c.validatorKey[idOf(k)]
	return v, ok
}

func frozenKey(c *Chain, k *hybridsig.PrivateKey) ([]byte, bool) {
	v, ok := c.epochKey[idOf(k)]
	return v, ok
}

// TestEpochKeyHoldsALapsedMembersKeyUntilTheBoundary: a member whose bond lapses mid-epoch leaves
// the live registry at once and keeps its frozen key until the next boundary, which drops it. A
// member that registers mid-epoch is live at once and frozen only from the next boundary. Both
// hold before the hand-off (anchors governing, no frozen epoch set) and after it.
func TestEpochKeyHoldsALapsedMembersKeyUntilTheBoundary(t *testing.T) {
	for _, tc := range []struct {
		name             string
		matureValidators int
		wantMature       bool
	}{
		{"before-the-hand-off", 50, false},
		{"after-the-hand-off", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := buildKeyFixture(t, tc.matureValidators)
			lapser, newcomer := f.keys[keyLapser], f.keys[keyNewcomer]
			// Genesis is a boundary: every key declared there is frozen from height 0.
			for i := 0; i <= keyLapser; i++ {
				if k, ok := frozenKey(f.c, f.keys[i]); !ok || !bytes.Equal(k, pubOf(f.keys[i])) {
					t.Fatalf("genesis: keys[%d] must be frozen at height 0 with its own key", i)
				}
			}
			runKeySchedule(t, f, 9, func(h uint64) {
				switch h {
				case 5:
					if k, ok := liveKey(f.c, newcomer); !ok || !bytes.Equal(k, pubOf(newcomer)) {
						t.Fatalf("h=5: the newcomer's registration must write its live key")
					}
					if _, ok := frozenKey(f.c, newcomer); ok {
						t.Fatal("h=5: a mid-epoch registration must not reach the frozen set before the boundary")
					}
				case 7:
					if _, ok := liveKey(f.c, lapser); ok {
						t.Fatal("h=7: the lapsed member's live key must go with its bond")
					}
					if _, bonded := f.c.bonded[idOf(lapser)]; bonded {
						t.Fatal("h=7: rig: the lapser's bond must have lapsed")
					}
					if k, ok := frozenKey(f.c, lapser); !ok || !bytes.Equal(k, pubOf(lapser)) {
						t.Fatal("h=7: the lapsed member must keep its frozen key until the boundary")
					}
				case 8:
					if _, ok := frozenKey(f.c, lapser); ok {
						t.Fatal("h=8: the boundary must drop the lapsed member's frozen key")
					}
					if k, ok := frozenKey(f.c, newcomer); !ok || !bytes.Equal(k, pubOf(newcomer)) {
						t.Fatal("h=8: the boundary must freeze the newcomer's key")
					}
				}
				// Positive control at every height: the members who never lapse stay live and frozen.
				for i := 0; i < keyLapser; i++ {
					if _, ok := liveKey(f.c, f.keys[i]); !ok {
						t.Fatalf("h=%d: keys[%d] renewed and must stay live", h, i)
					}
					if _, ok := frozenKey(f.c, f.keys[i]); !ok {
						t.Fatalf("h=%d: keys[%d] must stay frozen", h, i)
					}
				}
			})
			if f.c.everMature != tc.wantMature {
				t.Fatalf("rig: everMature = %v, want %v", f.c.everMature, tc.wantMature)
			}
			if !tc.wantMature && len(f.c.epochSet) != 0 {
				t.Fatal("rig: before the hand-off no epoch set is frozen; the key set must freeze anyway")
			}
		})
	}
}

// TestValidatorKeyFollowsTheBondNotTheStanding: a slash strips the culprit's bond but not its
// registration height, so the live key stays until the bond lapses; an eviction by the cap pass
// removes the key with the bond. The key's lifetime is the registration's.
func TestValidatorKeyFollowsTheBondNotTheStanding(t *testing.T) {
	t.Run("cap-eviction-removes-the-key", func(t *testing.T) {
		f := buildCapFixture(t, 0)
		if _, ok := liveKey(f.c, f.keys[2]); !ok {
			t.Fatal("rig: the smallest member must hold a live key before it is evicted")
		}
		commitAndBox(t, f, f.regBlock(t, map[int]int64{5: 5}, []int{5}))
		if _, ok := liveKey(f.c, f.keys[2]); ok {
			t.Fatal("the evicted member's live key must go with its seat")
		}
		if _, ok := liveKey(f.c, f.keys[5]); !ok {
			t.Fatal("control: the newcomer that outbid must hold a live key")
		}
	})
	t.Run("slash-keeps-the-key", func(t *testing.T) {
		f := buildStructFixture(t)
		culprit := f.keys[3]
		b := f.mkBlock(t, func(b *Block) {
			b.Slashes = []Equivocation{slashProof(culprit, b.Prev, 0x41, 0x42)}
		})
		commitAndBox(t, f, b)
		if !f.c.slashed[idOf(culprit)] {
			t.Fatal("rig: the culprit must be slashed")
		}
		if _, ok := liveKey(f.c, culprit); !ok {
			t.Fatal("a slash leaves the registration height, so the live key must stay until the bond lapses")
		}
	})
}

// TestEpochKeyReplayAcrossAKeyChange: a fresh replica that replays the committed history, and a
// replica booted from the committed state alone, reach the same live and frozen keys and the same
// state root as the node that built it. The history crosses a boundary where the frozen set both
// drops and adds a key. The negative: a boundary block whose root keeps the lapsed key frozen is
// refused on replay, so the committed root binds the freeze.
func TestEpochKeyReplayAcrossAKeyChange(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 9, nil)

	replica := New(f.c.cfg, func(ports.NodeID) int64 { return 0 })
	replica.SetBondVerifier(objectiveVerify)
	blocks := f.c.Blocks(0)
	if err := replica.AppendGenesis(blocks[0]); err != nil {
		t.Fatalf("replica genesis: %v", err)
	}
	for _, b := range blocks[1:] {
		if err := replica.Append(b); err != nil {
			t.Fatalf("replay height %d: %v", b.Height, err)
		}
	}
	assertSameKeys(t, "replay", f.c, replica)
	assertSameKeys(t, "snapshot boot", f.c, snapshotBoot(f.c))

	// The negative: rebuild the h=8 boundary block with a root that keeps the lapsed key frozen.
	stale := New(f.c.cfg, func(ports.NodeID) int64 { return 0 })
	stale.SetBondVerifier(objectiveVerify)
	if err := stale.AppendGenesis(blocks[0]); err != nil {
		t.Fatalf("stale genesis: %v", err)
	}
	for _, b := range blocks[1:8] {
		if err := stale.Append(b); err != nil {
			t.Fatalf("stale replay height %d: %v", b.Height, err)
		}
	}
	forged := forgeStaleFreeze(t, structFixture{c: stale, keys: f.keys}, blocks[8])
	if err := stale.Append(forged); err == nil {
		t.Fatal("a boundary block whose root keeps the lapsed key frozen must be refused")
	}
	// Positive control: the honest boundary block appends on the same replica.
	if err := stale.Append(blocks[8]); err != nil {
		t.Fatalf("control: the honest boundary block must append: %v", err)
	}
}

// forgeStaleFreeze rebuilds the boundary block honest with a state root computed as if the freeze had
// kept the lapsed member's key, re-signed and re-certified so only the root lies.
func forgeStaleFreeze(t *testing.T, f structFixture, honest Block) Block {
	t.Helper()
	b := honest
	b.PrepareQC, b.Atts = nil, nil
	post := f.c.cloneForDryRun()
	post.apply(b)
	lapser := f.keys[keyLapser]
	post.epochKey[idOf(lapser)] = pubOf(lapser)
	root, err := post.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatalf("forged root: %v", err)
	}
	if root == *honest.StateRoot {
		t.Fatal("rig: the forged root must differ from the honest one")
	}
	b.StateRoot = &root
	Sign(&b, f.keys[0])
	for _, k := range f.keys {
		b.PrepareQC = append(b.PrepareQC, AttestAt(&b, k, 0, PhasePrepare, f.c.ChainID()))
		b.Atts = append(b.Atts, AttestAt(&b, k, 0, PhasePrecommit, f.c.ChainID()))
	}
	f.c.CanonicalCertificate(&b)
	return b
}

func assertSameKeys(t *testing.T, how string, want, got *Chain) {
	t.Helper()
	for _, ks := range []struct {
		name      string
		want, got map[ports.NodeID][]byte
	}{
		{"validatorKey", want.validatorKey, got.validatorKey},
		{"epochKey", want.epochKey, got.epochKey},
	} {
		if len(ks.want) != len(ks.got) {
			t.Fatalf("%s: %s has %d members, want %d", how, ks.name, len(ks.got), len(ks.want))
		}
		for id, k := range ks.want {
			if !bytes.Equal(ks.got[id], k) {
				t.Fatalf("%s: %s[%x] differs", how, ks.name, id[:8])
			}
		}
	}
	wr, err := want.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatal(err)
	}
	gr, err := got.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatal(err)
	}
	if wr != gr {
		t.Fatalf("%s: v5 state root %x, want %x", how, gr, wr)
	}
}

// TestFloorBoxRefusesALyingKeyFreeze drives the h=8 boundary, where the frozen set drops the
// lapsed key and adds the newcomer's, through a floor box fed a bundle that lies about the freeze.
// Each lie stalls by name. The positive control is the honest bundle, accepted.
func TestFloorBoxRefusesALyingKeyFreeze(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 7, nil)
	b := f.keyScheduleBlock(t)
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("provider")
	}
	honest, err := prov.Bundle(b)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if len(honest.FrozenKeys) != 1 || honest.FrozenKeys[0].ID != idOf(f.keys[keyNewcomer]) {
		t.Fatalf("rig: the honest bundle must carry exactly the newcomer's key, got %d", len(honest.FrozenKeys))
	}
	newBox := func() *Box {
		_, next := f.c.Head()
		box, err := NewBox(f.c, f.c.Blocks(next - 1)[0], BoxConfig{BudgetBytes: 1 << 22, ChainID: f.c.ChainID()}, prov)
		if err != nil {
			t.Fatalf("NewBox: %v", err)
		}
		return box
	}
	// A lying WITNESS must stall (IndeterminateTrustlessly), never Reject: the block is honest, and
	// a provider must not be able to make a box disprove it. Only a lying ROOT is a Reject.
	refuses := func(name string, blk Block, w StateRootWitness, wantOut FloorBoxOutcome, want error) {
		t.Helper()
		out, err := newBox().Validate(blk, w)
		if out == Accept {
			t.Fatalf("%s: the box accepted a lying key freeze", name)
		}
		if out != wantOut || !errors.Is(err, want) {
			t.Fatalf("%s: refused the wrong way: %s / %v (want %s / %v)", name, out, err, wantOut, want)
		}
	}
	clone := func() StateRootWitness {
		w := honest
		w.FrozenKeys = append([]StateRootFrozenKey(nil), honest.FrozenKeys...)
		w.DigestPreSets = append([]StateRootDigestWitness(nil), honest.DigestPreSets...)
		return w
	}
	withPreIDs := func(w StateRootWitness, tag string, edit func([]ports.NodeID) []ports.NodeID) StateRootWitness {
		for i := range w.DigestPreSets {
			if w.DigestPreSets[i].Tag == tag {
				w.DigestPreSets[i].PreIDs = edit(append([]ports.NodeID(nil), w.DigestPreSets[i].PreIDs...))
				return w
			}
		}
		t.Fatalf("rig: no %s pre-set in the bundle", tag)
		return w
	}

	// A wrong key for the newcomer: another identity's key does not hash to its id. Without the
	// hash check the fold would still refuse it, but as a root mismatch, a Reject of an honest block.
	w := clone()
	w.FrozenKeys[0].Key = pubOf(f.keys[6])
	refuses("wrong-key", b, w, IndeterminateTrustlessly, ErrRecomputeFrozenKey)

	// No key at all for the newcomer.
	w = clone()
	w.FrozenKeys = nil
	refuses("missing-key", b, w, IndeterminateTrustlessly, ErrRecomputeFrozenKey)

	// The frozen pre-set withholds the lapsed member, so the box would never drop its stale key.
	w = withPreIDs(clone(), tagEpochKeyRoot, func(ids []ports.NodeID) []ports.NodeID {
		out := ids[:0]
		for _, id := range ids {
			if id != idOf(f.keys[keyLapser]) {
				out = append(out, id)
			}
		}
		return out
	})
	refuses("withheld-stale-key", b, w, IndeterminateTrustlessly, ErrRecomputeStateRootDigest)

	// The live pre-set invents a member, so the box would freeze a key the registry never held.
	w = withPreIDs(clone(), tagValidatorKeyRoot, func(ids []ports.NodeID) []ports.NodeID {
		return sortIDs(append(ids, idOf(f.keys[6])))
	})
	refuses("invented-live-member", b, w, IndeterminateTrustlessly, ErrRecomputeStateRootDigest)

	// An honest bundle for a block whose root keeps the lapsed key frozen.
	refuses("stale-freeze-root", forgeStaleFreeze(t, f, b), honest, Reject, ErrRecomputeStateRootMismatch)

	// Positive control: the honest bundle, and the same bundle across the wire, are accepted.
	assertBoxAccepts(t, newBox(), b, honest)
	raw, err := EncodeStateRootWitness(honest)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	wired, err := DecodeStateRootWitness(raw, 1<<24, 1<<20)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	assertBoxAccepts(t, newBox(), b, wired)
}

// withKeyLeaves extends a hand-built witness with what the two key keyspaces need: both membership
// pre-sets, a pre-state proof for every key leaf the block changes and for each registrant's live
// key (a renewal re-writes it unchanged), and the keys a boundary adds to the frozen set. It is
// over-supply, as the production bundle is: the box ignores what it does not derive. A builder that
// already carries one of these keeps its own.
func withKeyLeaves(t *testing.T, pre *Chain, prover *statehash.Prover, b Block, w StateRootWitness) StateRootWitness {
	t.Helper()
	post := pre.cloneForDryRun()
	post.apply(b)
	have := map[string]bool{}
	for _, d := range w.DigestPreSets {
		have["digest:"+d.Tag] = true
	}
	for _, d := range []struct {
		tag string
		m   map[ports.NodeID][]byte
	}{{tagValidatorKeyRoot, pre.validatorKey}, {tagEpochKeyRoot, pre.epochKey}} {
		if have["digest:"+d.tag] {
			continue
		}
		pf, err := prover.Prove(statehash.Key(d.tag, nil))
		if err != nil {
			t.Fatalf("Prove(%s): %v", d.tag, err)
		}
		w.DigestPreSets = append(w.DigestPreSets, StateRootDigestWitness{Tag: d.tag, PreIDs: sortIDs(keyIDs(d.m)), Proof: pf})
	}
	// The hand-off's anchor-majority check (anchorMajorityOf) reads the committed qualified set on
	// an anchored network, as the production bundle serves every digest pre-set unconditionally.
	if len(pre.cfg.Anchors) > 0 && !have["digest:"+tagQualifiedRoot] {
		pf, err := prover.Prove(statehash.Key(tagQualifiedRoot, nil))
		if err != nil {
			t.Fatalf("Prove(%s): %v", tagQualifiedRoot, err)
		}
		w.DigestPreSets = append(w.DigestPreSets, StateRootDigestWitness{Tag: tagQualifiedRoot, PreIDs: sortIDs(weightedIDs(pre.qualified)), Proof: pf})
	}
	for _, cl := range w.ChangedLeaves {
		have[string(cl.Key)] = true
	}
	var keys [][]byte
	for _, ks := range []struct {
		tag           string
		before, after map[ports.NodeID][]byte
	}{{tagValidatorKey, pre.validatorKey, post.validatorKey}, {tagEpochKey, pre.epochKey, post.epochKey}} {
		for id, v := range ks.before {
			if !bytes.Equal(ks.after[id], v) {
				keys = append(keys, statehash.Key(ks.tag, id[:]))
			}
		}
		for id := range ks.after {
			if _, ok := ks.before[id]; !ok {
				keys = append(keys, statehash.Key(ks.tag, id[:]))
			}
		}
	}
	for i := range b.BondRegs {
		id := b.BondRegs[i].ValidatorID()
		keys = append(keys, statehash.Key(tagValidatorKey, id[:]))
	}
	keys = append(keys, publishKeyReadKeysOver(pre, post, b)...) // class PK's reads, as the provider serves them
	preValues := leafValueMap(pre.stateRootLeavesV5())
	for _, k := range keys {
		if have[string(k)] {
			continue
		}
		have[string(k)] = true
		wit, sibs, err := prover.ProveWithSiblings(k)
		if err != nil {
			t.Fatalf("ProveWithSiblings(%x): %v", k, err)
		}
		w.ChangedLeaves = append(w.ChangedLeaves, StateRootChangedLeafWitness{
			Key: k, OldValue: preValues[string(k)], Proof: wit, DeleteSiblings: sibs,
		})
	}
	if post.epochStart != pre.epochStart && len(w.FrozenKeys) == 0 {
		for _, id := range sortIDs(keyIDs(post.epochKey)) {
			if _, held := pre.epochKey[id]; !held {
				w.FrozenKeys = append(w.FrozenKeys, StateRootFrozenKey{ID: id, Key: post.epochKey[id]})
			}
		}
	}
	return w
}

// appendCanon commits b the way a proposer does: its certificate in the canonical form for the
// chain's frozen key set (CanonicalCertificate), then Append.
func appendCanon(c *Chain, b *Block) error {
	c.CanonicalCertificate(b)
	return c.Append(*b)
}
