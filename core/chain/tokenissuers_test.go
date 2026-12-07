package chain

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// TestTokenIssuersCloseBondedPublishing is open bonding with one publisher: when the genesis names
// its token issuers, a token signed by qualified validators outside that list is refused, however
// many sign it, and a token signed by the named issuers commits, including an issuer that holds no
// bond (publishing must survive the hand-off). Without the list, the same outsider token commits:
// that is the hole the rule closes, because anyone who bonds is qualified.
func TestTokenIssuersCloseBondedPublishing(t *testing.T) {
	prop := key(1)
	vals := []*hybridsig.PrivateKey{key(2), key(3), key(4)}
	outsider := key(5) // the named issuer with no validator standing
	rsaKeys := map[ports.NodeID]*rsa.PrivateKey{}
	reps := map[ports.NodeID]int64{idOf(prop): 1000}
	for _, v := range append(append([]*hybridsig.PrivateKey(nil), vals...), outsider) {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		rsaKeys[idOf(v)] = k
	}
	for _, v := range vals {
		reps[idOf(v)] = 1000
	}
	rng := mrand.New(mrand.NewSource(7))
	var tokenNet ports.Hash // the network of the chain a token is minted for (newChain sets it)
	mint := func(signers ...*hybridsig.PrivateKey) *ports.PublishToken {
		serial, _ := blindtoken.NewSerial(rng)
		tok := &ports.PublishToken{Serial: serial}
		for _, v := range signers {
			iss := blindtoken.NewIssuer(rand.Reader, rsaKeys[idOf(v)])
			blinded, secret, err := blindtoken.Blind(rng, iss.Public(), tokenNet, serial)
			if err != nil {
				t.Fatal(err)
			}
			blindSig, _ := iss.Issue(tokenNet, func() error { return nil }, blinded)
			sig, err := blindtoken.Unblind(iss.Public(), tokenNet, serial, blindSig, secret)
			if err != nil {
				t.Fatal(err)
			}
			tok.Sigs = append(tok.Sigs, ports.TokenSig{Validator: idOf(v), Sig: sig})
		}
		return tok
	}
	newChain := func(issuers []ports.NodeID) *Chain {
		c := New(Config{MinProposerRep: 100, MinAttesterRep: 100, Quorum: 2, TokenIssuers: issuers},
			func(n ports.NodeID) int64 { return reps[n] })
		c.cfg.TokenQuorum = 2
		c.SetIssuerKeyFetch(func(n ports.NodeID) *rsa.PublicKey {
			if k, ok := rsaKeys[n]; ok {
				return &k.PublicKey
			}
			return nil
		})
		// A token is bound to its network, so the chain needs a genesis (an identity) first.
		g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(200)}}
		Sign(g, prop)
		if err := c.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		tokenNet = c.ChainID()
		return c
	}
	commit := func(c *Chain, b byte, tok *ports.PublishToken) error {
		prev, height := c.Head()
		e := entry(b)
		e.Token = tok
		blk := &Block{Version: 1, Height: height, Prev: prev, Entries: []ports.Entry{e}}
		Sign(blk, prop)
		blk.Atts = append(blk.Atts, Attest(blk, vals[0]), Attest(blk, vals[1]))
		return c.Append(*blk)
	}

	// The hole, without the rule: two bonded validators that are not the publisher mint a token.
	if err := commit(newChain(nil), 1, mint(vals[0], vals[1])); err != nil {
		t.Fatalf("without TokenIssuers any qualified pair signs a valid token; got %v", err)
	}

	issuers := SortedIDs([]ports.NodeID{idOf(vals[2]), idOf(outsider)})
	c := newChain(issuers)
	if !c.PublishingClosed() {
		t.Fatal("PublishingClosed must report a genesis with token issuers")
	}
	if err := commit(c, 1, mint(vals[0], vals[1])); err == nil {
		t.Fatal("a token signed only by validators outside TokenIssuers must be refused")
	}
	if err := commit(c, 2, mint(vals[0], vals[2])); err == nil {
		t.Fatal("one named issuer plus one outsider is below the quorum of named issuers and must be refused")
	}
	if err := commit(c, 3, mint(vals[2], outsider)); err != nil {
		t.Fatalf("a token signed by the named issuers must commit, bonded or not; got %v", err)
	}
	got := c.CanonicalIssuers(0)
	if len(got) != len(issuers) || got[0] != issuers[0] || got[1] != issuers[1] {
		t.Fatalf("CanonicalIssuers on a closed-publishing chain = %v, want the genesis list %v", got, issuers)
	}
	if one := c.CanonicalIssuers(1); len(one) != 1 || one[0] != issuers[0] {
		t.Fatalf("CanonicalIssuers(1) = %v", one)
	}
}

// TestTokenIssuersAreGenesisCommitted: the list changes the network's identity, so two networks
// that differ only in who may publish are different networks, and an unset list encodes exactly
// as before (no existing chain id moves).
func TestTokenIssuersAreGenesisCommitted(t *testing.T) {
	base := Config{Quorum: 2, NetworkName: "x"}
	a := ParamsFromConfig(base, 0, 0)
	withIssuers := base
	withIssuers.TokenIssuers = []ports.NodeID{idOf(key(9)), idOf(key(8)), idOf(key(9))}
	b := ParamsFromConfig(withIssuers, 0, 0)
	if len(b.TokenIssuers) != 2 {
		t.Fatalf("TokenIssuers must commit sorted and deduplicated; got %v", b.TokenIssuers)
	}
	if len(a.Diff(b)) == 0 {
		t.Fatal("Diff must name a TokenIssuers mismatch")
	}
	ea, err := encMode.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	eb, err := encMode.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(ea) == string(eb) {
		t.Fatal("TokenIssuers must change the committed parameters")
	}
	if a.TokenIssuers != nil {
		t.Fatal("an unset list must stay nil so it is omitted from the encoding")
	}
}

// TestTokenIssuersCloseIssuerKeyRegistration: on a closed-publishing network a bonded stranger
// cannot commit a demand-issuer key, at either node door or in the v5 composition, so the only
// issuer keys on chain are the named issuers'. A named issuer's registration still commits.
func TestTokenIssuersCloseIssuerKeyRegistration(t *testing.T) {
	f := buildStructFixture(t)
	fp := ports.HashBytes([]byte("issuer key fingerprint"))
	named, stranger := f.keys[2], f.keys[1] // both bonded at genesis
	f.c.cfg.TokenIssuers = SortedIDs([]ports.NodeID{idOf(named)})

	bad := f.mkBlock(t, func(b *Block) {
		b.Entries = nil
		b.IssuerKeys = []IssuerKeyReg{SignIssuerKeyReg(stranger, 0, fp)}
	})
	for name, err := range map[string]error{
		"ValidateProposal": f.c.ValidateProposal(&bad),
		"ValidateCommit":   f.c.ValidateCommit(&bad),
	} {
		if !errors.Is(err, ErrIssuerKeyNotIssuer) {
			t.Fatalf("%s must refuse a bonded stranger's issuer key on a closed-publishing chain; got %v", name, err)
		}
	}
	if out, err := ValidateProposalV5(liveView{f.c}, &bad); out != Reject || !errors.Is(err, ErrIssuerKeyNotIssuer) {
		t.Fatalf("the v5 composition must refuse a bonded stranger's issuer key; got %s / %v", out, err)
	}

	good := f.mkBlock(t, func(b *Block) {
		b.Entries = nil
		b.IssuerKeys = []IssuerKeyReg{SignIssuerKeyReg(named, 0, fp)}
	})
	if err := f.c.ValidateProposal(&good); err != nil {
		t.Fatalf("a named issuer's registration must pass; got %v", err)
	}
	if out, err := ValidateCommitV5(liveView{f.c}, &good); out != Accept {
		t.Fatalf("the v5 composition must accept a named issuer's registration; got %s / %v", out, err)
	}
}
