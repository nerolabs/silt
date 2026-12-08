package node

import (
	"errors"
	"strings"
	"testing"
	"time"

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

	// With a checkpoint at 12, a first record at 8 (a retired-anchor forgery at another height, or
	// a provider missing records) is refused, and so is another block at 12.
	root12 := ports.Hash{0x0c}
	b12 := chain.Block{Version: chain.BlockVersionWitnessable, Height: 12, StateRoot: &root12}
	want, err := b12.VerifiedHash()
	if err != nil {
		t.Fatal(err)
	}
	n := lightTestNode(t, LightAnchor{Params: params, Checkpoint: &LightCheckpoint{Height: 12, Block: want}})
	raw, _ := cbor.Marshal(epochRecordWire{Block: chain.Encode(&b), Digest: leafWire{Value: []byte{0x01}}})
	if err := n.lightApplyRecord(raw); !errors.Is(err, chain.ErrLightSet) {
		t.Fatalf("a first record off the checkpoint height must be refused: %v", err)
	}
	other := ports.Hash{0x0d}
	f12 := chain.Block{Version: chain.BlockVersionWitnessable, Height: 12, StateRoot: &other}
	raw, _ = cbor.Marshal(epochRecordWire{Block: chain.Encode(&f12)})
	if err := n.lightApplyRecord(raw); !errors.Is(err, ErrLightConflict) {
		t.Fatalf("another block at the checkpoint height (another state, so another set or weights) must be refused: %v", err)
	}
	if n.light.seen.Set != nil {
		t.Fatal("no set may be adopted from a refused first record")
	}
}

// With a checkpoint the client never accepts a launch-mode certificate, at any height: retired
// anchors cannot show it a fork that claims never to have handed off, above or below the checkpoint.
func TestLightCheckpointClosesLaunchModeAtEveryHeight(t *testing.T) {
	params := chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}, EpochBlocks: 4, MinBond: 1}
	n := lightTestNode(t, LightAnchor{Params: params, Checkpoint: &LightCheckpoint{Height: 800}})
	for _, h := range []uint64{1, 799, 800, 801, 50_000} {
		if err := n.light.admitHeight(h); !errors.Is(err, ErrLightHandedOff) {
			t.Fatalf("height %d: a client with a checkpoint must refuse every launch-mode head: %v", h, err)
		}
	}
}

// A checkpoint only narrows: it cannot move a client back from, or sideways off, what it verified.
func TestLightCheckpointCannotRollBackVerifiedState(t *testing.T) {
	params := chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}, EpochBlocks: 4, MinBond: 1}
	seen := LightSeen{SetHeight: 40, Set: map[ports.NodeID]int64{{0x01}: 1}, SetBlock: ports.Hash{0x40}}
	for _, tc := range []struct {
		cp   LightCheckpoint
		want string
	}{
		{LightCheckpoint{Height: 36, Block: ports.Hash{0x36}}, "older"},
		{LightCheckpoint{Height: 40, Block: ports.Hash{0x99}}, "names block"},
		{LightCheckpoint{Height: 42, Block: ports.Hash{0x42}}, "not an epoch boundary"},
	} {
		n := &Node{}
		cp := tc.cp
		err := n.SetLightAnchor(LightAnchor{ChainID: ports.Hash{0x01}, Params: params, Seen: seen, Checkpoint: &cp})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("checkpoint %+v: want a refusal (%s), got %v", tc.cp, tc.want, err)
		}
	}
	n := &Node{}
	if err := n.SetLightAnchor(LightAnchor{ChainID: ports.Hash{0x01}, Params: params, Seen: seen,
		Checkpoint: &LightCheckpoint{Height: 40, Block: ports.Hash{0x40}}}); err != nil {
		t.Fatalf("a checkpoint that agrees with what the client verified is accepted: %v", err)
	}
}

// Launch trust ends at the release's expiry by the client's clock, at every height: retired anchors
// can sign a fork at any height, so no height bound alone closes it. Once expired it stays expired
// when the clock is set back. A client with nothing verified to continue from refuses and asks for
// an update.
func TestLightLaunchTrustExpiresByTheClock(t *testing.T) {
	exp := time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC)
	now := exp.Add(-time.Second)
	params := chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}, EpochBlocks: 4, MinBond: 1}
	var saved LightSeen
	n := lightTestNode(t, LightAnchor{Params: params, LaunchTrustExpires: pt(exp), Now: func() ports.Time { return pt(now) },
		Persist: func(s LightSeen) error { saved = s; return nil }})
	if err := n.light.admitHeight(5); err != nil {
		t.Fatalf("before expiry a launch-mode head is admissible: %v", err)
	}
	now = exp
	for _, h := range []uint64{1, 5, 9} {
		err := n.light.admitHeight(h)
		if !errors.Is(err, ErrLightLaunchExpired) || !errors.Is(err, ErrLightHandedOff) {
			t.Fatalf("height %d: after expiry no launch-mode head is admissible: %v", h, err)
		}
	}
	if !saved.LaunchExpired {
		t.Fatal("the expiry must be latched in persisted state")
	}
	now = exp.Add(-72 * time.Hour) // the clock is set back
	if err := n.light.admitHeight(5); !errors.Is(err, ErrLightLaunchExpired) {
		t.Fatalf("setting the clock back must not reopen launch trust: %v", err)
	}
	// A restart with the clock set back reads the latch from persisted state.
	n = lightTestNode(t, LightAnchor{Params: params, LaunchTrustExpires: pt(exp), Now: func() ports.Time { return pt(now) }, Seen: saved})
	if err := n.light.admitHeight(5); !errors.Is(err, ErrLightLaunchExpired) {
		t.Fatalf("a restart must not reopen launch trust: %v", err)
	}
	// The walk's first record is anchor-certified, so it is refused too.
	b := chain.Block{Version: chain.BlockVersionWitnessable, Height: 8}
	raw, _ := cbor.Marshal(epochRecordWire{Block: chain.Encode(&b), Digest: leafWire{Value: []byte{0x01}}})
	err := n.lightApplyRecord(raw)
	if !errors.Is(err, ErrLightLaunchExpired) || !strings.Contains(err.Error(), "update silt") {
		t.Fatalf("an anchor-certified first record after expiry must be refused, asking for an update: %v", err)
	}
}

// The persisted clock only moves forward, so a set's age cannot be shortened by setting the clock
// back either.
func TestLightClockNeverRunsBackwards(t *testing.T) {
	now := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	n := lightTestNode(t, LightAnchor{Now: func() ports.Time { return pt(now) }})
	if got := n.light.now(); got != pt(now) {
		t.Fatalf("clock: %v", got)
	}
	now = now.Add(-30 * 24 * time.Hour)
	if got := n.light.now(); got != pt(now.Add(30*24*time.Hour)) {
		t.Fatalf("a clock set back must read as the latest time seen: %v", got)
	}
}

// A verified set goes stale: its members may have left the bonded set, after which signing a forged
// walk costs them nothing. A client holding only a stale set refuses, unless it has a newer
// checkpoint, which it then starts from. A checkpoint itself goes stale the same way.
func TestLightStaleSetRefusesUntilANewerCheckpoint(t *testing.T) {
	day := 24 * time.Hour
	verified := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	now := verified.Add(10 * day)
	params := chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}, EpochBlocks: 4, MinBond: 1}
	seen := LightSeen{SetHeight: 40, Set: map[ports.NodeID]int64{{0x01}: 1}, SetAt: pt(verified)}
	a := LightAnchor{Params: params, Seen: seen, SetStaleAfter: ports.Duration(30 * day), Now: func() ports.Time { return pt(now) }}
	n := lightTestNode(t, a)
	if from, err := n.light.walkStart(); err != nil || from != 41 {
		t.Fatalf("a fresh set resumes the walk: %d %v", from, err)
	}
	now = verified.Add(31 * day)
	if _, err := n.light.walkStart(); !errors.Is(err, ErrLightStale) || !strings.Contains(err.Error(), "update silt") {
		t.Fatalf("a stale set must be refused, asking for an update: %v", err)
	}
	var got error
	n.lightWalk(ports.NodeID{0x02}, 60, func(_ map[ports.NodeID]int64, err error) { got = err })
	if !errors.Is(got, ErrLightStale) {
		t.Fatalf("the walk must refuse to start from a stale set: %v", got)
	}

	a.Checkpoint = &LightCheckpoint{Height: 80, Block: ports.Hash{0x80}, At: pt(verified.Add(30 * day))}
	n = lightTestNode(t, a)
	if from, err := n.light.walkStart(); err != nil || from != 80 || n.light.seen.Set != nil {
		t.Fatalf("a newer checkpoint replaces a stale set and starts the walk: %d %v", from, err)
	}
	now = verified.Add(61 * day)
	n = lightTestNode(t, a)
	if _, err := n.light.walkStart(); !errors.Is(err, ErrLightStale) {
		t.Fatalf("a stale checkpoint must be refused too: %v", err)
	}
}

func pt(t time.Time) ports.Time { return ports.Time(t.UnixNano()) }

// On a network whose verified genesis names its token issuers, the client refuses to resolve any
// other identity's key before it asks a peer: a stranger cannot be shown to it as an issuer.
func TestLightResolveRefusesIdentitiesOutsideTheGenesisIssuers(t *testing.T) {
	named, stranger := ports.NodeID{0x11}, ports.NodeID{0x22}
	n := lightTestNode(t, LightAnchor{Params: chain.ConsensusParams{
		Anchors: []ports.NodeID{{0xaa}}, TokenIssuers: []ports.NodeID{named},
	}})
	var got error
	called := false
	n.lightResolve(stranger, []uint64{0}, func(err error) { got, called = err, true })
	if !called || !errors.Is(got, ErrLightNotIssuer) {
		t.Fatalf("a stranger's key must be refused against the genesis issuer list; called=%v err=%v", called, got)
	}
}

// Light state that verified a set but holds no frozen keys fails closed until it re-proves its
// record: an undecodable or foreign re-fetched record leaves it without keys. The proof itself is
// driven in core/chain (TestLightStateWithoutKeysReprovesItsRecord).
func TestLightStateWithoutKeysStaysClosedOnABadRefetch(t *testing.T) {
	params := chain.ConsensusParams{Anchors: []ports.NodeID{{0xaa}}, EpochBlocks: 4, MinBond: 1}
	n := lightTestNode(t, LightAnchor{Params: params, Seen: LightSeen{SetHeight: 8, Set: map[ports.NodeID]int64{{0x01}: 1}, SetBlock: ports.Hash{0x08}}})
	if err := n.lightRestoreKeysFrom([]byte{0xff, 0x00}); !errors.Is(err, chain.ErrLightRecheck) {
		t.Fatalf("an undecodable record must be refused: %v", err)
	}
	if err := n.lightRestoreKeysFrom(epochRecordAt(t, 8)); err == nil {
		t.Fatal("a record for a block this client did not verify must be refused")
	}
	if n.light.seen.Keys != nil {
		t.Fatal("a refused re-fetch must leave the state without keys, so it stays closed")
	}
}
