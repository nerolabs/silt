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

// TestAnEqualHeightReorgReportsTheCatchUp: a follower whose head is replaced at the same height (a
// reorg that adds no block) reports the catch-up, so the daemon's callback saves the new head
// (saveChain("catch-up") runs on every report) and a restart loads it rather than the dropped block.
//
// A trusted network's genesis names its one validator, so its replicas reorg at equal height only
// on that validator's equivocation, which they refuse. The fixture is therefore a chain that names
// no validator, built here: two proposers each commit their own block at height 1, and the follower,
// which keeps fork-choice (height, then the lower head hash), holds the higher hash and syncs from a
// peer holding the lower. CONTROL: synced from a peer holding the higher hash it keeps its head and
// reports nothing.
func TestAnEqualHeightReorgReportsTheCatchUp(t *testing.T) {
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("g-equal-height")}}
	chain.Sign(&g, identity.FromSeed(8300).Signer())
	block := func(seed int64, tag string) chain.Block {
		b := chain.Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{mkEntry(tag)}}
		chain.Sign(&b, identity.FromSeed(seed).Signer())
		return b
	}
	b1, b2 := block(8301, "by-one"), block(8302, "by-two")
	low, high := b1, b2
	if b2.Hash().String() < b1.Hash().String() {
		low, high = b2, b1
	}

	run := func(peerHead chain.Block) (ports.Hash, []int) {
		sched := simclock.New()
		net := simnet.New(sched, 4, simnet.DefaultConfig())
		mk := func(seed int64, head chain.Block, follow bool) *Node {
			id := identity.FromSeed(seed)
			nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
			nd.SetLedger(credit.New(50_000, 0))
			ch := chain.New(chain.Config{Quorum: 0}, func(ports.NodeID) int64 { return 0 })
			if err := ch.AppendGenesis(g); err != nil {
				t.Fatal(err)
			}
			if err := ch.Append(head); err != nil {
				t.Fatal(err)
			}
			if follow {
				nd.FollowChain(ch)
			} else {
				nd.EnableChain(ch, id.Signer())
			}
			return nd
		}
		peer := mk(8310, peerHead, false)
		f := mk(8311, high, true)
		f.Bootstrap([]ports.NodeID{peer.ID()}, func() {})
		sched.Run()
		var reports []int
		f.StartChainSync([]ports.NodeID{peer.ID()}, func(added int) { reports = append(reports, added) })
		sched.RunUntil(sched.Now().Add(f.cfg.ChainSyncInterval * 3))
		h, _ := f.Chain().Head()
		return h, reports
	}

	head, reports := run(low)
	if head != low.Hash() {
		t.Fatalf("setup: the follower did not reorg onto the lower head hash at equal height (head %s, want %s)", head, low.Hash())
	}
	if len(reports) == 0 || reports[0] != 0 {
		t.Fatalf("the equal-height reorg moved the head but reported %v, want one catch-up with 0 blocks added: the daemon would not save it", reports)
	}
	head, reports = run(high)
	if head != high.Hash() || len(reports) != 0 {
		t.Fatalf("CONTROL: a peer on the same head must change nothing and report nothing, got head %s, reports %v", head, reports)
	}
}
