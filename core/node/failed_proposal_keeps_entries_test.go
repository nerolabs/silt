package node

import (
	"testing"

	"github.com/nerolabs/silt/ports"
)

// A PROPOSAL THAT FAILS LEAVES THE PUBLISH ENTRIES IT CARRIED IN THE QUEUE, AND A BLOCK THAT
// COMMITS THEM CLEARS EVERY VALIDATOR'S COPY.
//
// The designee has entered round 1 without that round's certificate, so its proposal fails before
// it reaches the wire. The publisher was answered when the entry was queued and may not send it
// again. The designee must still hold it, and the next proposal must commit it. The other
// validators hold copies too: one left behind counts as work, and arms a round for an empty block.
func TestAFailedProposalKeepsTheEntriesItCarried(t *testing.T) {
	designee, peers, all, sched := renewalNet(t)
	e := mkEntry("published-into-a-failed-proposal")
	designee.SubmitEntry(e, all)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	for i, nd := range append([]*Node{designee}, peers...) {
		if len(nd.pendingEntries) != 1 {
			t.Fatalf("premise: validator %d holds %d entries, want the one published", i, len(nd.pendingEntries))
		}
	}

	designee.roundsFor().Round = 1 // entered, with no certificate held
	if err := proposeNow(designee, all, sched); err == nil || err == errNoAnswer {
		t.Fatalf("premise: a proposal without its round's certificate answered %v, want a refusal", err)
	}
	if len(designee.pendingEntries) != 1 {
		t.Fatal("a proposal that never reached the wire took a publish entry off the queue")
	}

	designee.roundsFor().Round = 0
	if err := proposeNow(designee, all, sched); err != nil {
		t.Fatalf("the proposal that could run did not commit: %v", err)
	}
	if _, ok := designee.chain.LookupRoot(e.Root); !ok {
		t.Fatal("the block did not carry the entry")
	}
	for i, nd := range append([]*Node{designee}, peers...) {
		if len(nd.pendingEntries) != 0 {
			t.Fatalf("validator %d still queues an entry that has committed", i)
		}
	}
}
