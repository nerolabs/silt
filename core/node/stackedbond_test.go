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
		StackedActivationHeight: 1, Era3ActivationHeight: 1, Era4ActivationHeight: 1, StrictPayloads: strict, ByzantineQuorum: true, DrawWindowSeconds: 5}

	ncfg := DefaultConfig()
	if stackedFixtureOfflinePeer {
		ncfg.RequestTimeout = 20 * ports.Second // a send to the offline peer takes this long to give up
	}
	nd := New(aid.NodeID(), ncfg, sched, net.Endpoint(aid.NodeID()), memstore.New())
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
	peer := New(bid.NodeID(), ncfg, sched, net.Endpoint(bid.NodeID()), memstore.New())
	peer.SetLedger(credit.New(50_000, 0))
	pch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	if err := pch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	peer.EnableChain(pch, bid.Signer())
	peer.EnableObjectiveChain()
	peer.Bootstrap([]ports.NodeID{aid.NodeID()}, func() {})
	sched.Run()
	ndTargets, peerTargets := []ports.NodeID{bid.NodeID()}, []ports.NodeID{aid.NodeID()}
	if stackedFixtureOfflinePeer {
		// A validator both sync with that is not running: every commit's broadcast waits out the
		// request timeout on it.
		off := identity.FromSeed(9399).NodeID()
		net.Endpoint(off) // a node the network knows of, and drops every message to: no reply, ever
		net.Kill(off)
		ndTargets, peerTargets = append(ndTargets, off), append(peerTargets, off)
	}
	nd.StartChainSync(ndTargets, nil)
	peer.StartChainSync(peerTargets, nil)

	// Step in seconds until the bond completes, recording how long it took, then run out the window.
	start, end := sched.Now(), sched.Now().Add(nd.cfg.ChainSyncInterval*60)
	stackedFixtureBondedAfter = -1
	for sched.Now() < end {
		sched.RunUntil(sched.Now().Add(ports.Second))
		if r, ok := ch.BondInitOf(aid.NodeID()); ok && r.Done() && stackedFixtureBondedAfter < 0 {
			stackedFixtureBondedAfter = ports.Duration(sched.Now() - start)
		}
	}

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

type fixedProven map[ports.NodeID]int64

func (f fixedProven) ProvenBondBytes(id ports.NodeID) int64 { return f[id] }

// TestAnUnauditedCommitKeepsNoProposerMakingEmptyBlocks (MFL Council confirmation read, 5 Dec
// 2026): a layer waiting for its draw is proposer work only if it is this node's own, or this node's
// bond audit has proved the committing identity's plot at the committed size. A stranger's
// throwaway commit, with no audited plot behind it, is not. CONTROL: the same stranger, audited at
// the committed size, is work; audited below it, is not.
func TestAnUnauditedCommitKeepsNoProposerMakingEmptyBlocks(t *testing.T) {
	self := identity.FromSeed(9501).NodeID()
	stranger := identity.FromSeed(9502).NodeID()
	const size = 256 << 20
	waiting := []chain.AwaitingInit{{ID: stranger, Size: size}}
	if beaconWorkFor(self, waiting, nil) || beaconWorkFor(self, waiting, fixedProven{}) {
		t.Fatal("a stranger's unaudited commit counted as proposer work")
	}
	if beaconWorkFor(self, waiting, fixedProven{stranger: size - 1}) {
		t.Fatal("a stranger audited below its committed size counted as proposer work")
	}
	if !beaconWorkFor(self, waiting, fixedProven{stranger: size}) {
		t.Fatal("CONTROL FAILED: a stranger audited at its committed size is not proposer work")
	}
	if !beaconWorkFor(self, []chain.AwaitingInit{{ID: self, Size: size}}, nil) {
		t.Fatal("this node's own waiting layer is not proposer work")
	}
	if !beaconWorkFor(self, []chain.AwaitingInit{{ID: stranger, Size: size, Anchor: true}}, nil) {
		t.Fatal("a governing launch anchor's waiting layer is not proposer work")
	}
}

// TestTheDrainsDesigneeIsTheChainsDesignee: on a beacon network the proposer drain treats as
// designee exactly the node the chain does (chain.DesignatedProposer): the round-r designee sits
// at distance 0, every other node at a positive distance. The drain once offset the per-height
// designee order by the height again, so the real round-0 designee waited for sync sweeps and
// draws advanced only at the sweep's cadence. CONTROL: without the beacon, the drain keeps its
// height-keyed rotation over the proposer list.
func TestTheDrainsDesigneeIsTheChainsDesignee(t *testing.T) {
	ch, _, _ := stackedFixtureWith(t, 1<<20, false)
	_, head := ch.Head()
	for h := head; h < head+4; h++ { // several heights, so a height offset cannot vanish by chance
		if !ch.BeaconActiveAt(h) {
			t.Fatal("fixture: the beacon is not active")
		}
		order := ch.DesigneeOrder(h)
		if len(order) < 2 {
			t.Fatalf("fixture: %d designees, want at least 2", len(order))
		}
		for round := uint64(0); round < 2*uint64(len(order)); round++ {
			want, ok := ch.DesignatedProposer(h, round)
			if !ok {
				t.Fatal("no designee")
			}
			for self, id := range order {
				dist := drainDistance(len(order), self, h, round, true)
				if (id == want) != (dist == 0) {
					t.Fatalf("height %d round %d: node %d has drain distance %d, chain designee is %v", h, round, self, dist, id == want)
				}
			}
		}
	}
	// Control: the height-keyed rotation without the beacon.
	if drainDistance(4, 3, 10, 1, false) != 0 || drainDistance(4, 0, 10, 1, false) != 1 {
		t.Fatal("CONTROL FAILED: the non-beacon rotation moved")
	}
}

// stackedFixtureOfflinePeer, when set, has stackedFixtureWith add a validator that never runs to both
// nodes' sync targets, with a 20 s request timeout.
var stackedFixtureOfflinePeer bool

// stackedFixtureBondedAfter is how long the last stackedFixtureWith run took to bond its validator,
// in simulated time; -1 if it never did.
var stackedFixtureBondedAfter ports.Duration = -1

// TestAStackedValidatorBondsWithoutWaitingForSyncSweeps: with the drain and the beacon offer both
// following the chain's designee for the current round, a validator's four layers advance at the
// beacon pace and the draw window, not at the 30 s sync sweep. In-process it bonds in about 31 s
// of simulated time (150 s while the drain named the wrong designee). It must stay under three
// sync intervals.
func TestAStackedValidatorBondsWithoutWaitingForSyncSweeps(t *testing.T) {
	_, _, nd := stackedFixtureWith(t, 1<<20, false)
	if stackedFixtureBondedAfter < 0 {
		t.Fatal("the validator never bonded")
	}
	if limit := 3 * nd.cfg.ChainSyncInterval; stackedFixtureBondedAfter > limit {
		t.Fatalf("bonding took %v s of simulated time, over %v s: initialization steps are waiting for sync sweeps",
			stackedFixtureBondedAfter/ports.Second, limit/ports.Second)
	}
	t.Logf("bonded after %v s of simulated time", stackedFixtureBondedAfter/ports.Second)
}

// TestAnOfflinePeerDoesNotHoldTheNextProposal: with a validator offline, a commit's broadcast to it
// waits out the request timeout (about 22 s on a daemon). The proposer's drain is released at the
// local commit, not when that broadcast gives up, and a paced beacon offer that finds a drain in
// flight re-arms instead of dropping, so a validator still bonds without waiting for sync sweeps.
// CONTROL: the same run with every peer up.
func TestAnOfflinePeerDoesNotHoldTheNextProposal(t *testing.T) {
	stackedFixtureOfflinePeer = true
	defer func() { stackedFixtureOfflinePeer = false }()
	_, _, nd := stackedFixtureWith(t, 1<<20, false)
	offline := stackedFixtureBondedAfter
	stackedFixtureOfflinePeer = false
	stackedFixtureWith(t, 1<<20, false)
	if offline < 0 {
		t.Fatal("with a peer offline the validator never bonded")
	}
	if limit := 3 * nd.cfg.ChainSyncInterval; offline > limit {
		t.Fatalf("with a peer offline bonding took %v s of simulated time, over %v s (all peers up: %v s)",
			offline/ports.Second, limit/ports.Second, stackedFixtureBondedAfter/ports.Second)
	}
	t.Logf("bonded after %v s with a peer offline, %v s with every peer up", offline/ports.Second, stackedFixtureBondedAfter/ports.Second)
}

// TestADrainIsReleasedAtItsLocalCommit: the in-flight mark clears when the drained height commits
// locally, and a finished drain's late callback does not clear a newer drain's mark.
func TestADrainIsReleasedAtItsLocalCommit(t *testing.T) {
	n := &Node{}
	first := n.startDrain(10)
	n.releaseDrainAt(9)
	if !n.bondDrainInFlight {
		t.Fatal("a commit below the drained height released the drain")
	}
	n.releaseDrainAt(10)
	if n.bondDrainInFlight {
		t.Fatal("the drained height committed locally and the drain is still in flight")
	}
	n.startDrain(11)
	n.endDrain(first) // the first drain's broadcast finishes late
	if !n.bondDrainInFlight {
		t.Fatal("a finished drain's late callback cleared a newer drain's mark")
	}
}
