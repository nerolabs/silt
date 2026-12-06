package chain

import (
	"crypto/ed25519"

	"github.com/nerolabs/silt/core/hybridsig"
)

// The hybrid-signature domains of every signature the chain makes or checks (core/hybridsig).
// Each kind of signed object has its own label, so a signature over one kind can never be
// presented as another: a vote is not a block, and a registration is not a takedown, even where
// two of them sign the same 32 bytes (a block's hash is both what its proposer signs and what a
// round-0 vote signs).
const (
	BlockSigDomain     = "silt/block/v1"
	VoteSigDomain      = "silt/vote/v1"
	BondRegSigDomain   = "silt/bondreg/v1"
	BondInitSigDomain  = "silt/bondinit/v1"
	TakedownSigDomain  = "silt/takedown/v1"
	IssuerKeySigDomain = "silt/issuer-key/v1"
	EndorseSigDomain   = "silt/endorse/v1"
)

// legacyEd reports whether a signature on an object of block version v is a bare Ed25519 one: an
// object of an era before the witnessable format (v5) whose key and signature have the Ed25519
// widths. Those eras were ratified with Ed25519, and a frozen format is never edited (TENETS Part
// IX), so their blocks and votes still verify under it, which keeps an archived store of an older
// network replayable. It opens nothing on a live network: the era floor refuses every block below v5
// above the activation height, so the only pre-v5 block a new network ever holds is its genesis,
// which is pinned by hash. Every v5 object is hybrid, without exception.
func legacyEd(v uint64, pub, sig []byte) bool {
	return v < BlockVersionWitnessable && len(pub) == ed25519.PublicKeySize && len(sig) == ed25519.SignatureSize
}

// legacyPhase reports whether an attestation phase belongs to an era before v5 (the era-1 bare
// hash or the era-2 payload), where legacyEd's Ed25519 form is still valid.
func legacyPhase(p uint8) bool { return p == PhaseLegacy || p == PhasePrepare || p == PhasePrecommit }

// keyWidthOK reports whether pub has a width an object of block version v may carry: the hybrid
// width always, and the Ed25519 width only before v5.
func keyWidthOK(v uint64, pub []byte) bool {
	return len(pub) == hybridsig.PublicKeySize || (v < BlockVersionWitnessable && len(pub) == ed25519.PublicKeySize)
}
