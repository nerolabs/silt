package chain

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// Attester keys by id, step (b2): the Signer-or-inline rule.
//
// A v5 attestation in a block names its signer by NodeID (Signer) IF AND ONLY IF the signer's key
// is in the frozen key set (epochKey) the block is validated against: the parent's committed state.
// Otherwise it carries the whole key inline, self-certifying. The rule is checked both ways, so an
// attestation has exactly one valid encoding:
//
//   - a Signer the frozen set does not hold is refused (ErrAttSignerNotFrozen), and resolution
//     never reads live state, so a member whose bond lapsed mid-epoch still resolves until the
//     boundary drops its frozen key;
//   - an inline key whose signer the frozen set holds is refused (ErrAttInlineButFrozen).
//
// The scope is the CARRYING block's parent state for every list a block carries: its PrepareQC and
// Atts, and its LastCommit carrier. At an epoch boundary h the carrier of h+1 holds precommits made
// under the outgoing set, but it is judged against the post-rotation set: a signer still frozen
// resolves by id (NodeID = H(pub), so its key never changes), and a signer the boundary dropped
// rides inline. A vote on the wire, outside any block, is always inline.
//
// Producers and validators decide the form with the same predicate (signerFormFor), so a proposer
// never mints a block its own replica refuses.
//
// Resolution turns a block into its inline form, which hashes identically (the carrier preimage
// commits each signer by id, carrierPreimage) and is what every signature check reads. Key bytes
// from any source are taken only if their SHA-256 is the signer's id.

var (
	// ErrAttForm is an attestation that names its signer both ways or neither, or a Signer on a
	// pre-v5 phase, which has no frozen set to resolve against.
	ErrAttForm = errors.New("chain: attestation names its signer both by id and by key, or neither, or by id on a pre-v5 phase")
	// ErrAttSignerNotFrozen is a Signer-form attestation whose id is not in the frozen key set the
	// block is validated against.
	ErrAttSignerNotFrozen = errors.New("chain: attestation names a signer by id that is not in the epoch's frozen key set")
	// ErrAttInlineButFrozen is an inline attestation whose signer is in the frozen key set: it must
	// be named by id, so no attestation has two valid encodings.
	ErrAttInlineButFrozen = errors.New("chain: attestation carries its key inline but its signer is in the epoch's frozen key set")
	// ErrAttFrozenKeyMismatch is a frozen key whose SHA-256 is not the id it is held under. The
	// committed state cannot hold one honestly; a box that is handed one stalls.
	ErrAttFrozenKeyMismatch = errors.New("chain: a frozen key does not hash to the signer id it resolves")
)

// frozenKeyLookup resolves a signer id against the frozen key set a block is validated against:
// the key and Present, ProvenAbsent, or NoWitness when the reader cannot tell (a box without a
// witness for the leaf).
type frozenKeyLookup func(id ports.NodeID) ([]byte, Availability)

// isV5Phase reports whether a phase is one of the chain-bound v5 vote phases, the only phases a
// Signer may name.
func isV5Phase(p uint8) bool { return p == PhasePrepareV5 || p == PhasePrecommitV5 }

// keyHashesTo reports whether k is a hybrid-width key whose SHA-256 is id.
func keyHashesTo(k []byte, id ports.NodeID) bool {
	return len(k) == hybridsig.PublicKeySize && sha256.Sum256(k) == [32]byte(id)
}

// resolveAtt returns a in inline form, enforcing the canonical-form rule against keys. The outcome
// is Reject for a form violation the reader has proven, and IndeterminateTrustlessly when it cannot
// read the frozen set or is handed a key that does not hash to its id: a witness the reader cannot
// anchor stalls, it never disproves.
func resolveAtt(a Attestation, keys frozenKeyLookup) (Attestation, FloorBoxOutcome, error) {
	if a.Signer != nil {
		if len(a.PubKey) != 0 || !isV5Phase(a.Phase) {
			return a, Reject, ErrAttForm
		}
		id := *a.Signer
		k, av := keys(id)
		switch av {
		case ProvenAbsent:
			return a, Reject, fmt.Errorf("%w: %s", ErrAttSignerNotFrozen, id)
		case Present:
		default:
			return a, IndeterminateTrustlessly, stall("epochKey[" + id.String() + "]")
		}
		if !keyHashesTo(k, id) {
			return a, IndeterminateTrustlessly, fmt.Errorf("%w: %s", ErrAttFrozenKeyMismatch, id)
		}
		a.PubKey, a.Signer = append([]byte(nil), k...), nil
		return a, Accept, nil
	}
	if len(a.PubKey) == 0 {
		return a, Reject, ErrAttForm
	}
	if isV5Phase(a.Phase) && len(a.PubKey) == hybridsig.PublicKeySize {
		id := a.AttesterID()
		switch _, av := keys(id); av {
		case Present:
			return a, Reject, fmt.Errorf("%w: %s", ErrAttInlineButFrozen, id)
		case ProvenAbsent:
		default:
			return a, IndeterminateTrustlessly, stall("epochKey[" + id.String() + "]")
		}
	}
	return a, Accept, nil
}

// resolveAtts resolves one attestation list into a new slice.
func resolveAtts(atts []Attestation, keys frozenKeyLookup) ([]Attestation, FloorBoxOutcome, error) {
	if len(atts) == 0 {
		return atts, Accept, nil
	}
	out := make([]Attestation, len(atts))
	for i := range atts {
		r, o, err := resolveAtt(atts[i], keys)
		if o != Accept {
			return nil, o, fmt.Errorf("attestation %d: %w", i, err)
		}
		out[i] = r
	}
	return out, Accept, nil
}

// resolveBlockAtts returns a copy of b whose PrepareQC, Atts and LastCommit are in inline form,
// each checked against the canonical-form rule over keys. The copy hashes as b does; every
// signature check after this reads it. b is not modified.
func resolveBlockAtts(b *Block, keys frozenKeyLookup) (Block, FloorBoxOutcome, error) {
	out := *b
	var o FloorBoxOutcome
	var err error
	if out.PrepareQC, o, err = resolveAtts(b.PrepareQC, keys); o != Accept {
		return *b, o, fmt.Errorf("prepare-QC: %w", err)
	}
	if out.Atts, o, err = resolveAtts(b.Atts, keys); o != Accept {
		return *b, o, fmt.Errorf("precommits: %w", err)
	}
	if out.LastCommit, o, err = resolveAtts(b.LastCommit, keys); o != Accept {
		return *b, o, fmt.Errorf("LastCommit: %w", err)
	}
	return out, Accept, nil
}

// signerFormFor is the ONE form predicate producers and validators share: a v5 attestation by id
// names its signer by id iff the frozen set holds the id.
func signerFormFor(a Attestation, frozen map[ports.NodeID][]byte) bool {
	if !isV5Phase(a.Phase) {
		return false
	}
	_, held := frozen[a.AttesterID()]
	return held
}

// canonicalAtts returns atts in the form a block validated against frozen must carry: each v5
// attestation whose signer frozen holds is named by id, every other one carries its key inline.
// keys supplies the bytes for an entry that arrives by id but must go inline (a signer a boundary
// dropped); an entry whose key no source holds, or holds under the wrong id, is left out, which a
// certificate builder may do, as an honest carrier may omit what it cannot carry.
func canonicalAtts(atts []Attestation, frozen map[ports.NodeID][]byte, keys func(ports.NodeID) ([]byte, bool)) []Attestation {
	if len(atts) == 0 {
		return atts
	}
	out := make([]Attestation, 0, len(atts))
	for _, a := range atts {
		id := a.AttesterID()
		if signerFormFor(a, frozen) {
			a.PubKey, a.Signer = nil, &id
			out = append(out, a)
			continue
		}
		if a.Signer != nil {
			k, ok := keys(id)
			if !ok || !keyHashesTo(k, id) {
				continue
			}
			a.PubKey, a.Signer = append([]byte(nil), k...), nil
		}
		out = append(out, a)
	}
	return out
}

// frozenLookup is the node's resolver: its own frozen key set at its head, which is the parent of
// the block it validates.
func (c *Chain) frozenLookup() frozenKeyLookup {
	return func(id ports.NodeID) ([]byte, Availability) {
		if k, ok := c.epochKey[id]; ok {
			return k, Present
		}
		return nil, ProvenAbsent
	}
}

// KnownKey is any key this node holds for id, from the frozen set, the generation the last boundary
// retired, or the live registry. Every source is keyed by the key's own hash, so any hit is the key.
// It supplies bytes; it never decides a form.
func (c *Chain) KnownKey(id ports.NodeID) ([]byte, bool) {
	for _, m := range []map[ports.NodeID][]byte{c.epochKey, c.retiredEpochKey, c.validatorKey} {
		if k, ok := m[id]; ok {
			return k, true
		}
	}
	return nil, false
}

// CanonicalCertificate puts a v5 block's PrepareQC, precommit certificate and LastCommit carrier in
// the form the block must carry when it is validated against this chain's head (its parent):
// signers in the frozen set by id, everyone else inline. A proposer calls it on the certificate it
// gathered from inline wire votes before it commits and broadcasts the block. The carrier is
// already canonical when it comes from HeadCarrier, and re-encoding it never moves the block's hash
// (the preimage commits signers by id). A pre-v5 block is left as it is.
func (c *Chain) CanonicalCertificate(b *Block) {
	if b.Version < BlockVersionWitnessable {
		return
	}
	b.PrepareQC = canonicalAtts(b.PrepareQC, c.epochKey, c.KnownKey)
	b.Atts = canonicalAtts(b.Atts, c.epochKey, c.KnownKey)
	b.LastCommit = canonicalAtts(b.LastCommit, c.epochKey, c.KnownKey)
}

// ResolvedAtts returns atts in inline form using every key this node holds, for a reader with no
// frozen set (a light client, an evidence builder). An entry no key resolves is left out.
func (c *Chain) ResolvedAtts(atts []Attestation) []Attestation {
	return canonicalAtts(atts, nil, c.KnownKey)
}

// FrozenKeyCache holds the frozen-key reads a floor box has proven, so a box that validates the
// blocks of one epoch resolves each signer once rather than once per list per block. A node that
// builds a box per block passes the same cache to each (BoxConfig.KeyCache); nil means no cache.
//
// WHY THE KEY IS (epochKeyRoot, id), not (epoch number, id). Two forks can turn the same epoch
// with different frozen sets, so an epoch number does not name a set. The committed epochKeyRoot
// does: it is the MTH over the set's ids, so two parents with the same root hold the same ids, and
// membership is a function of (root, id). The key bytes are a function of the id alone (their
// SHA-256 is the id), and resolveAtt checks that on every use, cached or not. A cached read is
// therefore exactly the read a fresh proof would give, and the cache can only save work.
type FrozenKeyCache struct {
	setRootOf map[ports.Hash]ports.Hash // parent StateRoot -> its proven epochKeyRoot
	sets      map[ports.Hash]map[ports.NodeID]frozenKeyEntry
}

type frozenKeyEntry struct {
	key []byte
	av  Availability
}

// NewFrozenKeyCache returns an empty cache.
func NewFrozenKeyCache() *FrozenKeyCache {
	return &FrozenKeyCache{setRootOf: map[ports.Hash]ports.Hash{}, sets: map[ports.Hash]map[ports.NodeID]frozenKeyEntry{}}
}

// setRoot is the proven epochKeyRoot of the view's parent, resolved once per parent.
func (fc *FrozenKeyCache) setRoot(v provenView) (ports.Hash, bool) {
	sr, ok := v.stateRoot()
	if !ok {
		return ports.Hash{}, false
	}
	if r, ok := fc.setRootOf[sr]; ok {
		return r, true
	}
	raw, av := v.resolveLeaf(tagEpochKeyRoot, nil)
	if av != Present || len(raw) != len(ports.Hash{}) {
		return ports.Hash{}, false
	}
	var r ports.Hash
	copy(r[:], raw)
	fc.setRootOf[sr] = r
	return r, true
}

func (fc *FrozenKeyCache) get(v provenView, id ports.NodeID) ([]byte, Availability, bool) {
	r, ok := fc.setRoot(v)
	if !ok {
		return nil, NoWitness, false
	}
	e, ok := fc.sets[r][id]
	return e.key, e.av, ok
}

func (fc *FrozenKeyCache) put(v provenView, id ports.NodeID, k []byte, av Availability) {
	r, ok := fc.setRoot(v)
	if !ok {
		return
	}
	if fc.sets[r] == nil {
		fc.sets[r] = map[ports.NodeID]frozenKeyEntry{}
	}
	fc.sets[r][id] = frozenKeyEntry{key: k, av: av}
}

// LightFrozenKeyKey is the committed leaf key of id's frozen key (epochKey), for a light client that
// reads a by-id signer's key from a full node. The proof is not what a light client trusts: the key
// is self-certifying, and LightResolveCert takes it only if its SHA-256 is the id.
func LightFrozenKeyKey(id ports.NodeID) []byte { return statehash.Key(tagEpochKey, id[:]) }

// LightLiveKeyKey is the committed leaf key of id's live key (validatorKey): another place a light
// client may read a by-id signer's key from, checked the same way.
func LightLiveKeyKey(id ports.NodeID) []byte { return statehash.Key(tagValidatorKey, id[:]) }

// LightBySignerIDs lists the ids a certificate names by id, once each, in order.
func LightBySignerIDs(cert []Attestation) []ports.NodeID {
	var out []ports.NodeID
	seen := map[ports.NodeID]bool{}
	for _, a := range cert {
		if a.Signer != nil && !seen[*a.Signer] {
			seen[*a.Signer] = true
			out = append(out, *a.Signer)
		}
	}
	return out
}

// LightResolveCert returns cert with every by-id entry made inline from keys, for a light client
// that has no frozen set: an entry whose key is missing, or does not hash to its id, is left out and
// counts for nothing. A light client counts verified signatures from the ids it trusts, so which
// form the block carried does not matter to it, only that each key is the signer's.
func LightResolveCert(cert []Attestation, keys map[ports.NodeID][]byte) []Attestation {
	return canonicalAtts(cert, nil, func(id ports.NodeID) ([]byte, bool) {
		k, ok := keys[id]
		return k, ok
	})
}

// LightKeyIs reports whether k is a hybrid key whose SHA-256 is id.
func LightKeyIs(k []byte, id ports.NodeID) bool { return keyHashesTo(k, id) }
