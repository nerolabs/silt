package node

import (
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

const otherValidatorEvent = "another validator is proposing on this network; trusted mode runs one validator — its block is refused and this chain is unchanged"

// otherRig is a trusted validator A and a raw peer B that sends A a committed block B proposed
// on A's genesis.
type otherRig struct {
	sched *simclock.Scheduler
	n     *Node
	peer  *simnet.Endpoint
	bID   ports.NodeID
	block chain.Block
	acks  []bool
	votes []bool
	lg    *levelCaptureLog
}

func newOtherRig(t *testing.T, sole, forge bool) *otherRig {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, 4, simnet.DefaultConfig())
	a, b := identity.FromSeed(51201), identity.FromSeed(51202)
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-trusted")}}
	chain.Sign(&g, a.Signer())
	nd := New(a.NodeID(), DefaultConfig(), sched, net.Endpoint(a.NodeID()), memstore.New())
	nd.SetLedger(credit.New(50_000, 0))
	cfg := chain.Config{Quorum: 0}
	if sole {
		cfg.SoleProposer = a.NodeID() // the genesis names this node
	}
	ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	if err := ch.AppendGenesis(g); err != nil {
		t.Fatal(err)
	}
	nd.EnableChain(ch, a.Signer())
	lg := &levelCaptureLog{}
	nd.SetLogger(lg)

	blk := chain.Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{mkEntry("b-own")}}
	chain.Sign(&blk, b.Signer())
	if forge {
		blk.ProposerSig = append([]byte(nil), blk.ProposerSig...)
		blk.ProposerSig[len(blk.ProposerSig)/2] ^= 0xff
	}
	r := &otherRig{sched: sched, n: nd, peer: net.Endpoint(b.NodeID()), bID: b.NodeID(), block: blk, lg: lg}
	r.peer.SetHandler(func(_ ports.NodeID, msg ports.Message) {
		switch msg.Kind {
		case ports.MsgCommitAck:
			r.acks = append(r.acks, msg.OK)
		case ports.MsgAttestReply:
			r.votes = append(r.votes, msg.OK)
		}
	})
	return r
}

func (r *otherRig) send(times int) {
	for i := 0; i < times; i++ {
		_ = r.peer.Send(r.n.ID(), ports.Message{Kind: ports.MsgCommitBlock, RID: uint64(i + 1), Data: chain.Encode(&r.block)})
		r.sched.Run()
	}
}

func (r *otherRig) logged() int {
	n := 0
	for _, e := range r.lg.events {
		if e == otherValidatorEvent {
			n++
		}
	}
	return n
}

// A trusted validator refuses a committed block another validator proposed, keeps its chain, and
// reports the other validator: counted on every refusal, logged at error on the 1st, 2nd, 4th ...
// (5 refusals, 3 lines), and shown by OtherValidator. A forged block is refused and reports no one.
// Ablation: on a network that names no validator the same block is appended.
func TestTrustedValidatorReportsAnotherValidatorAndKeepsItsChain(t *testing.T) {
	r := newOtherRig(t, true, false)
	r.send(5)
	if got := r.n.Chain().Len(); got != 1 {
		t.Fatalf("the other validator's block was appended: len %d, want 1", got)
	}
	for i, ok := range r.acks {
		if ok {
			t.Fatalf("commit %d acknowledged as accepted", i+1)
		}
	}
	o := r.n.OtherValidator()
	if o.Count != 5 || o.ID != fmt.Sprintf("%x", r.bID[:]) || o.Height != 1 || o.Via != "commit" {
		t.Fatalf("OtherValidator = %+v, want 5 refusals naming %x at height 1 via commit", o, r.bID[:])
	}
	if got := r.logged(); got != 3 {
		t.Fatalf("logged %d times for 5 refusals, want 3 (1st, 2nd, 4th)", got)
	}
	if _, lvl, _ := r.lg.last(otherValidatorEvent); lvl != ports.LogError {
		t.Fatalf("logged at %v, want error", lvl)
	}

	f := newOtherRig(t, true, true)
	f.send(2)
	if o := f.n.OtherValidator(); o.Count != 0 || f.logged() != 0 {
		t.Fatalf("a forged block reported another validator: %+v", o)
	}
	if f.n.Chain().Len() != 1 {
		t.Fatal("a forged block was appended")
	}

	ab := newOtherRig(t, false, false)
	ab.send(1)
	if ab.n.Chain().Len() != 2 {
		t.Fatalf("ablation: on a network that names no validator the block must be appended, len %d", ab.n.Chain().Len())
	}
	if ab.n.OtherValidator().Count != 0 {
		t.Fatal("ablation: a replica without the setting reported another validator")
	}
}

func (r *otherRig) propose() {
	_ = r.peer.Send(r.n.ID(), ports.Message{Kind: ports.MsgProposeBlock, RID: 99, Data: chain.Encode(&r.block)})
	r.sched.Run()
}

// A trusted validator signs no proposal another validator made: the proposal passes the
// network's own checks (ValidateProposal), and the node then refuses it as another validator's
// and reports it. A forged proposal is refused and reports no one. Ablation: without the
// sole-proposer setting the same proposal is attested.
func TestTrustedValidatorSignsNoProposalFromAnotherValidator(t *testing.T) {
	r := newOtherRig(t, true, false)
	r.propose()
	if len(r.votes) != 1 || r.votes[0] {
		t.Fatalf("replies %v, want one refusal", r.votes)
	}
	if o := r.n.OtherValidator(); o.Count != 1 || o.Via != "proposal" || o.ID != fmt.Sprintf("%x", r.bID[:]) {
		t.Fatalf("OtherValidator = %+v, want one refusal via proposal naming %x", o, r.bID[:])
	}

	f := newOtherRig(t, true, true)
	f.propose()
	if len(f.votes) != 1 || f.votes[0] {
		t.Fatalf("forged: replies %v, want one refusal", f.votes)
	}
	if o := f.n.OtherValidator(); o.Count != 0 {
		t.Fatalf("a forged proposal reported another validator: %+v", o)
	}

	ab := newOtherRig(t, false, false)
	ab.propose()
	if len(ab.votes) != 1 || !ab.votes[0] {
		t.Fatalf("ablation: on a network that names no validator the proposal must be attested, replies %v", ab.votes)
	}
}
