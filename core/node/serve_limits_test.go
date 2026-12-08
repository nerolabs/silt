package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/ports"
)

// TestServeLimitsBoundStrangersNotTheOperator: a non-writer gets a burst, then is held to the
// per-peer rate, refilled as time passes, and cut off at the daily ceiling until the next UTC
// day; the operator's own (a writer) is never throttled.
func TestServeLimitsBoundStrangersNotTheOperator(t *testing.T) {
	r := newNetgetRig(t)
	nd := r.nodes[4]
	operator, stranger := identity.FromSeed(4401).NodeID(), identity.FromSeed(4402).NodeID()
	nd.SetWriterOracle(writerSet{operator: true})
	const piece = 1 << 20
	nd.SetServeLimits(1<<20, 16<<20) // 1 MB/s per peer, 16 MB a day

	served := 0
	for i := 0; i < 10; i++ {
		if nd.serveAllowed(stranger, piece) {
			served++
		}
	}
	if served != 4 { // the burst floor is 4 MB
		t.Fatalf("a stranger's burst served %d MB, want 4", served)
	}
	r.sched.RunUntil(r.sched.Now().Add(3 * ports.Second))
	if !nd.serveAllowed(stranger, piece) || !nd.serveAllowed(stranger, piece) {
		t.Fatal("the bucket did not refill at the per-peer rate")
	}
	for i := 0; i < 100; i++ {
		if !nd.serveAllowed(operator, piece) {
			t.Fatal("the operator's own fetcher was throttled")
		}
	}
	// Exhaust the daily ceiling with many strangers (each has its own bucket).
	total := 6
	for s := int64(0); s < 50 && total < 16; s++ {
		other := identity.FromSeed(4500 + s).NodeID()
		for nd.serveAllowed(other, piece) {
			total++
			if total >= 16 {
				break
			}
		}
	}
	if nd.serveAllowed(identity.FromSeed(4999).NodeID(), piece) {
		t.Fatal("a fresh stranger was served past the daily ceiling")
	}
	if nd.Stats.ServeRefusedDaily == 0 || nd.Stats.ServeRefusedRate == 0 {
		t.Fatalf("refusals not counted: rate=%d daily=%d", nd.Stats.ServeRefusedRate, nd.Stats.ServeRefusedDaily)
	}
	r.sched.RunUntil(r.sched.Now().Add(24 * 60 * 60 * ports.Second))
	if !nd.serveAllowed(identity.FromSeed(4999).NodeID(), piece) {
		t.Fatal("the daily ceiling did not reset the next day")
	}
}
