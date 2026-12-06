package node

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/markstore"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// pkSwarm is a strict open-publishing network (tokens required, no genesis issuers, so publish keys
// are committed on chain) of two anchors at era 4, and a chainless publisher.
type pkSwarm struct {
	sched *simclock.Scheduler
	net   *simnet.Network
	a, b  *Node // a proposes; b attests only
	p     *Node // chainless publisher
	all   []ports.NodeID
	ids   []*identity.Identity
}

func newPKSwarm(t *testing.T) pkSwarm {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	net.EnableHeldDelivery()
	ids := []*identity.Identity{identity.FromSeed(7810), identity.FromSeed(7811)}
	anchors := map[ports.NodeID]bool{ids[0].NodeID(): true, ids[1].NodeID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("g-pk")}}
	chain.Sign(g, ids[0].Signer())
	cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors,
		MatureValidators: 99, Era3ActivationHeight: 1, Era4ActivationHeight: 1,
		StrictPayloads: true, TokenQuorum: 1, PublishKeyRotationBlocks: 2, PublishKeyOverlapBlocks: 1}
	nodes := make([]*Node, 2)
	for i, id := range ids {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(0, 0)) // no publish fee: the gather is what is under test
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		ch.SetBondVerifier(mcStubVerify)
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatalf("genesis: %v", err)
		}
		ch.SetIssuerKeyFetch(func(ports.NodeID) *rsa.PublicKey { return nil }) // a cold cache, always
		nd.EnableChain(ch, id.Signer())
		if err := nd.SetSignMarkStore(markstore.NewMem()); err != nil {
			t.Fatal(err)
		}
		nodes[i] = nd
	}
	pid := identity.FromSeed(7812)
	p := New(pid.NodeID(), DefaultConfig(), sched, net.Endpoint(pid.NodeID()), memstore.New())
	p.SetLedger(credit.New(50_000, 0))
	// A chainless publisher binds its tokens to the network its operator names (-chain-id).
	if err := p.SetNetworkIdentity(nodes[0].chain.ChainID()); err != nil {
		t.Fatal(err)
	}
	return pkSwarm{sched: sched, net: net, a: nodes[0], b: nodes[1], p: p, all: []ports.NodeID{ids[0].NodeID(), ids[1].NodeID()}, ids: ids}
}

// bondB commits b's bond, so the canonical issuer list (ranked by bond) names it.
func (s pkSwarm) bondB(t *testing.T) {
	t.Helper()
	s.b.EnableBond(s.ids[1].Signer(), 2<<20)
	head, _ := s.b.chain.Head()
	reg, ok := s.b.RegisterBondReg(head)
	if !ok {
		t.Fatal("setup: b could not build its bond reg")
	}
	s.a.handleChain(s.b.id, ports.Message{Kind: ports.MsgSubmitBondReg, Data: bondRegEncode(reg)})
	if err := s.proposeKeysOnly(t); err != nil {
		t.Fatalf("setup: the bond-carrying proposal must commit: %v", err)
	}
	if !s.a.chain.IsBonded(s.b.id) {
		t.Fatal("setup: b's bond is not committed")
	}
}

// proposeKeysOnly drives one proposal from s.a whose only payload is what the proposer folds in
// (publish-key registrations), and returns its error (nil: committed).
func (s pkSwarm) proposeKeysOnly(t *testing.T) error {
	t.Helper()
	prev, h := s.a.chain.Head()
	b := &chain.Block{Version: chain.BlockVersion, Height: h, Prev: prev}
	var done bool
	var perr error
	s.a.proposeBlock(b, []ports.NodeID{s.b.id}, s.all, 0, func(err error) { done, perr = true, err })
	drainHeld(t, s.net, fifo)
	if !done {
		t.Fatal("the proposal never completed")
	}
	return perr
}

func pkRSA(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// TestAnAttestOnlyIssuersKeyIsCommittedOnEveryReplica: a token issuer that never proposes submits
// its registration; the proposer queues it, carries it, and both replicas commit the key. A node
// with no issuer key submits nothing (control).
func TestAnAttestOnlyIssuersKeyIsCommittedOnEveryReplica(t *testing.T) {
	s := newPKSwarm(t)
	if s.b.ownPublishKeyRegDue() != nil {
		t.Fatal("control: a node with no issuer key has nothing to register")
	}
	k := pkRSA(t)
	s.b.EnableTokenIssuer(rand.Reader, k)
	if s.b.ownPublishKeyRegDue() == nil {
		t.Fatal("an issuer whose key is not committed must have a registration due")
	}
	s.b.submitOwnPublishKey([]ports.NodeID{s.a.id})
	drainHeld(t, s.net, fifo)
	if len(s.a.pendingPeerPublishKeys) != 1 || !s.a.publishKeysFoldable() {
		t.Fatalf("the proposer must queue the submitted registration and count it as work (%d queued)", len(s.a.pendingPeerPublishKeys))
	}
	if err := s.proposeKeysOnly(t); err != nil {
		t.Fatalf("the registration-carrying proposal must commit: %v", err)
	}
	want := blindtoken.MarshalPub(&k.PublicKey)
	for _, nd := range []*Node{s.a, s.b} {
		if got, ok := nd.chain.CommittedPublishKey(s.b.id); !ok || string(got) != string(want) {
			t.Fatalf("replica %s does not commit the key", nd.id)
		}
	}
	if s.b.ownPublishKeyRegDue() != nil || s.a.publishKeysFoldable() {
		t.Fatal("a committed key is no longer due anywhere")
	}
}

// TestAPublisherBlindsOnlyAgainstTheCommittedKey: a chainless publisher learns the committed keys
// with the canonical issuer list two validators agree on. Served the committed key, it gathers a
// token the chain accepts; served a different key, it refuses to blind and the gather fails.
func TestAPublisherBlindsOnlyAgainstTheCommittedKey(t *testing.T) {
	s := newPKSwarm(t)
	s.bondB(t)
	k := pkRSA(t)
	s.b.EnableTokenIssuer(rand.Reader, k)
	s.b.submitOwnPublishKey([]ports.NodeID{s.a.id})
	drainHeld(t, s.net, fifo)
	if err := s.proposeKeysOnly(t); err != nil {
		t.Fatalf("setup: %v", err)
	}
	var issuers []ports.NodeID
	var q int
	s.p.FetchPublishRequirementsFromAny(s.all, func(ids []ports.NodeID, quorum int, err error) {
		if err != nil {
			t.Fatalf("requirements: %v", err)
		}
		issuers, q = ids, quorum
	})
	drainHeld(t, s.net, fifo)
	if q != 1 || len(issuers) == 0 {
		t.Fatalf("setup: quorum %d, issuers %v", q, issuers)
	}
	if got, ok, on := s.p.committedPublishKey(s.b.id); !on || !ok || string(got) != string(blindtoken.MarshalPub(&k.PublicKey)) {
		t.Fatalf("the publisher must learn b's committed key with the list (on %v, ok %v)", on, ok)
	}
	gather := func(served *rsa.PublicKey) (*ports.PublishToken, error) {
		s.p.peerIssuerKeys[s.b.id] = served
		rng := mrand.New(mrand.NewSource(7))
		serial, _ := blindtoken.NewSerial(rng)
		var tok *ports.PublishToken
		var gerr error
		s.p.AcquireToken(rng, serial, []ports.NodeID{s.b.id}, s.p.IssuerKeyOf, 1, func(x *ports.PublishToken, err error) { tok, gerr = x, err })
		drainHeld(t, s.net, fifo)
		return tok, gerr
	}
	// Served a different key, the publisher never blinds: b is never asked to sign. (The gather
	// would fail anyway, since b signs under its real key; what is under test is that nothing
	// blinded under the served key ever leaves the publisher.)
	other := pkRSA(t)
	asked := len(s.b.tokenIssued)
	if _, err := gather(&other.PublicKey); !errors.Is(err, ErrTokenAcquire) {
		t.Fatalf("served a key that is not the committed one, the publisher must refuse to blind; got %v", err)
	}
	if len(s.b.tokenIssued) != asked {
		t.Fatal("the publisher sent a request blinded under a key that is not the committed one")
	}
	tok, err := gather(&k.PublicKey) // CONTROL
	if err != nil {
		t.Fatalf("served the committed key, the gather must succeed: %v", err)
	}
	if len(s.b.tokenIssued) == asked {
		t.Fatal("control: the successful gather must have asked b")
	}
	e := mkEntry("pk-publish")
	e.Token = tok
	for _, nd := range []*Node{s.a, s.b} {
		if err := nd.chain.ValidateEntry(e); err != nil {
			t.Fatalf("a token signed under the committed key must be accepted on %s: %v", nd.id, err)
		}
	}
	// A token b signs under a key it never registered counts nowhere, whatever any cache holds.
	iss := blindtoken.NewIssuer(rand.Reader, other)
	rng := mrand.New(mrand.NewSource(9))
	serial, _ := blindtoken.NewSerial(rng)
	blinded, secret, _ := blindtoken.Blind(rng, iss.Public(), s.a.chain.ChainID(), serial)
	bs, _ := iss.Issue(s.a.chain.ChainID(), func() error { return nil }, blinded)
	sig, err := blindtoken.Unblind(iss.Public(), s.a.chain.ChainID(), serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	bad := mkEntry("pk-publish-uncommitted")
	bad.Token = &ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: s.b.id, Sig: sig}}}
	for _, nd := range []*Node{s.a, s.b} {
		nd.peerIssuerKeys[s.b.id] = &other.PublicKey // even a node that cached the uncommitted key
		if err := nd.chain.ValidateEntry(bad); err == nil {
			t.Fatalf("a token under an uncommitted key must be refused on %s", nd.id)
		}
	}
}

// TestAYoungNetworksPublisherLearnsTheKeyHolders: before anyone bonds, the canonical list is the
// validators that committed a publish key, with their keys. Before any key is committed, the answer
// still says the network commits keys, so the publisher blinds against no served key.
func TestAYoungNetworksPublisherLearnsTheKeyHolders(t *testing.T) {
	s := newPKSwarm(t)
	learn := func() []ports.NodeID {
		t.Helper()
		var issuers []ports.NodeID
		s.p.FetchPublishRequirementsFromAny(s.all, func(ids []ports.NodeID, _ int, _ error) { issuers = ids })
		drainHeld(t, s.net, fifo)
		return issuers
	}
	if ids := learn(); len(ids) != 0 {
		t.Fatalf("setup: no key committed yet, so no signer to list; got %v", ids)
	}
	k := pkRSA(t)
	if _, _, on := s.p.committedPublishKey(s.b.id); !on {
		t.Fatal("an empty answer from a network that commits keys must still say so")
	}
	if s.p.blindKey(s.b.id, func(ports.NodeID) *rsa.PublicKey { return &k.PublicKey }) != nil {
		t.Fatal("with no committed key, the publisher must not blind against a served one")
	}
	s.b.EnableTokenIssuer(rand.Reader, k)
	s.b.submitOwnPublishKey([]ports.NodeID{s.a.id})
	drainHeld(t, s.net, fifo)
	if err := s.proposeKeysOnly(t); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if ids := learn(); len(ids) != 1 || ids[0] != s.b.id {
		t.Fatalf("the young network's signer list must be the key holders: %v", ids)
	}
	if pub := s.p.blindKey(s.b.id, func(ports.NodeID) *rsa.PublicKey { return nil }); pub == nil || string(blindtoken.MarshalPub(pub)) != string(blindtoken.MarshalPub(&k.PublicKey)) {
		t.Fatal("the publisher must blind against b's committed key")
	}
}
