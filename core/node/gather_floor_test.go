package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/markstore"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// matureFourNet is a mature-epoch world from genesis: four bonded identities of equal weight form
// the frozen epoch set (no anchors, MatureValidators 0), and the operator's -quorum is quorum.
// Only the first `live` identities run a node; the rest are bonded members that never answer.
func matureFourNet(t *testing.T, seedBase int64, quorum, live int) ([]*Node, []*identity.Identity, *simclock.Scheduler, *chain.Block) {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	ids := make([]*identity.Identity, 4)
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("gather-floor-genesis")}}
	for i := range ids {
		ids[i] = identity.FromSeed(seedBase + int64(i))
		pub := ids[i].NodeID()
		g.BondRegs = append(g.BondRegs, chain.NewBondReg(ids[i].Signer(), ports.HashBytes(pub[:]), 2<<20, []byte("stub"), ports.Hash{}, 1))
	}
	chain.Sign(g, ids[0].Signer())
	cfg := chain.Config{Quorum: quorum, MinBond: 1 << 20, ByzantineQuorum: true, MatureValidators: 0, EpochBlocks: 4}
	var nodes []*Node
	for i := 0; i < live; i++ {
		nd := New(ids[i].NodeID(), DefaultConfig(), sched, net.Endpoint(ids[i].NodeID()), memstore.New())
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		ch.SetBondVerifier(mcStubVerify)
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatalf("genesis: %v", err)
		}
		nd.EnableChain(ch, ids[i].Signer())
		if err := nd.SetSignMarkStore(markstore.NewMem()); err != nil {
			t.Fatalf("sign-mark store: %v", err)
		}
		nodes = append(nodes, nd)
	}
	ch := nodes[0].Chain()
	if got := ch.RequiredQuorum(); got != 0 {
		t.Fatalf("premise: a mature epoch's RequiredQuorum is 0 (the frozen-weight rule is the bar), got %d", got)
	}
	if got := len(ch.GovernedEpochMembers(1)); got != 4 {
		t.Fatalf("premise: the frozen epoch set governing height 1 has 4 members, got %d", got)
	}
	return nodes, ids, sched, g
}

// After the hand-off the frozen-weight rule is the bar, so the operator's -quorum no longer floors
// the proposer's gather. Four members of equal weight tolerate one absent (proposer plus two
// attesters is 3/4 of the weight, over two-thirds), but a -quorum 3 floor demanded all three other
// members: one member down stopped every proposer, and a member that stays down past its bond's
// TTL can never be lapsed out, because lapsing needs a committed block. Red before the policy
// change ("insufficient valid attestations"), green after. Control: with all four live the same
// proposal commits either way.
func TestAMatureEpochGathersToTheWeightRuleNotTheOperatorFloor(t *testing.T) {
	propose := func(nodes []*Node, ids []*identity.Identity, sched *simclock.Scheduler, g *chain.Block, tag string) (error, int) {
		var att, all []ports.NodeID
		for i, id := range ids {
			all = append(all, id.NodeID())
			if i != 0 {
				att = append(att, id.NodeID())
			}
		}
		b := &chain.Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{mkEntry(tag)}}
		var done bool
		var err error
		nodes[0].proposeBlock(b, att, all, 3, func(e error) { done, err = true, e })
		sched.Run()
		if !done {
			t.Fatalf("%s: the proposal never resolved", tag)
		}
		if err != nil {
			return err, 0
		}
		blk := nodes[0].Chain().Blocks(1)[0]
		return nil, nonProposerAttCount(&blk)
	}

	nodes, ids, sched, g := matureFourNet(t, 9100, 3, 3)
	if err, n := propose(nodes, ids, sched, g, "one-member-down"); err != nil {
		t.Fatalf("with one of four members down and -quorum 3, the proposal failed (%v): the operator floor "+
			"demanded every other member although the frozen-weight rule needs only two", err)
	} else {
		t.Logf("one member down: committed with %d non-proposer attestations", n)
	}

	nodes, ids, sched, g = matureFourNet(t, 9110, 3, 4)
	if err, n := propose(nodes, ids, sched, g, "all-live"); err != nil {
		t.Fatalf("CONTROL: with all four members live the proposal must commit: %v", err)
	} else {
		t.Logf("control, all live: committed with %d non-proposer attestations", n)
	}
}
