package hybridsig

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/hex"
	"errors"
	"testing"
)

func testKey(t *testing.T, b byte) *PrivateKey {
	t.Helper()
	var seed [SeedSize]byte
	for i := range seed {
		seed[i] = b
	}
	return MustPrivateKey(seed)
}

const dom = "silt/test/v1"

func TestASignatureVerifiesOnlyUnderItsKeyDomainAndMessage(t *testing.T) {
	k := testKey(t, 1)
	msg := []byte("the bytes")
	sig := k.Sign(dom, msg)
	if len(k.Public()) != PublicKeySize || len(sig) != SignatureSize {
		t.Fatalf("sizes: pub %d (want %d), sig %d (want %d)", len(k.Public()), PublicKeySize, len(sig), SignatureSize)
	}
	if !Verify(k.Public(), dom, msg, sig) {
		t.Fatal("CONTROL: a fresh signature does not verify")
	}
	if Verify(k.Public(), "silt/other/v1", msg, sig) {
		t.Fatal("a signature verified under another domain")
	}
	if Verify(k.Public(), dom, []byte("other bytes"), sig) {
		t.Fatal("a signature verified over another message")
	}
	if Verify(testKey(t, 2).Public(), dom, msg, sig) {
		t.Fatal("a signature verified under another key")
	}
}

// EITHER HALF ALONE IS NOT A SIGNATURE. Each case keeps one component valid and replaces the
// other, so a verifier that checked only one half would accept it.
func TestEachHalfAloneFails(t *testing.T) {
	k, other := testKey(t, 3), testKey(t, 4)
	msg := []byte("m")
	sig := k.Sign(dom, msg)
	otherSig := other.Sign(dom, msg)

	edOnly := append(append([]byte(nil), otherSig[:MLDSASigSize]...), sig[MLDSASigSize:]...)
	if Verify(k.Public(), dom, msg, edOnly) {
		t.Fatal("an Ed25519-only signature (ML-DSA half from another key) verified")
	}
	mlOnly := append(append([]byte(nil), sig[:MLDSASigSize]...), otherSig[MLDSASigSize:]...)
	if Verify(k.Public(), dom, msg, mlOnly) {
		t.Fatal("an ML-DSA-only signature (Ed25519 half from another key) verified")
	}
	zeroEd := append(append([]byte(nil), sig[:MLDSASigSize]...), make([]byte, ed25519.SignatureSize)...)
	if Verify(k.Public(), dom, msg, zeroEd) {
		t.Fatal("a signature with a zeroed Ed25519 half verified")
	}
	zeroML := append(make([]byte, MLDSASigSize), sig[MLDSASigSize:]...)
	if Verify(k.Public(), dom, msg, zeroML) {
		t.Fatal("a signature with a zeroed ML-DSA half verified")
	}
	// The Ed25519 half signs M', never the raw message: a bare Ed25519 signature over msg, paired
	// with a valid ML-DSA half, must not verify.
	bare := append(append([]byte(nil), sig[:MLDSASigSize]...), ed25519.Sign(k.Ed25519(), msg)...)
	if Verify(k.Public(), dom, msg, bare) {
		t.Fatal("an Ed25519 half over the raw message verified")
	}
}

func TestSwappedHalvesAndMixedKeysFail(t *testing.T) {
	k, other := testKey(t, 5), testKey(t, 6)
	msg := []byte("m")
	sig := k.Sign(dom, msg)
	mixedPub := append(append([]byte(nil), other.Public()[:MLDSAPubSize]...), k.Public()[MLDSAPubSize:]...)
	if Verify(mixedPub, dom, msg, sig) {
		t.Fatal("a public key with another identity's ML-DSA half verified")
	}
	mixedPub2 := append(append([]byte(nil), k.Public()[:MLDSAPubSize]...), other.Public()[MLDSAPubSize:]...)
	if Verify(mixedPub2, dom, msg, sig) {
		t.Fatal("a public key with another identity's Ed25519 half verified")
	}
}

func TestWrongLengthsAndBadKeysAreRefused(t *testing.T) {
	k := testKey(t, 7)
	msg := []byte("m")
	sig := k.Sign(dom, msg)
	pub := k.Public()
	for name, c := range map[string]struct{ pub, sig []byte }{
		"short pub":   {pub[:len(pub)-1], sig},
		"long pub":    {append(append([]byte(nil), pub...), 0), sig},
		"short sig":   {pub, sig[:len(sig)-1]},
		"long sig":    {pub, append(append([]byte(nil), sig...), 0)},
		"ed-only pub": {pub[MLDSAPubSize:], sig},
		"empty":       {nil, nil},
	} {
		if Verify(c.pub, dom, msg, c.sig) {
			t.Fatalf("%s verified", name)
		}
	}
	if Verify(pub, "", msg, sig) {
		t.Fatal("an empty domain verified")
	}
	if !ValidPublicKey(pub) || ValidPublicKey(pub[:10]) {
		t.Fatal("ValidPublicKey misjudges length")
	}
	// A wrong-length key is caught by the length gate above; NewPublicKey refusing a bad ML-DSA
	// encoding is checked through the parser directly.
	if _, err := mldsa.NewPublicKey(mldsa.MLDSA44(), make([]byte, MLDSAPubSize-1)); err == nil {
		t.Fatal("ML-DSA parser accepted a short key")
	}
}

func TestSigningIsDeterministic(t *testing.T) {
	k := testKey(t, 8)
	a, b := k.Sign(dom, []byte("m")), k.Sign(dom, []byte("m"))
	if !bytes.Equal(a, b) {
		t.Fatal("two signatures over the same message differ: signing is not deterministic")
	}
	k2 := testKey(t, 8)
	if !bytes.Equal(k.Public(), k2.Public()) || k.NodeID() != k2.NodeID() {
		t.Fatal("the same seed derived different keys")
	}
}

func TestTheTwoComponentKeysAreDerivedApart(t *testing.T) {
	k := testKey(t, 9)
	seed := k.Seed()
	if bytes.Equal(k.Ed25519().Seed(), seed[:]) {
		t.Fatal("the Ed25519 seed is the master seed: the components are not domain-separated")
	}
	if NodeID(k.Public()) != k.NodeID() {
		t.Fatal("NodeID(pub) and the key's NodeID disagree")
	}
	if !bytes.Equal(EdPublic(k.Public()), k.Ed25519().Public().(ed25519.PublicKey)) {
		t.Fatal("EdPublic does not return the Ed25519 half")
	}
}

// KNOWN-ANSWER VECTOR. A fixed seed pins the public key, the NodeID and a signature. Any change to
// the construction (labels, prefix, hash, encoding order) moves these and must be a deliberate
// re-pin in the same change.
func TestKnownAnswer(t *testing.T) {
	k := testKey(t, 0x42)
	sig := k.Sign(dom, []byte("silt known answer"))
	id := k.NodeID()
	gotID := hex.EncodeToString(id[:])
	gotSig := hex.EncodeToString(sig[MLDSASigSize:]) // the Ed25519 half, short enough to pin
	t.Logf("KAT nodeID=%s edHalf=%s", gotID, gotSig)
	if gotID != katNodeID || gotSig != katEdHalf {
		t.Fatalf("known answer moved:\n  nodeID %s\n    want %s\n  edHalf %s\n    want %s", gotID, katNodeID, gotSig, katEdHalf)
	}
}

const (
	katNodeID = "42c12c2b5b5bb75abcfb9c48645def58b8bb5fc990bd75e3a69e9994cec03075"
	katEdHalf = "579a1c7196422149f8dff40ac56a5172659718f70b1852fdeaa6a94198eb49dd6c7123ddb3b0aef93512b6d674ea71b31a9850917b14ddb10d01581370abdb08"
)

func TestADomainOutOfRangePanicsAtTheSigner(t *testing.T) {
	k := testKey(t, 10)
	defer func() {
		if recover() == nil {
			t.Fatal("signing under a 65-byte domain did not panic")
		}
	}()
	k.Sign(string(make([]byte, 65)), []byte("m"))
}

// TestGenerateKeyNeedsARandomnessSource: core imports no effects, so key generation takes its
// randomness from the caller and has no crypto/rand default. A nil reader is refused; a supplied
// reader is read for exactly the seed, so a fixed reader gives a fixed identity.
func TestGenerateKeyNeedsARandomnessSource(t *testing.T) {
	if _, _, err := GenerateKey(nil); !errors.Is(err, ErrNoRandomness) {
		t.Fatalf("GenerateKey(nil) must refuse, got %v", err)
	}
	seed := bytes.Repeat([]byte{0x2A}, SeedSize)
	pub, k, err := GenerateKey(bytes.NewReader(seed))
	if err != nil {
		t.Fatal(err)
	}
	if want := NewKeyFromSeed(seed); !bytes.Equal(pub, want.Public()) || k.NodeID() != want.NodeID() {
		t.Fatal("GenerateKey must derive the identity from exactly the seed it reads")
	}
}
