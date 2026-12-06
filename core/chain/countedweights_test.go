package chain

import (
	"errors"
	"math/big"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// countedRef is countedWeights in big.Int, the reference the 128-bit arithmetic is checked against.
func countedRef(anchors map[ports.NodeID]bool, set map[ports.NodeID]int64) map[ports.NodeID]int64 {
	a, s := new(big.Int), new(big.Int)
	for id, w := range set {
		if w <= 0 {
			continue
		}
		if anchors[id] {
			a.Add(a, big.NewInt(w))
		} else {
			s.Add(s, big.NewInt(w))
		}
	}
	out := map[ports.NodeID]int64{}
	for id, w := range set {
		out[id] = w
	}
	if a.Sign() == 0 || new(big.Int).Mul(a, big.NewInt(2)).Cmp(s) < 0 {
		return out
	}
	capW := new(big.Int)
	if s.Sign() > 0 {
		capW.Div(new(big.Int).Sub(s, big.NewInt(1)), big.NewInt(2))
	}
	for id, w := range set {
		if anchors[id] && w > 0 {
			q := new(big.Int).Mul(big.NewInt(w), capW)
			out[id] = q.Div(q, a).Int64()
		}
	}
	return out
}

func anchorSums(anchors map[ports.NodeID]bool, set map[ports.NodeID]int64) (a, s int64) {
	for id, w := range set {
		if anchors[id] {
			a += w
		} else {
			s += w
		}
	}
	return a, s
}

// TestCountedWeightsIsExactAtScale: at the largest sets a strict network seats (640 signers) and
// bonds whose sums still fit an int64 total (up to 2^52 bytes each, so wᵢ × Cap reaches about 2^111),
// the 128-bit arithmetic equals a big.Int reference exactly, and the anchors count under a third
// (2A′ < S). Controls: anchors already under a third are unchanged; with no other weight the anchors
// count nothing.
func TestCountedWeightsIsExactAtScale(t *testing.T) {
	rng := mrand.New(mrand.NewSource(2026))
	capped := 0
	for trial := 0; trial < 40; trial++ {
		anchors := map[ports.NodeID]bool{}
		set := map[ports.NodeID]int64{}
		for i := 0; i < strictUncappedSigners; i++ {
			id := ports.HashBytes([]byte{byte(trial), byte(i), byte(i >> 8)})
			set[id] = 1<<20 + rng.Int63n(1<<52)
			if i < 5 {
				anchors[id] = true
				set[id] = 1<<20 + rng.Int63n(1<<52)*int64(1+trial%8)/8*100 // anchors up to far over a third
			}
		}
		got, want := countedWeights(anchors, set), countedRef(anchors, set)
		if ra, rs := anchorSums(anchors, set); 2*ra >= rs {
			capped++
		}
		for id := range set {
			if got[id] != want[id] {
				t.Fatalf("trial %d: counted weight %d, the big.Int reference %d", trial, got[id], want[id])
			}
		}
		if a, s := anchorSums(anchors, got); 2*a >= s && a > 0 {
			t.Fatalf("trial %d: the anchors must count under a third: 2·%d ≥ %d", trial, a, s)
		}
	}
	if capped < 10 {
		t.Fatalf("NON-VACUITY: only %d of 40 trials put the anchors over a third, so the scaling is barely exercised", capped)
	}
	small := map[ports.NodeID]int64{{1}: 1 << 20, {2}: 8 << 20, {3}: 8 << 20}
	anchor := map[ports.NodeID]bool{{1}: true}
	if got := countedWeights(anchor, small); got[ports.NodeID{1}] != 1<<20 {
		t.Fatalf("CONTROL: anchors already under a third are unchanged, got %d", got[ports.NodeID{1}])
	}
	alone := map[ports.NodeID]int64{{1}: 1 << 30}
	if got := countedWeights(anchor, alone); got[ports.NodeID{1}] != 0 {
		t.Fatalf("with no other weight the anchors count nothing, got %d", got[ports.NodeID{1}])
	}
	if _, member := countedWeights(anchor, alone)[ports.NodeID{1}]; !member {
		t.Fatal("a capped anchor stays a member of the set")
	}
}

// capNet is an anchorNet that hands off with the three bonded anchors at the given sizes and the
// three strangers at strangerSize, ready at the boundary.
func capNet(t *testing.T, anchorSizes [3]int64, strangerSize int64, tweak func(*Config)) anchorNet {
	t.Helper()
	n := newAnchorNetWith(t, 2, anchorSizes[2], func(c *Config) {
		c.BondTTLBlocks = 64
		if tweak != nil {
			tweak(c)
		}
	})
	n.runTo(t, 2)
	n.step(t, func(prev ports.Hash, b *Block) {
		b.BondRegs = append(b.BondRegs, bondReg(n.anchors[0], anchorSizes[0], prev), bondReg(n.anchors[1], anchorSizes[1], prev))
		for _, s := range n.strange {
			b.BondRegs = append(b.BondRegs, bondReg(s, strangerSize, prev))
		}
	})
	n.runTo(t, handoffEpoch)
	if !n.f.c.matureEpoch {
		t.Fatal("rig: the network must hand off at the first boundary")
	}
	return n
}

// TestTheFreezeCountsTheAnchorsUnderAThird: anchors whose bonds outweigh the strangers' are counted
// under a third in the frozen set, keeping their ratios, while the strangers keep their full weight;
// the bonds are large enough (2^44 bytes) that wᵢ × Cap overflows 64 bits. Every block, the hand-off
// included, commits through the node and a floor box fed the production bundle, so their counted
// weights agree. Controls: anchors already under a third freeze unchanged. An anchor whose counted
// weight floors to zero stays a member for rule (i) and for attesting, and adds nothing to a sum.
func TestTheFreezeCountsTheAnchorsUnderAThird(t *testing.T) {
	n := capNet(t, [3]int64{3 << 44, 2 << 44, 1 << 44}, 1<<42, nil)
	set := n.f.c.epochSet
	a, s := anchorSums(n.f.c.cfg.Anchors, set)
	if 2*a >= s {
		t.Fatalf("the frozen anchors must count under a third: 2·%d ≥ %d", a, s)
	}
	for _, st := range n.strange {
		if set[idOf(st)] != 1<<42 {
			t.Fatal("strangers keep their full weight")
		}
	}
	w0, w1, w2 := set[idOf(n.anchors[0])], set[idOf(n.anchors[1])], set[idOf(n.anchors[2])]
	if !(w0 > w1 && w1 > w2) || w0/(w2+1) < 2 {
		t.Fatalf("the anchors keep their ratios (3:2:1), got %d %d %d", w0, w1, w2)
	}

	ctl := capNet(t, [3]int64{1 << 20, 1 << 20, 1 << 20}, 8<<20, nil)
	for _, an := range ctl.anchors[:3] {
		if ctl.f.c.epochSet[idOf(an)] != 1<<20 {
			t.Fatal("CONTROL: anchors already under a third freeze unchanged")
		}
	}

	zero := capNet(t, [3]int64{1 << 44, 1 << 44, 1 << 20}, 1<<20, nil)
	zid := idOf(zero.anchors[2])
	if w, member := zero.f.c.epochSet[zid]; !member || w != 0 {
		t.Fatalf("rig: the smallest anchor must floor to zero and stay a member, got %d %v", w, member)
	}
	if !zero.f.c.attesterQualified(zid) {
		t.Fatal("a zero-weight member is still a member: it may attest")
	}
	seen := map[ports.NodeID]bool{zid: true}
	if err := zero.f.c.requireEpochWeightQuorum(idOf(zero.anchors[0]), seen, handoffEpoch+1); !errors.Is(err, ErrNoQuorumWeight) {
		t.Fatalf("membership is not weight: the anchors alone must not reach the quorum, got %v", err)
	}
	strangers := map[ports.NodeID]bool{}
	for _, st := range zero.strange[1:] {
		strangers[idOf(st)] = true
	}
	if err := zero.f.c.requireEpochWeightQuorum(idOf(zero.strange[0]), strangers, handoffEpoch+1); err != nil {
		t.Fatalf("CONTROL: the strangers, over two-thirds of the counted weight, commit: %v", err)
	}
}

// TestTheRecoveryBoundaryCountsTheAnchorsToo: at a liveness-recovery boundary the block is validated
// against the live qualified set, and it is counted like a frozen one, on the node
// (effectiveEpochSet) and in the floor box's composition (v5EffectiveEpochSet): the anchors alone
// cannot carry the quorum there. Control: the strangers can.
func TestTheRecoveryBoundaryCountsTheAnchorsToo(t *testing.T) {
	const recovery = 2 * handoffEpoch
	n := capNet(t, [3]int64{4 << 30, 4 << 30, 4 << 30}, 1<<30, func(c *Config) { c.LivenessRecoveryHeight = recovery })
	n.runTo(t, recovery-1)
	live := n.f.c.effectiveEpochSet(recovery)
	if a, s := anchorSums(n.f.c.cfg.Anchors, live); 2*a >= s {
		t.Fatalf("the recovery re-base must count the anchors under a third: 2·%d ≥ %d", a, s)
	}
	box, out, err := v5EffectiveEpochSet(liveView{n.f.c}, recovery)
	if out != Accept || err != nil {
		t.Fatal(err)
	}
	for id, w := range live {
		if box[id] != w {
			t.Fatalf("node and box must count the recovery set alike: %d vs %d", w, box[id])
		}
	}
	anchorsOnly := map[ports.NodeID]bool{idOf(n.anchors[1]): true, idOf(n.anchors[2]): true}
	if err := n.f.c.requireEpochWeightQuorum(idOf(n.anchors[0]), anchorsOnly, recovery); !errors.Is(err, ErrNoQuorumWeight) {
		t.Fatalf("the anchors alone must not carry the recovery boundary, got %v", err)
	}
	strangers := map[ports.NodeID]bool{idOf(n.strange[1]): true, idOf(n.strange[2]): true}
	if err := n.f.c.requireEpochWeightQuorum(idOf(n.strange[0]), strangers, recovery); err != nil {
		t.Fatalf("CONTROL: the strangers carry it: %v", err)
	}
}

// TestTheDeMaturationQuorumCountsTheAnchors: the de-maturation super-quorum sums the live bonded
// weight counted like a frozen set, on the node and in the box (Q4) alike: anchors with two-thirds of
// the raw bonded weight cannot commit alone. Control: the strangers can.
func TestTheDeMaturationQuorumCountsTheAnchors(t *testing.T) {
	a1, a2, s1, s2 := key(58001), key(58002), key(58011), key(58012)
	c := New(Config{Anchors: map[ports.NodeID]bool{idOf(a1): true, idOf(a2): true}}, func(ports.NodeID) int64 { return 0 })
	c.bonded = map[ports.NodeID]int64{idOf(a1): 40 << 20, idOf(a2): 40 << 20, idOf(s1): 10 << 20, idOf(s2): 10 << 20}
	verdicts := func(proposer *hybridsig.PrivateKey, seen ...*hybridsig.PrivateKey) (node error, box FloorBoxOutcome) {
		b := &Block{Version: BlockVersionWitnessable, Height: 9}
		Sign(b, proposer)
		set := map[ports.NodeID]bool{}
		for _, k := range seen {
			set[idOf(k)] = true
		}
		node = c.requireDeMatureSuperQuorum(b, set)
		box, _ = v5RequireDeMatureSuperQuorum(liveView{c}, b, set)
		return node, box
	}
	if node, box := verdicts(a1, a2); !errors.Is(node, ErrDeMatureQuorum) || box != Reject {
		t.Fatalf("anchors with two-thirds of the raw weight must not commit alone (node %v, box %s)", node, box)
	}
	if node, box := verdicts(s1, s2); node != nil || box != Accept {
		t.Fatalf("CONTROL: the strangers, over two-thirds of the counted weight, commit (node %v, box %s)", node, box)
	}
}
