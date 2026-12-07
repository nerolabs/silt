package chain

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/ports"
)

// A trusted network (-min-rep 0) runs exactly one validator. Its replica is set to that
// validator's own ID, and from then on it takes no block proposed by anyone else: not as a
// proposal it would sign, not as a committed block, and not inside a fork offered to Reconcile.
// Two trusted validators each commit their own blocks, and without this the one with the higher
// head hash would be reorged onto the other's history. Refusing keeps every trusted validator's
// chain its own; the node reports the other validator so the operator can remove it.
//
// It is replica-local policy, not consensus: no genesis field carries it, a follower never sets it,
// and the validator's own persisted history replays without it (Reload).

// ErrForeignProposer is the refusal of a block proposed by another validator on a sole-proposer
// replica. The error is a *ForeignProposerError, which names the proposer.
var ErrForeignProposer = errors.New("chain: block proposed by another validator; a trusted network runs one validator")

// ForeignProposerError names the other validator. It is returned only for a block whose own
// checks passed (ancestry to this replica and the proposer signature), so a forged block can
// never name someone.
type ForeignProposerError struct {
	Proposer ports.NodeID
	Height   uint64
}

func (e *ForeignProposerError) Error() string {
	return fmt.Sprintf("%v: proposer %s at height %d", ErrForeignProposer, e.Proposer, e.Height)
}

func (e *ForeignProposerError) Is(target error) bool { return target == ErrForeignProposer }

// SetSoleProposer makes this replica refuse any block not proposed by id.
func (c *Chain) SetSoleProposer(id ports.NodeID) {
	c.soleProposer = id
	c.soleProposerSet = true
}

// SoleProposer reports the ID set by SetSoleProposer.
func (c *Chain) SoleProposer() (ports.NodeID, bool) { return c.soleProposer, c.soleProposerSet }

// foreignProposer is the refusal for b on a sole-proposer replica, or nil.
func (c *Chain) foreignProposer(b *Block) error {
	if !c.soleProposerSet || b.Height == 0 {
		return nil
	}
	if p := b.ProposerID(); p != c.soleProposer {
		return &ForeignProposerError{Proposer: p, Height: b.Height}
	}
	return nil
}
