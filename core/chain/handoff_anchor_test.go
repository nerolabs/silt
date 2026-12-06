package chain

import (
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// The hand-off needs a strict majority of the genesis anchors bonded (anchorMajorityIn): at the latch,
// and again at the boundary that freezes the set (the council's Must). The fixture has five anchors
// (a majority is three) and three strangers whose bonds meet the maturity bar. Every block after the
// genesis commits through the node's own door and is reproduced by a floor box fed the production
// witness bundle (commitAndBox), so the node and the box agree at every height, the latch and the
// freeze included.
const (
	handoffEpoch = 8
	handoffTTL   = 5 // a bond lapses once it is older than this: one made at h=1 lapses at h=7
)

type anchorNet struct {
	f       structFixture
	anchors []*hybridsig.PrivateKey
	strange []*hybridsig.PrivateKey
}

// newAnchorNet bonds anchor index lapsing at height 1 (so its bond lapses at height 2+handoffTTL,
// before the boundary at handoffEpoch) and nobody else yet. The genesis bonds no one, so no key is
// frozen before the boundary under test.
func newAnchorNet(t *testing.T, lapsing int) anchorNet {
	return newAnchorNetWith(t, lapsing, 4<<20, nil)
}

// newAnchorNetWith is newAnchorNet with the lapsing anchor's bond size and a config tweak.
func newAnchorNetWith(t *testing.T, lapsing int, size int64, tweak func(*Config)) anchorNet {
	t.Helper()
	var n anchorNet
	anchors := map[ports.NodeID]bool{}
	for i := 0; i < 5; i++ {
		k := key(int64(57001 + i))
		n.anchors = append(n.anchors, k)
		anchors[idOf(k)] = true
	}
	for i := 0; i < 3; i++ {
		n.strange = append(n.strange, key(int64(57101+i)))
	}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, EpochBlocks: handoffEpoch,
		MatureValidators: 2, BondTTLBlocks: handoffTTL, Anchors: anchors, AnchorQuorum: 3,
		Era3ActivationHeight: 1, Era4ActivationHeight: 1} // the shipped shape: v5 from height 1
	if tweak != nil {
		tweak(&cfg)
	}
	ch := New(cfg, func(ports.NodeID) int64 { return 0 })
	ch.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, n.anchors[0])
	if err := ch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	n.f = structFixture{c: ch, keys: append(append([]*hybridsig.PrivateKey(nil), n.anchors...), n.strange...)}
	n.bond(t, size, n.anchors[lapsing]) // h=1
	return n
}

// step commits one block (through commitAndBox: node and floor box), shaped by mutate.
func (n anchorNet) step(t *testing.T, mutate func(prev ports.Hash, b *Block)) {
	t.Helper()
	prev, h := n.f.c.Head()
	b := n.f.mkBlock(t, func(b *Block) {
		b.Entries = []ports.Entry{entry(byte(120 + h))}
		if h >= 2 {
			b.LastCommit = n.f.c.HeadCarrier() // seats the parent's signers, as an honest proposer does
		}
		if mutate != nil {
			mutate(prev, b)
		}
	})
	if h <= 1 {
		// The genesis is an era-1 block with no committed state root, so a box can anchor nothing
		// against it: the first block commits through the node's door alone.
		if err := n.f.c.Append(b); err != nil {
			t.Fatalf("h=%d: %v", h, err)
		}
		return
	}
	commitAndBox(t, n.f, b)
}

// bond registers ks at sz each in the next block.
func (n anchorNet) bond(t *testing.T, sz int64, ks ...*hybridsig.PrivateKey) {
	t.Helper()
	n.step(t, func(prev ports.Hash, b *Block) {
		for _, k := range ks {
			b.BondRegs = append(b.BondRegs, bondReg(k, sz, prev))
		}
	})
}

// runTo commits plain blocks until the head is at height h.
func (n anchorNet) runTo(t *testing.T, h uint64) {
	t.Helper()
	for {
		if _, next := n.f.c.Head(); next > h {
			return
		}
		n.step(t, nil)
	}
}

// TestAHandOffWaitsForAnAnchorThatLapsesBeforeTheBoundary: the latch trips with three of five
// anchors bonded; one anchor's bond lapses before the boundary; the boundary does not hand off, and
// the anchors keep governing. Control: the same anchor renews before it lapses, and the boundary
// hands off to a set that holds the three anchors. Node and floor box agree at every height.
func TestAHandOffWaitsForAnAnchorThatLapsesBeforeTheBoundary(t *testing.T) {
	for _, renew := range []bool{false, true} {
		name := map[bool]string{false: "an anchor lapses", true: "control: it renews"}[renew]
		t.Run(name, func(t *testing.T) {
			n := newAnchorNet(t, 2)
			n.runTo(t, 2)
			n.bond(t, 4<<20, n.anchors[0], n.anchors[1], n.strange[0], n.strange[1], n.strange[2]) // h=3
			n.runTo(t, 4)
			if !n.f.c.everMature {
				t.Fatalf("rig: with the strangers seated and three anchors bonded, the latch must trip by h=4 (bonded anchors %d)", func() int { b, _ := n.f.c.AnchorsBonded(); return b }())
			}
			if renew {
				n.bond(t, 4<<20, n.anchors[2]) // h=5: renewed before it lapses at h=7
			}
			n.runTo(t, handoffEpoch-1)
			bonded, _ := n.f.c.AnchorsBonded()
			if want := map[bool]int{false: 2, true: 3}[renew]; bonded != want {
				t.Fatalf("rig: %d anchors bonded before the boundary, want %d", bonded, want)
			}
			n.runTo(t, handoffEpoch) // the boundary
			if renew {
				if !n.f.c.matureEpoch {
					t.Fatal("CONTROL: with three anchors still bonded at the boundary, the network must hand off")
				}
				for _, a := range n.anchors[:3] {
					if _, ok := n.f.c.epochSet[idOf(a)]; !ok {
						t.Fatal("CONTROL: the bonded anchors must be in the frozen set")
					}
				}
				return
			}
			if n.f.c.matureEpoch {
				t.Fatal("an anchor lapsed between the latch and the boundary: the boundary must not hand off")
			}
			if !n.f.c.launchAnchor(idOf(n.anchors[0])) {
				t.Fatal("until the hand-off the anchors keep governing")
			}
		})
	}
}

// TestTheLatchNeedsAMajorityOfAnchorsBonded: strangers that meet the maturity bar with only two of
// five anchors bonded do not trip the latch; a third anchor bonding does (the control). Node and
// floor box agree at every height.
func TestTheLatchNeedsAMajorityOfAnchorsBonded(t *testing.T) {
	n := newAnchorNet(t, 2)
	n.runTo(t, 2)
	n.bond(t, 4<<20, n.anchors[0], n.strange[0], n.strange[1], n.strange[2]) // h=3: anchors 0 and 2
	n.runTo(t, 5)
	if !n.f.c.Mature() {
		t.Fatal("rig: the strangers must meet the maturity bar")
	}
	if n.f.c.everMature {
		t.Fatal("two of five anchors bonded: the latch must not trip")
	}
	n.bond(t, 4<<20, n.anchors[1]) // h=6: the third anchor (anchor 2 lapses at h=7)
	if !n.f.c.everMature {
		b, _ := n.f.c.AnchorsBonded()
		t.Fatalf("CONTROL: three anchors bonded (have %d): the latch must trip", b)
	}
}
