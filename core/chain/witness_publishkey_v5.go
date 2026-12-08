package chain

import (
	"crypto/sha256"

	"github.com/nerolabs/silt/ports"
)

// The PROVIDER's side of class PK (floorbox_recompute_stateroot_publishkey_v5.go): which leaves to
// serve. It reads the provider's own pre- and post-apply state, which the box never holds, so it
// lives outside the box's fold files.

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
