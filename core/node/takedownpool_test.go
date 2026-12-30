package node

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// takedownNet is four anchors on a simulated WAN with one committed root to take down.
func takedownNet(t *testing.T, seed int64) (*simclock.Scheduler, []*Node, []ports.NodeID, ports.Hash) {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, seed, simnet.Config{LatencyMin: 80 * ports.Millisecond, LatencyMax: 160 * ports.Millisecond})
	anchors := map[ports.NodeID]bool{}
	var ids []*identity.Identity
	var all []ports.NodeID
	for s := int64(8301); s <= 8304; s++ {
		id := identity.FromSeed(s)
		ids, all = append(ids, id), append(all, id.NodeID())
		anchors[id.NodeID()] = true
	}
	target := mkEntry("target")
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{target}}
	chain.Sign(g, ids[0].Signer())
	cfg := chain.Config{Quorum: 2, MinBond: 1 << 20, Anchors: anchors, AnchorQuorum: 3, MatureValidators: 99, ByzantineQuorum: true,
		Era3ActivationHeight: 1, Era4ActivationHeight: 1}
	ncfg := DefaultConfig()
	ncfg.RequestTimeout = 5 * ports.Second
	ncfg.ProposeDelay = ports.Second
	var nodes []*Node
	for _, id := range ids {
		nd := New(id.NodeID(), ncfg, sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		nd.EnableChain(ch, id.Signer())
		nd.EnableObjectiveChain()
		nodes = append(nodes, nd)
	}
	return sched, nodes, all, target.Root
}

// listing is one curator's signed takedown of root on nd's network.
func listing(nd *Node, curator int64, root ports.Hash, nonce uint64) []chain.TakedownAuth {
	return []chain.TakedownAuth{chain.SignTakedown(identity.FromSeed(curator).Signer(), nd.chainID(), chain.RevOp, root, nonce)}
}

func listed(nd *Node, curator int64, root ports.Hash) bool {
	return nd.chain.Listed(chain.Listing{Curator: identity.FromSeed(curator).NodeID(), Root: root})
}

// retryTakedown asks for the takedown every 2 s until it is listed, as the daemon does.
func retryTakedown(sched *simclock.Scheduler, nd *Node, all []ports.NodeID, root ports.Hash) {
	nonce := uint64(0)
	var try func()
	try = func() {
		if listed(nd, 8401, root) {
			return
		}
		nonce++
		nd.ProposeRevocation([]ports.Hash{root}, listing(nd, 8401, root, nonce), all, all, 0, func(err error) {
			if err != nil {
				sched.AfterFunc(2*ports.Second, try)
			}
		})
	}
	sched.AfterFunc(2*ports.Second, try)
}

// A TAKEDOWN COMMITS WITHIN A BOUND ON A BUSY NETWORK.
//
// Four validators, a publish every second, and one operator's takedown, retried every 2 s as the
// daemon does. Round 0 of the first height is already spent at every node, as after a gather that
// failed. While a takedown was only a proposal of its own it raced each round's designated proposer,
// and on about a third of these schedules it had not committed after 20 minutes.
func TestATakedownCommitsOnABusyNetwork(t *testing.T) {
	const bound = 120 * ports.Second // the spent round, then two turns of the rotation with slack
	for seed := int64(1); seed <= 40; seed++ {
		sched, nodes, all, root := takedownNet(t, seed)
		for i, nd := range nodes {
			nd := nd
			if !nd.recordSign(1, 0, chain.PhasePrepare, ports.HashBytes([]byte{byte(i)})) {
				t.Fatal("premise: the round 0 slot must be free to spend")
			}
			nd.queuePendingEntry(mkEntry("other-work"))
			nd.roundsFor().Armed = true
			sched.AfterFunc(ports.Duration((seed*7919+int64(i)*9973)%30000)*ports.Millisecond, func() { nd.StartChainSync(all, nil) })
		}
		published := 0
		var publish func()
		publish = func() {
			published++
			for _, nd := range nodes {
				nd.queuePendingEntry(mkEntry(fmt.Sprintf("stream-%d", published)))
			}
			sched.AfterFunc(ports.Second, publish)
		}
		sched.AfterFunc(ports.Second, publish)

		revoker := nodes[0]
		if revoker.id == revoker.designatedProposer(1, 1) {
			revoker = nodes[1]
		}
		retryTakedown(sched, revoker, all, root)

		took := ports.Duration(0)
		for took < bound && !listed(nodes[2], 8401, root) {
			sched.RunUntil(sched.Now().Add(ports.Second))
			took += ports.Second
		}
		if !listed(nodes[2], 8401, root) {
			t.Fatalf("seed %d: the takedown had not committed after %d s", seed, bound/ports.Second)
		}
		sched.RunUntil(sched.Now().Add(5 * ports.Second))
		if len(revoker.pendingTakedowns) != 0 {
			t.Fatalf("seed %d: a committed takedown is still queued", seed)
		}
		copies := 0
		for _, b := range nodes[2].chain.Blocks(0) {
			copies += len(b.Revocations)
		}
		if copies != 1 {
			t.Fatalf("seed %d: the chain carries the takedown %d times", seed, copies)
		}
	}
}

// A WAITING TAKEDOWN IS HELD, NOT RACED, and it is held once however often it is asked for.
func TestATakedownWaitsForItsTurnWhenAnotherNodeHasWork(t *testing.T) {
	_, nodes, all, root := takedownNet(t, 1)
	nd := nodes[0]
	if nd.id == nd.designatedProposer(1, 0) {
		nd = nodes[1]
	}
	nd.queuePendingEntry(mkEntry("other-work"))
	for i := 0; i < 3; i++ {
		var got error
		nd.ProposeRevocation([]ports.Hash{root}, listing(nd, 8401, root, uint64(i+1)), all, all, 0, func(err error) { got = err })
		if !errors.Is(got, ErrTakedownWaiting) {
			t.Fatalf("attempt %d: got %v, want ErrTakedownWaiting", i, got)
		}
	}
	if len(nd.pendingTakedowns) != 1 {
		t.Fatalf("%d copies queued, want 1", len(nd.pendingTakedowns))
	}
	if nd.signMarkSet {
		t.Fatal("a waiting takedown spent this node's sign slot")
	}
}

// A TAKEDOWN THE CHAIN REFUSES NEVER REACHES A BLOCK: asking says why, and one that turns bad while
// it waits is dropped when the block is built, with the publishes beside it untouched.
func TestARefusedTakedownDoesNotCostTheBlock(t *testing.T) {
	_, nodes, all, root := takedownNet(t, 1)
	nd := nodes[0]
	unknown := mkEntry("never-published").Root
	var got error
	nd.ProposeRevocation([]ports.Hash{unknown}, listing(nd, 8401, unknown, 1), all, all, 0, func(err error) { got = err })
	if !errors.Is(got, chain.ErrRevokeUnknownRoot) || len(nd.pendingTakedowns) != 0 {
		t.Fatalf("a takedown of an unknown root: err=%v queued=%d", got, len(nd.pendingTakedowns))
	}

	nd.pendingTakedowns = []pendingTakedown{
		{Root: unknown, Auth: &listing(nd, 8401, unknown, 1)[0]}, {Root: root, Auth: &listing(nd, 8401, root, 1)[0]}}
	nd.queuePendingEntry(mkEntry("beside-it"))
	b := &chain.Block{Version: chain.BlockVersion, Height: 1}
	nd.foldPendingEntries(b)
	nd.foldPendingTakedowns(b)
	if len(b.Entries) != 1 || len(b.Revocations) != 1 || b.Revocations[0] != root {
		t.Fatalf("block carries %d entries and takedowns %v; want the entry and the good takedown", len(b.Entries), b.Revocations)
	}
	if len(nd.pendingTakedowns) != 1 {
		t.Fatalf("%d takedowns queued; the good one waits for its commit and the bad one is gone", len(nd.pendingTakedowns))
	}
	nd.dropCommitted(b)
	if len(nd.pendingTakedowns) != 0 {
		t.Fatal("a committed takedown stayed queued")
	}
}

// Two curators may list one root. Each listing is its own queue slot, and a commit of one leaves
// the other waiting.
func TestQueuedListingsAreKeptPerCurator(t *testing.T) {
	_, nodes, _, root := takedownNet(t, 1)
	nd := nodes[0]
	a := chain.SignTakedown(identity.FromSeed(8401).Signer(), nd.chainID(), chain.RevOp, root, 1)
	a2 := chain.SignTakedown(identity.FromSeed(8401).Signer(), nd.chainID(), chain.RevOp, root, 2)
	c := chain.SignTakedown(identity.FromSeed(8402).Signer(), nd.chainID(), chain.RevOp, root, 1)
	for _, auth := range []*chain.TakedownAuth{&a, &c, &a2} {
		if err := nd.queueTakedown(pendingTakedown{Root: root, Auth: auth}); err != nil {
			t.Fatal(err)
		}
	}
	if len(nd.pendingTakedowns) != 2 || nd.pendingTakedowns[0].Auth.Nonce != 2 {
		t.Fatalf("queue %d long, first nonce %d; want 2 slots with the first curator's newest authority", len(nd.pendingTakedowns), nd.pendingTakedowns[0].Auth.Nonce)
	}
	nd.dropCommitted(&chain.Block{Revocations: []ports.Hash{root}, TakedownAuths: []chain.TakedownAuth{a}})
	if len(nd.pendingTakedowns) != 1 || nd.pendingTakedowns[0].curator() != c.CuratorID() {
		t.Fatal("committing one curator's listing must leave the other's queued")
	}
}

// A TAKEDOWN DOES NOT WAIT LONG FOR A PROPOSER THAT HAS NOTHING TO PROPOSE.
//
// Only the revoker holds the publish that makes it wait, so the round's designated proposer never
// moves. The takedown is proposed after takedownTurnWait, not when the round times out.
func TestATakedownDoesNotWaitForAnIdleProposer(t *testing.T) {
	for seed := int64(1); seed <= 10; seed++ {
		sched, nodes, all, root := takedownNet(t, seed)
		revoker := nodes[0]
		if revoker.id == revoker.designatedProposer(1, 0) {
			revoker = nodes[1]
		}
		revoker.queuePendingEntry(mkEntry("held-here-only"))
		for i, nd := range nodes {
			nd := nd
			sched.AfterFunc(ports.Duration((seed*7919+int64(i)*9973)%30000)*ports.Millisecond, func() { nd.StartChainSync(all, nil) })
		}
		retryTakedown(sched, revoker, all, root)
		sched.RunUntil(sched.Now().Add(takedownTurnWait + 10*ports.Second))
		if !listed(nodes[2], 8401, root) {
			t.Fatalf("seed %d: the takedown still waits for a proposer with nothing to carry", seed)
		}
	}
}

// A QUEUED TAKEDOWN IS WORK BY ITSELF. Nobody asks again and nothing else is queued: the node's own
// turn, or the round change that brings it, still carries the takedown.
func TestAQueuedTakedownAloneMovesAnIdleChain(t *testing.T) {
	for i := 0; i < 4; i++ {
		sched, nodes, all, root := takedownNet(t, int64(i+1))
		if err := nodes[i].queueTakedown(pendingTakedown{Root: root, Auth: &listing(nodes[i], 8401, root, 1)[0]}); err != nil {
			t.Fatal(err)
		}
		if nodes[i].id == nodes[i].designatedProposer(1, 0) { // its first turn is already spent
			if !nodes[i].recordSign(1, 0, chain.PhasePrepare, ports.HashBytes([]byte("spent"))) {
				t.Fatal("premise: the slot must be free to spend")
			}
		}
		for j, nd := range nodes {
			nd := nd
			sched.AfterFunc(ports.Duration(j)*7*ports.Second, func() { nd.StartChainSync(all, nil) })
		}
		sched.RunUntil(sched.Now().Add(600 * ports.Second))
		if !listed(nodes[(i+1)%4], 8401, root) {
			t.Fatalf("node %d: a takedown queued alone never committed", i)
		}
	}
}

// A queued takedown is offered to the next block at once, not at the next sweep.
func TestAQueuedTakedownArmsAnEarlyProposal(t *testing.T) {
	_, nodes, _, root := takedownNet(t, 1)
	nd := nodes[0]
	nd.offerProposal()
	before := nd.mempoolSig()
	if nd.proposeArmed {
		t.Fatal("premise: an empty queue offers nothing")
	}
	if err := nd.queueTakedown(pendingTakedown{Root: root, Auth: &listing(nd, 8401, root, 1)[0]}); err != nil {
		t.Fatal(err)
	}
	nd.offerProposal()
	if !nd.proposeArmed {
		t.Fatal("a queued takedown did not offer a proposal")
	}
	if nd.mempoolSig() == before {
		t.Fatal("a designee that gained a takedown would not try its round again")
	}
}

// A NODE THAT MAY NOT PROPOSE IS TOLD SO, not to wait for a turn it will never have.
func TestATakedownFromANodeThatMayNotProposeIsRefused(t *testing.T) {
	sched, nodes, all, root := takedownNet(t, 1)
	id := identity.FromSeed(8399)
	out := New(id.NodeID(), DefaultConfig(), sched, simnet.New(sched, 2, simnet.DefaultConfig()).Endpoint(id.NodeID()), memstore.New())
	out.SetLedger(credit.New(50_000, 0))
	out.EnableChain(nodes[0].chain, id.Signer())
	out.EnableObjectiveChain()
	out.pendingEntries = []pendingEntry{{E: mkEntry("other-work")}}
	err := errNoAnswer
	out.ProposeRevocation([]ports.Hash{root}, listing(out, 8401, root, 1), all, all, 0, func(e error) { err = e })
	if err == nil || err == errNoAnswer || errors.Is(err, ErrTakedownWaiting) {
		t.Fatalf("got %v, want the refusal", err)
	}
	if len(out.pendingTakedowns) != 0 || len(out.pendingEntries) != 1 {
		t.Fatalf("after the refusal %d takedowns and %d entries are queued, want 0 and 1", len(out.pendingTakedowns), len(out.pendingEntries))
	}
}

// A BLOCK THAT COMMITS WITHOUT THE TAKEDOWN IS NOT REPORTED AS THE TAKEDOWN. An entry in it spends
// the same fee token, so the takedown is left out, and its caller must be told to ask again.
func TestATakedownLeftOutOfItsBlockIsNotReportedCommitted(t *testing.T) {
	sched, nodes, all, root := takedownNet(t, 1)
	nd := nodes[0]
	for _, x := range nodes {
		if x.id == x.designatedProposer(1, 0) {
			nd = x
		}
	}
	fee := &ports.PublishToken{Serial: []byte("one fee")}
	thief := mkEntry("spends-the-fee")
	thief.Token = fee
	nd.pendingEntries = []pendingEntry{{E: thief}}
	auths := listing(nd, 8401, root, 1)
	auths[0].Token = fee
	err := errNoAnswer
	nd.ProposeRevocation([]ports.Hash{root}, auths, all, all, 0, func(e error) { err = e })
	sched.RunUntil(sched.Now().Add(20 * ports.Second))
	if nd.chain.Len() != 2 || listed(nd, 8401, root) {
		t.Fatalf("premise: the block must commit without the takedown (blocks %d, listed %v)", nd.chain.Len(), listed(nd, 8401, root))
	}
	if !errors.Is(err, ErrTakedownWaiting) {
		t.Fatalf("got %v, want ErrTakedownWaiting", err)
	}
}

// THE NODE WHOSE TURN IT IS PROPOSES A TAKEDOWN ON ITS NEXT SWEEP, though it is the only work and
// nobody asks again. Waiting for the round to time out would take two sweeps more.
func TestTheDesignatedProposerCarriesALoneTakedown(t *testing.T) {
	sched, nodes, all, root := takedownNet(t, 1)
	var nd *Node
	for _, x := range nodes {
		if x.id == x.designatedProposer(1, 0) {
			nd = x
		}
	}
	if err := nd.queueTakedown(pendingTakedown{Root: root, Auth: &listing(nd, 8401, root, 1)[0]}); err != nil {
		t.Fatal(err)
	}
	for _, x := range nodes {
		x.StartChainSync(all, nil)
	}
	sched.RunUntil(sched.Now().Add(35 * ports.Second))
	if !listed(nd, 8401, root) {
		t.Fatal("the designated proposer swept and did not carry its takedown")
	}
}
