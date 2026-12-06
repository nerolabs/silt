package chain

// The floor-box mirror of the init-challenge beacon's validity rule (beacon.go): the same pure
// transition, beaconNext, over inputs read through a StateView. Every input is a committed leaf or
// own config, so a box decides exactly as a node does, or stalls on a read it cannot witness.

import (
	"fmt"

	"github.com/nerolabs/silt/ports"
)

// v5BeaconGoverning mirrors Chain.beaconGoverning: the frozen epoch set in a mature epoch, the
// anchors (one each) before the hand-off, otherwise the qualified bonded set; never a slashed id.
func v5BeaconGoverning(v StateView, h uint64) (map[ports.NodeID]int64, FloorBoxOutcome, error) {
	var base map[ports.NodeID]int64
	mature, out, err := v5MatureEpochRegime(v)
	if out != Accept {
		return nil, out, err
	}
	p := v.Params()
	switch {
	case mature:
		set, out, err := v5EffectiveEpochSet(v, h)
		if out != Accept {
			return nil, out, err
		}
		base = set
	default:
		handedOff, out, err := v5HandedOff(v)
		if out != Accept {
			return nil, out, err
		}
		if len(p.Anchors) > 0 && !handedOff {
			base = make(map[ports.NodeID]int64, len(p.Anchors))
			for id := range p.Anchors {
				base[id] = 1
			}
		} else {
			q, av := v.Qualified()
			if av != Present {
				return nil, IndeterminateTrustlessly, stall("qualified (whole set, beacon governing)")
			}
			base = countedWeights(p.Anchors, q) // counted, as Chain.beaconGoverningBase
		}
	}
	gov := make(map[ports.NodeID]int64, len(base))
	for id, w := range base {
		slashed, av := v.Slashed(id)
		if av == NoWitness {
			return nil, IndeterminateTrustlessly, stall("slashed[" + id.String() + "] (beacon governing)")
		}
		if !slashed {
			gov[id] = w
		}
	}
	return gov, Accept, nil
}

// v5BeaconInputs mirrors Chain.beaconInputsFor over a view.
func v5BeaconInputs(v StateView, b *Block) (beaconInputs, FloorBoxOutcome, error) {
	gov, out, err := v5BeaconGoverning(v, b.Height)
	if out != Accept {
		return beaconInputs{}, out, err
	}
	st, av := v.Beacon()
	if av == NoWitness {
		return beaconInputs{}, IndeterminateTrustlessly, stall("beacon")
	}
	in := beaconInputs{state: st, proposer: b.ProposerID(), governing: gov}
	if order := designeeOrder(st.R, b.Height, gov); len(order) > 0 {
		in.designee = order[0]
	}
	var oav Availability
	in.onion, in.hasOnion, oav = v.OnionOf(in.proposer)
	if oav == NoWitness {
		return beaconInputs{}, IndeterminateTrustlessly, stall("onion[" + in.proposer.String() + "]")
	}
	var fav Availability
	in.floor, in.hasFloor, fav = v.DrawOf(st.DrawFloor)
	if fav == NoWitness {
		return beaconInputs{}, IndeterminateTrustlessly, stall(fmt.Sprintf("draw[%d] (beacon floor)", st.DrawFloor))
	}
	in.window = drawWindow(v.Params().Config)
	return in, Accept, nil
}

// v5BeaconActive mirrors Chain.beaconActive.
func v5BeaconActive(v StateView, h uint64) bool { return v.Objective() && v.StackedActive(h) }

// v5ValidateBeacon mirrors Chain.validateBeacon.
func v5ValidateBeacon(v StateView, b *Block) (FloorBoxOutcome, error) {
	if !v5BeaconActive(v, b.Height) {
		if b.Reveal != nil || b.OnionTip != nil || b.Timestamp != 0 {
			return Reject, fmt.Errorf("%w: beacon fields at height %d, before the beacon is active", ErrBeacon, b.Height)
		}
		return Accept, nil
	}
	in, out, err := v5BeaconInputs(v, b)
	if out != Accept {
		return out, err
	}
	if _, err := beaconNext(in, b); err != nil {
		return Reject, err
	}
	return Accept, nil
}

// v5EmptyBlockRefused mirrors Chain.emptyBlock: P5, the non-empty rule, with the beacon's
// exception read through the view.
func v5EmptyBlockRefused(v StateView, b *Block) (bool, FloorBoxOutcome, error) {
	if !emptyOfWork(b) {
		return false, Accept, nil
	}
	if !v5BeaconActive(v, b.Height) {
		return true, Accept, nil
	}
	in, out, err := v5BeaconInputs(v, b)
	if out != Accept {
		return false, out, err
	}
	return emptyBlockRefused(b, true, in), Accept, nil
}
