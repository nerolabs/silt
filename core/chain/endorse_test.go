package chain

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"sort"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// endorsers are a closed-publishing network's token issuers: each a hybrid identity key, sorted by
// ID, with a pinned RSA publish key.
type endorsers struct {
	keys []*hybridsig.PrivateKey
	ids  []ports.NodeID
	rsa  []*rsa.PrivateKey
}

func newEndorsers(t *testing.T, n int, withRSA bool) endorsers {
	t.Helper()
	var es endorsers
	for i := 0; i < n; i++ {
		es.keys = append(es.keys, key(int64(93000+i)))
	}
	sort.Slice(es.keys, func(i, j int) bool {
		a, b := hybridsig.NodeID(es.keys[i].Public()), hybridsig.NodeID(es.keys[j].Public())
		return bytes.Compare(a[:], b[:]) < 0
	})
	for _, k := range es.keys {
		es.ids = append(es.ids, hybridsig.NodeID(k.Public()))
		if withRSA {
			rk, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			es.rsa = append(es.rsa, rk)
		}
	}
	return es
}

// closed is the closed-publishing config these issuers make.
func (es endorsers) closed(cfg Config) Config {
	cfg.TokenIssuers = append([]ports.NodeID(nil), es.ids...)
	cfg.TokenIssuerKeys = map[ports.NodeID][]byte{}
	for i, id := range es.ids {
		if es.rsa != nil {
			cfg.TokenIssuerKeys[id] = blindtoken.MarshalPub(&es.rsa[i].PublicKey)
		} else {
			cfg.TokenIssuerKeys[id] = []byte{0x01}
		}
	}
	return cfg
}

// token is a valid publish token from the first k issuers (or a stand-in when they hold no RSA key).
func (es endorsers) token(t *testing.T, net ports.Hash, seed int64, k int) *ports.PublishToken {
	t.Helper()
	rng := mrand.New(mrand.NewSource(seed))
	serial, _ := blindtoken.NewSerial(rng)
	tok := &ports.PublishToken{Serial: serial}
	for i := 0; i < k; i++ {
		if es.rsa == nil {
			tok.Sigs = append(tok.Sigs, ports.TokenSig{Validator: es.ids[i], Sig: []byte{byte(i)}})
			continue
		}
		iss := blindtoken.NewIssuer(rand.Reader, es.rsa[i])
		blinded, secret, err := blindtoken.Blind(rng, iss.Public(), net, serial)
		if err != nil {
			t.Fatal(err)
		}
		bs, _ := iss.Issue(net, func() error { return nil }, blinded)
		sig, err := blindtoken.Unblind(iss.Public(), net, serial, bs, secret)
		if err != nil {
			t.Fatal(err)
		}
		tok.Sigs = append(tok.Sigs, ports.TokenSig{Validator: es.ids[i], Sig: sig})
	}
	return tok
}

// endorse attaches the endorsements of the issuers at idx, in that order.
func (es endorsers) endorse(chainID ports.Hash, e ports.Entry, idx ...int) ports.Entry {
	e.Endorsements = nil
	var ens []ports.Endorsement
	for _, i := range idx {
		ens = append(ens, Endorse(es.keys[i], chainID, e))
	}
	e.Endorsements = ens
	return e
}

// TestEndorsementsHaveOneCanonicalForm drives every refusal of the endorsement rule, each beside an
// honest control: exactly k, sorted by issuer ID, no duplicates, every issuer named and pinned, each
// key hashing to its ID, each signature valid over this chain and this entry, token included. An
// open-publishing network takes none.
func TestEndorsementsHaveOneCanonicalForm(t *testing.T) {
	es := newEndorsers(t, 3, false)
	cfg := es.closed(Config{StrictPayloads: true})
	chainID := ports.HashBytes([]byte("endorse-net"))
	const k = 2
	e := entry(1)
	e.Token = es.token(t, chainID, 1, k)
	honest := es.endorse(chainID, e, 0, 1)
	if err := cfg.checkEndorsements(chainID, honest, k); err != nil {
		t.Fatalf("CONTROL: k sorted endorsements by pinned issuers must pass: %v", err)
	}
	refuse := func(name string, cfg Config, x ports.Entry) {
		t.Helper()
		if err := cfg.checkEndorsements(chainID, x, k); !errors.Is(err, ErrEndorsement) {
			t.Fatalf("%s must be refused as an endorsement error; got %v", name, err)
		}
	}
	refuse("k-1 endorsements", cfg, es.endorse(chainID, e, 0))
	refuse("k+1 endorsements", cfg, es.endorse(chainID, e, 0, 1, 2))
	refuse("no endorsements", cfg, e)
	refuse("endorsements out of ID order", cfg, es.endorse(chainID, e, 1, 0))
	refuse("one issuer twice", cfg, es.endorse(chainID, e, 0, 0))

	stranger := key(93999)
	withStranger := honest
	withStranger.Endorsements = []ports.Endorsement{honest.Endorsements[0], Endorse(stranger, chainID, e)}
	if bytes.Compare(withStranger.Endorsements[0].IssuerID[:], withStranger.Endorsements[1].IssuerID[:]) > 0 {
		withStranger.Endorsements[0], withStranger.Endorsements[1] = withStranger.Endorsements[1], withStranger.Endorsements[0]
	}
	refuse("an endorsement by a key the genesis does not name", cfg, withStranger)

	// A key pinned for an identity the genesis does not name as an issuer (the daemon refuses such
	// a genesis; the rule does not rely on it).
	strangerID := hybridsig.NodeID(stranger.Public())
	keyedStranger := es.closed(Config{StrictPayloads: true})
	keyedStranger.TokenIssuerKeys[strangerID] = []byte{0x01}
	refuse("an endorsement by a pinned key the genesis does not name as an issuer", keyedStranger, withStranger)

	unpinned := cfg
	unpinned.TokenIssuerKeys = map[ports.NodeID][]byte{es.ids[0]: {0x01}, es.ids[2]: {0x01}}
	refuse("an endorsement by a named issuer with no pinned key", unpinned, honest)

	forged := es.endorse(chainID, e, 0, 1)
	forged.Endorsements[1].Sig = append([]byte{forged.Endorsements[1].Sig[0] ^ 0x01}, forged.Endorsements[1].Sig[1:]...)
	refuse("a forged endorsement", cfg, forged)

	// Issuer 2's own valid signature, labelled as pinned issuer 1: only the key-to-ID check sees it.
	relabelled := es.endorse(chainID, e, 0, 2)
	relabelled.Endorsements[1].IssuerID = es.ids[1]
	refuse("a key that does not hash to the named issuer", cfg, relabelled)

	otherChain := es.endorse(ports.HashBytes([]byte("another network")), e, 0, 1)
	refuse("endorsements made for another chain", cfg, otherChain)

	otherToken := e
	otherToken.Token = es.token(t, chainID, 2, k)
	moved := es.endorse(chainID, otherToken, 0, 1) // endorsed over another token...
	moved.Token = e.Token                          // ...presented with this one
	refuse("endorsements made over another entry's token", cfg, moved)

	open := Config{StrictPayloads: true}
	if err := open.checkEndorsements(chainID, e, k); err != nil {
		t.Fatalf("CONTROL: an open-publishing network takes an entry without endorsements: %v", err)
	}
	refuse("endorsements on an open-publishing network", open, honest)

	// The k-subset swap: another valid subset is a second valid encoding of the same entry. It
	// shares the root and the entry hash, which is all anything names an entry by.
	swap := es.endorse(chainID, e, 0, 2)
	if err := cfg.checkEndorsements(chainID, swap, k); err != nil {
		t.Fatalf("another valid k-subset is valid too: %v", err)
	}
	if swap.Root != honest.Root || EntryHash(swap) != EntryHash(honest) || indexedEntry(swap).Endorsements != nil {
		t.Fatal("a swapped subset must share the root and entry hash, and the index must keep no endorsements")
	}
}

// TestEndorsedEntriesOnBothPaths: on a strict closed-publishing network with real pinned tokens, a
// block carrying an entry with k valid endorsements is accepted by the node and the floor box's
// composition, and commits under a floor box (the positive control); the same entry with one
// endorsement missing, or one forged, is refused by both alike.
func TestEndorsedEntriesOnBothPaths(t *testing.T) {
	const k = 2
	es := newEndorsers(t, 3, true)
	f := buildStructFixture(t)
	f.c.cfg = es.closed(f.c.cfg)
	f.c.cfg.StrictPayloads = true
	f.c.cfg.TokenQuorum = k
	f.c.SetIssuerKeyFetch(func(ports.NodeID) *rsa.PublicKey { return nil })
	e := entry(42)
	e.Token = es.token(t, f.c.ChainID(), 3, k)

	both := func(name string, x ports.Entry) {
		t.Helper()
		b := f.mkBlock(t, func(bl *Block) { bl.Entries = []ports.Entry{x} })
		if err := f.c.ValidateCommit(&b); !errors.Is(err, ErrEndorsement) {
			t.Fatalf("%s: the node must refuse it; got %v", name, err)
		}
		if out, err := ValidateCommitV5(liveView{f.c}, &b); out == Accept || !errors.Is(err, ErrEndorsement) {
			t.Fatalf("%s: the box's composition must refuse it alike; got %s / %v", name, out, err)
		}
	}
	both("an entry missing an endorsement", es.endorse(f.c.ChainID(), e, 0))
	forged := es.endorse(f.c.ChainID(), e, 0, 1)
	forged.Endorsements[0].Sig = append([]byte{forged.Endorsements[0].Sig[0] ^ 0x01}, forged.Endorsements[0].Sig[1:]...)
	both("an entry with a forged endorsement", forged)

	good := f.mkBlock(t, func(bl *Block) { bl.Entries = []ports.Entry{es.endorse(f.c.ChainID(), e, 0, 1)} })
	assertHonestTwinAccepts(t, f.c, good)
	commitAndBox(t, f, good)
	if got, ok := f.c.LookupRoot(e.Root); !ok || got.Endorsements != nil || got.Token != nil {
		t.Fatalf("the committed entry must be indexed without its token or endorsements: %v %+v", ok, got)
	}
}

// TestAnIssuerEndorsesOnlyAnEntryValidButForItsEndorsements: ValidateEntryToEndorse checks
// everything but the endorsements, so an issuer refuses to endorse an entry with no token or a
// committed root, and accepts one that would be valid once endorsed.
func TestAnIssuerEndorsesOnlyAnEntryValidButForItsEndorsements(t *testing.T) {
	const k = 2
	es := newEndorsers(t, 3, true)
	f := buildStructFixture(t)
	f.c.cfg = es.closed(f.c.cfg)
	f.c.cfg.StrictPayloads = true
	f.c.cfg.TokenQuorum = k
	f.c.SetIssuerKeyFetch(func(ports.NodeID) *rsa.PublicKey { return nil })
	e := entry(43)
	e.Token = es.token(t, f.c.ChainID(), 4, k)
	if err := f.c.ValidateEntryToEndorse(e); err != nil {
		t.Fatalf("CONTROL: an entry valid but for its endorsements is endorsable: %v", err)
	}
	if err := f.c.ValidateEntry(e); !errors.Is(err, ErrEndorsement) {
		t.Fatalf("the same entry is not yet valid for a block: %v", err)
	}
	noToken := e
	noToken.Token = nil
	if err := f.c.ValidateEntryToEndorse(noToken); err == nil {
		t.Fatal("an issuer must not endorse an entry without a valid token")
	}
}

// TestTheTokenQuorumIsTheGenesisOnly: two replicas of one network, one a validator that set its
// issuer-key fetch and one a follower that set nothing (until 6 Dec 2026 each node set its own quorum,
// and a follower that never did required none), reach the same verdict on the same block: both refuse
// an entry with no token and both accept one with its token and endorsements. The quorum is the
// committed Config.TokenQuorum and nothing else.
func TestTheTokenQuorumIsTheGenesisOnly(t *testing.T) {
	const k = 2
	es := newEndorsers(t, 3, true)
	validator := buildStructFixture(t)
	validator.c.cfg = es.closed(validator.c.cfg)
	validator.c.cfg.StrictPayloads, validator.c.cfg.TokenQuorum = true, k
	validator.c.SetIssuerKeyFetch(func(ports.NodeID) *rsa.PublicKey { return nil })
	// The follower holds the same state (the fixture's history predates tokens) and set nothing.
	follower := validator.c.cloneForDryRun()
	follower.issuerKey = nil
	bare := validator.mkBlock(t, func(bl *Block) { bl.Entries = []ports.Entry{entry(61)} })
	for name, c := range map[string]*Chain{"validator": validator.c, "follower": follower} {
		if err := c.ValidateCommit(&bare); !errors.Is(err, ErrTokenRequired) {
			t.Fatalf("%s: an entry without a token must be refused by every replica alike; got %v", name, err)
		}
	}
	e := entry(62)
	e.Token = es.token(t, validator.c.ChainID(), 5, k)
	good := validator.mkBlock(t, func(bl *Block) { bl.Entries = []ports.Entry{es.endorse(validator.c.ChainID(), e, 0, 1)} })
	for name, c := range map[string]*Chain{"validator": validator.c, "follower": follower} {
		if err := c.ValidateCommit(&good); err != nil {
			t.Fatalf("CONTROL, %s: an entry with its token and endorsements is accepted by every replica: %v", name, err)
		}
	}
	if p := ParamsFromConfig(validator.c.cfg, 0, 0); p.TokenQuorum != k {
		t.Fatalf("the token quorum must be committed in the genesis params, got %d", p.TokenQuorum)
	}
}
