package chain

import (
	"testing"

	"github.com/nerolabs/silt/ports"
)

// GatherFloor, regime by regime. Before the hand-off the operator's floor is capped at what the
// governing set can supply and never raised; in a mature epoch it is 0; where the floor is the
// validity bar (non-objective, or -byzantine-quorum=false) it is unchanged. Ablation: return
// `floor` unconditionally and the capped and mature arms go red.
func TestGatherFloorFollowsTheRegime(t *testing.T) {
	keys := []int64{6101, 6102, 6103}
	anchors := map[ports.NodeID]bool{}
	for _, k := range keys {
		anchors[idOf(key(k))] = true
	}
	proposer := idOf(key(keys[0]))

	// Before the hand-off: three anchors, so two can attest for the proposer.
	pre := New(Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors, MatureValidators: 99, EpochBlocks: 4},
		func(ports.NodeID) int64 { return 0 })
	pre.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, key(keys[0]))
	if err := pre.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ floor, want int }{{5, 2}, {2, 2}, {1, 1}, {0, 0}} {
		if got := pre.GatherFloor(c.floor, 1, proposer); got != c.want {
			t.Fatalf("before the hand-off, floor %d: got %d, want %d (capped at the 2 anchors who can attest, never raised)", c.floor, got, c.want)
		}
	}
	if got := pre.RequiredQuorum(); got > pre.GatherFloor(5, 1, proposer) {
		t.Fatalf("premise: the capped floor (%d) must still reach RequiredQuorum (%d) here", pre.GatherFloor(5, 1, proposer), got)
	}

	// A mature epoch from genesis: the frozen-weight rule is the bar, so the floor is 0.
	w := key(6201)
	mat := New(Config{Quorum: 3, MinBond: 1 << 20, ByzantineQuorum: true, MatureValidators: 0, EpochBlocks: 4},
		func(ports.NodeID) int64 { return 0 })
	mat.SetBondVerifier(objectiveVerify)
	gm := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	gm.BondRegs = append(gm.BondRegs, bondReg(w, twoMiB, ports.Hash{}))
	Sign(gm, w)
	if err := mat.AppendGenesis(*gm); err != nil {
		t.Fatal(err)
	}
	if mat.RequiredQuorum() != 0 {
		t.Fatalf("premise: a mature epoch's RequiredQuorum is 0, got %d", mat.RequiredQuorum())
	}
	if got := mat.GatherFloor(3, 1, idOf(w)); got != 0 {
		t.Fatalf("in a mature epoch the floor must be 0 (the weight rule is the bar), got %d", got)
	}

	// CONTROLS: where the floor is validity, it is unchanged.
	optOut := New(Config{Quorum: 3, MinBond: 1 << 20, ByzantineQuorum: false, Anchors: anchors, MatureValidators: 99},
		func(ports.NodeID) int64 { return 0 })
	if got := optOut.GatherFloor(5, 1, proposer); got != 5 {
		t.Fatalf("-byzantine-quorum=false: the floor is validity and must be unchanged, got %d", got)
	}
	legacy := New(Config{Quorum: 3}, func(ports.NodeID) int64 { return 0 })
	if got := legacy.GatherFloor(5, 1, proposer); got != 5 {
		t.Fatalf("non-objective: the floor is validity and must be unchanged, got %d", got)
	}
}
