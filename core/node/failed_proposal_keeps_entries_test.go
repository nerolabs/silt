package node

import (
	"testing"

	"github.com/nerolabs/silt/core/chain"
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

// TWO QUEUED ENTRIES SPENDING ONE TOKEN DO NOT BOTH WAIT BEHIND A FAILING BLOCK. The first is
// folded and stays queued. The second could never commit after it, and kept, it would escape the
// time and count bounds on entries waiting for a signer's key.
func TestAnEntrySpendingAFoldedTokenLeavesTheQueue(t *testing.T) {
	designee, _, _, _ := renewalNet(t)
	first, second := mkEntry("first-spend"), mkEntry("second-spend")
	tok := &ports.PublishToken{Serial: []byte("one-serial")}
	first.Token, second.Token = tok, tok
	designee.pendingEntries = []pendingEntry{{E: first}, {E: second, KeyWait: true}}
	for attempt := 1; attempt <= 2; attempt++ { // a failed attempt folds again
		var b chain.Block
		designee.foldPendingEntries(&b)
		if len(b.Entries) != 1 || b.Entries[0].Root != first.Root {
			t.Fatalf("attempt %d folded %d entries, want the first spend alone", attempt, len(b.Entries))
		}
		if len(designee.pendingEntries) != 1 || designee.pendingEntries[0].E.Root != first.Root {
			t.Fatalf("attempt %d left %d entries queued, want the first spend alone", attempt, len(designee.pendingEntries))
		}
	}
}
