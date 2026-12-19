package node

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/servestore"
	"github.com/nerolabs/silt/ports"
)

// serveStrangers serves 1 MiB pieces to fresh strangers until nd refuses or max pieces go out,
// and returns the bytes served.
func serveStrangers(nd *Node, seed int64, max int) int64 {
	var served int64
	for i := 0; i < max; i++ {
		if !nd.serveAllowed(identity.FromSeed(seed+int64(i)).NodeID(), 1<<20) {
			break
		}
		served += 1 << 20
	}
	return served
}

// TestServeDailyCeilingSurvivesARestart: the -serve-daily ceiling holds across a restart on the
// same UTC day. Two node instances sharing one store stand in for one node before and after a
// restart: together they serve no more than the ceiling, and the second is not starved by more
// than one reservation step. Without the store, each instance would serve the full ceiling.
func TestServeDailyCeilingSurvivesARestart(t *testing.T) {
	r := newNetgetRig(t)
	const daily = 1 << 30 // 1 GiB; one reservation step is 64 MiB
	store := servestore.NewMem()

	before := r.nodes[4]
	before.SetWriterOracle(writerSet{})
	before.SetServeLimits(0, daily)
	if err := before.SetServeDayStore(store); err != nil {
		t.Fatal(err)
	}
	first := serveStrangers(before, 7000, 300) // 300 MiB, then "restart"

	after := r.nodes[3]
	after.SetWriterOracle(writerSet{})
	after.SetServeLimits(0, daily)
	if err := after.SetServeDayStore(store); err != nil {
		t.Fatal(err)
	}
	if after.serveLim.servedDay < first {
		t.Fatalf("after the restart the node counts %d B served today, but %d B went out before it", after.serveLim.servedDay, first)
	}
	second := serveStrangers(after, 8000, 2000)
	if first+second > daily {
		t.Fatalf("served %d B + %d B across a restart, past the %d B ceiling", first, second, daily)
	}
	if lost := daily - first - second; lost > serveDayStep(daily) {
		t.Fatalf("the restart withheld %d B, more than one reservation step (%d B)", lost, serveDayStep(daily))
	}

	// The next UTC day starts from zero again, store or not.
	r.sched.RunUntil(r.sched.Now().Add(24 * 60 * 60 * ports.Second))
	if !after.serveAllowed(identity.FromSeed(9000).NodeID(), 1<<20) {
		t.Fatal("the ceiling did not reset on the next UTC day")
	}
}

// TestServeDailyCeilingFailsClosed: when the reservation cannot be saved, limited replies are
// refused (and counted) rather than served uncounted; once the store saves again, serving resumes.
func TestServeDailyCeilingFailsClosed(t *testing.T) {
	r := newNetgetRig(t)
	store := servestore.NewMem()
	nd := r.nodes[4]
	nd.SetWriterOracle(writerSet{})
	nd.SetServeLimits(0, 1<<30)
	if err := nd.SetServeDayStore(store); err != nil {
		t.Fatal(err)
	}
	store.Fail = errors.New("disk full")
	if nd.serveAllowed(identity.FromSeed(7100).NodeID(), 1<<20) {
		t.Fatal("a piece was served although its reservation could not be saved")
	}
	if ok, _ := nd.serveReplyBudget(identity.FromSeed(7101).NodeID()); ok {
		t.Fatal("a sync reply was allowed although its reservation could not be saved")
	}
	if nd.Stats.ServeReserveFailed != 2 {
		t.Fatalf("ServeReserveFailed = %d, want 2", nd.Stats.ServeReserveFailed)
	}
	store.Fail = nil
	if !nd.serveAllowed(identity.FromSeed(7102).NodeID(), 1<<20) {
		t.Fatal("serving did not resume once the store saved again")
	}
}
