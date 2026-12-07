package node

import (
	"bytes"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// A DESIGNEE IS NEVER DEAD FOR ITS OWN STEP. A proposer carries its own initialization step in the
// blocks it proposes. A step its own chain refuses (a bond below the floor, a proof its plot can no
// longer answer) refused the whole proposal at the local pre-check, every time that node was the
// designee, and nothing ever dropped it: on a launch network whose designees all carried such a
// step, no block committed at all. The proposer now checks its own step as it folds it.

// recLayerStores is memLayerStores that keeps each layer's blocks, so a test can damage a sealed
// layer the way a failing disk would.
type recLayerStores struct {
	nb     int
	layers map[int]*memLayerBlocks
}

func (m *recLayerStores) Layer(j int) (ports.PlotBlocks, error) {
	l := &memLayerBlocks{b: make([][]byte, m.nb)}
	m.layers[j] = l
	return l, nil
}
func (m *recLayerStores) Drop(int) error { return nil }

// loopClock is the scheduler for the test's goroutine, and a queue for any other: the reseal worker
// wakes the event loop from its own goroutine, and simclock is not safe across goroutines. The test
// drains the queue between steps.
type loopClock struct {
	*simclock.Scheduler
	loop    int64
	mu      sync.Mutex
	pending []func()
}

func goid() int64 {
	var buf [64]byte
	s := bytes.TrimPrefix(buf[:runtime.Stack(buf[:], false)], []byte("goroutine "))
	id, _ := strconv.ParseInt(string(s[:bytes.IndexByte(s, ' ')]), 10, 64)
	return id
}

func (c *loopClock) AfterFunc(d ports.Duration, fn func()) func() {
	if goid() == c.loop {
		return c.Scheduler.AfterFunc(d, fn)
	}
	c.mu.Lock()
	c.pending = append(c.pending, fn)
	c.mu.Unlock()
	return func() {}
}

func (c *loopClock) queued() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

func (c *loopClock) step(d ports.Duration) {
	c.mu.Lock()
	fns := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, fn := range fns {
		c.Scheduler.AfterFunc(0, fn)
	}
	c.RunUntil(c.Now().Add(d))
}

// ownStepWorld is a lone stacked anchor (and an unbonded second anchor it syncs with) on a chain
// whose genesis activates stacked bonds, as in stackedFixtureWith, at the given bond size.
type ownStepWorld struct {
	clk    *loopClock
	nd     *Node
	peer   *Node
	ch     *chain.Chain
	stores *recLayerStores
	log    *levelCaptureLog
	id     ports.NodeID
}

func newOwnStepWorld(t *testing.T, bondSize int64) *ownStepWorld {
	t.Helper()
	clk := &loopClock{Scheduler: simclock.New(), loop: goid()}
	net := simnet.New(clk.Scheduler, 5, simnet.DefaultConfig())
	aid, bid := identity.FromSeed(9311), identity.FromSeed(9312)
	anchors := map[ports.NodeID]bool{aid.NodeID(): true, bid.NodeID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-ownstep")}}
	chain.Sign(g, aid.Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 128 << 10, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99,
		StackedActivationHeight: 1, Era3ActivationHeight: 1, Era4ActivationHeight: 1, ByzantineQuorum: true, DrawWindowSeconds: 5}
	w := &ownStepWorld{clk: clk, log: &levelCaptureLog{}, id: aid.NodeID()}
	w.nd = New(aid.NodeID(), DefaultConfig(), clk, net.Endpoint(aid.NodeID()), memstore.New())
	w.nd.SetLedger(credit.New(50_000, 0))
	w.nd.SetLogger(w.log)
	w.stores = &recLayerStores{nb: bond.NumBlocks(bondSize), layers: map[int]*memLayerBlocks{}}
	if _, err := w.nd.EnableStackedBond(aid.Signer(), bondSize, w.stores); err != nil {
		t.Fatal(err)
	}
	w.ch = chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	if err := w.ch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	w.nd.EnableChain(w.ch, aid.Signer())
	w.nd.EnableObjectiveChain()
	w.peer = New(bid.NodeID(), DefaultConfig(), clk, net.Endpoint(bid.NodeID()), memstore.New())
	w.peer.SetLedger(credit.New(50_000, 0))
	pch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	if err := pch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	w.peer.EnableChain(pch, bid.Signer())
	w.peer.EnableObjectiveChain()
	w.peer.Bootstrap([]ports.NodeID{aid.NodeID()}, func() {})
	clk.Run()
	return w
}

func (w *ownStepWorld) logged(event string) int {
	n := 0
	for _, ev := range w.log.events {
		if ev == event {
			n++
		}
	}
	return n
}

// TestADesigneeWithARefusedOwnStepStillProposes: a validator whose own step can never be valid
// (its bond is below the floor) proposes a block with an entry; the block leaves the step out,
// commits in its round, and the reason is logged once.
//
// Red before: "propose: local pre-check: chain: bond initialization refused: ... below the bond
// floor", every round.
func TestADesigneeWithARefusedOwnStepStillProposes(t *testing.T) {
	w := newOwnStepWorld(t, 64<<10) // the floor is 128 KiB
	if _, due := w.nd.bondInitStep(1, false); !due {
		t.Fatal("CONTROL: the node has no own step due, so nothing here is refused")
	}
	for i, label := range []string{"first", "second"} {
		prev, h := w.ch.Head()
		var done bool
		var err error
		w.nd.proposeBlock(&chain.Block{Height: h, Prev: prev, Entries: []ports.Entry{mkEntry("ownstep-" + label)}},
			[]ports.NodeID{w.peer.ID()}, []ports.NodeID{w.peer.ID()}, 1, func(e error) { done, err = true, e })
		w.clk.step(10 * ports.Second)
		if !done || err != nil {
			t.Fatalf("proposal %d did not commit in its round: done %v, err %v", i, done, err)
		}
		blk := w.ch.Blocks(h)[0]
		if len(blk.BondInits) != 0 {
			t.Fatalf("proposal %d carried the refused step", i)
		}
	}
	if n := w.logged("stacked bond: own step can never be valid; not carried"); n != 1 {
		t.Fatalf("the permanent refusal was logged %d times, want once", n)
	}
}

// TestADamagedPlotIsResealedAndTheBondCompletes: a plot whose sealed layer no longer matches its
// root (a damaged disk) cannot prove the layer its record waits on. The node reseals the plot for
// the attempt the chain recorded (sealing is deterministic, so the recorded roots come back) and
// the bond completes. CONTROL: the healthy walk,
// TestAStackedValidatorInitializesAndBondsThroughItsOwnProposals, carries every own step as before.
//
// Red before: the step stayed due and could never be built, so the node offered empty drain
// proposals ("nothing to carry") until the record expired.
func TestADamagedPlotIsResealedAndTheBondCompletes(t *testing.T) {
	w := newOwnStepWorld(t, 256<<10)
	w.nd.StartChainSync([]ports.NodeID{w.peer.ID()}, nil)
	w.peer.StartChainSync([]ports.NodeID{w.nd.ID()}, nil)
	damaged := false
	end := w.clk.Now().Add(w.nd.cfg.ChainSyncInterval * 60)
	for w.clk.Now() < end {
		// A reseal runs on its own goroutine in real time; the simulated loop waits for it to wake
		// the loop rather than running out its window first.
		for wait := time.Now().Add(60 * time.Second); w.nd.stackReseal != nil && w.clk.queued() == 0; {
			if time.Now().After(wait) {
				t.Fatal("the reseal never finished")
			}
			time.Sleep(5 * time.Millisecond)
		}
		w.clk.step(ports.Second)
		rec, ok := w.ch.BondInitOf(w.id)
		if !damaged && ok && rec.Layer == 0 && !rec.Proved {
			// Layer 0 is committed and its proof not yet built: damage every block of it.
			for _, blk := range w.stores.layers[0].b {
				if len(blk) > 0 {
					blk[0] ^= 0xFF
				}
			}
			damaged = true
		}
		if ok && rec.Done() {
			break
		}
	}
	rec, ok := w.ch.BondInitOf(w.id)
	if !damaged {
		t.Fatal("FIXTURE: layer 0 was never committed, so nothing was damaged")
	}
	if !ok || !rec.Done() {
		seen := map[string]bool{}
		for i, ev := range w.log.events {
			if w.log.levels[i] >= ports.LogInfo && !seen[ev] {
				seen[ev] = true
				t.Logf("log: %s %v", ev, w.log.kvs[i])
			}
		}
		t.Fatalf("the bond did not complete after the damage: layer %d proved %v (present %v)", rec.Layer, rec.Proved, ok)
	}
	if w.logged("stacked bond: cannot prove layer; resealing the plot for the recorded attempt") == 0 || w.logged("stacked bond: resealed") == 0 {
		t.Fatal("the bond completed without resealing, so the damage was never met")
	}
}

// TestAStaleOwnStepIsLeftOutAndTheNextIsDerived: an own step the chain has moved past (here the
// layer-0 Commit, offered again after it landed) is refused as stale at the fold. The proposer
// leaves it out and the block goes out; the step is not built again under the same record; the
// next step is derived from the record as it now stands, and the bond completes.
func TestAStaleOwnStepIsLeftOutAndTheNextIsDerived(t *testing.T) {
	w := newOwnStepWorld(t, 256<<10)
	w.nd.StartChainSync([]ports.NodeID{w.peer.ID()}, nil)
	w.peer.StartChainSync([]ports.NodeID{w.nd.ID()}, nil)
	sp := w.nd.stacked
	stale := chain.NewBondInitCommit(w.nd.signer, w.ch.ChainID(), sp.Size, 0, sp.Roots[0])
	checked := false
	end := w.clk.Now().Add(w.nd.cfg.ChainSyncInterval * 60)
	for w.clk.Now() < end {
		w.clk.step(ports.Second)
		rec, ok := w.ch.BondInitOf(w.id)
		if !checked && ok && rec.Layer == 0 && !rec.Proved {
			head, h := w.ch.Head()
			b := &chain.Block{Height: h, Prev: head}
			if w.nd.ownStepCarried(stale, b) {
				t.Fatal("the proposer carried a Commit the chain already recorded")
			}
			if w.nd.ownStepSuppressed == "" {
				t.Fatal("the stale refusal was not classified stale (nothing suppressed)")
			}
			checked = true
		}
		if ok && rec.Done() {
			break
		}
	}
	rec, ok := w.ch.BondInitOf(w.id)
	if !checked {
		t.Fatal("FIXTURE: layer 0 was never committed")
	}
	if !ok || !rec.Done() {
		t.Fatalf("the bond did not complete after the stale step: layer %d proved %v", rec.Layer, rec.Proved)
	}
	if w.logged("stacked bond: own step is stale; re-deriving it") == 0 {
		t.Fatal("no stale refusal was logged")
	}
}
