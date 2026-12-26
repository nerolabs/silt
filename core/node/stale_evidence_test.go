package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/markstore"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// EVIDENCE THE CHAIN STOPS ADMITTING DOES NOT STOP ITS HOLDER FROM PROPOSING.
//
// A bonded validator double-signs and the proof reaches three of four anchors. The fourth, which does
// not hold it, proposes the next block, and there the culprit's bond lapses. A strict chain refuses
// evidence against an identity that is not a qualified validator, so each holder's own pre-check
// refused every block it made, until it restarted. The culprit chooses when its bond lapses and whom
// it tells, so it could stop every anchor.
func TestEvidenceAgainstALapsedBondDoesNotStopItsHolder(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	var ids []*identity.Identity
	anchors := map[ports.NodeID]bool{}
	var all []ports.NodeID
	var regs []chain.BondReg
	for i := 0; i < 5; i++ {
		id := identity.FromSeed(int64(9700 + i))
		ids = append(ids, id)
		if i < 4 {
			anchors[id.NodeID()] = true
			all = append(all, id.NodeID())
		}
		regs = append(regs, chain.BondReg{Validator: pubOf(id), Root: ports.HashBytes(pubOf(id)), Size: 2 << 20})
	}
	culprit := ids[4]
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("g-lapse")}, BondRegs: regs}
	chain.Sign(g, ids[0].Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors, AnchorQuorum: 1,
		MatureValidators: 99, BondTTLBlocks: 4, StrictPayloads: true, Era3ActivationHeight: 1, Era4ActivationHeight: 1}
	var nodes []*Node
	for _, id := range ids[:4] {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		ch.SetBondVerifier(mcStubVerify)
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		nd.EnableChain(ch, id.Signer())
		if err := nd.SetSignMarkStore(markstore.NewMem()); err != nil {
			t.Fatal(err)
		}
		nd.cfg.ProposeDelay = 0
		nodes = append(nodes, nd)
	}
	step := func(nd *Node, label string) error {
		nd.pendingEntries = []pendingEntry{{E: mkEntry(label)}}
		return proposeNow(nd, all, sched)
	}
	for i := 0; i < 4; i++ {
		if err := step(nodes[0], "h"+string(rune('a'+i))); err != nil {
			t.Fatalf("height %d: %v", i+1, err)
		}
	}
	gen := nodes[0].chain.Blocks(0)[0]
	fork := func(culprit *identity.Identity, name string) chain.Block {
		b := chain.Block{Version: chain.BlockVersionWitnessable, Height: 1, Prev: gen.Hash(), Entries: []ports.Entry{mkEntry(name)}}
		chain.Sign(&b, ids[0].Signer())
		b.Atts = append(b.Atts, chain.AttestAt(&b, culprit.Signer(), 0, chain.PhasePrepare, nodes[0].chainID()))
		return b
	}
	e := chain.Equivocation{Culprit: pubOf(culprit), A: fork(culprit, "A"), B: fork(culprit, "B")}
	for _, nd := range nodes[1:] {
		raw, _ := encSlash(e)
		nd.handleSubmitSlash(identity.FromSeed(4242).NodeID(), ports.Message{Kind: ports.MsgSubmitSlash, Data: raw})
	}
	if len(nodes[1].pendingSlashes) != 1 {
		t.Fatal("premise: evidence not queued")
	}
	if err := step(nodes[0], "h5"); err != nil { // the culprit's bond lapses here, node 0 not having the evidence
		t.Fatal(err)
	}
	if nodes[1].chain.BondedSize(culprit.NodeID()) != 0 {
		t.Fatal("premise: the culprit's bond has not lapsed")
	}
	holder := nodes[1]
	// A second culprit is an anchor, which stays qualified: evidence against it must still commit.
	// The holder starts with a form of it a strict chain refuses, which the good one replaces.
	anchor := ids[3]
	good := chain.Equivocation{Culprit: pubOf(anchor), A: fork(anchor, "C"), B: fork(anchor, "D")}
	if holder.chain.SlashAdmissible(good) {
		t.Fatal("premise: a strict chain admits evidence that carries whole blocks")
	}
	holder.pendingSlashes = append(holder.pendingSlashes, good)
	holder.slashQueued[anchor.NodeID()] = true
	raw, _ := encSlash(good)
	holder.handleSubmitSlash(identity.FromSeed(4242).NodeID(), ports.Message{Kind: ports.MsgSubmitSlash, Data: raw})
	if len(holder.pendingSlashes) != 2 || !holder.chain.SlashAdmissible(holder.pendingSlashes[1]) {
		t.Fatal("evidence the chain admits did not replace evidence it refuses")
	}
	if err := step(holder, "h6"); err != nil {
		t.Fatalf("a validator holding evidence against a lapsed bond could not propose: %v", err)
	}
	if !holder.chain.IsSlashed(anchor.NodeID()) {
		t.Fatal("evidence the chain still admits was dropped with the stale one")
	}
	if n := len(holder.pendingSlashes); n > 1 || (n == 1 && holder.pendingSlashes[0].CulpritID() != anchor.NodeID()) || holder.slashQueued[culprit.NodeID()] {
		t.Fatal("the refused evidence stayed queued, or still bars the same culprit from being reported again")
	}
}
