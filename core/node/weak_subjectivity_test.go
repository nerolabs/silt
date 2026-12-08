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

// wsPair is windowedPair with a weak-subjectivity period of `period` blocks on both chains.
func wsPair(t *testing.T, period uint64) (*Node, *Node, *identity.Identity, *identity.Identity, *simclock.Scheduler) {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, 4, simnet.DefaultConfig())
	a1, a2 := identity.FromSeed(46701), identity.FromSeed(46702)
	anchors := map[ports.NodeID]bool{a1.NodeID(): true, a2.NodeID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-467")}}
	chain.Sign(g, a1.Signer())
	ccfg := chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors, AnchorQuorum: 1,
		MatureValidators: 99, WSPeriodBlocks: period}
	mk := func(id *identity.Identity) *Node {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		nd.EnableBond(id.Signer(), 2<<20)
		ch := chain.New(ccfg, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		nd.EnableChain(ch, id.Signer())
		nd.EnableObjectiveChain()
		return nd
	}
	n1, n2 := mk(a1), mk(a2)
	n2.Bootstrap([]ports.NodeID{a1.NodeID()}, func() {})
	sched.Run()
	return n1, n2, a1, a2, sched
}

// TestANodeTooFarBehindStopsWithTheRemedy: a fresh node with no checkpoint on a network more than the
// period old does not retry its sync forever: its sync proves the gap (the fork replays and still
// lies past the period) and hands the weak-subjectivity error to the daemon's handler once, which
// prints the remedy and exits. Positive control: on a network younger than the period the same node
// syncs and the handler is never called.
func TestANodeTooFarBehindStopsWithTheRemedy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grown  int
		wantWS bool
	}{
		{"older than the period", 12, true},
		{"younger than the period", 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n1, n2, a1, a2, sched := wsPair(t, 6)
			growChain(t, n1, a1, a2, tc.grown)
			var calls []error
			n2.SetOnWeakSubjectivity(func(err error) { calls = append(calls, err) })
			for i := 0; i < 3; i++ { // several sweeps: a gap is reported once, never retried
				n2.SyncChain([]ports.NodeID{n1.ID()}, func(int, error) {})
				sched.Run()
			}
			if !tc.wantWS {
				if len(calls) != 0 {
					t.Fatalf("a node inside the period must sync, not stop: %v", calls)
				}
				if h1, _ := n1.Chain().Head(); func() bool { h2, _ := n2.Chain().Head(); return h1 != h2 }() {
					t.Fatal("control: the node inside the period must reach the network's head")
				}
				return
			}
			if len(calls) != 1 || !errors.Is(calls[0], chain.ErrWeakSubjectivityGap) {
				t.Fatalf("a node past the period must stop once with the weak-subjectivity error, got %v", calls)
			}
			if _, next := n2.Chain().Head(); next != 1 {
				t.Fatal("a node that stopped must have adopted nothing")
			}
		})
	}
}

// TestANodeOfflineLongerThanThePeriodStopsWithTheRemedy: a node that synced, then fell more than the
// period behind, stops once with the weak-subjectivity error and keeps the history it had. The
// positive control is the same node falling behind by less than the period, which catches up.
func TestANodeOfflineLongerThanThePeriodStopsWithTheRemedy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		behind int
		wantWS bool
	}{
		{"longer than the period", 10, true},
		{"shorter than the period", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n1, n2, a1, a2, sched := wsPair(t, 6)
			growChain(t, n1, a1, a2, 2)
			n2.SyncChain([]ports.NodeID{n1.ID()}, func(int, error) {})
			sched.Run()
			if _, next := n2.Chain().Head(); next != 3 {
				t.Fatalf("rig: the node must first sync to height 2, at %d", next-1)
			}
			growMore(t, n1, a1, a2, tc.behind) // the node is away while the network moves on
			var calls []error
			n2.SetOnWeakSubjectivity(func(err error) { calls = append(calls, err) })
			n2.SyncChain([]ports.NodeID{n1.ID()}, func(int, error) {})
			sched.Run()
			h1, _ := n1.Chain().Head()
			h2, next := n2.Chain().Head()
			if !tc.wantWS {
				if len(calls) != 0 || h1 != h2 {
					t.Fatalf("control: a node away for less than the period catches up (calls %v)", calls)
				}
				return
			}
			if len(calls) != 1 || !errors.Is(calls[0], chain.ErrWeakSubjectivityGap) {
				t.Fatalf("a node offline past the period must stop once with the weak-subjectivity error, got %v", calls)
			}
			if next != 3 {
				t.Fatalf("a node that stopped must keep its own history (at %d)", next-1)
			}
		})
	}
}

// growMore is growChain continued: entries named by height, so it can run after growChain.
func growMore(t *testing.T, n1 *Node, a1, a2 *identity.Identity, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		prev, next := n1.Chain().Head()
		b := &chain.Block{Version: 1, Height: next, Prev: prev,
			Entries: []ports.Entry{mkEntry(fmt.Sprintf("ws-offline-block-%d", next))}}
		chain.Sign(b, a1.Signer())
		b.Atts = []chain.Attestation{chain.Attest(b, a2.Signer())}
		if err := n1.Chain().Append(*b); err != nil {
			t.Fatalf("grow block at %d: %v", next, err)
		}
	}
}
