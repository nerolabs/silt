package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nerolabs/silt/core/hybridsig"
)

func leaf(t *testing.T, c tls.Certificate) *x509.Certificate {
	t.Helper()
	x, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// A CERTIFICATE NAMES AN IDENTITY ONLY THROUGH A VALID BINDING: the extension's hybrid key must
// have the certificate's TLS key as its Ed25519 half, and its hybrid signature over that key must
// verify. Each negative keeps everything else valid.
func TestTheCertificateBindsTheHybridIdentity(t *testing.T) {
	id := FromSeed(1)
	c, err := id.Certificate()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := CertPublicKey(leaf(t, c))
	if err != nil {
		t.Fatalf("CONTROL: a fresh certificate's binding was refused: %v", err)
	}
	if hybridsig.NodeID(pub) != id.NodeID() {
		t.Fatal("CONTROL: the bound key does not hash to the identity's NodeID")
	}

	// An Ed25519-only certificate: the pre-hybrid shape, no binding at all.
	edOnly := selfSigned(t, id.Signer().Ed25519(), nil)
	if _, err := CertPublicKey(edOnly); err == nil {
		t.Fatal("an Ed25519-only certificate (no hybrid binding) named an identity")
	}

	// Another identity's binding, carried on this TLS key.
	other := FromSeed(2)
	otherEd := other.Signer().Ed25519().Public().(ed25519.PublicKey)
	stolen := append(other.Public(), other.Signer().Sign(certBindingDomain, otherEd)...)
	if _, err := CertPublicKey(selfSigned(t, id.Signer().Ed25519(), stolen)); err == nil {
		t.Fatal("a certificate carrying ANOTHER identity's binding was accepted")
	}

	// This identity's key, but the binding signature made under another domain.
	myEd := id.Signer().Ed25519().Public().(ed25519.PublicKey)
	wrongDomain := append(id.Public(), id.Signer().Sign("silt/other/v1", myEd)...)
	if _, err := CertPublicKey(selfSigned(t, id.Signer().Ed25519(), wrongDomain)); err == nil {
		t.Fatal("a binding signed under another domain was accepted")
	}

	// A binding whose ML-DSA half is another identity's (the Ed25519 half and TLS key still match).
	mixed := append(append([]byte(nil), other.Public()[:hybridsig.MLDSAPubSize]...), myEd...)
	mixedBinding := append(mixed, id.Signer().Sign(certBindingDomain, myEd)...)
	if _, err := CertPublicKey(selfSigned(t, id.Signer().Ed25519(), mixedBinding)); err == nil {
		t.Fatal("a binding with another identity's ML-DSA half was accepted")
	}

	// VerifyExpected pins by the BOUND key's hash.
	if err := VerifyExpected(id.NodeID())(c.Certificate, nil); err != nil {
		t.Fatalf("CONTROL: pinning to the right NodeID failed: %v", err)
	}
	if err := VerifyExpected(other.NodeID())(c.Certificate, nil); err == nil {
		t.Fatal("pinning to another NodeID passed")
	}
}

func selfSigned(t *testing.T, k ed25519.PrivateKey, binding []byte) *x509.Certificate {
	t.Helper()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	if binding != nil {
		tmpl.ExtraExtensions = []pkix.Extension{{Id: certBindingOID, Value: binding}}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, k.Public(), k)
	if err != nil {
		t.Fatal(err)
	}
	x, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// AN EXISTING KEY FILE STILL LOADS. A pre-hybrid PKCS#8 Ed25519 file's seed becomes the master seed:
// the operator keeps the file, the identity is stable across loads, and saving writes the new form,
// which loads to the same identity.
func TestALegacyKeyFileLoadsAsAStableHybridIdentity(t *testing.T) {
	dir := t.TempDir()
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 9
	der, err := x509.MarshalPKCS8PrivateKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(dir, "legacy.pem")
	if err := os.WriteFile(legacy, pem.EncodeToMemory(&pem.Block{Type: legacyPemType, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Load(legacy)
	if err != nil {
		t.Fatalf("a legacy key file did not load: %v", err)
	}
	var want [hybridsig.SeedSize]byte
	copy(want[:], seed)
	if a.NodeID() != FromMasterSeed(want).NodeID() {
		t.Fatal("a legacy key file's identity is not the hybrid identity of its seed")
	}
	saved := filepath.Join(dir, "saved.pem")
	if err := a.Save(saved); err != nil {
		t.Fatal(err)
	}
	b, err := Load(saved)
	if err != nil || b.NodeID() != a.NodeID() {
		t.Fatalf("a saved identity reloaded as %v (err %v), want %v", b.NodeID(), err, a.NodeID())
	}
}
