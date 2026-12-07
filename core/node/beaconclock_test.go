package node

import "testing"

// TestAnAttesterRefusesATimestampAheadOfItsOwnClock (MFL Council Q1 condition (ii)): the skew is
// measured against the attester's own clock, never the parent's. CONTROL: a timestamp at or
// within the skew, and one behind the attester's clock (a lagging proposer's copy of its parent),
// are attested.
func TestAnAttesterRefusesATimestampAheadOfItsOwnClock(t *testing.T) {
	const now = 1_000_000
	if !timestampTooFarAhead(now+beaconTimestampSkew+1, now) {
		t.Fatal("a timestamp more than the skew ahead of this node's clock was attested")
	}
	for _, ts := range []uint64{now + beaconTimestampSkew, now, now - 3600} {
		if timestampTooFarAhead(ts, now) {
			t.Fatalf("CONTROL FAILED: timestamp %d (now %d) was refused", ts, now)
		}
	}
}
