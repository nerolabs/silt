package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// Attester keys by id, step (b3): the light client. An epoch record carries the members' frozen
// keys, proven against the boundary's committed root, and a head's certificate resolves its by-id
// signers against those keys and nothing else.

// lightRecordAt is what an epoch record at the fixture's head proves: the frozen set and the
// members' frozen keys, against the head's committed root.
func lightRecordAt(t *testing.T, f structFixture) (ports.Hash, map[ports.NodeID]int64, map[ports.NodeID][]byte, []ProvenLeaf) {
	t.Helper()
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("provider")
	}
	root, err := f.c.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatal(err)
	}
	members, _ := prov.Members(LightEpochSetDigestTag)
	leaf := func(key []byte) ProvenLeaf {
		v, w, ok := prov.Leaf(key)
		if !ok {
			t.Fatalf("no leaf %x", key)
		}
		return ProvenLeaf{Value: v, W: w}
	}
	var weights, keyLeaves []ProvenLeaf
	for _, id := range members {
		weights = append(weights, leaf(LightEpochSetMemberKey(id)))
		keyLeaves = append(keyLeaves, leaf(LightFrozenKeyKey(id)))
	}
	set, err := LightEpochSet(root, members, leaf(LightEpochSetDigestKey()), weights)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	keys, err := LightFrozenKeys(root, members, keyLeaves)
	if err != nil {
		t.Fatalf("keys: %v", err)
	}
	return root, set, keys, keyLeaves
}

// TestLightFrozenKeysAreProvenAgainstTheBoundaryRoot: the record's keys resolve against the root
// they were served for, and a swapped key, a key for another member, or a missing one is refused.
func TestLightFrozenKeysAreProvenAgainstTheBoundaryRoot(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 8, nil)
	root, set, keys, leaves := lightRecordAt(t, f)
	prov, _ := NewWitnessProvider(f.c)
	members, _ := prov.Members(LightEpochSetDigestTag)
	if len(keys) != len(set) {
		t.Fatalf("rig: %d keys for %d members", len(keys), len(set))
	}
	swapped := append([]ProvenLeaf(nil), leaves...)
	swapped[0].Value = pubOf(f.keys[6])
	if _, err := LightFrozenKeys(root, members, swapped); !errors.Is(err, ErrLightKeys) {
		t.Fatalf("a swapped key must be refused, got %v", err)
	}
	if _, err := LightFrozenKeys(root, members[:len(members)-1], leaves); !errors.Is(err, ErrLightKeys) {
		t.Fatalf("a key list that does not line up with the members must be refused, got %v", err)
	}
	stale := append([]ports.NodeID(nil), members...)
	stale[0] = idOf(f.keys[keyLapser]) // dropped at this boundary: no frozen key here
	if _, err := LightFrozenKeys(root, stale, leaves); !errors.Is(err, ErrLightKeys) {
		t.Fatalf("a key for a signer the boundary dropped must be refused, got %v", err)
	}
}

// TestLightHeadResolvesSignersFromTheRecordOnly: head 9's certificate names the frozen members by
// id. With the record's keys it carries the set's weight. Without the keys of two members (signers
// outside the record) their precommits count for nothing and the head is refused; a key the client
// held from an earlier record is not consulted. An inline key for a frozen member, the
// non-canonical form, counts for nothing too.
func TestLightHeadResolvesSignersFromTheRecordOnly(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 8, nil)
	_, set, keys, _ := lightRecordAt(t, f)
	commitAndBox(t, f, f.keyScheduleBlock(t)) // head 9, certified by the set frozen at 8
	x := f.c.Blocks(9)[0]
	chainID := f.c.ChainID()
	if _, err := VerifyMatureCommittedHead(chainID, set, keys, x, x.Atts); err != nil {
		t.Fatalf("control: the record's keys must carry head 9: %v", err)
	}
	if _, err := VerifyMatureCommittedHead(chainID, set, nil, x, x.Atts); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("with no keys the by-id precommits must count for nothing, got %v", err)
	}
	outside := map[ports.NodeID][]byte{}
	for id, k := range keys {
		if id != idOf(f.keys[1]) && id != idOf(f.keys[2]) {
			outside[id] = k
		}
	}
	if _, err := VerifyMatureCommittedHead(chainID, set, outside, x, x.Atts); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("signers outside the record must count for nothing, got %v", err)
	}
	flipped := x
	flipped.Atts = append([]Attestation(nil), x.Atts...)
	for i := range flipped.Atts {
		for _, k := range f.keys[1:3] {
			if flipped.Atts[i].AttesterID() == idOf(k) {
				flipped.Atts[i] = inline(flipped.Atts[i], k)
			}
		}
	}
	if _, err := VerifyMatureCommittedHead(chainID, set, keys, flipped, flipped.Atts); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("an inline key for a frozen member must count for nothing, got %v", err)
	}
}
