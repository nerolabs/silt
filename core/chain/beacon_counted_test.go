package chain

import (
	"maps"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// THE BEACON COUNTS THE ANCHORS UNDER A THIRD AFTER THE HAND-OFF. Andrew's 4 Dec rule makes
// countedWeights the weight of every post-hand-off quorum and tally. The beacon's two weight reads
// are a quorum and a tally of the same kind: the round-0 designee is drawn in proportion to
// governing weight, and a draw closes once its distinct revealers hold more than a third of it. So
// both read counted weight, in the node (beaconGoverning) and in the floor box (v5BeaconGoverning
// when it validates, beaconRecomputeGoverning when it recomputes the state root), in each
// post-hand-off regime: the frozen epoch set (stored counted at the freeze), and the qualified set
// of a network that hands off without epochs (counted where the beacon reads it).

// countedBeaconSet is three heavy anchors and four lighter strangers: raw, the anchors hold 3/4 of
// the weight; counted, under a third.
func countedBeaconSet(stranger ports.NodeID) (map[ports.NodeID]bool, map[ports.NodeID]int64) {
	anchors := map[ports.NodeID]bool{}
	raw := map[ports.NodeID]int64{}
	for i := 0; i < 3; i++ {
		id := ports.HashBytes([]byte{0xA7, byte(i)})
		anchors[id], raw[id] = true, 100<<20
	}
	raw[stranger] = 25 << 20
	for i := 0; i < 3; i++ {
		raw[ports.HashBytes([]byte{0x57, byte(i)})] = 25 << 20
	}
	return anchors, raw
}

func anchorShare(anchors map[ports.NodeID]bool, set map[ports.NodeID]int64) float64 {
	var a, all int64
	for id, w := range set {
		all += w
		if anchors[id] {
			a += w
		}
	}
	return float64(a) / float64(all)
}

// TestTheBeaconReadsCountedWeightAfterTheHandOff: node, box validation and box recompute agree on
// the beacon's governing weights, and those are the counted weights, in both post-hand-off regimes.
//
// Ablation: in beaconGoverningBase return c.qualified uncounted; the epochless regime fails here
// (node), and the agreement fails for whichever of v5BeaconGoverning and beaconRecomputeGoverning
// still counts.
func TestTheBeaconReadsCountedWeightAfterTheHandOff(t *testing.T) {
	prop := idOfKey(key(51001)) // buildStateRootFixtureWith's validator
	anchors, raw := countedBeaconSet(prop)
	want := countedWeights(anchors, raw)
	if s := anchorShare(anchors, raw); s < 0.74 {
		t.Fatalf("FIXTURE: raw, the anchors must dominate; they hold %.2f", s)
	}
	if s := anchorShare(anchors, want); s >= 1.0/3 {
		t.Fatalf("FIXTURE: counted, the anchors must hold under a third; they hold %.3f", s)
	}

	for _, tc := range []struct {
		name   string
		epochs uint64
	}{
		{"epochless, handed off by the latch (the qualified set)", 0},
		{"a mature epoch (the frozen set)", 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := buildStateRootFixtureWith(t, func(cfg Config) Config {
				cfg.StackedActivationHeight, cfg.EpochBlocks, cfg.Anchors = 1, tc.epochs, anchors
				return cfg
			})
			c := f.c
			c.qualified = maps.Clone(raw)
			c.everMature = true
			if tc.epochs > 0 {
				c.matureEpoch = true
				c.epochSet = c.countedWeights(raw) // as the freeze stores it
			}
			if !c.handedOff() {
				t.Fatal("FIXTURE: the network has not handed off")
			}
			prev, h := c.Head()

			node := c.beaconGoverning(h)
			if !maps.Equal(node, want) {
				t.Fatalf("the node's governing weights are not the counted ones:\n got  %v\n want %v", node, want)
			}

			box, out, err := v5BeaconGoverning(liveView{c}, h)
			if out != Accept || err != nil {
				t.Fatalf("box (validation): %s / %v", out, err)
			}
			if !maps.Equal(box, node) {
				t.Fatalf("box (validation) and node disagree:\n box  %v\n node %v", box, node)
			}

			// The recompute reads the weights from the production bundle, proven against the
			// pre-state root, for a block that counts a reveal.
			prevRoot, err := c.StateRootForVersion(BlockVersionWitnessable)
			if err != nil {
				t.Fatal(err)
			}
			b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(40)},
				Reveal: &ports.Hash{0x5A}, Proposer: append([]byte(nil), key(51001).Public()...)}
			prov, ok := NewWitnessProvider(c)
			if !ok {
				t.Fatal("no witness provider")
			}
			w, err := prov.Bundle(b)
			if err != nil {
				t.Fatalf("bundle: %v", err)
			}
			pre := stateRootHandoffPre{everMature: c.everMature, matureEpoch: c.matureEpoch}
			rec, err := c.beaconRecomputeGoverning(prevRoot, b, w, pre)
			if err != nil {
				t.Fatalf("box (recompute): %v", err)
			}
			if !maps.Equal(rec, node) {
				t.Fatalf("box (recompute) and node disagree:\n box  %v\n node %v", rec, node)
			}
		})
	}
}

// TestCountedWeightDecidesTheDesigneeAndTheThreshold: over the counted set, the anchors are the
// round-0 designee at about their counted share (under a third), and all of them revealing does
// not close a draw; one stranger more does. CONTROLS: over the raw set, the anchors are designee
// at about 3/4 of heights and close a draw alone.
func TestCountedWeightDecidesTheDesigneeAndTheThreshold(t *testing.T) {
	anchors, raw := countedBeaconSet(ports.HashBytes([]byte("stranger")))
	counted := countedWeights(anchors, raw)

	share := func(gov map[ports.NodeID]int64) float64 {
		const heights = 20000
		n := 0
		r := ports.Hash{0x3C}
		for h := uint64(1); h <= heights; h++ {
			if anchors[designeeOrder(r, h, gov)[0]] {
				n++
			}
		}
		return float64(n) / heights
	}
	exp := anchorShare(anchors, counted)
	if got := share(counted); got > exp+0.02 || got < exp-0.02 || got >= 1.0/3+0.01 {
		t.Fatalf("counted: the anchors were round-0 designee at %.3f of heights, want about %.3f (under a third)", got, exp)
	}
	if got := share(raw); got < 0.70 {
		t.Fatalf("CONTROL FAILED: raw, the anchors were designee at only %.3f, so the test does not tell the weights apart", got)
	}

	closes := func(gov map[ports.NodeID]int64, revealers []ports.NodeID) bool {
		var got, total int64
		for _, w := range gov {
			total += w
		}
		for _, id := range revealers {
			got += gov[id]
		}
		// The rule beaconNext applies: distinct governing revealers above a third of the weight.
		return 3*got > total
	}
	var anchorIDs, strangers []ports.NodeID
	for id := range raw {
		if anchors[id] {
			anchorIDs = append(anchorIDs, id)
		} else {
			strangers = append(strangers, id)
		}
	}
	if closes(counted, anchorIDs) {
		t.Fatal("counted: the anchors alone closed a draw")
	}
	if !closes(counted, append(append([]ports.NodeID(nil), anchorIDs...), strangers[0])) {
		t.Fatal("counted: the anchors and one stranger did not close a draw")
	}
	if !closes(raw, anchorIDs) {
		t.Fatal("CONTROL FAILED: raw, the anchors alone do not close a draw, so the test does not tell the weights apart")
	}
}
