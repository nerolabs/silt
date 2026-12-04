package node

import (
	"errors"
	"testing"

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
// launch-mode head at or above that height: the bound is the client's own, not the head's.
func TestLightClientNeverReturnsToLaunchTrustAfterSeeingTheHandOff(t *testing.T) {
	var saved LightSeen
	n := lightTestNode(t, LightAnchor{Seen: LightSeen{HandedOffBy: 500}, Persist: func(s LightSeen) error { saved = s; return nil }})
	if err := n.light.admitHeight(499); err != nil {
		t.Fatalf("a head below the hand-off this client saw is still admissible: %v", err)
	}
	for _, h := range []uint64{500, 501, 10_000} {
		if err := n.light.admitHeight(h); !errors.Is(err, ErrLightHandedOff) {
			t.Fatalf("height %d: a launch-mode head at or above the seen hand-off must be refused: %v", h, err)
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
