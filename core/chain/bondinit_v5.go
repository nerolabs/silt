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

// v5ValidateBondInits mirrors Chain.validateBondInits over a StateView.
func v5ValidateBondInits(v StateView, b *Block) (FloorBoxOutcome, error) {
	if len(b.BondInits) == 0 {
		return Accept, nil
	}
	if !v.StackedActive(b.Height) {
		return Reject, validateBondInitsInactive(b)
	}
	p := v.Params()
	beacon, bav := v.Beacon()
	if bav == NoWitness {
		return IndeterminateTrustlessly, stall("beacon (stacked init)")
	}
	// A Prove reads its challenge milestone; an unwitnessed one stalls, and the transition sees only
	// milestones the view proved present or absent.
	milestones := map[uint64]Milestone{}
	env := bondInitEnv{
		chainID: v.Head().ChainID, minBond: p.MinBond, minBondBytes: p.MinBondBytes,
		verifyLayer: v.VerifyLayer, strict: p.StrictPayloads, beaconMs: beacon.Ms,
		milestone: func(ms uint64) (Milestone, bool) { m, ok := milestones[ms]; return m, ok },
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
		if e.IsProve() && av == Present {
			m, ok, mav := v.MilestoneOf(rec.ChalMs)
			if mav == NoWitness {
				return IndeterminateTrustlessly, stall("milestone[" + fmt.Sprint(rec.ChalMs) + "] (stacked init)")
			}
			if ok {
				milestones[rec.ChalMs] = m
			}
		}
		if _, err := bondInitNext(env, rec, av == Present, e, b.Height, b.Prev); err != nil {
			return Reject, err
		}
	}
	return Accept, nil
}
