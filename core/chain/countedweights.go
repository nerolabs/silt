package chain

import (
	"math/bits"

	"github.com/nerolabs/silt/ports"
)

// ANDREW'S 4 DEC RULE, IN THE CHAIN (approved by the council, 6 Dec 2026): after the hand-off the
// genesis anchors' combined weight counts for under a third of any set a quorum is measured over.
//
// countedWeights is the ONE function every post-hand-off quorum sum reads its weights through:
//   - the freeze (rotateEpoch), so the frozen epochSet holds counted weight, and with it the
//     commit quorum (requireEpochWeightQuorum), the round-change catch-up (RoundCatchupMet), the
//     liveness diagnostic (BoundaryLivenessFloorLost), the three activation tallies and the light
//     client's epoch records;
//   - the liveness-recovery boundary, which validates against the live qualified set
//     (effectiveEpochSet), and the freeze at that boundary;
//   - the de-maturation super-quorum over the live bonded set (requireDeMatureSuperQuorum).
//
// The floor box calls the same function at the same three places (rotateOps, v5EffectiveEpochSet,
// v5RequireDeMatureSuperQuorum).
//
// The rule. With A the anchors' raw weight in the set and S everyone else's, the anchors count for
// A′ with 2A′ < S, so 3A′ < A′ + S: under a third of the counted total. When 2A < S already, nothing
// changes. Otherwise each anchor counts ⌊wᵢ × Cap / A⌋ with Cap = ⌊(S − 1)/2⌋ (0 when S = 0):
// proportional, so the anchors keep their ratios, and the floors keep the sum at or under Cap.
//
// It binds only the genesis anchor IDs. Any other identity counts at its full bond, whoever runs it.
//
// Membership is not weight. An anchor whose counted weight floors to zero stays in the set: rule
// (i)'s anchor majority and every membership test (may attest, may propose) read the set's keys;
// only the sums read the counted values.
//
// Overflow. wᵢ × Cap can reach about 2^85 in bonded bytes (a 1 TiB bond times tens of TiB), so the
// product is taken in 128 bits (bits.Mul64) and divided back (bits.Div64). wᵢ ≤ A makes the quotient
// at most Cap, so the high word is always below A and Div64 never panics.
func countedWeights(anchors map[ports.NodeID]bool, set map[ports.NodeID]int64) map[ports.NodeID]int64 {
	out := make(map[ports.NodeID]int64, len(set))
	var a, s uint64
	for id, w := range set {
		out[id] = w
		if w <= 0 {
			continue
		}
		if anchors[id] {
			a += uint64(w)
		} else {
			s += uint64(w)
		}
	}
	if a == 0 || 2*a < s {
		return out
	}
	var capW uint64
	if s > 0 {
		capW = (s - 1) / 2
	}
	for id, w := range set {
		if !anchors[id] || w <= 0 {
			continue
		}
		hi, lo := bits.Mul64(uint64(w), capW)
		q, _ := bits.Div64(hi, lo, a)
		out[id] = int64(q)
	}
	return out
}

// countedWeights is countedWeights over this network's genesis anchors.
func (c *Chain) countedWeights(set map[ports.NodeID]int64) map[ports.NodeID]int64 {
	return countedWeights(c.cfg.Anchors, set)
}
