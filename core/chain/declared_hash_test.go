package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// A block marked pruned DECLARES its hash (Block.Hash returns Pruned). These tests pin that a
// declared hash never authenticates a body a peer served: not a genesis in Reconcile, not a
// receipt anchor, not a block on the ingress paths.

// TestReconcileReplaysFromOurOwnGenesis: a fork whose genesis is a forged body declaring our
// genesis hash passes the identity comparison, but the replay starts from OUR genesis, so the
// forged body (an extra entry here; anchors or bond registrations in an attack) never enters
// state. Ablation: AppendGenesis(fork[0]) in Reconcile ⇒ RED (the forged entry is adopted).
func TestReconcileReplaysFromOurOwnGenesis(t *testing.T) {
	a1, a2 := key(9400), key(9401)
	anchors := map[ports.NodeID]bool{idOf(a1): true, idOf(a2): true}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, a1)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	gh := g.Hash()
	forged := Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0), entry(77)}, Pruned: gh}
	Sign(&forged, a1) // the signature covers the DECLARED hash, so it verifies
	if forged.Hash() != gh {
		t.Fatal("fixture: the forged genesis must declare our hash")
	}
	b1 := &Block{Version: 1, Height: 1, Prev: gh, Entries: []ports.Entry{entry(1)}}
	Sign(b1, a1)
	b1.Atts = []Attestation{Attest(b1, a2)}

	adopted, err := c.Reconcile([]Block{forged, *b1})
	if err != nil || !adopted {
		t.Fatalf("an honest block 1 on our genesis must still be adopted (the forged genesis is irrelevant): adopted=%v err=%v", adopted, err)
	}
	if got := c.BlockAt(0); len(got.Entries) != 1 || got.IsPruned() {
		t.Fatalf("our genesis was replaced by a served body declaring its hash: %d entries, pruned=%v", len(got.Entries), got.IsPruned())
	}
}

// TestRevocationReceiptRefusesAPrunedAnchor: a pruned header declares its hash, so its LogRoot is
// unauthenticated and a receipt anchored on it proves nothing.
func TestRevocationReceiptRefusesAPrunedAnchor(t *testing.T) {
	root := ports.Hash{0x11}
	anchor := Block{Version: BlockVersionStateRoot, Height: 4, LogRoot: &root, Pruned: ports.Hash{0x22}}
	err := VerifyRevocationReceipt(RevocationReceipt{At: 4, BlockHash: ports.Hash{0x22}, LogRoot: root}, anchor)
	if !errors.Is(err, ErrUnverifiableHash) {
		t.Fatalf("a receipt on a pruned anchor must be refused as unverifiable: %v", err)
	}
}

// TestDecodeIngressRefusesADeclaredHash: the node's peer-ingress decoder refuses a pruned block;
// the store's decoder still reads one (a node's own pruned history is trusted by linkage).
func TestDecodeIngressRefusesADeclaredHash(t *testing.T) {
	b := Block{Version: 1, Height: 3, Entries: []ports.Entry{entry(3)}, Pruned: ports.Hash{0x33}}
	raw := Encode(&b)
	if _, err := DecodeIngress(raw); !errors.Is(err, ErrUnverifiableHash) {
		t.Fatalf("ingress must refuse a declared hash: %v", err)
	}
	if _, err := Decode(raw); err != nil {
		t.Fatalf("the store's decoder must still read a pruned block: %v", err)
	}
	whole := Block{Version: 1, Height: 3, Entries: []ports.Entry{entry(3)}}
	if _, err := DecodeIngress(Encode(&whole)); err != nil {
		t.Fatalf("a whole block must pass ingress: %v", err)
	}
}
