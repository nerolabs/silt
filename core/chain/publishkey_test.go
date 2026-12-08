package chain

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// pkNet is a strict open-publishing network (no genesis issuers, tokens required, k = 1) on the
// struct fixture, with short rotation and overlap windows so they fit in a test.
func pkNet(t *testing.T) structFixture {
	t.Helper()
	f := buildStructFixture(t)
	f.c.cfg.StrictPayloads, f.c.cfg.TokenQuorum = true, 1
	f.c.cfg.PublishKeyRotationBlocks, f.c.cfg.PublishKeyOverlapBlocks = 3, 2
	f.c.SetIssuerKeyFetch(nil) // a cold cache: nothing fetched, ever
	return f
}

// pkBlock is the fixture's block without its default entry, which carries no token.
func pkBlock(t *testing.T, f structFixture, mutate func(*Block)) Block {
	t.Helper()
	return f.mkBlock(t, func(b *Block) {
		b.Entries = nil
		if mutate != nil {
			mutate(b)
		}
	})
}

// testRSAKey is a fixed 2048-bit key per seed, generated once per test binary (key generation is
// slow; a corpus that needs stable keys reuses them).
func testRSAKey(t *testing.T, seed int64) *rsa.PrivateKey {
	t.Helper()
	if k, ok := testRSAKeys.Load(seed); ok {
		return k.(*rsa.PrivateKey)
	}
	k := rsaKey(t)
	v, _ := testRSAKeys.LoadOrStore(seed, k)
	return v.(*rsa.PrivateKey)
}

var testRSAKeys sync.Map

func rsaKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pkReg(t *testing.T, f structFixture, id *hybridsig.PrivateKey, k *rsa.PrivateKey) PublishKeyReg {
	t.Helper()
	r, err := SignPublishKeyReg(id, k, f.c.ChainID())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// pkToken is a one-signature token by signer under key k.
func pkToken(t *testing.T, net ports.Hash, signer ports.NodeID, k *rsa.PrivateKey) *ports.PublishToken {
	t.Helper()
	serial, _ := blindtoken.NewSerial(rand.Reader)
	iss := blindtoken.NewIssuer(rand.Reader, k)
	blinded, secret, err := blindtoken.Blind(rand.Reader, iss.Public(), net, serial)
	if err != nil {
		t.Fatal(err)
	}
	bs, _ := iss.Issue(net, func() error { return nil }, blinded)
	sig, err := blindtoken.Unblind(iss.Public(), net, serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	return &ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: signer, Sig: sig}}}
}

func pkTokenEntry(tag byte, tok *ports.PublishToken) ports.Entry {
	e := entry(tag)
	e.Token = tok
	return e
}

// bothRefuse requires the node and the floor box's composition to refuse b alike.
func pkBothRefuse(t *testing.T, f structFixture, name string, b Block, want error) {
	t.Helper()
	if err := f.c.ValidateCommit(&b); err == nil || (want != nil && !errors.Is(err, want)) {
		t.Fatalf("%s: the node must refuse it (%v); got %v", name, want, err)
	}
	if out, err := ValidateCommitV5(liveView{f.c}, &b); out == Accept {
		t.Fatalf("%s: the box's composition must refuse it alike; got %s / %v", name, out, err)
	}
}

// TestATokenCountsOnlyUnderACommittedKey: on a strict open network with a cold key cache, a token
// signed under a key its signer registered on chain is accepted by the node and the floor box (the
// block commits under a box), and one signed under a key never registered is refused by both.
func TestATokenCountsOnlyUnderACommittedKey(t *testing.T) {
	f := pkNet(t)
	signer := f.keys[0]
	k := rsaKey(t)
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, signer, k)} }))
	if got, ok := f.c.CommittedPublishKey(idOf(signer)); !ok || string(got) != string(blindtoken.MarshalPub(&k.PublicKey)) {
		t.Fatal("the registered key must be committed")
	}
	good := pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(150, pkToken(t, f.c.ChainID(), idOf(signer), k))}
	})
	assertHonestTwinAccepts(t, f.c, good)
	commitAndBox(t, f, good)

	stray := rsaKey(t)
	strayBlock := pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(151, pkToken(t, f.c.ChainID(), idOf(signer), stray))}
	})
	pkBothRefuse(t, f, "a token under a key never registered (cold cache)", strayBlock, nil)
	// A validator whose cache holds the uncommitted key (it fetched it from the signer) refuses it
	// too: the committed rule never reads the cache. And it still accepts the committed key's token.
	f.c.SetIssuerKeyFetch(func(ports.NodeID) *rsa.PublicKey { return &stray.PublicKey })
	pkBothRefuse(t, f, "a token under a key never registered (warm cache holding it)", strayBlock, nil)
	assertHonestTwinAccepts(t, f.c, pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(152, pkToken(t, f.c.ChainID(), idOf(signer), k))}
	}))
}

// TestARotatedKeyCountsThroughItsOverlapOnly: after a rotation at h, a token under the old key
// counts through h + overlap and is refused after it; a token under the new key counts from h+1.
func TestARotatedKeyCountsThroughItsOverlapOnly(t *testing.T) {
	f := pkNet(t)
	signer := f.keys[0]
	k1, k2 := rsaKey(t), rsaKey(t)
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, signer, k1)} }))
	for i := 0; i < 3; i++ { // filler, each paying with a token under k1
		commitAndBox(t, f, pkBlock(t, f, func(b *Block) {
			b.Entries = []ports.Entry{pkTokenEntry(byte(170+i), pkToken(t, f.c.ChainID(), idOf(signer), k1))}
		}))
	}
	_, h := f.c.Head()
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, signer, k2)} })) // rotation at h
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(160, pkToken(t, f.c.ChainID(), idOf(signer), k2))}
	}))
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(161, pkToken(t, f.c.ChainID(), idOf(signer), k1))}
	})) // h+2 = h+overlap
	if _, next := f.c.Head(); next != h+3 {
		t.Fatalf("rig: the next block must be h+3, got %d (h=%d)", next, h)
	}
	pkBothRefuse(t, f, "the old key after its overlap", pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(162, pkToken(t, f.c.ChainID(), idOf(signer), k1))}
	}), nil)
}

// TestARegistrationHasOneAdmissibleForm: each malformed or unauthorised registration is refused by
// the node and the floor box alike, beside the honest one (control).
func TestARegistrationHasOneAdmissibleForm(t *testing.T) {
	f := pkNet(t)
	x, y := f.keys[1], f.keys[2]
	ky, kx := rsaKey(t), rsaKey(t)
	honest := pkReg(t, f, y, ky)
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{honest} }))

	reg := func(name string, r PublishKeyReg) {
		t.Helper()
		pkBothRefuse(t, f, name, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{r} }), ErrPublishKey)
	}
	unsigned := pkReg(t, f, x, kx)
	unsigned.Sig = append([]byte{unsigned.Sig[0] ^ 1}, unsigned.Sig[1:]...)
	reg("a registration its identity did not sign", unsigned)

	// X takes Y's committed key: X can sign the registration, but not prove possession (the PoP
	// names Y), and the index already gives the key to Y.
	stolen := pkReg(t, f, x, kx)
	stolen.Key, stolen.PoP = honest.Key, honest.PoP
	stolen.Sig = x.Sign(PublishKeySigDomain, publishKeyRegMsg(f.c.ChainID(), stolen.Key))
	reg("X registering Y's key", stolen)

	other, err := SignPublishKeyReg(x, kx, ports.HashBytes([]byte("another network")))
	if err != nil {
		t.Fatal(err)
	}
	reg("a registration made for another chain", other)

	reg("a registration inside the rotation window", pkReg(t, f, y, rsaKey(t)))

	stranger := key(77999)
	reg("a registration by an identity that is not a qualified signer", pkReg(t, f, stranger, rsaKey(t)))

	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	reg("a weak key", pkReg(t, f, x, weak))

	a, b := pkReg(t, f, x, kx), pkReg(t, f, f.keys[3], rsaKey(t))
	if idOf(x) == idOf(f.keys[3]) {
		t.Fatal("rig")
	}
	pair := []PublishKeyReg{a, b}
	if string(pair[0].RegistrantID().String()) < string(pair[1].RegistrantID().String()) {
		pair[0], pair[1] = pair[1], pair[0]
	}
	pkBothRefuse(t, f, "unsorted registrations", pkBlock(t, f, func(bl *Block) { bl.PublishKeys = pair }), ErrPublishKey)
	pkBothRefuse(t, f, "one registrant twice", pkBlock(t, f, func(bl *Block) { bl.PublishKeys = []PublishKeyReg{a, a} }), ErrPublishKey)

	commitAndBox(t, f, pkBlock(t, f, func(bl *Block) { bl.PublishKeys = []PublishKeyReg{pkReg(t, f, x, kx)} })) // CONTROL
}

// TestPublishKeysAreRefusedWhereTheGenesisGoverns: a network that pins its issuers' keys, or one
// without strict payloads, takes no registration.
func TestPublishKeysAreRefusedWhereTheGenesisGoverns(t *testing.T) {
	for name, tweak := range map[string]func(*Config){
		"pinned keys": func(c *Config) {
			c.TokenIssuers = []ports.NodeID{{1}}
			c.TokenIssuerKeys = map[ports.NodeID][]byte{{1}: {1}}
		},
		"no strict payloads": func(c *Config) { c.StrictPayloads = false },
	} {
		f := pkNet(t)
		tweak(&f.c.cfg)
		b := pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, f.keys[0], rsaKey(t))} })
		if err := f.c.validatePublishKeys(&b); !errors.Is(err, ErrPublishKey) {
			t.Fatalf("%s: a registration must be refused, got %v", name, err)
		}
	}
}

// TestALapsedValidatorsKeysGo: an evicted bond's keys and their index entries are dropped.
func TestALapsedValidatorsKeysGo(t *testing.T) {
	f := pkNet(t)
	k := rsaKey(t)
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, f.keys[1], k)} }))
	if len(f.c.publishKeyOwner) != 1 {
		t.Fatal("rig: one key committed")
	}
	f.c.evictBonded(idOf(f.keys[1]))
	if _, ok := f.c.CommittedPublishKey(idOf(f.keys[1])); ok || len(f.c.publishKeyOwner) != 0 {
		t.Fatal("an evicted validator's keys and index entries must go")
	}
}

// TestEachPossessionCheckRefusesOnItsOwn: the proof of possession and the owner index each refuse a
// key taken from another identity where the other check cannot.
//
//   - Index out of play (Y has not committed its key yet): X submits Y's key with Y's proof. The
//     index has no owner to object; the proof names Y, so it refuses. Control: Y's own registration.
//   - Proof out of play (X genuinely holds the RSA key Y committed, so X's proof verifies): the
//     index gives the key to Y and refuses. Control: a fresh key of X's own.
func TestEachPossessionCheckRefusesOnItsOwn(t *testing.T) {
	t.Run("the proof, with no owner on record", func(t *testing.T) {
		f := pkNet(t)
		x, y := f.keys[1], f.keys[2]
		ky := rsaKey(t)
		hy := pkReg(t, f, y, ky)
		stolen := PublishKeyReg{Validator: append([]byte(nil), x.Public()...), Key: hy.Key, PoP: hy.PoP}
		stolen.Sig = x.Sign(PublishKeySigDomain, publishKeyRegMsg(f.c.ChainID(), stolen.Key))
		b := pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{stolen} })
		if err := f.c.validatePublishKeys(&b); !errors.Is(err, ErrPublishKey) || !strings.Contains(err.Error(), "proof of possession") {
			t.Fatalf("the proof must refuse it: %v", err)
		}
		commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{hy} })) // CONTROL
	})
	t.Run("the index, with a proof that verifies", func(t *testing.T) {
		f := pkNet(t)
		x, y := f.keys[1], f.keys[2]
		shared := rsaKey(t)
		commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, y, shared)} }))
		reuse := pkReg(t, f, x, shared) // X holds the key, so its own proof is genuine
		b := pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{reuse} })
		if err := f.c.validatePublishKeys(&b); !errors.Is(err, ErrPublishKey) || !strings.Contains(err.Error(), "already committed") {
			t.Fatalf("the index must refuse it: %v", err)
		}
		pkBothRefuse(t, f, "a key committed to another identity", b, ErrPublishKey)
		commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, x, rsaKey(t))} })) // CONTROL
	})
}

// TestARotatedOutKeyIsFreedAfterItsOverlap: the index frees a key once nothing commits it, so the
// owner index never grows past two keys per identity.
func TestARotatedOutKeyIsFreedAfterItsOverlap(t *testing.T) {
	f := pkNet(t)
	y := f.keys[2]
	keys := []*rsa.PrivateKey{rsaKey(t), rsaKey(t), rsaKey(t)}
	for i, k := range keys {
		if i > 0 {
			for j := 0; j < 3; j++ {
				commitAndBox(t, f, pkBlock(t, f, func(b *Block) {
					b.Entries = []ports.Entry{pkTokenEntry(byte(190+3*i+j), pkToken(t, f.c.ChainID(), idOf(y), keys[i-1]))}
				}))
			}
		}
		commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, y, k)} }))
	}
	if n := len(f.c.publishKeyOwner); n != 2 {
		t.Fatalf("the index must hold the current and previous key only, holds %d", n)
	}
}

// rebaseStateRootFixture re-derives the fixture's prover and pre-state root after the test applied
// more blocks to its chain.
func rebaseStateRootFixture(t *testing.T, f stateRootFixture) stateRootFixture {
	t.Helper()
	prover, err := statehash.NewProver(f.c.stateRootLeavesV5())
	if err != nil {
		t.Fatalf("NewProver: %v", err)
	}
	f.prover, f.prevRoot = prover, prover.Root()
	return f
}

// publishKeyWorld is the leave-one-out world for class PK: a strict open network on which
// keys[1] registered k1, then rotated to k2, and the next height is still inside k1's overlap.
// Each probe's verdict depends on one of the three committed fields:
//   - publishKey: a token under k2 (the current key) is accepted; without it, refused.
//   - publishKeyPrev: a token under k1 (in its overlap) is accepted; without it, refused.
//   - publishKeyOwner: keys[2] registering k2 (it holds the key, so its proof verifies) is refused
//     as committed to keys[1]; without the index, admitted.
func publishKeyWorld(t *testing.T) (*Chain, []probe) {
	t.Helper()
	f := pkNet(t)
	f.c.cfg.PublishKeyOverlapBlocks = 4
	signer := f.keys[1]
	k1, k2 := testRSAKey(t, 21), testRSAKey(t, 22)
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, signer, k1)} }))
	for i := 0; i < 3; i++ {
		commitAndBox(t, f, pkBlock(t, f, func(b *Block) {
			b.Entries = []ports.Entry{pkTokenEntry(byte(210+i), pkToken(t, f.c.ChainID(), idOf(signer), k1))}
		}))
	}
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, signer, k2)} }))
	tok1, tok2 := pkToken(t, f.c.ChainID(), idOf(signer), k1), pkToken(t, f.c.ChainID(), idOf(signer), k2)
	steal := pkReg(t, f, f.keys[2], k2)
	// A snapshot-booted chain holds no blocks, so its own head reads height 0: every probe asks
	// at the world's real next height, which is inside k1's overlap.
	_, next := f.c.Head()
	chainID := f.c.ChainID()
	tokenProbe := func(field, under string, tok *ports.PublishToken) probe {
		return probe{
			name:   "a token under " + under + " must be accepted; a snapshot that lost " + field + " refuses it",
			detect: []string{field},
			ask: func(c *Chain) string {
				signers := c.cfg.tokenSigners(func(v ports.NodeID) bool { return c.attesterQualifiedAt(v, next) })
				return verdict(c.cfg.verifyToken(chainID, *tok, c.cfg.TokenQuorum, c.issuerKey, signers, next, chainPublishKeys{c}))
			},
		}
	}
	return f.c, []probe{
		tokenProbe("publishKey", "the current committed key", tok2),
		tokenProbe("publishKeyPrev", "the replaced key inside its overlap", tok1),
		{
			name:   "a key committed to another identity must be refused at registration; a snapshot that lost publishKeyOwner admits it",
			detect: []string{"publishKeyOwner"},
			ask: func(c *Chain) string {
				// The chain ID too comes from the world: a snapshot holds no genesis to hash.
				b := Block{Version: BlockVersionWitnessable, Height: next, PublishKeys: []PublishKeyReg{steal}}
				return verdict(c.cfg.checkPublishKeys(chainID, &b, chainPublishKeys{c}, func(v ports.NodeID) (bool, error) {
					return c.cfg.tokenSigners(func(x ports.NodeID) bool { return c.attesterQualifiedAt(x, next) })(v), nil
				}))
			},
		},
	}
}
