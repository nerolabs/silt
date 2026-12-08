package node

import (
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// beaconTimestampSkew is how far ahead of this node's own clock a proposal's timestamp may be
// before this node refuses to attest it, in seconds (MFL Council, 5 Dec 2026). The skew is
// measured against this node's clock, never the parent's, so a proposer whose clock lags copies
// its parent's time (chain.BeaconTimestamp) and drift cannot accumulate. Under the Byzantine
// quorum, an adversary below a third cannot run the chain's clock ahead of the honest attesters'
// by more than this, so a draw window cannot be opened early by more than this. The archive bound
// on the beacon assumes honest attesters' clocks agree within it.
const beaconTimestampSkew = 30

// nowSeconds is this node's clock in whole seconds: Unix seconds on a daemon (walltime), seconds
// since the scheduler's epoch in a simulation.
func (n *Node) nowSeconds() uint64 {
	t := n.clock.Now()
	if t < 0 {
		return 0
	}
	return uint64(t) / uint64(ports.Second)
}

// timestampTooFarAhead reports whether a proposal's timestamp is more than the skew ahead of now.
func timestampTooFarAhead(ts, now uint64) bool { return ts > now+beaconTimestampSkew }

// timestampAhead is the attester's skew check on a proposal: the node's one reader of
// Block.Timestamp besides the proposer that stamps it (foldBeacon).
func (n *Node) timestampAhead(b *chain.Block) (ts, now uint64, ahead bool) {
	ts, now = b.Timestamp, n.nowSeconds()
	return ts, now, timestampTooFarAhead(ts, now)
}
