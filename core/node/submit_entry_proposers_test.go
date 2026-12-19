package node

import (
	"testing"

	"github.com/nerolabs/silt/ports"
)

// TestSubmittedEntryReachesEveryEligibleProposer: a registry host relays a client's entry to
// every proposer the chain names, not only to its static peer list. With an empty list (a
// host started without -attesters, or validators that bonded after it started) the entry used
// to stay in the host's own mempool, and any other designee proposed it only after a view
// change, a full round timeout later.
func TestSubmittedEntryReachesEveryEligibleProposer(t *testing.T) {
	nodes, _, net, _, _ := tier2AnchorNet(t, 4)
	e := mkEntry("relayed-with-no-configured-peers")
	nodes[0].SubmitEntry(e, nil)
	reached := map[ports.NodeID]int{}
	for _, m := range net.Pending() {
		if m.Kind == ports.MsgSubmitEntry {
			reached[m.To]++
			net.Deliver(m.ID)
		}
	}
	for i, nd := range nodes {
		if i > 0 && reached[nd.id] != 1 {
			t.Fatalf("proposer %d got the entry %d time(s), want exactly 1", i, reached[nd.id])
		}
		queued := false
		for _, pe := range nd.pendingEntries {
			queued = queued || pe.E.Root == e.Root
		}
		if !queued {
			t.Fatalf("proposer %d does not hold the entry for its next proposal", i)
		}
	}
	if reached[nodes[0].id] != 0 {
		t.Fatal("the host sent the entry to itself")
	}
}
