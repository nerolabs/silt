package chain

// Class ID (strict-payloads networks): the floor-box recompute of the stacked-plot reap index
// (initDue) and of the reap itself. It mirrors Chain.reindexInit and Chain.sweepInits exactly:
// each class BI transition moves its identity between reap heights, and at the end of the block
// every record still indexed at b.Height is removed (or shrunk to its earlier finished bond).
// Every bucket's pre-state member list is verified against prevStateRoot (an empty list must be
// proven absent), and each reaped record's pre-state value comes from its changed-leaf witness,
// which the fold verifies; a short, padded or forged list stalls.

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// ErrRecomputeInitDue: the recompute could not establish an initDue bucket's pre-state.
var ErrRecomputeInitDue = errors.New("chain: floor-box reap-index recompute could not establish its pre-state")

func initDueKey(h uint64) []byte {
	var hk [8]byte
	binary.BigEndian.PutUint64(hk[:], h)
	return statehash.Key(tagInitDue, hk[:])
}

func (c *Chain) initDueWrites(prevStateRoot ports.Hash, b Block, w StateRootWitness, witByKey map[string]*StateRootChangedLeafWitness, trans []biTransition) ([]stateRootWrite, error) {
	// Anchor every supplied bucket.
	pre := map[uint64]map[ports.NodeID]struct{}{}
	for _, bk := range w.InitBuckets {
		key := initDueKey(bk.DueHeight)
		if len(bk.PreMembers) == 0 {
			if !statehash.Resolve(prevStateRoot, key, nil, bk.Proof).IsProvenAbsent() {
				return nil, fmt.Errorf("%w: initDue[%d] claimed empty but not proven absent", ErrRecomputeInitDue, bk.DueHeight)
			}
		} else if !statehash.Resolve(prevStateRoot, key, dueBucketMTHFromSlice(bk.PreMembers), bk.Proof).IsProvenPresent() {
			return nil, fmt.Errorf("%w: initDue[%d] members do not verify", ErrRecomputeInitDue, bk.DueHeight)
		}
		set := map[ports.NodeID]struct{}{}
		for _, id := range bk.PreMembers {
			set[id] = struct{}{}
		}
		pre[bk.DueHeight] = set
	}
	post := map[uint64]map[ports.NodeID]struct{}{}
	bucket := func(h uint64) (map[ports.NodeID]struct{}, error) {
		if s, ok := post[h]; ok {
			return s, nil
		}
		p, ok := pre[h]
		if !ok {
			return nil, fmt.Errorf("%w: no witness for initDue[%d]", ErrRecomputeInitDue, h)
		}
		s := make(map[ports.NodeID]struct{}, len(p))
		for id := range p {
			s[id] = struct{}{}
		}
		post[h] = s
		return s, nil
	}
	// Reindex, as apply does after each transition.
	for _, t := range trans {
		if t.existed {
			if h, ok := t.old.reapHeight(); ok {
				s, err := bucket(h)
				if err != nil {
					return nil, err
				}
				delete(s, t.id)
			}
		}
		if h, ok := t.next.reapHeight(); ok {
			s, err := bucket(h)
			if err != nil {
				return nil, err
			}
			s[t.id] = struct{}{}
		}
	}
	// Reap what is still indexed at this height.
	due, err := bucket(b.Height)
	if err != nil {
		return nil, err
	}
	var out []stateRootWrite
	for id := range due {
		key := bondInitKey(id)
		wit, ok := witByKey[string(key)]
		if !ok {
			return nil, fmt.Errorf("%w: no witness for reaped record %x", ErrRecomputeInitDue, key)
		}
		rec, ok := decodeBondInitRec(wit.OldValue)
		if !ok {
			return nil, fmt.Errorf("%w: reaped record %x is not canonical", ErrRecomputeInitDue, key)
		}
		if rec.Final != (ports.Hash{}) {
			out = append(out, stateRootWrite{key: key, newValue: encodeBondInitRec(finishedOnly(rec))})
		} else {
			out = append(out, stateRootWrite{key: key, newValue: nil})
		}
	}
	for id := range due {
		delete(due, id)
	}
	// Bucket leaves: every bucket that changed.
	for h, s := range post {
		p := pre[h]
		if idSetsEqual(p, s) {
			continue
		}
		if len(s) == 0 {
			out = append(out, stateRootWrite{key: initDueKey(h), newValue: nil})
		} else {
			out = append(out, stateRootWrite{key: initDueKey(h), newValue: dueBucketMTH(s)})
		}
	}
	return out, nil
}
