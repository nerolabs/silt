package chain

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// THE CLOSED-PUBLISHING ENDORSEMENT. On a network whose genesis pins its token issuers' keys
// (TokenIssuerKeys), a publish entry carries, beside its RSA token, exactly k of the named issuers'
// hybrid signatures over the entry, k the token quorum. The RSA token falls to a quantum computer;
// these do not, so a forged token plus one stolen issuer key still mints nothing.
//
// What is signed: the domain tag, the chain ID (the genesis hash, the binding every other hybrid
// signature context uses) and the entry's hash, its canonical encoding with Endorsements empty, so
// the signature covers the root, the manifest, the token and the publisher.
//
// One canonical form: exactly k, sorted by issuer ID, no duplicates, every issuer named and pinned,
// each key hashing to its ID. Anything else is refused, never ignored. A holder of more than k valid
// endorsements can still build a second encoding of the same entry from another k-subset; nothing
// depends on which one commits, because everything names an entry by its Root, only one of the two
// can commit (dup root, spent serial), and the index keeps neither (indexedEntry).

// ErrEndorsement: an entry's endorsements do not have the one form this network accepts.
var ErrEndorsement = errors.New("chain: publish endorsements")

// EntryHash is what an endorsement signs for an entry: SHA-256 of its canonical encoding with its
// endorsements removed.
func EntryHash(e ports.Entry) ports.Hash {
	e.Endorsements = nil
	raw, err := encMode.Marshal(e)
	if err != nil {
		return ports.Hash{}
	}
	return ports.Hash(sha256.Sum256(raw))
}

// endorsementMsg is the signed message: the domain tag, the chain ID, the entry hash.
func endorsementMsg(chainID, entryHash ports.Hash) []byte {
	out := make([]byte, 0, len(EndorseSigDomain)+2*len(chainID))
	out = append(out, EndorseSigDomain...)
	out = append(out, chainID[:]...)
	return append(out, entryHash[:]...)
}

// Endorse is an issuer's endorsement of e on the network chainID, made with its identity key.
func Endorse(priv *hybridsig.PrivateKey, chainID ports.Hash, e ports.Entry) ports.Endorsement {
	pub := append([]byte(nil), priv.Public()...)
	return ports.Endorsement{
		IssuerID:  hybridsig.NodeID(pub),
		HybridPub: pub,
		Sig:       priv.Sign(EndorseSigDomain, endorsementMsg(chainID, EntryHash(e))),
	}
}

// VerifyEndorsement reports whether en is a well-formed endorsement of e on chainID by the issuer
// it names. It checks the signature only, not that the issuer is one this network names.
func VerifyEndorsement(chainID ports.Hash, e ports.Entry, en ports.Endorsement) bool {
	return len(en.HybridPub) == hybridsig.PublicKeySize && len(en.Sig) == hybridsig.SignatureSize &&
		hybridsig.NodeID(en.HybridPub) == en.IssuerID &&
		hybridsig.Verify(en.HybridPub, EndorseSigDomain, endorsementMsg(chainID, EntryHash(e)), en.Sig)
}

// RequiresEndorsements reports whether this network's entries carry issuer endorsements: a
// closed-publishing genesis that pins its issuers' keys.
func (cfg Config) RequiresEndorsements() bool { return len(cfg.TokenIssuerKeys) > 0 }

// RequiresEndorsements reports whether this chain's entries carry issuer endorsements.
func (c *Chain) RequiresEndorsements() bool { return c.cfg.RequiresEndorsements() }

// checkEndorsements is the rule, shared by the node (ValidateEntry) and the floor box
// (v5ValidateEntry): on a network that requires endorsements, exactly k in the one canonical form,
// each valid; on any other, none.
func (cfg Config) checkEndorsements(chainID ports.Hash, e ports.Entry, k int) error {
	if !cfg.RequiresEndorsements() {
		if len(e.Endorsements) > 0 {
			return fmt.Errorf("%w: entry %s carries %d, and an open-publishing network takes none", ErrEndorsement, e.Root, len(e.Endorsements))
		}
		return nil
	}
	if len(e.Endorsements) != k {
		return fmt.Errorf("%w: entry %s carries %d, this network requires exactly %d", ErrEndorsement, e.Root, len(e.Endorsements), k)
	}
	for i, en := range e.Endorsements {
		if i > 0 && bytes.Compare(e.Endorsements[i-1].IssuerID[:], en.IssuerID[:]) >= 0 {
			return fmt.Errorf("%w: entry %s: endorsements must be sorted by issuer ID, each issuer once", ErrEndorsement, e.Root)
		}
		if !cfg.IsTokenIssuer(en.IssuerID) || len(cfg.TokenIssuerKeys[en.IssuerID]) == 0 {
			return fmt.Errorf("%w: entry %s: %s is not one of this network's pinned token issuers", ErrEndorsement, e.Root, en.IssuerID)
		}
		if !VerifyEndorsement(chainID, e, en) {
			return fmt.Errorf("%w: entry %s: the endorsement by %s does not verify", ErrEndorsement, e.Root, en.IssuerID)
		}
	}
	return nil
}

// IsPinnedIssuer reports whether id is one of this network's token issuers with a pinned key: an
// identity whose endorsements count.
func (c *Chain) IsPinnedIssuer(id ports.NodeID) bool {
	return c.cfg.IsTokenIssuer(id) && len(c.cfg.TokenIssuerKeys[id]) > 0
}

// PinnedIssuers is this network's endorsing issuers, sorted by ID (nil on an open network).
func (c *Chain) PinnedIssuers() []ports.NodeID {
	var out []ports.NodeID
	for _, id := range c.cfg.TokenIssuers {
		if c.IsPinnedIssuer(id) {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}
