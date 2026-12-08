package chain

import (
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// TestAMassEvictionMidEpochStillCrossesTheBoundary: on a mature network, one block evicts half the
// frozen epoch's weight (two newcomers outbid the two smaller members). Qualification is frozen
// for the epoch, so the evicted members keep their votes until the rotation: blocks attested by
// the frozen set keep committing, the boundary block commits with no recovery height, and only
// then does the rotation seat the newcomers in the governing set.
func TestAMassEvictionMidEpochStillCrossesTheBoundary(t *testing.T) {
	a, b, c := key(93001), key(93002), key(93003)
	n1, n2 := key(93011), key(93012)
	const epoch = 4
	ch := New(Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, EpochBlocks: epoch,
		MatureValidators: 0, BondTTLBlocks: 64, MaxBonded: 3}, func(ports.NodeID) int64 { return 0 })
	ch.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{bondReg(a, 8<<20, ports.Hash{}), bondReg(b, 4<<20, ports.Hash{}), bondReg(c, 4<<20, ports.Hash{})}
	Sign(g, a)
	if err := ch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	f := structFixture{c: ch, keys: []*hybridsig.PrivateKey{a, b, c}}
	commit := func(label string, mutate func(*Block)) {
		t.Helper()
		_, h := ch.Head()
		blk := f.mkBlock(t, func(bb *Block) {
			bb.Entries = []ports.Entry{entry(byte(100 + h))}
			if mutate != nil {
				mutate(bb)
			}
		})
		if err := ch.Append(blk); err != nil {
			t.Fatalf("%s (h=%d): the frozen set's block must commit: %v", label, h, err)
		}
	}
	// Reach a mature epoch past its first boundary.
	for {
		_, h := ch.Head()
		if h > epoch {
			break
		}
		commit("warm-up", nil)
	}
	if !ch.matureEpoch {
		t.Fatal("setup: the network must be in a mature epoch")
	}
	frozen := map[ports.NodeID]int64{}
	for id, w := range ch.epochSet {
		frozen[id] = w
	}
	if len(frozen) != 3 {
		t.Fatalf("setup: the frozen set must be the three members, got %d", len(frozen))
	}

	// Mid-epoch: two 9 MiB newcomers evict the two 4 MiB members: half the frozen weight.
	prev, _ := ch.Head()
	commit("mass eviction", func(bb *Block) {
		bb.BondRegs = []BondReg{bondReg(n1, 9<<20, prev), bondReg(n2, 9<<20, prev)}
	})
	for _, gone := range []*hybridsig.PrivateKey{b, c} {
		if _, ok := ch.bonded[idOf(gone)]; ok {
			t.Fatal("the two smaller members must have been evicted")
		}
	}
	if _, ok := ch.epochSet[idOf(b)]; !ok {
		t.Fatal("an evicted member must keep its frozen seat until the rotation")
	}

	// Without the evicted members' votes the frozen weight is short: a block signed only by the
	// surviving member and the newcomers does not commit, so it is the evicted members' votes that
	// carry the chain to the boundary.
	short := structFixture{c: ch, keys: []*hybridsig.PrivateKey{a, n1, n2}}
	if blk := short.mkBlock(t, func(bb *Block) { bb.Entries = []ports.Entry{entry(250)} }); ch.ValidateCommit(&blk) == nil {
		t.Fatal("before the rotation, the newcomers' votes must not stand in for the frozen set's")
	}

	// The evicted members keep signing; every block up to and through the boundary commits.
	if ch.cfg.LivenessRecoveryHeight != 0 {
		t.Fatal("no recovery height may be set")
	}
	for {
		_, h := ch.Head()
		if h%epoch == 0 {
			commit("boundary", nil)
			break
		}
		commit("mid-epoch", nil)
	}
	for _, in := range []*hybridsig.PrivateKey{a, n1, n2} {
		if _, ok := ch.epochSet[idOf(in)]; !ok {
			t.Fatal("after the rotation the governing set must be the members still bonded")
		}
	}
	for _, out := range []*hybridsig.PrivateKey{b, c} {
		if _, ok := ch.epochSet[idOf(out)]; ok {
			t.Fatal("after the rotation the evicted members must have left the governing set")
		}
	}
}
