// Package hybridsig is silt's one signature scheme: a hybrid of Ed25519 and ML-DSA-44 (FIPS 204),
// where a signature verifies only if BOTH halves verify. It holds while either algorithm holds:
// a quantum computer that breaks Ed25519 still has to forge ML-DSA, and a flaw in the lattice
// assumptions behind ML-DSA still leaves Ed25519 standing.
//
// THE CONSTRUCTION follows the shape of the IETF LAMPS composite signatures
// (draft-ietf-lamps-pq-composite-sigs): both components sign one representative message that binds
// a fixed prefix, the call site's domain label and a hash of the message, and ML-DSA also takes the
// label as its FIPS 204 context string. It is that shape, adopted, not a claim of X.509
// interoperability; silt never puts these keys in certificates.
//
//	M' = Prefix ‖ len(D) ‖ D ‖ SHA-512(m)
//	sig = ML-DSA-44.SignDeterministic(skML, M', context = D) ‖ Ed25519.Sign(skEd, M')
//	pub = ML-DSA-44 public key (1312 B) ‖ Ed25519 public key (32 B)
//
// ONE SEED, TWO KEYS. An identity is a 32-byte master seed; each component's seed is derived from it
// by HKDF-SHA-256 with its own label, so the two keys share no bytes and one stored secret is the
// whole identity.
//
// DETERMINISTIC SIGNING. Ed25519 is deterministic and ML-DSA signs with SignDeterministic, so a
// signature is a function of (key, domain, message): simulations replay, golden vectors stay fixed,
// and anything hashed over a signature is a function of what was signed.
//
// This package is pure: no store, no network, no clock, and no silt imports, so every layer can
// use it (ports included). A NodeID is returned as [32]byte, which converts to ports.NodeID.
package hybridsig

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"io"
)

// Sizes of the fixed encodings. Every length check in silt that used to read ed25519.PublicKeySize
// or ed25519.SignatureSize reads these.
const (
	SeedSize       = 32
	MLDSAPubSize   = mldsa.MLDSA44PublicKeySize // 1312
	MLDSASigSize   = mldsa.MLDSA44SignatureSize // 2420
	PublicKeySize  = MLDSAPubSize + ed25519.PublicKeySize
	SignatureSize  = MLDSASigSize + ed25519.SignatureSize
	maxDomainBytes = 64
)

// Prefix opens every representative message, so a hybrid signature can never be mistaken for a
// signature by either component over some other protocol's bytes.
const Prefix = "silt/hybrid-sig/v1"

const (
	edSeedLabel = "silt/hybrid/ed25519/v1"
	mlSeedLabel = "silt/hybrid/mldsa44/v1"
)

// ErrSeed: a seed of the wrong length.
var ErrSeed = errors.New("hybridsig: seed must be 32 bytes")

// PrivateKey is one identity's signing key: the master seed and the two component keys derived
// from it.
type PrivateKey struct {
	seed [SeedSize]byte
	ed   ed25519.PrivateKey
	ml   *mldsa.PrivateKey
	pub  []byte
}

// NewPrivateKey derives an identity from its 32-byte master seed.
func NewPrivateKey(seed []byte) (*PrivateKey, error) {
	if len(seed) != SeedSize {
		return nil, ErrSeed
	}
	edSeed, err := hkdf.Key(sha256.New, seed, nil, edSeedLabel, ed25519.SeedSize)
	if err != nil {
		return nil, fmt.Errorf("hybridsig: %w", err)
	}
	mlSeed, err := hkdf.Key(sha256.New, seed, nil, mlSeedLabel, mldsa.PrivateKeySize)
	if err != nil {
		return nil, fmt.Errorf("hybridsig: %w", err)
	}
	ml, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), mlSeed)
	if err != nil {
		return nil, fmt.Errorf("hybridsig: %w", err)
	}
	k := &PrivateKey{ed: ed25519.NewKeyFromSeed(edSeed), ml: ml}
	copy(k.seed[:], seed)
	k.pub = make([]byte, 0, PublicKeySize)
	k.pub = append(k.pub, ml.PublicKey().Bytes()...)
	k.pub = append(k.pub, k.ed.Public().(ed25519.PublicKey)...)
	return k, nil
}

// MustPrivateKey is NewPrivateKey for a seed known to be 32 bytes.
func MustPrivateKey(seed [SeedSize]byte) *PrivateKey {
	k, err := NewPrivateKey(seed[:])
	if err != nil {
		panic(err) // a 32-byte seed cannot fail
	}
	return k
}

// NewKeyFromSeed is NewPrivateKey for a seed the caller guarantees is 32 bytes, shaped like
// ed25519.NewKeyFromSeed. It panics on any other length.
func NewKeyFromSeed(seed []byte) *PrivateKey {
	k, err := NewPrivateKey(seed)
	if err != nil {
		panic(err)
	}
	return k
}

// ErrNoRandomness is GenerateKey called with no reader. Core imports no effects, so the caller (an
// adapter or cmd) supplies crypto/rand.Reader; there is no default to fall back on.
var ErrNoRandomness = errors.New("hybridsig: GenerateKey needs a randomness source; pass crypto/rand.Reader")

// GenerateKey draws a fresh identity from r, shaped like ed25519.GenerateKey: it returns the encoded
// public key and the private key. r is the caller's randomness (crypto/rand.Reader in production,
// injected so this package stays effect-free and sims stay deterministic); a nil r is refused.
func GenerateKey(r io.Reader) ([]byte, *PrivateKey, error) {
	if r == nil {
		return nil, nil, ErrNoRandomness
	}
	var seed [SeedSize]byte
	if _, err := io.ReadFull(r, seed[:]); err != nil {
		return nil, nil, fmt.Errorf("hybridsig: %w", err)
	}
	k := MustPrivateKey(seed)
	return k.Public(), k, nil
}

// Seed returns the master seed: the whole secret.
func (k *PrivateKey) Seed() [SeedSize]byte { return k.seed }

// Public returns the encoded hybrid public key (a copy).
func (k *PrivateKey) Public() []byte { return append([]byte(nil), k.pub...) }

// NodeID is the hash of the public key: the identity's network name.
func (k *PrivateKey) NodeID() [32]byte { return sha256.Sum256(k.pub) }

// Ed25519 returns the Ed25519 component. It exists for the one place a bare Ed25519 key is
// required, the TLS certificate, where the session's identity proof then carries both halves.
func (k *PrivateKey) Ed25519() ed25519.PrivateKey { return k.ed }

// Sign signs msg under the call site's domain label.
func (k *PrivateKey) Sign(domain string, msg []byte) []byte {
	mp := representative(domain, msg)
	ms, err := k.ml.SignDeterministic(mp, &mldsa.Options{Context: domain})
	if err != nil {
		panic(fmt.Sprintf("hybridsig: ML-DSA sign: %v", err)) // only a domain over 255 bytes fails; representative refuses that first
	}
	sig := make([]byte, 0, SignatureSize)
	sig = append(sig, ms...)
	sig = append(sig, ed25519.Sign(k.ed, mp)...)
	return sig
}

// Verify reports whether sig is a valid hybrid signature by pub over msg under domain. Both halves
// must verify; a wrong length, an unparseable ML-DSA key or either half failing is false.
func Verify(pub []byte, domain string, msg, sig []byte) bool {
	if len(pub) != PublicKeySize || len(sig) != SignatureSize || len(domain) == 0 || len(domain) > maxDomainBytes {
		return false
	}
	mlPub, err := parseMLDSA(pub[:MLDSAPubSize])
	if err != nil {
		return false
	}
	mp := representative(domain, msg)
	mlOK := mldsa.Verify(mlPub, mp, sig[:MLDSASigSize], &mldsa.Options{Context: domain}) == nil
	edOK := ed25519.Verify(ed25519.PublicKey(pub[MLDSAPubSize:]), mp, sig[MLDSASigSize:])
	return mlOK && edOK
}

// ValidPublicKey reports whether pub is a well-formed hybrid public key: the right length, and an
// ML-DSA half that parses.
func ValidPublicKey(pub []byte) bool {
	if len(pub) != PublicKeySize {
		return false
	}
	_, err := parseMLDSA(pub[:MLDSAPubSize])
	return err == nil
}

// EdPublic returns the Ed25519 half of a well-formed hybrid public key.
func EdPublic(pub []byte) ed25519.PublicKey {
	if len(pub) != PublicKeySize {
		return nil
	}
	return ed25519.PublicKey(pub[MLDSAPubSize:])
}

// NodeID is the hash of an encoded hybrid public key.
func NodeID(pub []byte) [32]byte { return sha256.Sum256(pub) }

func parseMLDSA(b []byte) (*mldsa.PublicKey, error) {
	return mldsa.NewPublicKey(mldsa.MLDSA44(), b)
}

// representative is M' = Prefix ‖ len(D) ‖ D ‖ SHA-512(m). A domain outside 1..64 bytes is a
// programming error at a call site, never input from a peer: domains are constants.
func representative(domain string, msg []byte) []byte {
	if len(domain) == 0 || len(domain) > maxDomainBytes {
		panic(fmt.Sprintf("hybridsig: domain label of %d bytes", len(domain)))
	}
	h := sha512.Sum512(msg)
	out := make([]byte, 0, len(Prefix)+1+len(domain)+len(h))
	out = append(out, Prefix...)
	out = append(out, byte(len(domain)))
	out = append(out, domain...)
	out = append(out, h[:]...)
	return out
}
