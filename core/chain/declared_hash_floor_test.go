package chain

import (
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// BELOW THE TRUST FLOOR a pruned block is trusted by linkage alone: its hash is declared, so its
// body is NOT authenticated by any signature. What stops a forged pruned body from feeding state
// is the next whole era-3+ block: its StateRoot/LogRoot are recomputed over the replayed state
// (validateEra3Roots), and a body that changed committed state makes them disagree.
//
// These tests pin that, per body field a forger could change, and show which fields the
// recompute does NOT see. A field outside the committed roots that still fed node state would
// be an unauthenticated input; the cases below record each one's outcome explicitly.

type floorForgeryFixture struct {
	a1, a2 *hybridsig.PrivateKey
	cfg    Config
	blocks []Block // g, b1, b2 (v1), b3 (v4: whole, with committed roots)
}

func buildFloorForgeryFixture(t *testing.T) floorForgeryFixture {
	t.Helper()
	a1, a2 := key(9500), key(9501)
	anchors := map[ports.NodeID]bool{idOf(a1): true, idOf(a2): true}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, Anchors: anchors, AnchorQuorum: 1,
		MatureValidators: 99, Era3ActivationHeight: 3, Era4ActivationHeight: 1 << 40}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, a1)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	out := []Block{*g}
	for h := uint64(1); h <= 3; h++ {
		prev, _ := c.Head()
		b := &Block{Height: h, Prev: prev, Entries: []ports.Entry{entry(byte(h))}}
		if c.MintVersion(h) >= BlockVersionStateRoot {
			if err := c.PopulateEra3Roots(b); err != nil {
				t.Fatalf("era-3 roots at %d: %v", h, err)
			}
		} else {
			b.Version = 1
		}
		if b.Version >= BlockVersionStateRoot {
			twoPhaseSign(b, []*hybridsig.PrivateKey{a1, a2}, c.ChainID())
		} else {
			Sign(b, a1)
			b.Atts = []Attestation{Attest(b, a2)}
		}
		if err := c.Append(*b); err != nil {
			t.Fatalf("honest h%d: %v", h, err)
		}
		out = append(out, *b)
	}
	if out[3].StateRoot == nil {
		t.Fatal("fixture: height 3 must be a whole era-3 block with committed roots")
	}
	return floorForgeryFixture{a1: a1, a2: a2, cfg: cfg, blocks: out}
}

// receiver is a node holding only the genesis whose trust floor is 3: heights 1 and 2 may arrive
// pruned (finalized history), height 3 may not.
func (f floorForgeryFixture) receiver(t *testing.T) *Chain {
	t.Helper()
	c := New(f.cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	if err := c.AppendGenesis(f.blocks[0]); err != nil {
		t.Fatal(err)
	}
	floor := uint64(3)
	c.trustFloorOverride = &floor
	return c
}

// forge returns height 2 as a pruned block declaring the honest hash over a body mutate changed,
// signed (the signature covers the declared hash, so it verifies).
func (f floorForgeryFixture) forge(mutate func(*Block)) Block {
	b := f.blocks[2]
	h := b.Hash()
	b.hashMemoSet = false
	mutate(&b)
	b.Pruned = h
	Sign(&b, f.a1)
	b.Atts = []Attestation{Attest(&b, f.a2)}
	return b
}

// The control: honest pruned history below the floor syncs.
func TestFloorForgeryControlHonestPrunedHistorySyncs(t *testing.T) {
	f := buildFloorForgeryFixture(t)
	c := f.receiver(t)
	honest := f.forge(func(*Block) {})
	if ok, err := c.Reconcile([]Block{f.blocks[0], f.blocks[1], honest, f.blocks[3]}); err != nil || !ok {
		t.Fatalf("honest pruned history below the floor must sync: ok=%v err=%v", ok, err)
	}
}

// A forged ENTRY below the floor changes the committed log, so the next whole block's recomputed
// roots disagree and the fork is refused.
func TestFloorForgeryForgedEntryIsCaughtByTheNextRoots(t *testing.T) {
	f := buildFloorForgeryFixture(t)
	c := f.receiver(t)
	forged := f.forge(func(b *Block) { b.Entries = append(b.Entries, entry(99)) })
	ok, err := c.Reconcile([]Block{f.blocks[0], f.blocks[1], forged, f.blocks[3]})
	if err == nil || ok {
		t.Fatalf("a forged entry below the floor must be refused at the next whole block: ok=%v err=%v", ok, err)
	}
	t.Logf("refused: %v", err)
}

// A forged REVOCATION below the floor, of a root that really was published (height 1): revocations
// are committed state (tagRevoked), so the next whole block's StateRoot recompute must refuse it.
func TestFloorForgeryForgedRevocation(t *testing.T) {
	f := buildFloorForgeryFixture(t)
	c := f.receiver(t)
	forged := f.forge(func(b *Block) {
		b.Revocations = append(b.Revocations, entry(1).Root)
	})
	ok, err := c.Reconcile([]Block{f.blocks[0], f.blocks[1], forged, f.blocks[3]})
	if err == nil && ok {
		t.Fatalf("a forged revocation below the floor was ADOPTED: the committed roots do not cover it")
	}
	if !strings.Contains(err.Error(), "StateRoot") {
		t.Fatalf("a forged revocation of a published root must be caught by the state-root recompute, got: %v", err)
	}
}
