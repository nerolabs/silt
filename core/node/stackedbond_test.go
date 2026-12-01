package node

import (
	"fmt"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

type memLayerBlocks struct{ b [][]byte }

func (m *memLayerBlocks) ReadBlock(i int, into []byte) error {
	if m.b[i] == nil {
		return fmt.Errorf("no block %d", i)
	}
	copy(into, m.b[i])
	return nil
}
func (m *memLayerBlocks) WriteBlock(i int, b []byte) error {
	m.b[i] = append([]byte(nil), b...)
	return nil
}
func (m *memLayerBlocks) BlockRef(i int) []byte { return m.b[i] }

type memLayerStores struct {
	nb      int
	dropped map[int]bool
}

func (m *memLayerStores) Layer(int) (ports.PlotBlocks, error) {
	return &memLayerBlocks{b: make([][]byte, m.nb)}, nil
}
func (m *memLayerStores) Drop(j int) error { m.dropped[j] = true; return nil }

// TestAStackedValidatorInitializesAndBondsThroughItsOwnProposals: a lone anchor on a chain whose
// genesis activates stacked bonds seals its plot, then walks the whole initialization (commit and
// prove each layer) on idle blocks it proposes for that purpose, registers its final root with a
// possession proof, and holds standing. Its lower layers are dropped once the root is bound.
func TestAStackedValidatorInitializesAndBondsThroughItsOwnProposals(t *testing.T) {
	const bondSize = int64(256) << 10
	sched := simclock.New()
	net := simnet.New(sched, 5, simnet.DefaultConfig())
	aid, bid := identity.FromSeed(9301), identity.FromSeed(9302)
	anchors := map[ports.NodeID]bool{aid.NodeID(): true, bid.NodeID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-stacked")}}
	chain.Sign(g, aid.Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 128 << 10, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99,
		StackedActivationHeight: 1}

	nd := New(aid.NodeID(), DefaultConfig(), sched, net.Endpoint(aid.NodeID()), memstore.New())
	nd.SetLedger(credit.New(50_000, 0))
	lg := &levelCaptureLog{}
	nd.SetLogger(lg)
	stores := &memLayerStores{nb: bond.NumBlocks(bondSize), dropped: map[int]bool{}}
	if _, err := nd.EnableStackedBond(aid.Signer(), bondSize, stores); err != nil {
		t.Fatal(err)
	}
	ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	if err := ch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	nd.EnableChain(ch, aid.Signer())
	nd.EnableObjectiveChain()
	// A second, unbonded anchor: the peer the stacked validator syncs with (the drain runs on a
	// sync sweep, and a real validator always has peers).
	peer := New(bid.NodeID(), DefaultConfig(), sched, net.Endpoint(bid.NodeID()), memstore.New())
	peer.SetLedger(credit.New(50_000, 0))
	pch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	if err := pch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	peer.EnableChain(pch, bid.Signer())
	peer.EnableObjectiveChain()
	peer.Bootstrap([]ports.NodeID{aid.NodeID()}, func() {})
	sched.Run()
	nd.StartChainSync([]ports.NodeID{bid.NodeID()}, nil)
	peer.StartChainSync([]ports.NodeID{aid.NodeID()}, nil)

	sched.RunUntil(sched.Now().Add(nd.cfg.ChainSyncInterval * 60))

	rec, ok := ch.BondInitOf(aid.NodeID())
	_, h := ch.Head()
	if !ok || !rec.Done() || rec.Final != nd.stacked.Roots[chain.StackLayers-1] {
		for i, blk := range ch.Blocks(0) {
			for _, e := range blk.BondInits {
				t.Logf("block %d: layer %d prove=%v", i, e.Layer, e.IsProve())
			}
		}
		seen := map[string]int{}
		for i, ev := range lg.events {
			if lg.levels[i] >= ports.LogInfo && seen[ev] < 2 {
				seen[ev]++
				t.Logf("log: %s %v", ev, lg.kvs[i])
			}
		}
		t.Fatalf("the initialization did not complete by head %d: record %+v (present %v)", h, rec, ok)
	}
	if got := ch.BondedSize(aid.NodeID()); got != bondSize {
		t.Fatalf("the validator is not bonded with its stacked plot (bonded %d, want %d, head %d)", got, bondSize, h)
	}
	for j := 0; j < chain.StackLayers-1; j++ {
		if !stores.dropped[j] {
			t.Fatalf("lower layer %d was not dropped after the root was bound", j)
		}
	}
	t.Logf("initialized and bonded by head %d", h)
}
