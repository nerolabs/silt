package node

import (
	"crypto/ed25519"
	"fmt"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/vdf"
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
	stackedFixtureBody(t)
}

func stackedFixtureBody(t *testing.T) (*chain.Chain, chain.Config, *Node) {
	return stackedFixtureWith(t, int64(256)<<10, false)
}

// TestAStackedValidatorInitializesOnAStrictNetwork: the same walk on a strict-payloads network,
// where every Commit carries only a commitment to its layer root and every Prove reveals it.
func TestAStackedValidatorInitializesOnAStrictNetwork(t *testing.T) {
	ch, _, nd := stackedFixtureWith(t, int64(1)<<20, true)
	pub := nd.signer.Public().(ed25519.PublicKey)
	commits := 0
	for _, blk := range ch.Blocks(0) {
		for _, e := range blk.BondInits {
			if e.IsProve() {
				if e.RevealRoot != nd.stacked.Roots[e.Layer] {
					t.Fatalf("layer %d's Prove must reveal its root", e.Layer)
				}
				continue
			}
			commits++
			if e.Root != chain.StackRootCommitment(nd.stacked.Roots[e.Layer], pub) || e.Root == nd.stacked.Roots[e.Layer] {
				t.Fatalf("layer %d's Commit must carry only the commitment to its root", e.Layer)
			}
		}
	}
	if commits < chain.StackLayers {
		t.Fatalf("saw %d commits, want at least %d", commits, chain.StackLayers)
	}
}

func stackedFixtureWith(t *testing.T, bondSize int64, strict bool) (*chain.Chain, chain.Config, *Node) {
	sched := simclock.New()
	net := simnet.New(sched, 5, simnet.DefaultConfig())
	aid, bid := identity.FromSeed(9301), identity.FromSeed(9302)
	anchors := map[ports.NodeID]bool{aid.NodeID(): true, bid.NodeID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-stacked")}}
	chain.Sign(g, aid.Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 128 << 10, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99,
		StackedActivationHeight: 1, Era3ActivationHeight: 1, Era4ActivationHeight: 1, StrictPayloads: strict}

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
	return ch, cfg, nd
}

// wakeClock records AfterFunc calls (the worker's wake-up, from its own goroutine) on a channel.
type wakeClock struct{ wakes chan struct{} }

func (c *wakeClock) Now() ports.Time { return 0 }
func (c *wakeClock) AfterFunc(_ ports.Duration, _ func()) func() {
	c.wakes <- struct{}{}
	return func() {}
}

// TestALongInitVDFRunsOffTheEventLoop: a challenge VDF above the inline limit (a real network's
// is about a minute) is computed by a background worker. The first check starts it and reports
// not-ready instead of blocking the loop; the worker wakes the loop when done; the next check
// returns a proof that verifies.
func TestALongInitVDFRunsOffTheEventLoop(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	id := identity.FromSeed(9401)
	clk := &wakeClock{wakes: make(chan struct{}, 4)}
	nd := New(id.NodeID(), DefaultConfig(), clk, net.Endpoint(id.NodeID()), memstore.New())
	input := []byte("a committed layer's challenge input")
	const delay = stackVDFInlineMax + 1
	if _, ready := nd.stackVDFResult(input, delay); ready {
		t.Fatal("a long VDF reported ready at once: it ran on the caller's goroutine")
	}
	select {
	case <-clk.wakes:
	case <-time.After(30 * time.Second):
		t.Fatal("the background worker never woke the loop")
	}
	out, ready := nd.stackVDFResult(input, delay)
	if !ready {
		t.Fatal("the worker finished but the result is not ready")
	}
	if !vdf.Verify(vdf.Default(), input, out) || out.T != delay {
		t.Fatal("the background VDF does not verify")
	}
	if _, ready := nd.stackVDFResult([]byte("another layer's input"), delay); ready {
		t.Fatal("a new input reused the previous layer's VDF")
	}
	<-clk.wakes // let the second worker finish before the test exits
}

// fnClock hands every AfterFunc callback (the reseal worker's wake-up, from its own goroutine) to
// the test, which runs it on its own goroutine as the event loop would.
type fnClock struct{ fns chan func() }

func (c *fnClock) Now() ports.Time { return 0 }
func (c *fnClock) AfterFunc(_ ports.Duration, f func()) func() {
	c.fns <- f
	return func() {}
}

// TestARetryResealsThePlotOffTheEventLoop (MFL Council, 5 Dec 2026, Must 1): a plot sealed for one
// initialization attempt cannot serve the next, so a node whose initialization must start again
// reseals for the attempt the chain will record. The reseal runs off the loop; while it runs the
// node advertises and answers for no plot (its layer files are being rewritten); when it finishes
// the new plot is installed, sealed for the new attempt, with different roots.
func TestARetryResealsThePlotOffTheEventLoop(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	id := identity.FromSeed(9402)
	clk := &fnClock{fns: make(chan func(), 4)}
	nd := New(id.NodeID(), DefaultConfig(), clk, net.Endpoint(id.NodeID()), memstore.New())
	const size = int64(256) << 10
	stores := &memLayerStores{nb: bond.NumBlocks(size), dropped: map[int]bool{}}
	if _, err := nd.EnableStackedBond(id.Signer(), size, stores); err != nil {
		t.Fatal(err)
	}
	old := nd.stacked
	if old.Attempt != 0 {
		t.Fatalf("a node with no chain record sealed attempt %d, want 0", old.Attempt)
	}
	nd.startStackReseal(1)
	if nd.stacked != nil || nd.bond != nil {
		t.Fatal("the node still advertises a plot while its layer files are being rewritten")
	}
	nd.startStackReseal(1) // a second request while one runs is ignored
	var finish func()
	select {
	case finish = <-clk.fns:
	case <-time.After(60 * time.Second):
		t.Fatal("the reseal worker never woke the loop")
	}
	finish()
	if nd.stackReseal != nil || nd.stacked == nil || nd.bond == nil {
		t.Fatal("the finished reseal was not installed")
	}
	if nd.stacked.Attempt != 1 {
		t.Fatalf("the resealed plot is for attempt %d, want 1", nd.stacked.Attempt)
	}
	for j := 0; j < chain.StackLayers; j++ {
		if nd.stacked.Roots[j] == old.Roots[j] {
			t.Fatalf("layer %d has the same root after a reseal for another attempt: the attempt is not in the seed", j)
		}
	}
	if nd.bond.Root != nd.stacked.Roots[chain.StackLayers-1] {
		t.Fatal("the node's bond is not the resealed plot's final layer")
	}
	select {
	case <-clk.fns: // offerStackedStep may arm nothing without a chain; drain anything it scheduled
	default:
	}
}
