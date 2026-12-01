package chain

// The floor-box side of stacked-plot initialization (bondinit.go): the StateView reads and the
// composition's mirror of validateBondInits. Both go through bondInitNext, the one transition.

import (
	"bytes"
	"fmt"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/ports"
)

// decodeBondInitRec decodes a committed record and requires the encoding to be canonical, so a
// leaf has exactly one decoding.
func decodeBondInitRec(raw []byte) (BondInitRec, bool) {
	var r BondInitRec
	if err := cbor.Unmarshal(raw, &r); err != nil {
		return BondInitRec{}, false
	}
	if !bytes.Equal(encodeBondInitRec(r), raw) {
		return BondInitRec{}, false
	}
	return r, true
}

// stackAncestorWindow is how many ancestors a Prove's challenge can reach back: the challenge
// blocks are at most stackChalBlocks + stackProveWindow − 1 below the block being validated.
const stackAncestorWindow = stackChalBlocks + stackProveWindow

// v5ValidateBondInits mirrors Chain.validateBondInits over a StateView.
func v5ValidateBondInits(v StateView, b *Block) (FloorBoxOutcome, error) {
	if len(b.BondInits) == 0 {
		return Accept, nil
	}
	if !v.StackedActive(b.Height) {
		return Reject, validateBondInitsInactive(b)
	}
	var anc []ports.Hash
	nonceAt := func(x uint64) (uint64, bool) {
		if x >= b.Height {
			return 0, false
		}
		i := b.Height - 1 - x
		if i >= uint64(len(anc)) {
			return 0, false
		}
		return BondRegNonce(anc[i]), true
	}
	for _, e := range b.BondInits {
		if e.IsProve() {
			hs, av := v.Ancestors(stackAncestorWindow)
			if av != Present {
				return IndeterminateTrustlessly, stall(fmt.Sprintf("ancestors(%d) (stacked-init challenge)", stackAncestorWindow))
			}
			anc = hs
			break
		}
	}
	p := v.Params()
	env := bondInitEnv{
		chainID: v.Head().ChainID, minBond: p.MinBond, minBondBytes: p.MinBondBytes,
		nonceAt: nonceAt, verifyLayer: v.VerifyLayer,
	}
	// Shed layer proofs: the same pruned-tolerance rule as v5ValidateBondRegs (the node's
	// trustFloor rule, read through the view; NoWitness stalls rather than inventing a floor).
	if b.HeavyProofsShed() {
		tolerated, av := v.PrunedTolerated(b.Height)
		if av != Present {
			return IndeterminateTrustlessly, fmt.Errorf("%w: pruned block at height %d, no view of the pruned-tolerance rule", ErrViewNoWitness, b.Height)
		}
		if !tolerated {
			return Reject, fmt.Errorf("%w: pruned block at height %d", ErrPrunedAboveHorizon, b.Height)
		}
		env.shed = true
	}
	seen := make(map[ports.NodeID]bool, len(b.BondInits))
	for _, e := range b.BondInits {
		id := e.ValidatorID()
		if seen[id] {
			return Reject, fmt.Errorf("%w: validator %s has two steps in one block", ErrBondInit, id)
		}
		seen[id] = true
		slashed, av := v.Slashed(id)
		if av == NoWitness {
			return IndeterminateTrustlessly, stall("slashed[" + id.String() + "] (stacked init)")
		}
		if slashed {
			return Reject, fmt.Errorf("%w: validator %s is slashed", ErrBondInit, id)
		}
		rec, av := v.BondInitOf(id)
		if av == NoWitness {
			return IndeterminateTrustlessly, stall("bondInit[" + id.String() + "]")
		}
		if _, err := bondInitNext(env, rec, av == Present, e, b.Height); err != nil {
			return Reject, err
		}
	}
	return Accept, nil
}
