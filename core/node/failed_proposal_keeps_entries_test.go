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

// TWO ENTRIES SPENDING ONE TOKEN: ONE IS FOLDED, AND THE OTHER WAITS UNTIL A BLOCK COMMITS.
//
// The first here is the caller's own and is on no queue. If its block fails and the queued one was
// dropped for the conflict, nobody holds either. Once a block commits the token's spend, the other
// can never commit and must leave.
func TestAnEntryWaitsOutABlockThatSpendsItsToken(t *testing.T) {
	designee, _, _, _ := renewalNet(t)
	direct, queued, other := mkEntry("direct-spend"), mkEntry("queued-spend"), mkEntry("another-token")
	direct.Token = &ports.PublishToken{Serial: []byte("one-serial")}
	queued.Token = direct.Token
	other.Token = &ports.PublishToken{Serial: []byte("two-serial")}
	designee.pendingEntries = []pendingEntry{{E: queued}, {E: other}}
	b := chain.Block{Entries: []ports.Entry{direct}}
	designee.foldPendingEntries(&b)
	if len(b.Entries) != 2 || b.Entries[1].Root != other.Root {
		t.Fatalf("the block carries %d entries, want the direct one and the one on another token", len(b.Entries))
	}
	if len(designee.pendingEntries) != 2 {
		t.Fatalf("%d entries stayed queued behind a block that may fail, want both", len(designee.pendingEntries))
	}
	designee.dropCommitted(&chain.Block{Entries: []ports.Entry{direct}})
	if len(designee.pendingEntries) != 1 || designee.pendingEntries[0].E.Root != other.Root {
		t.Fatalf("after the spend committed %d entries are queued, want only the one on another token", len(designee.pendingEntries))
	}
}
