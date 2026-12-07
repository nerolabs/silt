package publishtoken

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/ports"
)

// VerifyStrict refuses what an attacker controls and every node sees alike: a wrong-length serial,
// a repeated signer, more signatures than the cap. A signer whose key this node lacks is skipped,
// as Verify skips it: an honest token can carry one while a node is still fetching its key.
func TestVerifyStrictRefusesWhatVerifySkips(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	v := ports.NodeID{0x01}
	issuerKey := func(id ports.NodeID) *rsa.PublicKey {
		if id == v {
			return &key.PublicKey
		}
		return nil
	}
	qualified := func(id ports.NodeID) bool { return id == v }
	rng := mrand.New(mrand.NewSource(3))
	serial, _ := blindtoken.NewSerial(rng)
	iss := blindtoken.NewIssuer(rand.Reader, key)
	blinded, secret, err := blindtoken.Blind(rng, iss.Public(), testChainID, serial)
	if err != nil {
		t.Fatal(err)
	}
	bs, _ := iss.Issue(testChainID, func() error { return nil }, blinded)
	sig, err := blindtoken.Unblind(iss.Public(), testChainID, serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	good := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: v, Sig: sig}}}
	if err := VerifyStrict(testChainID, good, 1, 4, issuerKey, qualified); err != nil {
		t.Fatalf("an honest one-signature token must pass: %v", err)
	}
	cases := map[string]ports.PublishToken{
		"long serial":     {Serial: append(append([]byte(nil), serial...), 'x'), Sigs: good.Sigs},
		"repeated signer": {Serial: serial, Sigs: []ports.TokenSig{good.Sigs[0], good.Sigs[0]}},
	}
	for name, tok := range cases {
		if err := VerifyStrict(testChainID, tok, 1, 4, issuerKey, qualified); err == nil {
			t.Fatalf("%s: must be refused", name)
		}
	}
	unknown := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{good.Sigs[0], {Validator: ports.NodeID{0x02}, Sig: []byte("not yet checkable")}}}
	if err := VerifyStrict(testChainID, unknown, 1, 4, issuerKey, qualified); err != nil {
		t.Fatalf("a signer whose key this node lacks is skipped, not refused: %v", err)
	}
	over := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{good.Sigs[0], good.Sigs[0]}}
	if err := VerifyStrict(testChainID, over, 1, 1, issuerKey, qualified); !errors.Is(err, ErrBadSig) {
		t.Fatalf("more signatures than the cap must be refused: %v", err)
	}
}
