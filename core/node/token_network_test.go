package node

import (
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/adapters/guardstore"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/demand"
	"github.com/nerolabs/silt/core/relaypay"
	"github.com/nerolabs/silt/ports"
)

// otherNet is a second network on which the same issuer keys are valid.
var otherNet = ports.HashBytes([]byte("another network, same keys"))

// TestACreditFromAnotherNetworkIsRefusedByItsIssuer: an issuer on network Y spends a credit minted
// for Y under its key (control) and refuses one minted for network X under the same key.
func TestACreditFromAnotherNetworkIsRefusedByItsIssuer(t *testing.T) {
	publishKey, committed := csKeys(t)
	iss, _ := csBootIssuer(t, csIssuerSeed, publishKey, committed, guardstore.NewMem())
	atCreditEpoch(iss, 10)
	if err := spendCredit(iss, epochCredit(t, otherNet, publishKey, 10)); !errors.Is(err, errCreditRefused) {
		t.Fatalf("a credit minted for another network under this issuer's key must be refused, got %v", err)
	}
	if err := spendCredit(iss, epochCredit(t, iss.chainID(), publishKey, 10)); err != nil {
		t.Fatalf("CONTROL: a credit minted for this network must spend: %v", err)
	}
}

// TestADemandTokenFromAnotherNetworkDoesNotOpenASession: a delivery server on network Y opens a
// session on a token minted for Y under its committed key (control) and refuses one minted for X
// under the same key.
func TestADemandTokenFromAnotherNetworkDoesNotOpenASession(t *testing.T) {
	const E = 3
	nd, keyE, ledger, _ := liveEpochServer(t, E)
	fID, gID := identity.FromSeed(7401), identity.FromSeed(7402)
	ledger.Register(fID.NodeID())
	ledger.Register(gID.NodeID())
	ledger.Register(nd.id)
	foreign := mintDemandTokenUnder(t, otherNet, keyE, E)
	if _, err := nd.OpenDeliverySession(fID.NodeID(), demand.SignSessionOpen(fID.Signer(), nd.id, []demand.Token{foreign})); err == nil {
		t.Fatal("a demand token minted for another network under this server's key must not open a session")
	}
	own := mintDemandTokenUnder(t, nd.chainID(), keyE, E)
	if _, err := nd.OpenDeliverySession(gID.NodeID(), demand.SignSessionOpen(gID.Signer(), nd.id, []demand.Token{own})); err != nil {
		t.Fatalf("CONTROL: a token minted for this network must open a session: %v", err)
	}
}

// TestARelayAnchorFromAnotherNetworkDoesNotFundASession: a relay on network Y opens a session on
// an anchor minted for Y under its key (control) and refuses one minted for X under the same key.
func TestARelayAnchorFromAnotherNetworkDoesNotFundASession(t *testing.T) {
	cl := newAnchorCluster(t, 8500, 1, 0, shippedGrant, nil)
	r := cl.relays[0]
	foreign := mintAnchorUnder(t, otherNet, r.key, 0)
	if _, err := r.open(newEphemeral(8590), freshChain(t, "net-foreign", 8).Root(), 8, []relaypay.Anchor{foreign}); err == nil {
		t.Fatal("an anchor minted for another network under this relay's key must not fund a session")
	}
	if _, err := r.open(newEphemeral(8591), freshChain(t, "net-own", 8).Root(), 8, []relaypay.Anchor{r.mintAnchor(t, 0)}); err != nil {
		t.Fatalf("CONTROL: an anchor minted for this network must fund a session: %v", err)
	}
}

// TestAChainlessRequesterWithoutANetworkBlindsNothing: a node that holds no chain and was told no
// network refuses to gather a token or mint a credit (ErrNoNetworkIdentity), before any request.
// Told one, it proceeds (control: it gets as far as the issuer).
func TestAChainlessRequesterWithoutANetworkBlindsNothing(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	id := identity.FromSeed(7501)
	p := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
	issuer := identity.FromSeed(7502).NodeID()
	pub := func(ports.NodeID) *rsa.PublicKey { return &cachedRSAKey(t, 4).PublicKey }
	var gerr, cerr error
	rng := mrand.New(mrand.NewSource(1))
	serial := make([]byte, 32)
	p.AcquireToken(rng, serial, []ports.NodeID{issuer}, pub, 1, func(_ *ports.PublishToken, err error) { gerr = err })
	p.AcquireCredits(rng, issuer, 1, pub, func(_ []ports.PublishCredit, err error) { cerr = err })
	sched.Run()
	if !errors.Is(gerr, ErrNoNetworkIdentity) || !errors.Is(cerr, ErrNoNetworkIdentity) {
		t.Fatalf("with no network a requester must blind nothing: token %v, credit %v", gerr, cerr)
	}
	if err := p.SetNetworkIdentity(otherNet); err != nil {
		t.Fatal(err)
	}
	p.AcquireCredits(rng, issuer, 1, pub, func(_ []ports.PublishCredit, err error) { cerr = err })
	sched.Run()
	if errors.Is(cerr, ErrNoNetworkIdentity) {
		t.Fatal("CONTROL: told its network, the requester must go on to ask the issuer")
	}
}
