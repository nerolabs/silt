package node

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/markstore"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/demand"
	"github.com/nerolabs/silt/ports"
)

// closedPublishingNet is era4AnchorNet on a network whose genesis names nodes 0 and 1 as its only
// token issuers.
func closedPublishingNet(t *testing.T) ([]*Node, []*identity.Identity, *simnet.Network) {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	net.EnableHeldDelivery()
	ids := make([]*identity.Identity, 4)
	anchors := map[ports.NodeID]bool{}
	for i := range ids {
		ids[i] = identity.FromSeed(int64(7700 + i))
		anchors[ids[i].NodeID()] = true
	}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("g-closed")}}
	chain.Sign(g, ids[0].Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors,
		MatureValidators: 99, Era3ActivationHeight: 3, Era4ActivationHeight: 3,
		TokenIssuers: chain.SortedIDs([]ports.NodeID{ids[0].NodeID(), ids[1].NodeID()})}
	nodes := make([]*Node, len(ids))
	for i, id := range ids {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		ch.SetBondVerifier(mcStubVerify)
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatalf("genesis: %v", err)
		}
		nd.EnableChain(ch, id.Signer())
		if err := nd.SetSignMarkStore(markstore.NewMem()); err != nil {
			t.Fatal(err)
		}
		nodes[i] = nd
	}
	return nodes, ids, net
}

// TestABondedNonIssuerCannotStallProposers: on a closed-publishing network a bonded validator that
// is not a token issuer stages no key of its own, every proposer refuses its submitted keys across
// several epochs, a key that reached a queue anyway is never folded, and the issuers keep
// committing blocks throughout.
func TestABondedNonIssuerCannotStallProposers(t *testing.T) {
	nodes, ids, net := closedPublishingNet(t)
	all := make([]ports.NodeID, len(ids))
	for i, id := range ids {
		all[i] = id.NodeID()
	}
	saturateValidatorsSeen(t, nodes, net, all)
	issuer, stranger := nodes[0], nodes[3]
	stranger.EnableBond(ids[3].Signer(), 2<<20)
	if err := proposeOnce(t, stranger, net, all, "stranger-bonds"); err != nil {
		t.Fatalf("the stranger's bonding proposal must commit: %v", err)
	}
	if !stranger.chain.IsBonded(stranger.id) {
		t.Fatal("setup: the stranger must be bonded")
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	stranger.SetDemandIssuerKey(rand.Reader, stranger.DemandEpoch(), key)
	if len(stranger.pendingIssuerKeys) != 0 {
		t.Fatalf("a non-issuer must stage no key registration, staged %d", len(stranger.pendingIssuerKeys))
	}

	fp := demand.KeyFingerprint(&key.PublicKey)
	epoch := issuer.DemandEpoch()
	for e := epoch; e <= epoch+chain.IssuerKeyPrePublish; e++ {
		raw := issuerKeyRegEncode(chain.SignIssuerKeyReg(ids[3].Signer(), e, fp))
		for _, p := range []*Node{nodes[0], nodes[1], nodes[2]} {
			stranger.request(p.id, ports.Message{Kind: ports.MsgSubmitIssuerKeyReg, Data: raw}, func(ports.Message, error) {})
		}
	}
	drainHeld(t, net, fifo)
	for i, p := range nodes[:3] {
		if len(p.pendingPeerIssuerKeys) != 0 {
			t.Fatalf("node %d queued a non-issuer's key registration", i)
		}
	}

	// Belt and braces: a registration already in a proposer's queue is never folded.
	issuer.pendingPeerIssuerKeys = append(issuer.pendingPeerIssuerKeys, chain.SignIssuerKeyReg(ids[3].Signer(), epoch, fp))
	for i := 0; i < 4; i++ {
		if err := proposeOnce(t, issuer, net, all, "after-"+string(rune('0'+i))); err != nil {
			t.Fatalf("the issuer's proposal %d must commit while a stranger pushes keys: %v", i, err)
		}
	}
	if _, ok := issuer.chain.IssuerKeyCommitment(stranger.id, epoch); ok {
		t.Fatal("a non-issuer's key must never commit")
	}
}
