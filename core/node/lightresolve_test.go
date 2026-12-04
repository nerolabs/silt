package node

import (
	"errors"
	"testing"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

func lightTestNode(t *testing.T, a LightAnchor) *Node {
	t.Helper()
	n := &Node{}
	if a.ChainID == (ports.Hash{}) {
		a.ChainID = ports.Hash{0x01}
	}
	if len(a.Params.Anchors) == 0 {
		a.Params = chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}}
	}
	if err := n.SetLightAnchor(a); err != nil {
		t.Fatal(err)
	}
	return n
}

// Once a client has seen a committed head past the hand-off, retired anchors cannot show it a
// launch-mode head above that height: the bound is the client's own, not the head's.
func TestLightClientNeverReturnsToLaunchTrustAfterSeeingTheHandOff(t *testing.T) {
	var saved LightSeen
	n := lightTestNode(t, LightAnchor{Seen: LightSeen{HandedOffBy: 500}, Persist: func(s LightSeen) error { saved = s; return nil }})
	for _, h := range []uint64{499, 500} {
		if err := n.light.admitHeight(h); err != nil {
			t.Fatalf("height %d: a head at or below the seen hand-off (which may be the hand-off boundary itself) is admissible: %v", h, err)
		}
	}
	for _, h := range []uint64{501, 10_000} {
		if err := n.light.admitHeight(h); !errors.Is(err, ErrLightHandedOff) {
			t.Fatalf("height %d: a launch-mode head above the seen hand-off must be refused: %v", h, err)
		}
	}
	n.light.seen.HandedOffBy = 400
	if err := n.light.save(); err != nil || saved.HandedOffBy != 400 {
		t.Fatalf("the tightened bound must be persisted: %+v %v", saved, err)
	}
}

// A release's launch-trust deadline bounds a fresh install too.
func TestLightClientRefusesLaunchHeadsPastTheReleaseDeadline(t *testing.T) {
	n := lightTestNode(t, LightAnchor{LaunchTrustUntil: 1000})
	if err := n.light.admitHeight(1000); err != nil {
		t.Fatalf("the deadline height itself is admissible: %v", err)
	}
	if err := n.light.admitHeight(1001); !errors.Is(err, ErrLightHandedOff) {
		t.Fatalf("a head past the release's deadline must be refused: %v", err)
	}
}

// Two providers that each proved a binding for one epoch must agree; a disagreement under valid
// certificates is anchor double-signing, and the client refuses rather than choose.
func TestLightClientRefusesConflictingProviders(t *testing.T) {
	n := lightTestNode(t, LightAnchor{})
	issuer := ports.NodeID{0x0b}
	var got error
	n.lightSettle(issuer, []lightAnswer{
		{height: 10, fps: map[uint64]ports.Hash{3: {0x01}}},
		{height: 11, fps: map[uint64]ports.Hash{3: {0x02}}},
	}, nil, func(err error) { got = err })
	if !errors.Is(got, ErrLightConflict) {
		t.Fatalf("conflicting proven bindings must be refused: %v", got)
	}
	if _, ok := n.lightBinding(issuer, 3); ok {
		t.Fatal("no binding may be held after a conflict")
	}
	// A stale provider that lacks the binding is not a conflict: absent is not different.
	n.lightSettle(issuer, []lightAnswer{
		{height: 10, fps: map[uint64]ports.Hash{}},
		{height: 11, fps: map[uint64]ports.Hash{3: {0x02}}},
	}, nil, func(err error) { got = err })
	if got != nil {
		t.Fatalf("a stale provider without the binding is not a conflict: %v", got)
	}
	if fp, ok := n.lightBinding(issuer, 3); !ok || fp != (ports.Hash{0x02}) {
		t.Fatalf("the proven binding must be held: %x %v", fp, ok)
	}
}

func epochRecordAt(t *testing.T, h uint64) []byte {
	t.Helper()
	b := chain.Block{Version: chain.BlockVersionWitnessable, Height: h}
	raw, err := cbor.Marshal(epochRecordWire{Block: chain.Encode(&b)})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The walk takes only epoch boundaries, one epoch at a time: a record off a boundary, or one that
// skips a rotation, is refused before any signature is even considered.
func TestLightWalkRefusesGapsAndNonBoundaries(t *testing.T) {
	params := chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}, EpochBlocks: 4, MinBond: 1}
	n := lightTestNode(t, LightAnchor{Params: params})
	if err := n.lightApplyRecord(epochRecordAt(t, 6)); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("a record off an epoch boundary must be refused: %v", err)
	}
	n.light.seen.SetHeight, n.light.seen.Set = 8, map[ports.NodeID]int64{{0x01}: 1}
	if err := n.lightApplyRecord(epochRecordAt(t, 16)); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("a record that skips the rotation at 12 must be refused: %v", err)
	}
	if err := n.lightApplyRecord([]byte{0xff, 0x00}); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("an undecodable record must be refused: %v", err)
	}
	pruned := chain.Block{Version: 1, Height: 12, Pruned: ports.Hash{0x99}}
	raw, _ := cbor.Marshal(epochRecordWire{Block: chain.Encode(&pruned)})
	if err := n.lightApplyRecord(raw); !errors.Is(err, chain.ErrLightHead) {
		t.Fatalf("a record whose block declares its hash must be refused: %v", err)
	}
	if n.light.seen.SetHeight != 8 {
		t.Fatalf("a refused record must not move the verified boundary: %d", n.light.seen.SetHeight)
	}
}

// The first record must BE the hand-off boundary: a record with no parent, or whose parent is not
// the block it extends, cannot prove it, and is refused. A release checkpoint pins it exactly.
func TestLightWalkFirstRecordMustBeTheHandOffBoundary(t *testing.T) {
	params := chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}, EpochBlocks: 4, MinBond: 1}
	b := chain.Block{Version: chain.BlockVersionWitnessable, Height: 8, Prev: ports.Hash{0x07}}
	if err := lightIsHandOffBoundary(params, b, epochRecordWire{}); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("a first record with no parent must be refused: %v", err)
	}
	root := ports.Hash{0x01}
	parent := chain.Block{Version: chain.BlockVersionWitnessable, Height: 7, StateRoot: &root}
	if err := lightIsHandOffBoundary(params, b, epochRecordWire{Parent: chain.Encode(&parent)}); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("a parent the boundary does not extend must be refused: %v", err)
	}

	// With a release checkpoint at 12, a first record at 8 (a retired-anchor forgery at another
	// height, or a provider missing records) is refused before any signature is considered.
	n := lightTestNode(t, LightAnchor{Params: params, HandOff: &LightCheckpoint{Height: 12, SetDigest: []byte{0x01}}})
	raw, _ := cbor.Marshal(epochRecordWire{Block: chain.Encode(&b), Digest: leafWire{Value: []byte{0x01}}})
	if err := n.lightApplyRecord(raw); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("a first record off the release's hand-off checkpoint must be refused: %v", err)
	}
	b12 := chain.Block{Version: chain.BlockVersionWitnessable, Height: 12}
	raw, _ = cbor.Marshal(epochRecordWire{Block: chain.Encode(&b12), Digest: leafWire{Value: []byte{0x02}}})
	if err := n.lightApplyRecord(raw); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("a first record at the checkpoint height with another set must be refused: %v", err)
	}
	if n.light.seen.Set != nil {
		t.Fatal("no set may be adopted from a refused first record")
	}
}
