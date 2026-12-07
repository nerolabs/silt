package chain

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// After the hand-off a token signature counts only from a member of the epoch set frozen at the
// last boundary (attesterQualified). The canonical issuer list is what publishers sign with, so it
// must name exactly those members. It used to rank the LIVE bonded set: a validator that bonded
// after the boundary, with the heaviest bond, came first, and a publisher's token carried its
// signature and was refused at commit ("0 of 2" on field sheet 6dcb9644-49902). On an idle chain no
// block commits, no boundary rotates the set, and the wedge holds for good.
func TestCanonicalIssuersAreTheGoverningEpochSet(t *testing.T) {
	prop := key(1)
	vals := []*hybridsig.PrivateKey{key(2), key(3), key(4)}
	late := key(5) // bonds after the boundary froze the set, with the heaviest bond
	c := New(Config{Quorum: 3, MinBond: 1 << 20, EpochBlocks: 4}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondReg(prop, 2<<20, ports.Hash{}),
		bondReg(vals[0], 2<<20, ports.Hash{}),
		bondReg(vals[1], 2<<20, ports.Hash{}),
		bondReg(vals[2], 2<<20, ports.Hash{}),
		bondReg(late, 9<<20, ports.Hash{}),
	}
	Sign(g, prop)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	// A mature epoch whose frozen set predates late's bond.
	c.matureEpoch = true
	c.epochSet = map[ports.NodeID]int64{}
	for _, k := range append([]*hybridsig.PrivateKey{prop}, vals...) {
		c.epochSet[idOf(k)] = 2 << 20
	}

	got := c.CanonicalIssuers(0)
	if len(got) != len(c.epochSet) {
		t.Fatalf("canonical issuers: %d, want the %d members of the governing set", len(got), len(c.epochSet))
	}
	for _, id := range got {
		if !c.attesterQualified(id) {
			t.Fatalf("canonical issuer %s is not qualified to sign a token this chain accepts", id)
		}
	}
	if c.attesterQualified(idOf(late)) {
		t.Fatal("test premise: the late bond must not be qualified until the next rotation")
	}

	// Before the hand-off the bonded set governs, and the ranking is unchanged.
	c.matureEpoch = false
	if got := c.CanonicalIssuers(0); len(got) != 5 || got[0] != idOf(late) {
		t.Fatalf("pre-hand-off canonical issuers: %v, want all 5 with the heaviest first", got)
	}
}

// A recovery boundary exists because the frozen set bled, so its issuers may not
// answer. If committing the recovery block needed a publish, and a publish needed tokens from the
// bled set, the recovery could never commit. It does not: a block needs content, but not a publish.
// A validator proposes a block of bond registrations alone (proposeDrain), and the live validators
// re-register the bonds the bled set let lapse. So the recovery block commits with tokens required
// and no issuer key resolvable at all. After it the canonical issuers are the re-based set, so
// publishing resumes from validators that are there.
func TestRecoveryBoundaryCommitsWithNoIssuerReachable(t *testing.T) {
	c, ak, mk, yk, fresh := setup535Fix3(t, 2)
	c.cfg.TokenQuorum = 2
	c.SetIssuerKeyFetch(func(ports.NodeID) *rsa.PublicKey { return nil }) // no frozen issuer answers

	b := boundary535Fix3(c, ak, mk, yk, fresh, true, 7)
	// Nothing to publish (the bled set signs no token); a lapsed maturer's re-registration is the
	// block's only content.
	b.Entries = nil
	b.BondRegs = []BondReg{bondRegDom(mk[1], int64(64)<<20, b.Prev, 21)}
	b.Atts = nil
	Sign(b, ak[0])
	b.Atts = append(b.Atts, Attest(b, ak[1]), Attest(b, ak[2]), Attest(b, ak[3]), Attest(b, mk[0]), Attest(b, fresh))
	for _, k := range yk {
		b.Atts = append(b.Atts, Attest(b, k))
	}
	if err := c.Append(*b); err != nil {
		t.Fatalf("the recovery boundary must commit without a publish, got: %v", err)
	}

	got := c.CanonicalIssuers(0)
	in := map[ports.NodeID]bool{}
	for _, id := range got {
		in[id] = true
		if !c.attesterQualified(id) {
			t.Fatalf("post-recovery canonical issuer %s is not qualified", id)
		}
	}
	if !in[idOf(fresh)] || in[idOf(mk[2])] {
		t.Fatalf("post-recovery canonical issuers must be the re-based set (fresh in, lapsed out): %v", got)
	}
	if len(got) != len(c.epochSet) {
		t.Fatalf("post-recovery canonical issuers: %d, want the %d members of the new set", len(got), len(c.epochSet))
	}
}

// A token signed just before a boundary by members that leave the set is refused
// after it, with ErrInsufficientSigs. A publisher that resends the same signers stays refused; one
// that fetches the canonical issuers again gets a token the chain counts.
func TestATokenStaleAcrossABoundaryRecoversByRefetchingIssuers(t *testing.T) {
	prop := key(1)
	vals := []*hybridsig.PrivateKey{key(2), key(3), key(4)}
	late := key(5)
	all := append([]*hybridsig.PrivateKey{prop, late}, vals...)
	issuers := map[ports.NodeID]*rsa.PrivateKey{}
	for _, k := range all {
		rk, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		issuers[idOf(k)] = rk
	}
	c := New(Config{Quorum: 3, MinBond: 1 << 20, EpochBlocks: 4}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range all {
		g.BondRegs = append(g.BondRegs, bondReg(k, 2<<20, ports.Hash{}))
	}
	Sign(g, prop)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	c.cfg.TokenQuorum = 2
	c.SetIssuerKeyFetch(func(n ports.NodeID) *rsa.PublicKey {
		if k, ok := issuers[n]; ok {
			return &k.PublicKey
		}
		return nil
	})
	rng := mrand.New(mrand.NewSource(1))
	mint := func(signers []ports.NodeID) ports.Entry {
		serial, _ := blindtoken.NewSerial(rng)
		tok := &ports.PublishToken{Serial: serial}
		for _, id := range signers[:2] {
			iss := blindtoken.NewIssuer(rand.Reader, issuers[id])
			blinded, secret, err := blindtoken.Blind(rng, iss.Public(), c.ChainID(), serial)
			if err != nil {
				t.Fatal(err)
			}
			blindSig, _ := iss.Issue(c.ChainID(), func() error { return nil }, blinded)
			sig, err := blindtoken.Unblind(iss.Public(), c.ChainID(), serial, blindSig, secret)
			if err != nil {
				t.Fatal(err)
			}
			tok.Sigs = append(tok.Sigs, ports.TokenSig{Validator: id, Sig: sig})
		}
		e := entry(serial[0])
		e.Token = tok
		return e
	}
	setEpoch := func(ks ...*hybridsig.PrivateKey) {
		c.matureEpoch = true
		c.epochSet = map[ports.NodeID]int64{}
		for _, k := range ks {
			c.epochSet[idOf(k)] = 2 << 20
		}
	}

	setEpoch(prop, vals[0], vals[1])
	signers := c.CanonicalIssuers(0)
	stale := mint(signers)
	if err := c.ValidateEntry(stale); err != nil {
		t.Fatalf("a token from the governing set must be accepted: %v", err)
	}

	// The boundary rotates two of those signers out.
	setEpoch(vals[1], vals[2], late)
	if err := c.ValidateEntry(stale); !errors.Is(err, publishtoken.ErrInsufficientSigs) {
		t.Fatalf("a token whose signers left the set must be refused as too few qualified, got: %v", err)
	}
	if err := c.ValidateEntry(mint(signers)); !errors.Is(err, publishtoken.ErrInsufficientSigs) {
		t.Fatal("resending to the same signers must stay refused: the publisher must refetch")
	}
	if err := c.ValidateEntry(mint(c.CanonicalIssuers(0))); err != nil {
		t.Fatalf("a token from the refetched canonical issuers must be accepted: %v", err)
	}
}
