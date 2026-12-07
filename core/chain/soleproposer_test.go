package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// soleWorld is a trusted-shape replica (one proposer of its own, rep-gated so any key qualifies)
// with a second validator, other, whose blocks chain to the same genesis.
type soleWorld struct {
	*world
	other *hybridsig.PrivateKey
	g     *Block
}

func newSoleWorld(t *testing.T, sole bool) *soleWorld {
	t.Helper()
	w := newWorld(Config{Quorum: 0})
	s := &soleWorld{world: w, other: w.vals[0]}
	s.g = w.genesis()
	if sole {
		w.c.SetSoleProposer(idOf(w.prop))
	}
	return s
}

// by builds a block at height h on prev proposed by signer, with an entry of its own.
func (s *soleWorld) by(signer *hybridsig.PrivateKey, prev ports.Hash, h uint64, e byte) *Block {
	b := &Block{Version: 1, Height: h, Prev: prev, Entries: []ports.Entry{entry(e)}}
	Sign(b, signer)
	return b
}

// A trusted validator's replica takes no block another validator proposed, by any path: not a
// proposal it would sign (ForeignProposer, asked after ValidateProposal), not a committed block,
// and not a taller fork offered to Reconcile. The
// refusal names the other proposer. Positive controls: its own block appends, and the same taller
// fork IS adopted by a replica without the setting (the ablation: drop the refusal and the reorg
// happens).
func TestSoleProposerRefusesAnotherValidatorsBlockByEveryPath(t *testing.T) {
	s := newSoleWorld(t, true)
	otherID := idOf(s.other)
	o1 := s.by(s.other, s.g.Hash(), 1, 11)
	o2 := s.by(s.other, o1.Hash(), 2, 12)

	assertForeign := func(path string, err error) {
		t.Helper()
		var fe *ForeignProposerError
		if !errors.Is(err, ErrForeignProposer) || !errors.As(err, &fe) {
			t.Fatalf("%s: got %v, want ErrForeignProposer", path, err)
		}
		if fe.Proposer != otherID {
			t.Fatalf("%s: names %s, want the other validator %s", path, fe.Proposer, otherID)
		}
	}
	// ValidateProposal is the network's rule and stays clean; the node asks ForeignProposer after it.
	if err := s.c.ValidateProposal(o1); err != nil {
		t.Fatalf("setup: the other validator's block must pass the network's own checks: %v", err)
	}
	assertForeign("ForeignProposer", s.c.ForeignProposer(o1))
	assertForeign("Append", s.c.Append(*o1))
	if s.c.Len() != 1 {
		t.Fatalf("a refused block was applied: len %d, want 1", s.c.Len())
	}

	own := s.by(s.prop, s.g.Hash(), 1, 1)
	if err := s.c.ValidateProposal(own); err != nil {
		t.Fatalf("control: own proposal refused: %v", err)
	}
	if err := s.c.ForeignProposer(own); err != nil {
		t.Fatalf("control: own proposal reported as another validator's: %v", err)
	}
	if err := s.c.Append(*own); err != nil {
		t.Fatalf("control: own block refused: %v", err)
	}
	head, _ := s.c.Head()

	adopted, err := s.c.Reconcile([]Block{*s.g, *o1, *o2})
	assertForeign("Reconcile", err)
	if adopted {
		t.Fatal("Reconcile adopted another validator's fork")
	}
	if h, _ := s.c.Head(); h != head {
		t.Fatal("the head moved: the trusted replica was reorged onto another validator's fork")
	}

	// Ablation: the same replica without the setting takes the taller fork.
	a := newSoleWorld(t, false)
	if err := a.c.Append(*own); err != nil {
		t.Fatalf("ablation setup: %v", err)
	}
	adopted, err = a.c.Reconcile([]Block{*a.g, *o1, *o2})
	if err != nil || !adopted {
		t.Fatalf("ablation: without the sole-proposer refusal the taller fork must be adopted, got adopted=%v err=%v", adopted, err)
	}
	if h, _ := a.c.Head(); h != o2.Hash() {
		t.Fatal("ablation: the head is not the other validator's block after the reorg")
	}
}

// A forged block names no one: the refusal runs after the block's own checks, so a block whose
// proposer signature fails is refused for that and never reported as another validator. The
// positive control is the same block, correctly signed, which is reported.
func TestSoleProposerForgedBlockNamesNoOne(t *testing.T) {
	s := newSoleWorld(t, true)
	forged := s.by(s.other, s.g.Hash(), 1, 21)
	forged.ProposerSig = append([]byte(nil), forged.ProposerSig...)
	forged.ProposerSig[len(forged.ProposerSig)/2] ^= 0xff
	for path, err := range map[string]error{
		"ValidateProposal": s.c.ValidateProposal(forged),
		"Append":           s.c.Append(*forged),
	} {
		if err == nil {
			t.Fatalf("%s: a forged block was accepted", path)
		}
		if errors.Is(err, ErrForeignProposer) {
			t.Fatalf("%s: a forged block was reported as another validator: %v", path, err)
		}
	}
	if _, err := s.c.Reconcile([]Block{*s.g, *forged}); err == nil || errors.Is(err, ErrForeignProposer) {
		t.Fatalf("Reconcile: forged fork gave %v, want a validation error that names no one", err)
	}

	signed := s.by(s.other, s.g.Hash(), 1, 21)
	if err := s.c.ValidateProposal(signed); err != nil {
		t.Fatalf("control: the correctly signed block must pass the network's checks: %v", err)
	}
	if err := s.c.ForeignProposer(signed); !errors.Is(err, ErrForeignProposer) {
		t.Fatalf("control: the correctly signed block gave %v, want ErrForeignProposer", err)
	}
}

// The commit path for a v5 block does not run ValidateProposal (ValidateCommitV5 is its own
// composition), so Append carries the refusal itself. A v5 block by another proposer is refused
// at Append and leaves the replica as it was; the control is the same height minted by the sole
// proposer, which commits.
func TestSoleProposerRefusesAnotherValidatorsV5Commit(t *testing.T) {
	c, keys := era4AnchorChain(t, 1, 1)
	c.SetSoleProposer(idOf(keys[0]))
	other := mintNext4(t, c, []*hybridsig.PrivateKey{keys[1], keys[0], keys[2], keys[3]})
	if other.Version != BlockVersionWitnessable {
		t.Fatalf("setup: want a v5 block, got v%d", other.Version)
	}
	err := c.Append(*other)
	var fe *ForeignProposerError
	if !errors.As(err, &fe) || fe.Proposer != idOf(keys[1]) {
		t.Fatalf("Append of another proposer's v5 block: got %v, want ErrForeignProposer naming it", err)
	}
	if c.Len() != 1 {
		t.Fatalf("a refused v5 block was applied: len %d", c.Len())
	}
	mustAppend(t, c, mintNext4(t, c, keys))
}
