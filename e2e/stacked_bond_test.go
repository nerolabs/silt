package e2e

import (
	"regexp"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// TestStackedBondsInitializeOverTCP: two objective anchors on a network whose genesis activates
// stacked bonds from height 1. Each seals a stacked plot on disk (memory-mapped layers), walks
// the chain's layer-by-layer initialization through its own proposals, and has its final root
// bound on chain: real daemons, real TCP, the real core/bond verifiers.
func TestStackedBondsInitializeOverTCP(t *testing.T) { runStackedInit(t, "0") }

// TestStackedBondsInitializeOverTCPWithBackgroundVDF runs the same with an init challenge delay
// above the inline limit (core/node stackVDFInlineMax), so every layer proof waits on the
// background VDF worker and its wake-up of the event loop, as a real network's (30M) does.
func TestStackedBondsInitializeOverTCPWithBackgroundVDF(t *testing.T) { runStackedInit(t, "200000") }

func runStackedInit(t *testing.T, initDelay string) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA := identity.FromSeed(8301).NodeID().String()
	idB := identity.FromSeed(8302).NodeID().String()
	stacked := func(store, seed string, extra ...string) []string {
		return append([]string{
			"-listen", "127.0.0.1:0", "-store", store, "-validator",
			"-min-bond", "256K", "-min-bond-floor", "0", "-mature-validators", "2",
			"-anchors", idA + "," + idB, "-quorum", "1",
			"-stacked-activation-height", "1", "-stack-init-vdf-delay", initDelay,
			"-bond", "512K", "-bond-audit", "1s",
			"-capacity", "1G", "-mdns=false", "-id-seed", seed,
		}, extra...)
	}
	a := startDaemon(t, "A(anchor)", stacked(t.TempDir(), "8301", "-attesters", idB)...)
	pa := a.waitFor(t, rePeer, 120*time.Second)
	boot := pa[1] + "@" + pa[2]
	b := startDaemon(t, "B(anchor)", stacked(t.TempDir(), "8302", "-bootstrap", boot)...)
	b.waitFor(t, reBootstrap, 120*time.Second)

	// Both validators' v6 registrations committed: the chain reports two bonded validators. A v6
	// registration is valid only for a root the initialization bound, so this is the end state.
	bonded := regexp.MustCompile(`chain: saved .* bonded=2 `)
	a.waitFor(t, bonded, 180*time.Second)
	b.waitFor(t, bonded, 180*time.Second)
}

// TestANonProposingValidatorInitializesItsStackedBond: on a stacked network, a validator that joins
// later is not an anchor and does not propose, so its initialization steps cannot ride its own
// proposals. It submits them; the anchors carry them; it ends bonded. It joins with -join, as the
// instructions in docs/NETWORKS.md say a validator does.
func TestANonProposingValidatorInitializesItsStackedBond(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA := identity.FromSeed(8311).NodeID().String()
	idB := identity.FromSeed(8312).NodeID().String()
	anchor := func(store, seed string, extra ...string) []string {
		return append([]string{
			"-listen", "127.0.0.1:0", "-store", store, "-validator",
			"-min-bond", "256K", "-min-bond-floor", "0", "-mature-validators", "2",
			"-anchors", idA + "," + idB, "-quorum", "1",
			"-stacked-activation-height", "1", "-stack-init-vdf-delay", "0",
			"-bond", "512K", "-bond-audit", "1s",
			"-capacity", "1G", "-mdns=false", "-id-seed", seed,
		}, extra...)
	}
	a := startDaemon(t, "A(anchor)", anchor(t.TempDir(), "8311", "-attesters", idB)...)
	pa := a.waitFor(t, rePeer, 120*time.Second)
	boot := pa[1] + "@" + pa[2]
	b := startDaemon(t, "B(anchor)", anchor(t.TempDir(), "8312", "-bootstrap", boot)...)
	b.waitFor(t, reBootstrap, 120*time.Second)
	a.waitFor(t, regexp.MustCompile(`chain: saved .* bonded=2 `), 180*time.Second)

	c := startDaemon(t, "C(joiner)",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator",
		"-join", "-bootstrap", boot, "-bond", "512K", "-bond-audit", "1s",
		"-stacked-activation-height", "1", "-stack-init-vdf-delay", "0", // startDaemon prepends the opt-out; -join accepts these, which agree
		"-capacity", "1G", "-mdns=false", "-id-seed", "8313")
	c.waitFor(t, reBootstrap, 120*time.Second)
	a.waitFor(t, regexp.MustCompile(`chain: saved .* bonded=3 `), 240*time.Second)
}
