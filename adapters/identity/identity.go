// Package identity makes a node's ID and its cryptographic identity the
// same thing: NodeID = SHA-256(hybrid public key), the Ed25519 + ML-DSA-44
// key of core/hybridsig. Connections are TLS with self-signed certificates,
// verified not by any CA but by hashing the hybrid key the certificate binds
// and comparing it to the NodeID you meant to talk to — the identity IS the key. Consequences worth savoring:
//
// - No accounts, no certificate authority, no enrollment. Generating
// A keypair is joining.
// - Peer addresses ("ID@host:port") are self-authenticating: if the
// TLS handshake's key doesn't hash to the ID you dialed, you are
// talking to an impostor and the connection dies.
// - Reputation (audit history, serving record) attaches to the key.
// Shedding a bad reputation means shedding the identity — and
// starting from zero trust again.
package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	mrand "math/rand"
	"os"
	"time"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

type Identity struct {
	key *hybridsig.PrivateKey
}

// Generate draws a fresh identity from r (crypto/rand in production).
func Generate(r io.Reader) (*Identity, error) {
	var seed [hybridsig.SeedSize]byte
	if _, err := io.ReadFull(r, seed[:]); err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	return &Identity{key: hybridsig.MustPrivateKey(seed)}, nil
}

// FromSeed derives a deterministic identity — for scripted demos and
// tests only; a predictable key is no identity at all.
func FromSeed(seed int64) *Identity {
	var b [hybridsig.SeedSize]byte
	mrand.New(mrand.NewSource(seed)).Read(b[:])
	return &Identity{key: hybridsig.MustPrivateKey(b)}
}

// FromMasterSeed is the identity whose 32-byte master seed is seed.
func FromMasterSeed(seed [hybridsig.SeedSize]byte) *Identity {
	return &Identity{key: hybridsig.MustPrivateKey(seed)}
}

// Public is the identity's encoded hybrid public key (ML-DSA-44 ‖ Ed25519).
func (id *Identity) Public() []byte { return id.key.Public() }

// Signer exposes the hybrid signing key for chain signing (M12): proposals and
// attestations are signed by the same key whose hash is the NodeID.
func (id *Identity) Signer() *hybridsig.PrivateKey { return id.key }

// NodeID is the identity's network name: the hash of its hybrid public key.
func (id *Identity) NodeID() ports.NodeID { return id.key.NodeID() }

// pemType is the stored form: the 32-byte master seed, the whole secret.
const pemType = "SILT HYBRID SEED"

// legacyPemType is the pre-hybrid form, a PKCS#8 Ed25519 key. Its 32-byte Ed25519 seed is
// read as the master seed, so an operator's existing key file still loads; the NodeID changes,
// because it now hashes the hybrid key.
const legacyPemType = "BITBIT ED25519 PRIVATE KEY"

// Save writes the master seed as PEM, owner-readable only.
func (id *Identity) Save(path string) error {
	seed := id.key.Seed()
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: pemType, Bytes: seed[:]}), 0o600)
}

func Load(path string) (*Identity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("identity: %s is not PEM", path)
	}
	switch block.Type {
	case pemType:
		if len(block.Bytes) != hybridsig.SeedSize {
			return nil, fmt.Errorf("identity: %s holds a %d-byte seed, want %d", path, len(block.Bytes), hybridsig.SeedSize)
		}
		var seed [hybridsig.SeedSize]byte
		copy(seed[:], block.Bytes)
		return FromMasterSeed(seed), nil
	case legacyPemType:
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		priv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("identity: not an Ed25519 key")
		}
		var seed [hybridsig.SeedSize]byte
		copy(seed[:], priv.Seed())
		return FromMasterSeed(seed), nil
	}
	return nil, fmt.Errorf("identity: %s is a %q PEM, want %q", path, block.Type, pemType)
}

// LoadOrCreate returns the identity at path, minting and saving one on
// first run.
func LoadOrCreate(path string) (*Identity, error) {
	if id, err := Load(path); err == nil {
		return id, nil
	}
	id, err := Generate(rand.Reader)
	if err != nil {
		return nil, err
	}
	return id, id.Save(path)
}

// certBindingOID names the certificate extension that binds the TLS key to the identity. It sits
// under IANA's enterprise number 32473, reserved for documentation and private use (RFC 5612): only
// silt reads silt certificates, so the OID needs no registration, only to differ from every
// standard extension. (A random arc under the UUID arc 2.25 would be the textbook choice, but its
// 128-bit arc does not fit Go's x509 parser.)
var certBindingOID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 32473, 7337, 1}

// certBindingDomain is the hybrid-signature domain of that binding.
const certBindingDomain = "silt/tls-cert/v1"

// Certificate builds the identity's self-signed TLS certificate. Go's TLS cannot present an
// ML-DSA key, so the certificate's key is the identity's Ed25519 half, and a non-critical
// extension carries the whole hybrid public key and a hybrid signature over that Ed25519 key. A
// peer reads its NodeID from the extension, never from the TLS key alone. The x509 fields are
// ceremony.
func (id *Identity) Certificate() (tls.Certificate, error) {
	edPub := id.key.Ed25519().Public().(ed25519.PublicKey)
	binding := append(id.key.Public(), id.key.Sign(certBindingDomain, edPub)...)
	tmpl := &x509.Certificate{
		SerialNumber:    big.NewInt(1),
		NotBefore:       time.Now().Add(-time.Hour),
		NotAfter:        time.Now().AddDate(20, 0, 0),
		KeyUsage:        x509.KeyUsageDigitalSignature,
		ExtKeyUsage:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		ExtraExtensions: []pkix.Extension{{Id: certBindingOID, Value: binding}},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, edPub, id.key.Ed25519())
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: id.key.Ed25519()}, nil
}

// CertPublicKey returns the hybrid public key a certificate binds: the extension's key, after
// checking that its Ed25519 half IS the certificate's TLS key and that the hybrid signature over
// that key verifies. A certificate without a valid binding names no identity.
func CertPublicKey(cert *x509.Certificate) ([]byte, error) {
	tlsPub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("identity: peer TLS key is not Ed25519")
	}
	var binding []byte
	for _, e := range cert.Extensions {
		if e.Id.Equal(certBindingOID) {
			binding = e.Value
		}
	}
	if len(binding) != hybridsig.PublicKeySize+hybridsig.SignatureSize {
		return nil, errors.New("identity: peer certificate carries no hybrid identity binding")
	}
	pub, sig := binding[:hybridsig.PublicKeySize], binding[hybridsig.PublicKeySize:]
	if !bytes.Equal(hybridsig.EdPublic(pub), tlsPub) {
		return nil, errors.New("identity: the bound hybrid key is not the certificate's TLS key")
	}
	if !hybridsig.Verify(pub, certBindingDomain, tlsPub, sig) {
		return nil, errors.New("identity: the hybrid identity binding does not verify")
	}
	return append([]byte(nil), pub...), nil
}

// PeerID extracts the authenticated NodeID from a completed TLS
// handshake: the hash of the hybrid key the peer certificate binds.
func PeerID(state tls.ConnectionState) (ports.NodeID, error) {
	if len(state.PeerCertificates) == 0 {
		return ports.NodeID{}, errors.New("identity: peer presented no certificate")
	}
	pub, err := CertPublicKey(state.PeerCertificates[0])
	if err != nil {
		return ports.NodeID{}, err
	}
	return hybridsig.NodeID(pub), nil
}

// VerifyExpected returns a VerifyPeerCertificate hook pinning the
// remote end to a specific NodeID. InsecureSkipVerify is set alongside
// it because we are REPLACING PKI verification with pubkey pinning,
// not skipping verification.
func VerifyExpected(expect ports.NodeID) func([][]byte, [][]*x509.Certificate) error {
	return func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		if len(rawCerts) == 0 {
			return errors.New("identity: no certificate presented")
		}
		cert, err := x509.ParseCertificate(rawCerts[0])
		if err != nil {
			return err
		}
		pub, err := CertPublicKey(cert)
		if err != nil {
			return err
		}
		if got := hybridsig.NodeID(pub); got != expect {
			return fmt.Errorf("identity: peer key hashes to %x, expected %s — impostor or stale address book",
				got, expect)
		}
		return nil
	}
}

// ClientConfig is the pinned dialer config every Silt client-side TLS
// connection uses — swarm frames and relay control conns alike: present
// our certificate, replace PKI verification with pinning to expect, TLS
// 1.3 only. One place, so a hardening change lands everywhere at once.
func ClientConfig(cert tls.Certificate, expect ports.NodeID) *tls.Config {
	return &tls.Config{
		Certificates:          []tls.Certificate{cert},
		InsecureSkipVerify:    true, // replaced by pinning, not skipped
		VerifyPeerCertificate: VerifyExpected(expect),
		MinVersion:            tls.VersionTLS13,
	}
}

// sessionProofDomain is the hybrid-signature domain of a session identity proof, and
// sessionProofLabel the TLS exporter label it signs.
const (
	sessionProofDomain = "silt/tls-binding/v1"
	sessionProofLabel  = "silt hybrid identity v1"
)

// SessionProofSize is the fixed size of one session identity proof on the wire: the hybrid public
// key, then its signature over this session's exporter value.
const SessionProofSize = hybridsig.PublicKeySize + hybridsig.SignatureSize

// ExchangeSessionProof proves this identity to the peer of a completed TLS 1.3 handshake, and checks
// the peer's proof, before either side sends anything else. It returns the peer's NodeID.
//
// WHY, given the certificate binding. The certificate's binding is static: anyone who has seen a
// node's certificate can present it again, and only the TLS handshake's Ed25519 signature shows
// that the presenter holds the key. A quantum attacker who can forge Ed25519 could therefore pass
// for any node it had seen. Each side here signs the session's own exporter value with its hybrid
// key, so passing for a node also needs a fresh ML-DSA signature over THIS session, which only the
// node can make. With the handshake's hybrid ML-KEM key exchange, the session is then post-quantum
// in both secrecy and authentication.
//
// Both sides write and read at once (the write runs beside the read), so neither waits on the
// other's read, whatever the transport buffers. The peer's proof must carry exactly the hybrid key its
// certificate binds, so the NodeID the handshake pinned and the one proved here are the same.
func ExchangeSessionProof(conn *tls.Conn, self *Identity, timeout time.Duration) (ports.NodeID, error) {
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return ports.NodeID{}, errors.New("identity: peer presented no certificate")
	}
	if timeout > 0 {
		conn.SetDeadline(time.Now().Add(timeout))
		defer conn.SetDeadline(time.Time{})
	}
	mine, err := SessionProof(state, self)
	if err != nil {
		return ports.NodeID{}, err
	}
	wrote := make(chan error, 1)
	go func() { _, err := conn.Write(mine); wrote <- err }()
	theirs := make([]byte, SessionProofSize)
	_, rerr := io.ReadFull(conn, theirs)
	if werr := <-wrote; werr != nil {
		return ports.NodeID{}, fmt.Errorf("identity: sending the session proof: %w", werr)
	}
	if rerr != nil {
		return ports.NodeID{}, fmt.Errorf("identity: reading the session proof: %w", rerr)
	}
	id, err := VerifySessionProof(state, theirs)
	if err != nil {
		return ports.NodeID{}, err
	}
	if id == self.NodeID() {
		return ports.NodeID{}, errors.New("identity: the session proof is this node's own (a reflection)")
	}
	return id, nil
}

// SessionProof is this identity's proof over the TLS session state describes: its hybrid public key,
// then its hybrid signature over the session's exporter value. ExchangeSessionProof sends it on a
// conversation where both sides prove; a server whose clients are anonymous (the HTTPS registry)
// serves it on request.
func SessionProof(state tls.ConnectionState, self *Identity) ([]byte, error) {
	ekm, err := state.ExportKeyingMaterial(sessionProofLabel, nil, 32)
	if err != nil {
		return nil, fmt.Errorf("identity: exporter: %w", err)
	}
	return append(self.Public(), self.key.Sign(sessionProofDomain, ekm)...), nil
}

// VerifySessionProof checks the peer's proof over the TLS session state describes and returns the
// peer's NodeID. The proof must carry exactly the hybrid key the peer's certificate binds and verify
// over this session's exporter value, so a proof made over any other session fails.
func VerifySessionProof(state tls.ConnectionState, proof []byte) (ports.NodeID, error) {
	if len(state.PeerCertificates) == 0 {
		return ports.NodeID{}, errors.New("identity: peer presented no certificate")
	}
	if len(proof) != SessionProofSize {
		return ports.NodeID{}, fmt.Errorf("identity: a session proof is %d bytes, got %d", SessionProofSize, len(proof))
	}
	certPub, err := CertPublicKey(state.PeerCertificates[0])
	if err != nil {
		return ports.NodeID{}, err
	}
	ekm, err := state.ExportKeyingMaterial(sessionProofLabel, nil, 32)
	if err != nil {
		return ports.NodeID{}, fmt.Errorf("identity: exporter: %w", err)
	}
	pub, sig := proof[:hybridsig.PublicKeySize], proof[hybridsig.PublicKeySize:]
	if !bytes.Equal(pub, certPub) {
		return ports.NodeID{}, errors.New("identity: the session proof names a key the certificate does not bind")
	}
	if !hybridsig.Verify(pub, sessionProofDomain, ekm, sig) {
		return ports.NodeID{}, errors.New("identity: the session proof does not verify")
	}
	return hybridsig.NodeID(pub), nil
}
