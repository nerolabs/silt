package blindtoken

import (
	"crypto/rand"
	"errors"
	"testing"
)

// TestEveryTokenKindIsBoundToItsNetwork: under one issuer key K, a token of each kind minted for
// network X verifies on X (control) and is refused on network Y, which holds the same K. A zero
// chain ID blinds nothing and verifies nothing.
func TestEveryTokenKindIsBoundToItsNetwork(t *testing.T) {
	k := testKey(t)
	pub := &k.PublicKey
	x := ChainID{0xa1}
	y := ChainID{0xb2}
	const epoch = uint64(9)
	type kind struct {
		name   string
		blind  func(ChainID, []byte) ([]byte, []byte, error)
		unblnd func(ChainID, []byte, []byte, []byte) ([]byte, error)
		verify func(ChainID, []byte, []byte) bool
	}
	kinds := []kind{
		{"publish token",
			func(c ChainID, s []byte) ([]byte, []byte, error) { return Blind(rand.Reader, pub, c, s) },
			func(c ChainID, s, bs, sec []byte) ([]byte, error) { return Unblind(pub, c, s, bs, sec) },
			func(c ChainID, s, sig []byte) bool { return Verify(pub, c, s, sig) }},
		{"publish credit",
			func(c ChainID, s []byte) ([]byte, []byte, error) { return BlindCredit(rand.Reader, pub, c, epoch, s) },
			func(c ChainID, s, bs, sec []byte) ([]byte, error) { return UnblindCredit(pub, c, epoch, s, bs, sec) },
			func(c ChainID, s, sig []byte) bool { return VerifyCredit(pub, c, epoch, s, sig) }},
		{"demand token",
			func(c ChainID, s []byte) ([]byte, []byte, error) { return BlindDemand(rand.Reader, pub, c, epoch, s) },
			func(c ChainID, s, bs, sec []byte) ([]byte, error) { return UnblindDemand(pub, c, epoch, s, bs, sec) },
			func(c ChainID, s, sig []byte) bool { return VerifyDemand(pub, c, epoch, s, sig) }},
		{"relay anchor",
			func(c ChainID, s []byte) ([]byte, []byte, error) {
				return BlindRelayAnchor(rand.Reader, pub, c, epoch, s)
			},
			func(c ChainID, s, bs, sec []byte) ([]byte, error) {
				return UnblindRelayAnchor(pub, c, epoch, s, bs, sec)
			},
			func(c ChainID, s, sig []byte) bool { return VerifyRelayAnchor(pub, c, epoch, s, sig) }},
	}
	for _, kd := range kinds {
		t.Run(kd.name, func(t *testing.T) {
			serial, _ := NewSerial(rand.Reader)
			blinded, secret, err := kd.blind(x, serial)
			if err != nil {
				t.Fatal(err)
			}
			iss := NewIssuer(rand.Reader, k)
			bs, err := iss.Issue(x, func() error { return nil }, blinded)
			if err != nil {
				t.Fatal(err)
			}
			sig, err := kd.unblnd(x, serial, bs, secret)
			if err != nil {
				t.Fatalf("unblind on the minting network: %v", err)
			}
			if !kd.verify(x, serial, sig) {
				t.Fatal("CONTROL: a token must verify on the network it was minted for")
			}
			if kd.verify(y, serial, sig) {
				t.Fatal("a token minted for network X verified on network Y under the same key")
			}
			if kd.verify(ChainID{}, serial, sig) {
				t.Fatal("a zero chain ID must verify nothing")
			}
			if _, _, err := kd.blind(ChainID{}, serial); !errors.Is(err, ErrZeroChainID) {
				t.Fatalf("a zero chain ID must blind nothing, got %v", err)
			}
		})
	}
	if _, err := NewIssuer(rand.Reader, k).Issue(ChainID{}, func() error { t.Fatal("charged with no network"); return nil }, []byte{1}); !errors.Is(err, ErrZeroChainID) {
		t.Fatalf("an issuer that knows no network must issue nothing and charge nothing, got %v", err)
	}
}
