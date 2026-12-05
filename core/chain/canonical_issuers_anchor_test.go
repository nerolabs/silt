package chain

import (
	"slices"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// anchorIssuerChain is an objective chain founded by three launch anchors, none bonded yet: a
// new network while its anchors' stacked bonds initialize.
func anchorIssuerChain(t *testing.T) (*Chain, []ports.NodeID) {
	t.Helper()
	anchors := map[ports.NodeID]bool{}
	for _, s := range []string{"a", "b", "c"} {
		anchors[ports.HashBytes([]byte("anchor-"+s))] = true
	}
	c := New(Config{Quorum: 2, MinBond: 1 << 20, ByzantineQuorum: true, StackedActivationHeight: 1,
		Anchors: anchors, AnchorQuorum: 2, MatureValidators: 99}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	return c, SortedAnchors(anchors)
}

// TestCanonicalIssuersListTheLaunchAnchorsBeforeTheHandOff: before the hand-off a launch anchor
// signs tokens on its anchor standing, so the canonical issuer set a publisher is served lists
// the anchors, in ID order, after any bonded validator. Without it a new network's set is empty
// until its anchors' stacked bonds complete, and a publisher naming one peer cannot publish.
// CONTROLS: a slashed anchor is not listed; across the hand-off an unbonded anchor drops out, and
// a token it signs is refused, exactly as for any signer that no longer qualifies.
func TestCanonicalIssuersListTheLaunchAnchorsBeforeTheHandOff(t *testing.T) {
	c, anchors := anchorIssuerChain(t)
	if got := c.CanonicalIssuers(0); !slices.Equal(got, anchors) {
		t.Fatalf("an unbonded new network's canonical issuers are %v, want its anchors %v", got, anchors)
	}
	stranger := ports.HashBytes([]byte("bonded stranger"))
	c.bonded[stranger] = 2 << 20
	if got := c.CanonicalIssuers(0); len(got) != 4 || got[0] != stranger || !slices.Equal(got[1:], anchors) {
		t.Fatalf("with a bonded validator the set is %v, want it first and then the anchors", got)
	}
	if got := c.CanonicalIssuers(2); len(got) != 2 || got[0] != stranger || got[1] != anchors[0] {
		t.Fatalf("the cap cut the set to %v, want the bonded validator and the first anchor", got)
	}
	c.slashed[anchors[1]] = true
	if got := c.CanonicalIssuers(0); slices.Contains(got, anchors[1]) {
		t.Fatal("CONTROL FAILED: a slashed anchor is still listed")
	}
	delete(c.slashed, anchors[1])

	signs := func(id ports.NodeID) bool {
		return c.cfg.tokenSigners(func(v ports.NodeID) bool { return c.attesterQualified(v) })(id)
	}
	if !signs(anchors[0]) {
		t.Fatal("an unbonded launch anchor's token signature is refused before the hand-off")
	}
	// Across the hand-off (the one-way latch; epochs are off here).
	c.everMature = true
	got := c.CanonicalIssuers(0)
	if len(got) != 1 || got[0] != stranger {
		t.Fatalf("after the hand-off the set is %v, want only the bonded validator", got)
	}
	if signs(anchors[0]) {
		t.Fatal("after the hand-off an unbonded anchor's token signature still counts")
	}
	c.bonded[anchors[2]] = 1 << 20
	if got := c.CanonicalIssuers(0); !slices.Contains(got, anchors[2]) {
		t.Fatal("CONTROL FAILED: after the hand-off a bonded anchor is not listed on its bond")
	}
}

// TestEveryPublisherIsServedTheSameIssuersBeforeTheHandOff (privacy): the canonical set exists so a
// publisher is not fingerprinted by whom it asks. Two replicas of the same chain, the validators
// two publishers with different peer lists would ask, serve the identical set: it is a function of
// committed state alone, with no input from the asker.
func TestEveryPublisherIsServedTheSameIssuersBeforeTheHandOff(t *testing.T) {
	v1, anchors := anchorIssuerChain(t)
	v2, _ := anchorIssuerChain(t)
	a, b := v1.CanonicalIssuers(canonicalIssuerCapForTest), v2.CanonicalIssuers(canonicalIssuerCapForTest)
	if len(a) == 0 || !slices.Equal(a, b) || !slices.Equal(a, anchors) {
		t.Fatalf("two validators served different or empty sets before the hand-off: %v and %v", a, b)
	}
}

const canonicalIssuerCapForTest = 32

// TestAClosedNetworkPublishesFromItsPinnedIssuersWithoutBonds (Aslan's shape: -token-issuers with
// -token-issuer-keys, strict payloads): the canonical set is the genesis issuer list and the signer
// rule is membership in it, so publishing needs no bond and no registration from the first block.
// CONTROL: a non-issuer, bonded or not, is not a signer.
func TestAClosedNetworkPublishesFromItsPinnedIssuersWithoutBonds(t *testing.T) {
	i1, i2 := ports.HashBytes([]byte("issuer-1")), ports.HashBytes([]byte("issuer-2"))
	issuers := []ports.NodeID{i1, i2}
	slices.SortFunc(issuers, func(x, y ports.NodeID) int {
		if bytesLess(x[:], y[:]) {
			return -1
		}
		return 1
	})
	c := New(Config{Quorum: 2, MinBond: 1 << 20, ByzantineQuorum: true, StackedActivationHeight: 1, StrictPayloads: true,
		TokenIssuers: issuers, TokenIssuerKeys: map[ports.NodeID][]byte{i1: {0x30, 0x01}, i2: {0x30, 0x02}}},
		func(ports.NodeID) int64 { return 0 })
	if got := c.CanonicalIssuers(0); !slices.Equal(got, issuers) {
		t.Fatalf("a closed network's canonical issuers are %v, want its genesis issuers %v", got, issuers)
	}
	signs := c.cfg.tokenSigners(func(ports.NodeID) bool { return false }) // nobody bonded or qualified
	if !signs(i1) || !signs(i2) {
		t.Fatal("a pinned issuer is not a token signer before any bond")
	}
	other := ports.HashBytes([]byte("bonded non-issuer"))
	c.bonded[other] = 4 << 20
	if signs(other) {
		t.Fatal("CONTROL FAILED: a non-issuer signs tokens on a closed network")
	}
}
