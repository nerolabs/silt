package chain

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/ports"
)

// A trusted network (-min-rep 0) runs exactly one validator, and its genesis names it
// (Config.SoleProposer, ConsensusParams key 34). Off objective, a block proposed by anyone else is
// invalid on every replica: proposerQualifiedAt refuses it, so ValidateProposal, ValidateCommit,
// Append, Reconcile and the v5 composition (v5RequireProposerQualified) all do.
//
// Why it is a validity rule and not a node's own policy: a trusted network needs no attestation
// (-quorum 0) and has no finality gate, and -min-rep 0 qualifies every key. Without the name, any
// key that reaches a follower could push it a block, or offer it a taller fork that fork choice
// adopts. With it, every role (validator, follower, floor box) refuses the same blocks.
//
// The refusal is a *ForeignProposerError naming the proposer, so the node can report another
// validator (node/othervalidator.go). Every path checks the proposer's signature before it asks
// whether the proposer qualifies, so a forged block names no one.

// ErrForeignProposer is the refusal of a block proposed by someone other than the validator a
// trusted network's genesis names. The error is a *ForeignProposerError, which names the proposer.
var ErrForeignProposer = errors.New("chain: block proposed by another validator; this trusted network's genesis names a different one")

// ForeignProposerError names the other proposer.
type ForeignProposerError struct {
	Proposer ports.NodeID
	Height   uint64
}

func (e *ForeignProposerError) Error() string {
	return fmt.Sprintf("%v: proposer %s at height %d", ErrForeignProposer, e.Proposer, e.Height)
}

func (e *ForeignProposerError) Is(target error) bool { return target == ErrForeignProposer }

// SoleProposer reports the validator this network's config names, and whether it names one.
func (c *Chain) SoleProposer() (ports.NodeID, bool) {
	return c.cfg.SoleProposer, c.cfg.SoleProposer != (ports.NodeID{})
}

// foreignProposerID reports whether id is not the validator a trusted network names. It is false
// on a network that names no one, and on an objective network, where the field is never set.
func (c *Chain) foreignProposerID(id ports.NodeID) bool {
	sole, named := c.SoleProposer()
	return named && id != sole
}

// ErrTrustedGenesisUnnamed is a trusted network's genesis that names no validator: one minted
// before the field existed. Such a network accepts a block or a fork from any key that reaches it,
// so a node refuses to found it, join it or restart on it.
var ErrTrustedGenesisUnnamed = errors.New("chain: this trusted network's genesis names no validator (it predates -sole-proposer), " +
	"so any key that reaches a node could propose its blocks. Start a new trusted network with this release; its genesis names the validator")

// ErrSoleProposerOnObjective is an objective network's genesis that names a sole proposer. An
// objective network's proposers are its bonded validators, and the field is read only off
// objective, so naming one would commit a rule nobody applies.
var ErrSoleProposerOnObjective = errors.New("chain: an objective network's genesis names no sole proposer; only a trusted network (-min-rep 0) does")

// TrustedGenesisNamesValidator checks a genesis's committed params against the sole-proposer rule:
// a trusted network (no bond floor, or no params at all) must name its validator, and an objective
// network must not name one.
func TrustedGenesisNamesValidator(p *ConsensusParams) error {
	switch {
	case p == nil:
		return ErrTrustedGenesisUnnamed
	case p.MinBond > 0 && p.SoleProposer != nil:
		return ErrSoleProposerOnObjective
	case p.MinBond == 0 && p.SoleProposer == nil:
		return ErrTrustedGenesisUnnamed
	}
	return nil
}
