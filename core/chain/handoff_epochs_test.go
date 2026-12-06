package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// paramsGenesis is a signed genesis committing p.
func paramsGenesis(p ConsensusParams, signer *hybridsig.PrivateKey) Block {
	g := Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}, Params: &p}
	Sign(&g, signer)
	return g
}

// TestAHandOffNeedsEpochs: a genesis committing an objective network with launch anchors and epochs
// off is refused by AppendGenesis, since after its hand-off the quorum would fall back to a head
// count the anchors' cap cannot bound. Controls: the same network with epochs on is accepted, and
// epochs off with no anchors (nothing to hand off from) is accepted.
func TestAHandOffNeedsEpochs(t *testing.T) {
	a1, a2 := key(59001), key(59002)
	anchors := []ports.NodeID{idOf(a1), idOf(a2)}
	try := func(p ConsensusParams) error {
		c := New(Config{Quorum: 1}, func(ports.NodeID) int64 { return 0 })
		return c.AppendGenesis(paramsGenesis(p, a1))
	}
	// Stacked from height 1 with the Byzantine quorum: this launch era refuses any other objective
	// genesis first (ErrSingleLayerBonds, ErrBeaconNeedsFinality), so the epochs rule is what decides.
	bad := ConsensusParams{Anchors: anchors, MinBond: 1 << 20, MatureValidators: 3, EpochBlocks: 0, StackedActivationHeight: 1, ByzantineQuorum: true}
	if err := try(bad); !errors.Is(err, ErrHandOffWithoutEpochs) {
		t.Fatalf("anchors, a hand-off bar and epochs off must be refused at adoption, got %v", err)
	}
	if err := bad.HandOffNeedsEpochs(); !errors.Is(err, ErrHandOffWithoutEpochs) {
		t.Fatalf("the shared check minting uses must refuse it too, got %v", err)
	}
	ok := bad
	ok.EpochBlocks = 8
	if err := try(ok); err != nil {
		t.Fatalf("CONTROL: the same network with epochs on is accepted: %v", err)
	}
	noAnchors := ConsensusParams{MinBond: 1 << 20, MatureValidators: 3, EpochBlocks: 0, StackedActivationHeight: 1, ByzantineQuorum: true}
	if err := try(noAnchors); err != nil {
		t.Fatalf("CONTROL: epochs off with no anchors to hand off from is accepted: %v", err)
	}
}

// TestAnEquivocatingProposerCannotGatherTwoConflictingBlocks (the council's test): a Byzantine
// proposer sends one block to some members and a conflicting one to the rest; each honest member
// signs at most one. On a supported configuration (epochs on), no split lets both blocks gather a
// quorum, before the hand-off (the launch rule over the anchors) or after it (the counted-weight rule
// over the frozen set, the anchors capped).
func TestAnEquivocatingProposerCannotGatherTwoConflictingBlocks(t *testing.T) {
	check := func(name string, c *Chain, proposer ports.NodeID, honest []ports.NodeID, h uint64) {
		t.Helper()
		splits := 0
		for mask := 0; mask < 1<<len(honest); mask++ {
			var x, y []ports.NodeID
			for i, id := range honest {
				if mask&(1<<i) != 0 {
					x = append(x, id)
				} else {
					y = append(y, id)
				}
			}
			if c.SupportMeetsQuorum(proposer, x, h) && c.SupportMeetsQuorum(proposer, y, h) {
				t.Fatalf("%s: an equivocating proposer gathered two conflicting quorums: %d and %d honest signers", name, len(x), len(y))
			}
			splits++
		}
		if splits < 8 {
			t.Fatalf("%s: VACUOUS: only %d splits tried", name, splits)
		}
	}

	// Before the hand-off: the five anchors govern.
	pre := newAnchorNet(t, 2)
	var anchorIDs []ports.NodeID
	for _, a := range pre.anchors[1:] {
		anchorIDs = append(anchorIDs, idOf(a))
	}
	if pre.f.c.handedOff() {
		t.Fatal("rig: the launch network must not have handed off")
	}
	_, h := pre.f.c.Head()
	check("before the hand-off", pre.f.c, idOf(pre.anchors[0]), anchorIDs, h)
	if !pre.f.c.SupportMeetsQuorum(idOf(pre.anchors[0]), anchorIDs, h) {
		t.Fatal("CONTROL: the anchors signing one block together commit it")
	}

	// After the hand-off, anchors capped: a stranger proposer equivocates over everyone else.
	post := capNet(t, [3]int64{4 << 30, 4 << 30, 4 << 30}, 1<<30, nil)
	var others []ports.NodeID
	for id := range post.f.c.epochSet {
		if id != idOf(post.strange[0]) {
			others = append(others, id)
		}
	}
	_, h = post.f.c.Head()
	check("after the hand-off", post.f.c, idOf(post.strange[0]), sortIDs(others), h)
	if !post.f.c.SupportMeetsQuorum(idOf(post.strange[0]), others, h) {
		t.Fatal("CONTROL: everyone signing one block together commits it")
	}
}
