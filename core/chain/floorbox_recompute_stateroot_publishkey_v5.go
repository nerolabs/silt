package chain

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"

	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// CLASS PK (publish-key registrations and their lapse), the floor box's mirror of applyPublishKeys
// and dropPublishKeys in apply's order: the cap pass's evictions drop their keys, then the block's
// registrations write theirs, then the TTL sweep's expiries and the block's slash culprits drop theirs. Every read is a witnessed
// pre-state leaf verified against prevStateRoot; the writes are the net change of each touched leaf.

// ErrRecomputePublishKey: class PK cannot derive its writes from the witnessed pre-state.
var ErrRecomputePublishKey = errors.New("chain: floor-box publish-key recompute")

func publishKeyLeafKey(tag string, raw []byte) []byte { return statehash.Key(tag, raw) }

// publishKeyWrites derives class PK's writes. evicted and expired are the identities class B's cap
// pass and the TTL sweep removed (compose).
func (c *Chain) publishKeyWrites(prevStateRoot ports.Hash, b Block, witByKey map[string]*StateRootChangedLeafWitness,
	evicted map[ports.NodeID]struct{}, expired []ports.NodeID) ([]stateRootWrite, error) {
	// Only a network that takes registrations ever holds a key (a registration elsewhere is
	// refused), so only there does a lapse, eviction or slash have keys to drop.
	if !c.cfg.publishKeysOnChain() || (len(b.PublishKeys) == 0 && len(evicted) == 0 && len(expired) == 0 && len(b.Slashes) == 0) {
		return nil, nil
	}
	orig := map[string][]byte{}
	cur := map[string][]byte{}
	load := func(key []byte) ([]byte, error) {
		k := string(key)
		if v, ok := cur[k]; ok {
			return v, nil
		}
		wit, ok := witByKey[k]
		if !ok {
			// A missing read is a fold stall: the box never folds a leaf it cannot see.
			return nil, fmt.Errorf("%w: %w: no witness for %x", ErrRecomputeStateRootFold, ErrRecomputePublishKey, key)
		}
		res := statehash.Resolve(prevStateRoot, key, wit.OldValue, wit.Proof)
		var v []byte
		switch {
		case res.IsProvenPresent():
			v = wit.OldValue
		case res.IsProvenAbsent():
		default:
			return nil, fmt.Errorf("%w: the witness for %x does not verify against the pre-state root", ErrRecomputePublishKey, key)
		}
		orig[k], cur[k] = v, v
		return v, nil
	}
	set := func(key []byte, v []byte) { cur[string(key)] = v }
	entry := func(tag string, id ports.NodeID) (publishKeyEntry, bool, error) {
		raw, err := load(publishKeyLeafKey(tag, id[:]))
		if err != nil || raw == nil {
			return publishKeyEntry{}, false, err
		}
		e, ok := decodePublishKeyEntry(raw)
		if !ok {
			return publishKeyEntry{}, false, fmt.Errorf("%w: a committed %s leaf is not canonical", ErrRecomputePublishKey, tag)
		}
		return e, true, nil
	}
	ownerKey := func(key []byte) []byte {
		h := sha256.Sum256(key)
		return publishKeyLeafKey(tagPublishKeyOwner, h[:])
	}
	// dropOwner mirrors dropPublishKeyOwner: remove key's index entry if it names id, unless id's
	// current key is that same key.
	dropOwner := func(key []byte, id ports.NodeID) error {
		ok := ownerKey(key)
		raw, err := load(ok)
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, statehash.EncodeID(id)) {
			return nil
		}
		if e, has, err := entry(tagPublishKey, id); err != nil {
			return err
		} else if has && bytes.Equal(e.Key, key) {
			return nil
		}
		set(ok, nil)
		return nil
	}
	drop := func(id ports.NodeID) error {
		for _, tag := range []string{tagPublishKey, tagPublishKeyPrev} {
			e, has, err := entry(tag, id)
			if err != nil {
				return err
			}
			if !has {
				continue
			}
			if tag == tagPublishKeyPrev {
				if err := dropOwner(e.Key, id); err != nil {
					return err
				}
				set(publishKeyLeafKey(tag, id[:]), nil)
				continue
			}
			set(publishKeyLeafKey(tag, id[:]), nil) // the current key first, so its index entry goes too
			if err := dropOwner(e.Key, id); err != nil {
				return err
			}
		}
		return nil
	}

	for _, id := range sortIDs(idsOf(evicted)) {
		if err := drop(id); err != nil {
			return nil, err
		}
	}
	for _, r := range b.PublishKeys {
		id := r.RegistrantID()
		if old, has, err := entry(tagPublishKeyPrev, id); err != nil {
			return nil, err
		} else if has {
			if err := dropOwner(old.Key, id); err != nil {
				return nil, err
			}
		}
		if now, has, err := entry(tagPublishKey, id); err != nil {
			return nil, err
		} else if has {
			set(publishKeyLeafKey(tagPublishKeyPrev, id[:]), encodePublishKeyEntry(publishKeyEntry{Key: now.Key, At: b.Height + c.cfg.publishKeyOverlap()}))
		}
		set(publishKeyLeafKey(tagPublishKey, id[:]), encodePublishKeyEntry(publishKeyEntry{Key: bytes.Clone(r.Key), At: b.Height + 1}))
		if _, err := load(ownerKey(r.Key)); err != nil {
			return nil, err
		}
		set(ownerKey(r.Key), statehash.EncodeID(id))
	}
	for _, id := range expired {
		if err := drop(id); err != nil {
			return nil, err
		}
	}
	for i := range b.Slashes {
		if err := drop(b.Slashes[i].CulpritID()); err != nil {
			return nil, err
		}
	}

	keys := make([]string, 0, len(cur))
	for k := range cur {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var writes []stateRootWrite
	for _, k := range keys {
		if !bytes.Equal(cur[k], orig[k]) || (cur[k] == nil) != (orig[k] == nil) {
			writes = append(writes, stateRootWrite{key: []byte(k), newValue: cur[k]})
		}
	}
	return writes, nil
}

// publishKeyReadKeys are the leaves class PK reads for block b over the provider's pre-state: each
// registrant's and each dropped identity's key leaves and the index entries of every key involved.
// The provider serves them whether or not they change; the box asks for no others.
func (p *WitnessProvider) publishKeyReadKeys(b Block, post *Chain) [][]byte {
	return publishKeyReadKeysOver(p.snap, post, b)
}

// publishKeyReadKeysOver derives class PK's read set from the pre- and post-state of b.
func publishKeyReadKeysOver(pre, post *Chain, b Block) [][]byte {
	if !pre.cfg.publishKeysOnChain() {
		return nil
	}
	ids := map[ports.NodeID]bool{}
	for _, r := range b.PublishKeys {
		ids[r.RegistrantID()] = true
	}
	// Every identity that leaves the bonded set (evicted or expired), and every slash culprit: the
	// box reads their key leaves to drop them, present or proven absent.
	for id := range pre.bonded {
		if _, still := post.bonded[id]; !still {
			ids[id] = true
		}
	}
	for i := range b.Slashes {
		ids[b.Slashes[i].CulpritID()] = true
	}
	var keys [][]byte
	owner := func(key []byte) {
		h := sha256.Sum256(key)
		keys = append(keys, publishKeyLeafKey(tagPublishKeyOwner, h[:]))
	}
	for id := range ids {
		keys = append(keys, publishKeyLeafKey(tagPublishKey, id[:]), publishKeyLeafKey(tagPublishKeyPrev, id[:]))
		if e, ok := pre.publishKey[id]; ok {
			owner(e.Key)
		}
		if e, ok := pre.publishKeyPrev[id]; ok {
			owner(e.Key)
		}
	}
	for _, r := range b.PublishKeys {
		owner(r.Key)
	}
	return keys
}
