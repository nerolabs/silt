package node

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// renewalNet is four bonded anchors on one genesis that know each other and run NO sync sweep, so
// the test alone decides when one proposes. It returns round 0's designee for the
// next height first, then the rest.
func renewalNet(t *testing.T) (designee *Node, peers []*Node, all []ports.NodeID, sched *simclock.Scheduler) {
	t.Helper()
	sched = simclock.New()
	net := simnet.New(sched, 11, simnet.DefaultConfig())
	anchors := map[ports.NodeID]bool{}
	var ids []*identity.Identity
	for s := int64(8301); s <= 8304; s++ {
		id := identity.FromSeed(s)
		ids = append(ids, id)
		anchors[id.NodeID()] = true
		all = append(all, id.NodeID())
	}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-renewal")}}
	chain.Sign(g, ids[0].Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99}
	nodes := map[ports.NodeID]*Node{}
	for _, id := range ids {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		nd.EnableBond(id.Signer(), int64(2)<<20)
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		nd.EnableChain(ch, id.Signer())
		nd.EnableObjectiveChain()
		nd.chainSyncSeed = all
		nodes[id.NodeID()] = nd
	}
	_, next := nodes[all[0]].chain.Head()
	d := nodes[all[0]].designatedProposer(next, 0)
	for _, id := range all {
		if id != d {
			peers = append(peers, nodes[id])
		}
	}
	if nodes[d] == nil {
		t.Fatalf("no designee among the four anchors for height %d", next)
	}
	return nodes[d], peers, all, sched
}

// A PROPOSAL THAT FAILS LEAVES THE RENEWALS IT CARRIED IN THE QUEUE.
//
// The designee holds one peer's renewal and has entered round 1 without that round's certificate,
// so its first proposal fails before it reaches the wire. The peer has its receipt and will not
// send the renewal again while the head stands still. The designee must still hold it, and the
// proposal it makes once it can must commit it and take it off the queue.
func TestAFailedProposalKeepsTheRenewalsItCarried(t *testing.T) {
	designee, peers, all, sched := renewalNet(t)
	peers[0].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	if len(designee.pendingBondRegs) != 1 || !peers[0].ownRegAcks[designee.ID()] {
		t.Fatalf("premise: the designee holds %d renewals and its receipt is %v", len(designee.pendingBondRegs), peers[0].ownRegAcks[designee.ID()])
	}
	propose := func() error { return proposeNow(designee, all, sched) }

	designee.roundsFor().Round = 1 // entered, with no certificate held
	if err := propose(); err == nil || err == errNoAnswer {
		t.Fatalf("premise: a proposal without its round's certificate answered %v, want a refusal", err)
	}
	if len(designee.pendingBondRegs) != 1 {
		t.Fatal("a proposal that never reached the wire took a peer's renewal off the queue: its " +
			"submitter holds the receipt and does not re-send, so nobody is left to propose it")
	}

	designee.roundsFor().Round = 0
	if err := propose(); err != nil {
		t.Fatalf("the proposal that could run did not commit: %v", err)
	}
	if designee.chain.BondedSize(peers[0].ID()) == 0 {
		t.Fatal("the block did not carry the renewal")
	}
	if len(designee.pendingBondRegs) != 0 {
		t.Fatal("a committed renewal stayed on the proposer's queue")
	}
}

var errNoAnswer = errors.New("the proposal never answered")

// proposeNow has nd propose at its head and reports how the proposal ended.
func proposeNow(nd *Node, all []ports.NodeID, sched *simclock.Scheduler) error {
	prev, height := nd.chain.Head()
	got := errNoAnswer
	nd.proposeBlock(&chain.Block{Version: chain.BlockVersion, Height: height, Prev: prev}, all, all, 0, func(err error) { got = err })
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	return got
}

// A COMMITTED RENEWAL LEAVES EVERY VALIDATOR'S QUEUE, NOT ONLY THE PROPOSER'S.
//
// A submitter sends its renewal to every peer. A copy left on the others is work, so the next
// designee proposes it again at once: blocks 35 to 37 of one retention run landed inside 0.3 s
// carrying the same validators' renewals, and a live validator's standing, counted in blocks,
// lapsed. A renewal newer than the committed one must stay.
func TestACommittedRenewalLeavesEveryValidatorsQueue(t *testing.T) {
	designee, peers, all, sched := renewalNet(t)
	peers[0].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	for i, p := range peers[1:] {
		if len(p.pendingBondRegs) != 1 {
			t.Fatalf("premise: validator %d holds %d renewals, want its copy", i+1, len(p.pendingBondRegs))
		}
	}
	newer := peers[2].pendingBondRegs[0].R
	newer.Sig = append([]byte(nil), newer.Sig...)
	newer.Sig[0] ^= 1 // stands for a later registration of the same validator
	peers[2].pendingBondRegs[0].R = newer

	if err := proposeNow(designee, all, sched); err != nil {
		t.Fatalf("premise: the proposal did not commit: %v", err)
	}
	if len(peers[1].pendingBondRegs) != 0 {
		t.Fatal("a validator still holds a renewal another validator's block committed, and would propose it again")
	}
	if len(peers[2].pendingBondRegs) != 1 {
		t.Fatal("committing one renewal dropped a different one from the same validator")
	}
}

// A REGISTRATION THAT ONLY THE WHOLE BLOCK'S RULES REFUSE DOES NOT STAY TO REFUSE EVERY BLOCK.
//
// Each queued registration is checked alone, and a block is held to more than that. Here a peer's
// registration carries a digest field its block may not. The proposal is refused by this node's own
// rules, and at a head that stands still it would be refused on every later turn.
func TestARegistrationTheBlockRefusesIsNotFoldedAgain(t *testing.T) {
	designee, peers, all, sched := renewalNet(t)
	peers[0].SubmitBondRenewal(all)
	peers[1].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	if len(designee.pendingBondRegs) != 2 {
		t.Fatalf("premise: the designee holds %d renewals, want 2", len(designee.pendingBondRegs))
	}
	designee.pendingBondRegs[0].R.AnswerDigest = &ports.Hash{1}
	if !designee.chain.ValidateBondReg(designee.pendingBondRegs[0].R) {
		t.Fatal("premise: the registration must pass alone")
	}
	if err := proposeNow(designee, all, sched); err == nil || err == errNoAnswer {
		t.Fatalf("premise: the block answered %v, want a refusal by its proposer's own rules", err)
	}
	if n := len(designee.pendingBondRegs); n != 0 {
		t.Fatalf("%d registrations stayed queued behind a block this node refuses, to be refused again every turn", n)
	}
}

// A TAKEDOWN THIS NODE'S RULES REFUSE LEAVES THE QUEUE ALONE.
//
// The renewal and the entry had nothing to do with it, the renewal's owner holds this node's receipt
// and does not send it again while the head stands still, and -revoke asks again every two seconds.
func TestARefusedTakedownKeepsQueuedWork(t *testing.T) {
	designee, peers, all, sched := renewalNet(t)
	peers[0].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	designee.pendingEntries = []pendingEntry{{E: mkEntry("unrelated")}}
	if len(designee.pendingBondRegs) != 1 {
		t.Fatalf("premise: the designee holds %d renewals, want 1", len(designee.pendingBondRegs))
	}
	err := errNoAnswer
	designee.ProposeRevocation([]ports.Hash{ports.HashBytes([]byte("never published"))}, nil, all, all, 0, func(e error) { err = e })
	if !errors.Is(err, chain.ErrRevokeUnknownRoot) {
		t.Fatalf("premise: the takedown answered %v, want a refusal by its proposer's own rules", err)
	}
	if len(designee.pendingBondRegs) != 1 || len(designee.pendingEntries) != 1 {
		t.Fatalf("a refused takedown left %d renewals and %d entries queued, want 1 and 1", len(designee.pendingBondRegs), len(designee.pendingEntries))
	}
}

// WORK A NODE LEARNS WAS COMMITTED BY SYNCING LEAVES ITS QUEUE.
//
// The node missed the broadcast. Its copies would otherwise make it propose committed work again.
func TestWorkCommittedWhileANodeWasAwayLeavesItsQueue(t *testing.T) {
	t.Run("replaying the whole chain", func(t *testing.T) {
		testSyncedWorkLeavesTheQueue(t, func(away, from *Node) { away.SyncChain([]ports.NodeID{from.ID()}, func(int, error) {}) })
	})
	t.Run("appending only the missing blocks", func(t *testing.T) {
		testSyncedWorkLeavesTheQueue(t, func(away, from *Node) {
			if _, ext, err := away.appendExtension(from.chain.Blocks(0)); !ext || err != nil {
				t.Fatalf("premise: the blocks did not extend the node's chain: ext=%v err=%v", ext, err)
			}
		})
	})
}

func testSyncedWorkLeavesTheQueue(t *testing.T, sync func(away, from *Node)) {
	t.Helper()
	designee, peers, all, sched := renewalNet(t)
	peers[0].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	away := peers[2]
	entry := mkEntry("published-while-away")
	designee.pendingEntries = []pendingEntry{{E: entry}}
	away.pendingEntries = []pendingEntry{{E: entry}}
	var others []ports.NodeID
	for _, id := range all {
		if id != away.ID() {
			others = append(others, id)
		}
	}
	if err := proposeNow(designee, others, sched); err != nil {
		t.Fatalf("premise: the block did not commit: %v", err)
	}
	if away.chain.Len() != 1 || len(away.pendingBondRegs) != 1 || len(away.pendingEntries) != 1 {
		t.Fatalf("premise: the absent node holds %d blocks, %d renewals and %d entries, want 1 of each", away.chain.Len(), len(away.pendingBondRegs), len(away.pendingEntries))
	}
	sync(away, designee)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	if away.chain.Len() != designee.chain.Len() {
		t.Fatalf("premise: the node synced to %d blocks, want %d", away.chain.Len(), designee.chain.Len())
	}
	if len(away.pendingBondRegs) != 0 || len(away.pendingEntries) != 0 {
		t.Fatalf("after syncing the block that carried them, %d renewals and %d entries stayed queued", len(away.pendingBondRegs), len(away.pendingEntries))
	}
}
