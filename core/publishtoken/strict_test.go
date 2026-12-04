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

// VerifyStrict refuses what Verify skips: a wrong-length serial, a repeated or unknown signer, and
// more signatures than the cap.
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
	blinded, secret, err := blindtoken.Blind(rng, iss.Public(), serial)
	if err != nil {
		t.Fatal(err)
	}
	bs, _ := iss.Issue(func() error { return nil }, blinded)
	sig, err := blindtoken.Unblind(iss.Public(), serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	good := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: v, Sig: sig}}}
	if err := VerifyStrict(good, 1, 4, issuerKey, qualified); err != nil {
		t.Fatalf("an honest one-signature token must pass: %v", err)
	}
	cases := map[string]ports.PublishToken{
		"long serial":     {Serial: append(append([]byte(nil), serial...), 'x'), Sigs: good.Sigs},
		"repeated signer": {Serial: serial, Sigs: []ports.TokenSig{good.Sigs[0], good.Sigs[0]}},
		"unknown signer":  {Serial: serial, Sigs: []ports.TokenSig{good.Sigs[0], {Validator: ports.NodeID{0x02}, Sig: []byte("free bytes")}}},
	}
	for name, tok := range cases {
		if err := VerifyStrict(tok, 1, 4, issuerKey, qualified); err == nil {
			t.Fatalf("%s: must be refused", name)
		}
		if name != "long serial" {
			if err := Verify(tok, 1, issuerKey, qualified); err != nil {
				t.Fatalf("%s: the lenient Verify accepts it (that is the gap VerifyStrict closes): %v", name, err)
			}
		}
	}
	over := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{good.Sigs[0], good.Sigs[0]}}
	if err := VerifyStrict(over, 1, 1, issuerKey, qualified); !errors.Is(err, ErrBadSig) {
		t.Fatalf("more signatures than the cap must be refused: %v", err)
	}
}
