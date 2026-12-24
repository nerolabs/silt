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
	propose := func() error {
		prev, height := designee.chain.Head()
		got := errNoAnswer
		designee.proposeBlock(&chain.Block{Version: chain.BlockVersion, Height: height, Prev: prev}, all, all, 0, func(err error) { got = err })
		sched.RunUntil(sched.Now().Add(5 * ports.Second))
		return got
	}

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
