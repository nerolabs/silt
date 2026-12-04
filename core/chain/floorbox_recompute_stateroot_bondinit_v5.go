package chain

// Class BI (stacked-plot initialization) of the floor-box state-root recompute: the bondInit
// leaf writes a block's BondInits produce, derived from the payload and the pre-state records,
// which are verified against prevStateRoot. It mirrors Chain.applyBondInits exactly: the same
// transition (bondInitNext), the same identity order, and the same skip of a step the transition
// refuses (validation has already refused such a block, so the skip is never taken on an accepted
// one; mirroring it keeps the two functions equal on every input).

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// ErrRecomputeBondInit: the recompute could not establish a bondInit pre-state.
var ErrRecomputeBondInit = errors.New("chain: floor-box bond-init recompute could not establish its pre-state")

func bondInitKey(id ports.NodeID) []byte { return statehash.Key(tagBondInit, id[:]) }

// bondInitReadKeys are the leaves class BI reads and may write for block b: one per identity
// with a step in the block.
func bondInitReadKeys(b Block) [][]byte {
	if len(b.BondInits) == 0 {
		return nil
	}
	seen := map[ports.NodeID]bool{}
	var keys [][]byte
	for _, e := range b.BondInits {
		if id := e.ValidatorID(); !seen[id] {
			seen[id] = true
			keys = append(keys, bondInitKey(id))
		}
	}
	return keys
}

// bondInitWrites derives class BI's writes for block b.
func (c *Chain) bondInitWrites(prevStateRoot ports.Hash, b Block, witByKey map[string]*StateRootChangedLeafWitness) ([]stateRootWrite, error) {
	if len(b.BondInits) == 0 {
		return nil, nil
	}
	es := append([]BondInit(nil), b.BondInits...)
	slices.SortFunc(es, func(x, y BondInit) int {
		a, b := x.ValidatorID(), y.ValidatorID()
		return bytes.Compare(a[:], b[:])
	})
	// Own-cfg bond floors only: the step was verified at validation, so the recompute, like apply,
	// only transitions. It reads no box-own state (no chain id, no history, no verifier).
	env := bondInitEnv{minBond: c.cfg.MinBond, minBondBytes: c.cfg.MinBondBytes, shed: true, strict: c.cfg.StrictPayloads}
	var out []stateRootWrite
	for _, e := range es {
		id := e.ValidatorID()
		key := bondInitKey(id)
		wit, ok := witByKey[string(key)]
		if !ok {
			return nil, fmt.Errorf("%w: no witness for %x", ErrRecomputeBondInit, key)
		}
		res := statehash.Resolve(prevStateRoot, key, wit.OldValue, wit.Proof)
		var rec BondInitRec
		exists := false
		switch {
		case res.IsProvenPresent():
			r, ok := decodeBondInitRec(wit.OldValue)
			if !ok {
				return nil, fmt.Errorf("%w: committed record %x is not canonical", ErrRecomputeBondInit, key)
			}
			rec, exists = r, true
		case res.IsProvenAbsent():
		default:
			return nil, fmt.Errorf("%w: the witness for %x does not verify against the pre-state root", ErrRecomputeBondInit, key)
		}
		next, err := bondInitNext(env, rec, exists, e, b.Height, b.Prev)
		if err != nil {
			continue // mirrors applyBondInits
		}
		out = append(out, stateRootWrite{key: key, newValue: encodeBondInitRec(next)})
	}
	return out, nil
}
