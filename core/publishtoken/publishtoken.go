// Package publishtoken is the quorum-issued publish token (T3, risk 14 / F1):
// a publisher's authorship is unlinked from its durable reputation key without
// a single issuer. A token is a random serial blind-signed by a QUORUM of
// distinct validators, each with its own issuer key — the same "k distinct
// qualified validators" shape the block chain already uses, so no single party
// can mint publish rights and no trusted key-setup ceremony is needed.
//
// Each signature is a Chaumian blind signature (core/blindtoken): a validator
// charges the fee to the requesting identity and signs a BLINDED serial, so it
// learns nothing linkable. The token later spends as (serial, k·sig) carrying
// no durable identity. What a colluding validator set can still narrow is the
// anonymity SET — identities that requested from the same validator subset in
// the same epoch — not the publisher directly; mitigate by requesting from a
// canonical validator set so everyone shares one set (documented, honest).
package publishtoken

import (
	"crypto/rsa"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/ports"
)

var (
	ErrBadSig           = errors.New("publishtoken: a validator signature does not verify")
	ErrInsufficientSigs = errors.New("publishtoken: too few distinct qualified validator signatures")
)

// SigError is ErrBadSig naming the validator whose signature did not verify under the issuer key
// the checker holds. A checker that fetched that key, rather than reading it from its genesis, can
// tell from it which cached key to re-check: the validator may have replaced its key since.
type SigError struct{ Validator ports.NodeID }

func (e *SigError) Error() string { return fmt.Sprintf("%v: validator %s", ErrBadSig, e.Validator) }

// Is makes a SigError match ErrBadSig.
func (e *SigError) Is(target error) bool { return target == ErrBadSig }

// Verify checks a quorum token (ports.PublishToken): at least k DISTINCT
// validators, each qualified (qualified) and each signature valid under that
// validator's issuer key (issuerKey). Mirrors chain.ValidateCommit — distinct,
// qualified, count ≥ k. A signature that is present but forged fails the whole
// token (a liar); an unknown or unqualified validator's signature simply
// doesn't count.
//
// chainID is the verifier's own network: a token signed for any other network does not verify.
func Verify(chainID ports.Hash, tok ports.PublishToken, k int, issuerKey func(ports.NodeID) *rsa.PublicKey, qualified func(ports.NodeID) bool) error {
	seen := make(map[ports.NodeID]bool)
	valid := 0
	for _, s := range tok.Sigs {
		if seen[s.Validator] {
			continue
		}
		pub := issuerKey(s.Validator)
		if pub == nil || !qualified(s.Validator) {
			continue // unknown or unqualified issuer — ignored, not fatal
		}
		if !blindtoken.Verify(pub, chainID, tok.Serial, s.Sig) {
			return &SigError{Validator: s.Validator}
		}
		seen[s.Validator] = true
		valid++
	}
	if valid < k {
		return fmt.Errorf("%w: %d of %d", ErrInsufficientSigs, valid, k)
	}
	return nil
}

// VerifyStrict is Verify for a network that must not record bytes it did not check: the serial is
// exactly blindtoken.SerialSize, there are at most maxSigs signatures, and no signer appears twice.
// A signer this verifier holds no key for, or that is not qualified at this head, is skipped as
// Verify skips it: both depend on what one node has fetched or when it looks, so refusing them
// would refuse honest tokens on some nodes and not others. The caller bounds who may sign at all
// (a closed-publishing network's issuer list).
func VerifyStrict(chainID ports.Hash, tok ports.PublishToken, k, maxSigs int, issuerKey func(ports.NodeID) *rsa.PublicKey, qualified func(ports.NodeID) bool) error {
	if len(tok.Serial) != blindtoken.SerialSize {
		return fmt.Errorf("%w: serial of %d bytes", ErrBadSig, len(tok.Serial))
	}
	if len(tok.Sigs) > maxSigs {
		return fmt.Errorf("%w: %d signatures, at most %d", ErrBadSig, len(tok.Sigs), maxSigs)
	}
	seen := make(map[ports.NodeID]bool)
	for _, s := range tok.Sigs {
		if seen[s.Validator] {
			return fmt.Errorf("%w: validator %s signs twice", ErrBadSig, s.Validator)
		}
		seen[s.Validator] = true
	}
	return Verify(chainID, tok, k, issuerKey, qualified)
}
