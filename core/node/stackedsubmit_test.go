package node

import (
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

// TestSubmittedInitStepsCostAPlotAndShareBlockSpace: a validator that does not propose submits its
// stacked initialization steps for a proposer to carry. The receiving validator refuses a step
// relayed by anyone but its own validator, refuses a first step (layer-0 Commit) from a peer that
// has not passed its bond audit for a plot that size, admits it once the peer has, and carries at
// most one peer Commit in a block, so fresh keys cannot buy the block space joiners need.
func TestSubmittedInitStepsCostAPlotAndShareBlockSpace(t *testing.T) {
	const bondSize = int64(256) << 10
	sched := simclock.New()
	net := simnet.New(sched, 5, simnet.DefaultConfig())
	rid, jid, kid := identity.FromSeed(9401), identity.FromSeed(9402), identity.FromSeed(9403)
	anchors := map[ports.NodeID]bool{rid.NodeID(): true, identity.FromSeed(9404).NodeID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-stacked-submit")}}
	chain.Sign(g, rid.Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 128 << 10, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99,
		StackedActivationHeight: 1, ByzantineQuorum: true, DrawWindowSeconds: 5}

	mk := func(id *identity.Identity, stacked bool) (*Node, *credit.Ledger) {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		led := credit.New(50_000, 0)
		nd.SetLedger(led)
		if stacked {
			stores := &memLayerStores{nb: bond.NumBlocks(bondSize), dropped: map[int]bool{}}
			if _, err := nd.EnableStackedBond(id.Signer(), bondSize, stores); err != nil {
				t.Fatal(err)
			}
		}
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		nd.EnableChain(ch, id.Signer())
		nd.EnableObjectiveChain()
		return nd, led
	}
	r, rLedger := mk(rid, false)
	j, _ := mk(jid, true)
	k, _ := mk(kid, true)

	firstStep := func(nd *Node) chain.BondInit {
		_, h := nd.chain.Head()
		e, ok := nd.bondInitStep(h, true)
		if !ok || e.IsProve() || e.Layer != 0 {
			t.Fatalf("expected a layer-0 Commit to be due, got %+v (due %v)", e, ok)
		}
		return e
	}
	submit := func(from ports.NodeID, e chain.BondInit) {
		raw, err := encBondInit(e)
		if err != nil {
			t.Fatal(err)
		}
		r.handleSubmitBondInit(from, ports.Message{Kind: ports.MsgSubmitBondInit, Data: raw})
	}
	ej, ek := firstStep(j), firstStep(k)

	submit(kid.NodeID(), ej) // J's step, relayed by K
	if len(r.pendingBondInits) != 0 {
		t.Fatal("a step relayed by another identity was queued")
	}
	submit(jid.NodeID(), ej) // J's own, but J has proved no plot to R
	if len(r.pendingBondInits) != 0 {
		t.Fatal("a first step from a peer with no audited plot was queued: a fresh key bought a slot")
	}
	rLedger.RecordBondChallenge(jid.NodeID(), ports.HashBytes([]byte("j-final")), bondSize/2, true, 1)
	submit(jid.NodeID(), ej) // proved a plot, but smaller than the one it commits
	if len(r.pendingBondInits) != 0 {
		t.Fatal("a first step was queued for a plot larger than the one the peer proved")
	}
	rLedger.RecordBondChallenge(jid.NodeID(), ports.HashBytes([]byte("j-final")), bondSize, true, 2)
	submit(jid.NodeID(), ej)
	if len(r.pendingBondInits) != 1 {
		t.Fatalf("a first step from a peer that passed its audit was not queued (held %d)", len(r.pendingBondInits))
	}
	rLedger.RecordBondChallenge(kid.NodeID(), ports.HashBytes([]byte("k-final")), bondSize, true, 3)
	submit(kid.NodeID(), ek)
	if len(r.pendingBondInits) != 2 {
		t.Fatalf("a second audited joiner's step was not queued (held %d)", len(r.pendingBondInits))
	}

	prev, h := r.chain.Head()
	b := &chain.Block{Height: h, Prev: prev}
	r.foldPeerBondInits(b)
	if len(b.BondInits) != 1 {
		t.Fatalf("a block carried %d peer Commits, want 1 (one per block, so Commits cannot crowd out proofs)", len(b.BondInits))
	}
	if len(r.pendingBondInits) != 2 {
		t.Fatalf("the step left for a later block was dropped (held %d)", len(r.pendingBondInits))
	}
	if carriesLayerProof(b) {
		t.Fatal("a block of Commits reported a layer proof")
	}
	if !carriesLayerProof(&chain.Block{BondInits: []chain.BondInit{{Proof: []byte{1}}}}) {
		t.Fatal("a block carrying a layer proof was not recognised, so it could be digest-relayed and refused as pruned")
	}
}
