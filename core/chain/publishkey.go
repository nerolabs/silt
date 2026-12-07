package chain

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// PUBLISH-TOKEN ISSUER KEYS ON CHAIN (deploy/pq/ISSUER-KEYS-ON-CHAIN.md, the council's yes with
// additions, 6 Dec 2026). On a strict network that pins no issuer keys in its genesis, a token
// signature counts only under a key its signer committed here, so a block's verdict never depends
// on keys a node fetched: no fetch, no cache, no refresh.
//
// The record is self-authenticating twice over: the registrant's hybrid identity signs it, and the
// RSA key itself signs a proof of possession naming the registrant, so a validator cannot register
// another's key. An index by the key's hash refuses a key already committed to another identity.
//
// A registration at height h makes the key current from h+1; the key it replaces keeps counting
// through h + overlap, so tokens signed under it can still be included. After the overlap it no
// longer counts: a token's validity depends on the height of the block that includes it.

// Signature domains.
const (
	PublishKeySigDomain = "silt/publish-key/v1"
	publishKeyPoPDomain = "silt/publish-key-pop/v1"
)

// Defaults for the genesis-committed rotation window and overlap.
const (
	DefaultPublishKeyRotationBlocks   = 1882 // about a day at 45.9 s
	DefaultPublishKeyOverlapEpochsOff = 64   // the overlap with epochs off; with epochs on, one epoch
)

var (
	// ErrPublishKey: a block's publish-key registrations do not have the one admissible form.
	ErrPublishKey = errors.New("chain: publish-key registration")
	// ErrGenesisPublishKeys: a genesis block may not carry publish-key registrations. A genesis is
	// not validated against a prior state, so a registration there would skip the identity
	// signature's check against qualification, the proof of possession, the owner index and the
	// network's kind; registrations land only in validated blocks.
	ErrGenesisPublishKeys = errors.New("chain: the genesis block may not carry publish-key registrations")
)

// PublishKeyReg registers Validator's RSA publish key. Key is blindtoken.MarshalPub bytes; PoP is
// the key's RSA signature (PKCS#1 v1.5, SHA-256) over the proof-of-possession message; Sig is the
// registrant's hybrid signature over the registration message.
type PublishKeyReg struct {
	Validator []byte `cbor:"1,keyasint"`
	Key       []byte `cbor:"2,keyasint"`
	PoP       []byte `cbor:"3,keyasint"`
	Sig       []byte `cbor:"4,keyasint"`
}

// RegistrantID is the registrant's NodeID.
func (r PublishKeyReg) RegistrantID() ports.NodeID { return hybridsig.NodeID(r.Validator) }

func publishKeyRegMsg(chainID ports.Hash, key []byte) []byte {
	h := sha256.Sum256(key)
	return append(append(append([]byte(nil), PublishKeySigDomain...), chainID[:]...), h[:]...)
}

func publishKeyPoPDigest(chainID ports.Hash, id ports.NodeID) []byte {
	d := sha256.Sum256(append(append(append([]byte(nil), publishKeyPoPDomain...), chainID[:]...), id[:]...))
	return d[:]
}

// SignPublishKeyReg makes id's registration of key on chainID.
func SignPublishKeyReg(id *hybridsig.PrivateKey, key *rsa.PrivateKey, chainID ports.Hash) (PublishKeyReg, error) {
	pub := append([]byte(nil), id.Public()...)
	raw := blindtoken.MarshalPub(&key.PublicKey)
	pop, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, publishKeyPoPDigest(chainID, hybridsig.NodeID(pub)))
	if err != nil {
		return PublishKeyReg{}, err
	}
	return PublishKeyReg{Validator: pub, Key: raw, PoP: pop, Sig: id.Sign(PublishKeySigDomain, publishKeyRegMsg(chainID, raw))}, nil
}

// publishKeyEntry is one committed key: its bytes and a height (the first height a current key
// counts at; the last height a previous key counts at).
type publishKeyEntry struct {
	Key []byte `cbor:"1,keyasint"`
	At  uint64 `cbor:"2,keyasint"`
}

func encodePublishKeyEntry(e publishKeyEntry) []byte {
	raw, _ := encMode.Marshal(e)
	return raw
}

func decodePublishKeyEntry(raw []byte) (publishKeyEntry, bool) {
	var e publishKeyEntry
	if err := cbor.Unmarshal(raw, &e); err != nil || !bytes.Equal(encodePublishKeyEntry(e), raw) {
		return publishKeyEntry{}, false
	}
	return e, true
}

// publishKeysOnChain reports whether this network's tokens are checked against committed keys: a
// strict network that names no genesis issuers (an open-publishing strict network).
func (cfg Config) publishKeysOnChain() bool {
	return cfg.StrictPayloads && len(cfg.TokenIssuers) == 0 && len(cfg.TokenIssuerKeys) == 0
}

func (cfg Config) publishKeyRotation() uint64 {
	if cfg.PublishKeyRotationBlocks > 0 {
		return cfg.PublishKeyRotationBlocks
	}
	return DefaultPublishKeyRotationBlocks
}

func (cfg Config) publishKeyOverlap() uint64 {
	switch {
	case cfg.PublishKeyOverlapBlocks > 0:
		return cfg.PublishKeyOverlapBlocks
	case cfg.EpochBlocks > 0:
		return cfg.EpochBlocks
	default:
		return DefaultPublishKeyOverlapEpochsOff
	}
}

// publishKeyView is what the admission and the token rule read: the committed current and previous
// key of an identity, and the owner of a key hash. The node reads its maps; the floor box reads
// proven leaves. ok=false is a stall (no witness), never an absence.
type publishKeyView interface {
	cur(id ports.NodeID) (publishKeyEntry, bool, bool) // entry, present, ok
	prev(id ports.NodeID) (publishKeyEntry, bool, bool)
	owner(h ports.Hash) (ports.NodeID, bool, bool)
}

// checkPublishKeys is the admission, shared by the node and the floor box. qualified reports
// whether an identity's signature counts toward a token at this height.
func (cfg Config) checkPublishKeys(chainID ports.Hash, b *Block, view publishKeyView, qualified func(ports.NodeID) (bool, error)) error {
	if len(b.PublishKeys) == 0 {
		return nil
	}
	if b.Version < BlockVersionWitnessable {
		return fmt.Errorf("%w: block version %d (v5 only)", ErrPublishKey, b.Version)
	}
	if !cfg.publishKeysOnChain() {
		return fmt.Errorf("%w: this network takes none (only a strict network that pins no issuer keys does)", ErrPublishKey)
	}
	for i, r := range b.PublishKeys {
		id := r.RegistrantID()
		if prevID := b.PublishKeys[max(i-1, 0)].RegistrantID(); i > 0 && bytes.Compare(prevID[:], id[:]) >= 0 {
			return fmt.Errorf("%w: registrations must be sorted by validator, one each", ErrPublishKey)
		}
		if len(r.Validator) != hybridsig.PublicKeySize || !hybridsig.Verify(r.Validator, PublishKeySigDomain, publishKeyRegMsg(chainID, r.Key), r.Sig) {
			return fmt.Errorf("%w: %s: the identity's signature does not verify", ErrPublishKey, id)
		}
		pub, err := blindtoken.ParsePub(r.Key)
		if err != nil || !bytes.Equal(blindtoken.MarshalPub(pub), r.Key) {
			return fmt.Errorf("%w: %s: the key does not decode canonically", ErrPublishKey, id)
		}
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, publishKeyPoPDigest(chainID, id), r.PoP); err != nil {
			return fmt.Errorf("%w: %s: no proof of possession of the key", ErrPublishKey, id)
		}
		if ok, err := qualified(id); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: %s is not a qualified token signer", ErrPublishKey, id)
		}
		owner, owned, ok := view.owner(ports.Hash(sha256.Sum256(r.Key)))
		if !ok {
			return stallErr("publishKeyOwner")
		}
		if owned && owner != id {
			return fmt.Errorf("%w: %s: the key is already committed to %s", ErrPublishKey, id, owner)
		}
		cur, has, ok := view.cur(id)
		if !ok {
			return stallErr("publishKey")
		}
		if has && b.Height+1 < cur.At+cfg.publishKeyRotation() {
			return fmt.Errorf("%w: %s registered at %d; the next registration is allowed from %d", ErrPublishKey, id, cur.At-1, cur.At-1+cfg.publishKeyRotation())
		}
		if err := blindtoken.ValidatePub(pub); err != nil {
			return fmt.Errorf("%w: %s: weak key: %v", ErrPublishKey, id, err)
		}
	}
	return nil
}

func stallErr(what string) error { return fmt.Errorf("%w: %s", ErrViewNoWitness, what) }

// committedTokenRule checks a token on an open-publishing strict network against committed keys
// only, at block height h: exact serial, at most maxSigs signatures, each signer once, each a
// qualified signer whose committed key at h (current from its height, previous through its overlap)
// verifies the signature, and at least k of them.
func committedTokenRule(chainID ports.Hash, tok ports.PublishToken, k, maxSigs int, h uint64, view publishKeyView, qualified func(ports.NodeID) bool) error {
	if len(tok.Serial) != blindtoken.SerialSize {
		return fmt.Errorf("%w: serial of %d bytes", ErrPublishKey, len(tok.Serial))
	}
	if len(tok.Sigs) > maxSigs {
		return fmt.Errorf("chain: token carries %d signatures, at most %d", len(tok.Sigs), maxSigs)
	}
	seen := map[ports.NodeID]bool{}
	for _, s := range tok.Sigs {
		if seen[s.Validator] {
			return fmt.Errorf("chain: token signer %s signs twice", s.Validator)
		}
		seen[s.Validator] = true
		if !qualified(s.Validator) {
			return fmt.Errorf("chain: token signer %s is not qualified", s.Validator)
		}
		var keys [][]byte
		if e, has, ok := view.cur(s.Validator); !ok {
			return stallErr("publishKey")
		} else if has && h >= e.At {
			keys = append(keys, e.Key)
		}
		if e, has, ok := view.prev(s.Validator); !ok {
			return stallErr("publishKeyPrev")
		} else if has && h <= e.At {
			keys = append(keys, e.Key)
		}
		verified := false
		for _, raw := range keys {
			if pub := pinnedIssuerKey(raw); pub != nil && blindtoken.Verify(pub, chainID, tok.Serial, s.Sig) {
				verified = true
				break
			}
		}
		if !verified {
			return fmt.Errorf("chain: token signer %s has no committed key at height %d that verifies its signature", s.Validator, h)
		}
	}
	if len(seen) < k {
		return fmt.Errorf("chain: token carries %d signatures, needs %d", len(seen), k)
	}
	return nil
}

// ---- the node's state ----

type chainPublishKeys struct{ c *Chain }

func (v chainPublishKeys) cur(id ports.NodeID) (publishKeyEntry, bool, bool) {
	e, ok := v.c.publishKey[id]
	return e, ok, true
}
func (v chainPublishKeys) prev(id ports.NodeID) (publishKeyEntry, bool, bool) {
	e, ok := v.c.publishKeyPrev[id]
	return e, ok, true
}
func (v chainPublishKeys) owner(h ports.Hash) (ports.NodeID, bool, bool) {
	id, ok := v.c.publishKeyOwner[h]
	return id, ok, true
}

// validatePublishKeys is the node's admission.
func (c *Chain) validatePublishKeys(b *Block) error {
	return c.cfg.checkPublishKeys(c.ChainID(), b, chainPublishKeys{c}, func(id ports.NodeID) (bool, error) {
		return c.cfg.tokenSigners(func(v ports.NodeID) bool { return c.attesterQualifiedAt(v, b.Height) })(id), nil
	})
}

// applyPublishKeys commits a block's registrations: each key current from h+1, the key it replaces
// kept through h + overlap, the index updated. Payload-driven: a block with none writes nothing.
func (c *Chain) applyPublishKeys(b Block) {
	for _, r := range b.PublishKeys {
		id := r.RegistrantID()
		if old, ok := c.publishKeyPrev[id]; ok {
			c.dropPublishKeyOwner(old.Key, id)
		}
		if cur, ok := c.publishKey[id]; ok {
			c.publishKeyPrev[id] = publishKeyEntry{Key: cur.Key, At: b.Height + c.cfg.publishKeyOverlap()}
		}
		key := bytes.Clone(r.Key)
		c.publishKey[id] = publishKeyEntry{Key: key, At: b.Height + 1}
		c.publishKeyOwner[ports.Hash(sha256.Sum256(key))] = id
	}
}

// dropPublishKeys removes id's committed keys and their index entries: a lapsed or evicted bond's
// keys lapse with it, at the sites that delete its validator key.
func (c *Chain) dropPublishKeys(id ports.NodeID) {
	if e, ok := c.publishKey[id]; ok {
		delete(c.publishKey, id) // first, so its own index entry is not kept for it
		c.dropPublishKeyOwner(e.Key, id)
	}
	if e, ok := c.publishKeyPrev[id]; ok {
		c.dropPublishKeyOwner(e.Key, id)
		delete(c.publishKeyPrev, id)
	}
}

func (c *Chain) dropPublishKeyOwner(key []byte, id ports.NodeID) {
	h := ports.Hash(sha256.Sum256(key))
	if c.publishKeyOwner[h] == id {
		// Still the current key's entry if the replaced key equals the current one.
		if cur, ok := c.publishKey[id]; ok && bytes.Equal(cur.Key, key) {
			return
		}
		delete(c.publishKeyOwner, h)
	}
}

// CommittedPublishKey is id's current committed publish key, if any: what a publisher's client must
// blind against on an open-publishing strict network.
func (c *Chain) CommittedPublishKey(id ports.NodeID) ([]byte, bool) {
	e, ok := c.publishKey[id]
	return e.Key, ok
}

func clonePublishKeys(m map[ports.NodeID]publishKeyEntry) map[ports.NodeID]publishKeyEntry {
	out := make(map[ports.NodeID]publishKeyEntry, len(m))
	for k, v := range m {
		out[k] = publishKeyEntry{Key: bytes.Clone(v.Key), At: v.At}
	}
	return out
}

func clonePublishKeyOwner(m map[ports.Hash]ports.NodeID) map[ports.Hash]ports.NodeID {
	out := make(map[ports.Hash]ports.NodeID, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// sortedPublishKeyIDs is the registrants of m in ID order (leaf emission is order-free; tests sort).
func sortedPublishKeyIDs(m map[ports.NodeID]publishKeyEntry) []ports.NodeID {
	out := make([]ports.NodeID, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}

// publishKeyLeafLive renders the node's state as the leaf a proven view would resolve.
func (c *Chain) publishKeyLeafLive(tag string, rawKey []byte) ([]byte, Availability) {
	switch tag {
	case tagPublishKey, tagPublishKeyPrev:
		var id ports.NodeID
		copy(id[:], rawKey)
		m := c.publishKey
		if tag == tagPublishKeyPrev {
			m = c.publishKeyPrev
		}
		if e, ok := m[id]; ok {
			return encodePublishKeyEntry(e), Present
		}
		return nil, ProvenAbsent
	case tagPublishKeyOwner:
		var h ports.Hash
		copy(h[:], rawKey)
		if id, ok := c.publishKeyOwner[h]; ok {
			return statehash.EncodeID(id), Present
		}
		return nil, ProvenAbsent
	}
	return nil, NoWitness
}

// PublishKeysOnChain reports whether this network checks publish tokens against keys committed on
// chain (a strict network that pins no issuer keys), so a validator must register its key and a
// publisher must blind only against committed keys.
func (c *Chain) PublishKeysOnChain() bool { return c.cfg.publishKeysOnChain() }

// PublishKeyRegAdmissible is the admission a block at height h would apply to r alone: what a
// proposer checks before carrying a registration and a receiver checks before queuing one. Policy
// only; the block's own validity decides.
func (c *Chain) PublishKeyRegAdmissible(r PublishKeyReg, h uint64) error {
	v := c.MintVersion(h)
	if v < BlockVersionWitnessable {
		return fmt.Errorf("%w: height %d mints v%d (v5 only)", ErrPublishKey, h, v)
	}
	b := Block{Version: v, Height: h, PublishKeys: []PublishKeyReg{r}}
	return c.validatePublishKeys(&b)
}

// PublishKeyRegCommitted reports whether r's key is id's committed current key already.
func (c *Chain) PublishKeyRegCommitted(r PublishKeyReg) bool {
	e, ok := c.publishKey[r.RegistrantID()]
	return ok && bytes.Equal(e.Key, r.Key)
}

// PublishKeyHolders is the identities with a committed current publish key, sorted by ID, at most
// max (0: all). On a young network nobody is bonded yet, so this is the signer set a publisher can
// use: only a qualified signer can register.
func (c *Chain) PublishKeyHolders(max int) []ports.NodeID {
	ids := sortedPublishKeyIDs(c.publishKey)
	if max > 0 && len(ids) > max {
		ids = ids[:max]
	}
	return ids
}

// PublishKeyRotationBlocks and PublishKeyOverlapBlocks are the windows this network applies.
func (c *Chain) PublishKeyRotationBlocks() uint64 { return c.cfg.publishKeyRotation() }
func (c *Chain) PublishKeyOverlapBlocks() uint64  { return c.cfg.publishKeyOverlap() }
