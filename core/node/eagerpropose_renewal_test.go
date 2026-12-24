package node

import (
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
// anything they commit was proposed because work arrived. It returns round 0's designee for the
// next height first, then the rest.
func renewalNet(t *testing.T, delay ports.Duration) (designee *Node, peers []*Node, all []ports.NodeID, sched *simclock.Scheduler) {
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
		ncfg := DefaultConfig()
		ncfg.ProposeDelay = delay
		nd := New(id.NodeID(), ncfg, sched, net.Endpoint(id.NodeID()), memstore.New())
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

// A PEER'S RENEWAL REACHING THE DESIGNEE IS PROPOSED WITHOUT WAITING FOR A SWEEP.
//
// No node here sweeps, so on the sweep alone nothing is ever proposed. Two peers submit their
// registrations over the wire; the designee must commit both in one block within ProposeDelay and
// a moment for the gather, and then stay quiet.
func TestAPeersRenewalIsProposedByTheDesigneeWithoutASweep(t *testing.T) {
	designee, peers, all, sched := renewalNet(t, ports.Second)
	_, before := designee.chain.Head()
	peers[0].SubmitBondRenewal(all)
	peers[1].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(10 * ports.Second))

	_, after := designee.chain.Head()
	if after != before+1 {
		t.Fatalf("the designee held two peers' renewals and next height went %d -> %d, want one block: "+
			"a renewal that arrives between sweeps waits for the next one", before, after)
	}
	blocks := designee.chain.Blocks(0)
	b := blocks[len(blocks)-1]
	if b.ProposerID() != designee.ID() {
		t.Fatal("the block was not the designee's")
	}
	for _, p := range peers[:2] {
		if designee.chain.BondedSize(p.ID()) == 0 {
			t.Fatal("a renewal that arrived inside the delay did not share the block")
		}
	}

	sched.RunUntil(sched.Now().Add(60 * ports.Second))
	if _, end := designee.chain.Head(); end != after {
		t.Fatalf("with no new renewal the next height moved %d -> %d: an offer must follow an arrival, never a commit", after, end)
	}
}

// Only the designee acts on the offer: the others hold the same renewal and never sign a proposal.
func TestARenewalOfferLeavesTheOtherValidatorsQuiet(t *testing.T) {
	designee, peers, all, sched := renewalNet(t, ports.Second)
	var others []ports.NodeID
	for _, id := range all {
		if id != designee.ID() {
			others = append(others, id)
		}
	}
	peers[0].SubmitBondRenewal(others) // the designee never hears of it
	sched.RunUntil(sched.Now().Add(10 * ports.Second))
	for _, p := range peers {
		if p.Stats.DrainProposalsArmed != 0 || p.drainWaitSweeps != 0 {
			t.Fatalf("a validator that is not the designee acted on an offer (proposals %d, wait %d)", p.Stats.DrainProposalsArmed, p.drainWaitSweeps)
		}
	}
	if len(peers[1].pendingBondRegs) != 1 {
		t.Fatalf("premise: the peer holds %d renewals, want 1", len(peers[1].pendingBondRegs))
	}
}

// With ProposeDelay off a renewal waits for the sweep, as before.
func TestARenewalArmsNoOfferWhenTheDelayIsOff(t *testing.T) {
	designee, peers, all, sched := renewalNet(t, 0)
	_, before := designee.chain.Head()
	peers[0].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(10 * ports.Second))
	if len(designee.pendingBondRegs) != 1 {
		t.Fatalf("premise: the designee holds %d renewals, want 1", len(designee.pendingBondRegs))
	}
	if _, after := designee.chain.Head(); after != before || designee.proposeArmed {
		t.Fatal("a renewal armed an offer with ProposeDelay off")
	}
}
