package node

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// closedNet is a closed-publishing network of two pinned issuers (a, b), a chain-holding node that
// is not an issuer (x), and a chainless publisher (p), over a simulated network.
type closedNet struct {
	sched      *simclock.Scheduler
	a, b, x, p *Node
	rsaKeys    map[ports.NodeID]*rsa.PrivateKey
	chainID    ports.Hash
}

func newClosedNet(t *testing.T) closedNet {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, 4, simnet.DefaultConfig())
	ia, ib, ix, ip := identity.FromSeed(49001), identity.FromSeed(49002), identity.FromSeed(49003), identity.FromSeed(49004)
	cn := closedNet{sched: sched, rsaKeys: map[ports.NodeID]*rsa.PrivateKey{}}
	pinned := map[ports.NodeID][]byte{}
	for _, id := range []*identity.Identity{ia, ib} {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		cn.rsaKeys[id.NodeID()] = k
		pinned[id.NodeID()] = blindtoken.MarshalPub(&k.PublicKey)
	}
	cfg := chain.Config{Quorum: 1, StrictPayloads: true, TokenQuorum: 2, TokenIssuers: []ports.NodeID{ia.NodeID(), ib.NodeID()}, TokenIssuerKeys: pinned}
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g-490"))}}}
	chain.Sign(&g, ia.Signer())
	mk := func(id *identity.Identity, withChain bool) *Node {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		if withChain {
			ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
			if err := ch.AppendGenesis(g); err != nil {
				t.Fatal(err)
			}
			ch.SetIssuerKeyFetch(func(ports.NodeID) *rsa.PublicKey { return nil })
			nd.EnableChain(ch, id.Signer())
			cn.chainID = ch.ChainID()
		}
		return nd
	}
	cn.a, cn.b, cn.x, cn.p = mk(ia, true), mk(ib, true), mk(ix, true), mk(ip, false)
	return cn
}

// token is a valid 2-of-2 publish token from the pinned issuers.
func (cn closedNet) token(t *testing.T, net ports.Hash, seed int64) *ports.PublishToken {
	t.Helper()
	rng := mrand.New(mrand.NewSource(seed))
	serial, _ := blindtoken.NewSerial(rng)
	tok := &ports.PublishToken{Serial: serial}
	for _, nd := range []*Node{cn.a, cn.b} {
		iss := blindtoken.NewIssuer(rand.Reader, cn.rsaKeys[nd.ID()])
		blinded, secret, err := blindtoken.Blind(rng, iss.Public(), net, serial)
		if err != nil {
			t.Fatal(err)
		}
		bs, _ := iss.Issue(net, func() error { return nil }, blinded)
		sig, err := blindtoken.Unblind(iss.Public(), net, serial, bs, secret)
		if err != nil {
			t.Fatal(err)
		}
		tok.Sigs = append(tok.Sigs, ports.TokenSig{Validator: nd.ID(), Sig: sig})
	}
	return tok
}

func (cn closedNet) gather(t *testing.T, e ports.Entry) (ports.Entry, error) {
	t.Helper()
	return cn.gatherOn(t, cn.chainID, e)
}

func (cn closedNet) gatherOn(t *testing.T, chainID ports.Hash, e ports.Entry) (ports.Entry, error) {
	t.Helper()
	var out ports.Entry
	var gerr error
	called := false
	cn.p.AcquireEndorsements(e, chainID, []ports.NodeID{cn.a.ID(), cn.b.ID(), cn.x.ID()}, 2, func(x ports.Entry, err error) {
		out, gerr, called = x, err, true
	})
	cn.sched.Run()
	if !called {
		t.Fatal("the gather never finished")
	}
	return out, gerr
}

// TestAPublisherGathersKEndorsementsFromThePinnedIssuers: a publisher asks every candidate in ID
// order, falls forward past a chain-holder that is not an issuer, and comes back with the two pinned
// issuers' endorsements, sorted by ID, which the chain then accepts. An issuer refuses an entry that
// would be invalid apart from its endorsements (no token), so the gather fails: the control that
// issuers check before they sign.
func TestAPublisherGathersKEndorsementsFromThePinnedIssuers(t *testing.T) {
	cn := newClosedNet(t)
	e := ports.Entry{Root: ports.HashBytes([]byte("closed-publish")), ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte("m"))}, FileSize: 4096}
	e.Token = cn.token(t, cn.chainID, 1)

	if err := cn.a.Chain().ValidateEntry(e); !errors.Is(err, chain.ErrEndorsement) {
		t.Fatalf("rig: the bare entry must need endorsements, got %v", err)
	}
	out, err := cn.gather(t, e)
	if err != nil {
		t.Fatalf("the publisher must gather two endorsements: %v", err)
	}
	if len(out.Endorsements) != 2 {
		t.Fatalf("exactly k endorsements, got %d", len(out.Endorsements))
	}
	for _, en := range out.Endorsements {
		if en.IssuerID != cn.a.ID() && en.IssuerID != cn.b.ID() {
			t.Fatalf("only pinned issuers endorse, got %s", en.IssuerID)
		}
	}
	if err := cn.a.Chain().ValidateEntry(out); err != nil {
		t.Fatalf("the chain must accept the gathered endorsements: %v", err)
	}

	if r := cn.x.answerEndorseRequest(cn.p.ID(), ports.Message{Kind: ports.MsgEndorseRequest, Data: entryEncode(e)}); r.OK {
		t.Fatal("a chain-holder that is not a pinned issuer must refuse to endorse")
	}
	if r := cn.a.answerEndorseRequest(cn.p.ID(), ports.Message{Kind: ports.MsgEndorseRequest, Data: entryEncode(e)}); !r.OK {
		t.Fatalf("control: a pinned issuer endorses the same entry: %s", r.Data)
	}

	// The publisher checks every endorsement before it counts: asked for another network, the
	// issuers' honest endorsements (made for theirs) do not verify, and the gather fails.
	other := e
	other.Root = ports.HashBytes([]byte("closed-publish-elsewhere"))
	if _, err := cn.gatherOn(t, ports.HashBytes([]byte("another network")), other); !errors.Is(err, ErrEndorseAcquire) {
		t.Fatalf("endorsements that do not verify for the publisher's network must not count, got %v", err)
	}

	noToken := e
	noToken.Root = ports.HashBytes([]byte("closed-publish-no-token"))
	noToken.Token = nil
	if _, err := cn.gather(t, noToken); !errors.Is(err, ErrEndorseAcquire) {
		t.Fatalf("issuers must refuse to endorse an entry without a valid token, got %v", err)
	}
}
