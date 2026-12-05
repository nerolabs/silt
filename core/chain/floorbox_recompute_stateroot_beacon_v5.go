package chain

// Class BC: the floor-box recompute of the init-challenge beacon (beacon.go). It reproduces
// Chain.applyBeacon from witnessed pre-state: the beacon state, the proposer's onion and the
// milestone at the prune floor (each a changed-leaf witness verified against prevStateRoot, served
// on every beacon block whether or not it changes), and, when a reveal is counted, the governing
// set's committed weights (BeaconWeights, complete per the set's digest root) for the milestone
// threshold. It runs beaconNext, the one definition, and emits the leaves that change.
//
// A reveal is counted iff the block carries one: validity (beaconNext through the view) already
// required that only the height's round-0 designee carries one, so the recompute needs no
// ranking. The governing set matters only for the threshold.

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// ErrRecomputeBeacon: the recompute could not establish the beacon's pre-state.
var ErrRecomputeBeacon = errors.New("chain: floor-box beacon recompute could not establish its pre-state")

func beaconKey() []byte               { return statehash.Key(tagBeacon, nil) }
func onionKey(id ports.NodeID) []byte { return statehash.Key(tagOnion, id[:]) }
func milestoneKey(ms uint64) []byte   { return statehash.Key(tagMilestone, milestoneRawKey(ms)) }

// beaconReadKeys are the beacon leaves a block's recompute reads, given the provider's pre-state:
// the beacon, the proposer's onion, the milestone at the floor, and every Prove's challenge
// milestone (class BI reads it). Served whether or not they change.
func beaconReadKeys(c *Chain, b Block) [][]byte {
	if !c.beaconActive(b.Height) {
		return nil
	}
	keys := [][]byte{beaconKey(), onionKey(b.ProposerID()), milestoneKey(c.beacon.MsFloor)}
	for _, e := range b.BondInits {
		if rec, ok := c.bondInit[e.ValidatorID()]; ok && e.IsProve() {
			keys = append(keys, milestoneKey(rec.ChalMs))
		}
	}
	return keys
}

// resolveWitnessed reads a pre-state leaf from its witness: (value, present).
func resolveWitnessed(prevStateRoot ports.Hash, witByKey map[string]*StateRootChangedLeafWitness, key []byte) ([]byte, bool, error) {
	wit, ok := witByKey[string(key)]
	if !ok {
		return nil, false, fmt.Errorf("%w: no witness for %x", ErrRecomputeBeacon, key)
	}
	res := statehash.Resolve(prevStateRoot, key, wit.OldValue, wit.Proof)
	switch {
	case res.IsProvenPresent():
		return wit.OldValue, true, nil
	case res.IsProvenAbsent():
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("%w: the witness for %x does not verify against the pre-state root", ErrRecomputeBeacon, key)
}

// beaconPreState is the witnessed beacon state (the zero state when absent).
func beaconPreState(prevStateRoot ports.Hash, witByKey map[string]*StateRootChangedLeafWitness) (BeaconState, error) {
	raw, ok, err := resolveWitnessed(prevStateRoot, witByKey, beaconKey())
	if err != nil || !ok {
		return BeaconState{}, err
	}
	st, ok := decodeBeaconState(raw)
	if !ok {
		return BeaconState{}, fmt.Errorf("%w: the committed beacon state is not canonical", ErrRecomputeBeacon)
	}
	return st, nil
}

// witnessedMilestone reads a closed milestone (ok=false when proven absent).
func witnessedMilestone(prevStateRoot ports.Hash, witByKey map[string]*StateRootChangedLeafWitness, ms uint64) (Milestone, bool, error) {
	raw, ok, err := resolveWitnessed(prevStateRoot, witByKey, milestoneKey(ms))
	if err != nil || !ok {
		return Milestone{}, false, err
	}
	m, ok := decodeMilestone(raw)
	if !ok {
		return Milestone{}, false, fmt.Errorf("%w: committed milestone %d is not canonical", ErrRecomputeBeacon, ms)
	}
	return m, true, nil
}

// beaconRecomputeGoverning is beaconGoverning over witnesses: anchors (one each) before the
// hand-off, else the frozen epoch set or the qualified set from BeaconWeights, complete per the
// anchored digest set; slashed members, per the anchored slashed set, never count.
func (c *Chain) beaconRecomputeGoverning(prevStateRoot ports.Hash, b Block, w StateRootWitness, pre stateRootHandoffPre) (map[ports.NodeID]int64, error) {
	byTag := digestWitnessesByTag(w.DigestPreSets)
	slashed, err := anchoredPreSet(byTag, tagSlashedRoot, prevStateRoot)
	if err != nil {
		return nil, err
	}
	mature := c.epochsEnabled() && pre.matureEpoch
	handedOff := pre.everMature
	if c.epochsEnabled() {
		handedOff = pre.matureEpoch
	}
	gov := map[ports.NodeID]int64{}
	if !mature && len(c.cfg.Anchors) > 0 && !handedOff {
		for id := range c.cfg.Anchors {
			if _, s := slashed[id]; !s {
				gov[id] = 1
			}
		}
		return gov, nil
	}
	if mature && c.cfg.LivenessRecoveryHeight != 0 && b.Height == c.cfg.LivenessRecoveryHeight {
		return nil, fmt.Errorf("%w: the liveness-recovery boundary's governing set is not reproduced here", ErrRecomputeBeacon)
	}
	tag, digest := tagQualified, tagQualifiedRoot
	if mature {
		tag, digest = tagEpochSet, tagEpochSetRoot
	}
	members, err := anchoredPreSet(byTag, digest, prevStateRoot)
	if err != nil {
		return nil, err
	}
	got := map[ports.NodeID]int64{}
	for _, m := range w.BeaconWeights {
		if _, ok := members[m.ID]; !ok {
			return nil, fmt.Errorf("%w: beacon weight for %s, not a member", ErrRecomputeBeacon, m.ID)
		}
		if !statehash.Resolve(prevStateRoot, statehash.Key(tag, m.ID[:]), statehash.EncodeInt64(m.Size), m.Proof).IsProvenPresent() {
			return nil, fmt.Errorf("%w: beacon weight for %s does not verify", ErrRecomputeBeacon, m.ID)
		}
		got[m.ID] = m.Size
	}
	if len(got) != len(members) {
		return nil, fmt.Errorf("%w: %d of %d governing weights witnessed", ErrRecomputeBeacon, len(got), len(members))
	}
	for id, wt := range got {
		if _, s := slashed[id]; !s {
			gov[id] = wt
		}
	}
	return gov, nil
}

// beaconWrites is class BC: the beacon, onion and milestone leaves the block changes.
func (c *Chain) beaconWrites(prevStateRoot ports.Hash, b Block, w StateRootWitness, witByKey map[string]*StateRootChangedLeafWitness, pre stateRootHandoffPre) ([]stateRootWrite, error) {
	if !c.beaconActive(b.Height) {
		return nil, nil
	}
	st, err := beaconPreState(prevStateRoot, witByKey)
	if err != nil {
		return nil, err
	}
	pid := b.ProposerID()
	in := beaconInputs{state: st, proposer: pid}
	raw, has, err := resolveWitnessed(prevStateRoot, witByKey, onionKey(pid))
	if err != nil {
		return nil, err
	}
	if has {
		o, ok := decodeOnionState(raw)
		if !ok {
			return nil, fmt.Errorf("%w: the committed onion of %s is not canonical", ErrRecomputeBeacon, pid)
		}
		in.onion, in.hasOnion = o, true
	}
	if in.floor, in.hasFloor, err = witnessedMilestone(prevStateRoot, witByKey, st.MsFloor); err != nil {
		return nil, err
	}
	if b.Reveal != nil {
		in.designee = pid // validity already required that only the round-0 designee reveals
		if in.governing, err = c.beaconRecomputeGoverning(prevStateRoot, b, w, pre); err != nil {
			return nil, err
		}
	}
	d, err := beaconNext(in, &b)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRecomputeBeacon, err)
	}
	var out []stateRootWrite
	if before, after := encodeBeaconLeaf(st), encodeBeaconLeaf(d.state); string(before) != string(after) {
		out = append(out, stateRootWrite{key: beaconKey(), newValue: after})
	}
	if d.writeOnion {
		out = append(out, stateRootWrite{key: onionKey(pid), newValue: encodeCanon(d.onion)})
	}
	if d.closed != nil {
		out = append(out, stateRootWrite{key: milestoneKey(d.closedIdx), newValue: encodeCanon(*d.closed)})
	}
	if d.pruned {
		out = append(out, stateRootWrite{key: milestoneKey(d.prunedIdx), newValue: nil})
	}
	return out, nil
}

// encodeBeaconLeaf is the beacon leaf's value: nil (no leaf) for the zero state.
func encodeBeaconLeaf(s BeaconState) []byte {
	if s.isZero() {
		return nil
	}
	return encodeCanon(s)
}
