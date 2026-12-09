package node

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// THE PUSH REPRO. A peer sends a trusted network's follower one MsgCommitBlock that it proposed and
// signed alone. A stranger's block is refused and not acknowledged, because the genesis names the
// validator. CONTROL: the same block proposed by the named validator is appended and acknowledged.
func TestATrustedFollowerRefusesAStrangersPushedBlock(t *testing.T) {
	validator, stranger := identity.FromSeed(77111), identity.FromSeed(77112)
	push := func(proposer *identity.Identity) (int, []bool) {
		sched := simclock.New()
		net := simnet.New(sched, 4, simnet.DefaultConfig())
		fol := identity.FromSeed(77110)
		cfg := chain.Config{Quorum: 0, StrictPayloads: true, Era3ActivationHeight: 1, Era4ActivationHeight: 1, SoleProposer: validator.NodeID()}
		p := chain.ParamsFromConfig(cfg, 0)
		g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("trusted-genesis")}, Params: &p}
		chain.Sign(&g, identity.FromSeed(77100).Signer())

		nd := New(fol.NodeID(), DefaultConfig(), sched, net.Endpoint(fol.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 }) // -min-rep 0
		if err := ch.AppendGenesis(g); err != nil {
			t.Fatal(err)
		}
		nd.EnableChain(ch, fol.Signer())

		rk, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		reg, err := chain.SignPublishKeyReg(identity.FromSeed(77113).Signer(), rk, ch.ChainID())
		if err != nil {
			t.Fatal(err)
		}
		b := chain.Block{Version: chain.BlockVersionWitnessable, Height: 1, Prev: g.Hash(), PublishKeys: []chain.PublishKeyReg{reg}}
		if err := ch.PopulateEra4Roots(&b); err != nil {
			t.Fatal(err)
		}
		chain.Sign(&b, proposer.Signer())
		b.PrepareQC = []chain.Attestation{chain.AttestAt(&b, proposer.Signer(), 0, chain.PhasePrepare, ch.ChainID())}
		b.Atts = []chain.Attestation{chain.AttestAt(&b, proposer.Signer(), 0, chain.PhasePrecommit, ch.ChainID())}

		peer := net.Endpoint(proposer.NodeID())
		var acks []bool
		peer.SetHandler(func(_ ports.NodeID, m ports.Message) {
			if m.Kind == ports.MsgCommitAck {
				acks = append(acks, m.OK)
			}
		})
		_ = peer.Send(fol.NodeID(), ports.Message{Kind: ports.MsgCommitBlock, RID: 1, Data: chain.Encode(&b)})
		sched.Run()
		return ch.Len(), acks
	}
	if n, acks := push(stranger); n != 1 || (len(acks) == 1 && acks[0]) {
		t.Fatalf("the follower appended a block a stranger proposed and signed alone (len %d, acks %v)", n, acks)
	}
	if n, acks := push(validator); n != 2 || len(acks) != 1 || !acks[0] {
		t.Fatalf("CONTROL: the follower must append and acknowledge the named validator's block (len %d, acks %v)", n, acks)
	}
}
