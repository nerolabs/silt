package e2e

// The init-challenge beacon (core/chain beacon.go) rests on BFT finality: under the Byzantine
// quorum every committed block is final, so no beacon draw is ever reorged. An objective network
// with stacked bonds that opts out of the Byzantine quorum is therefore refused at start-up (and
// again by the chain at its genesis, core/chain TestAnObjectiveStackedChainWithoutFinalityRefusesItsGenesis).
// A trusted swarm (-min-rep 0) runs the legacy path, which has no objective chain and no beacon, and
// starts as before.

import (
	"errors"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

func beaconFinalityArgs(store, seed string, extra ...string) []string {
	idA := identity.FromSeed(8401).NodeID().String()
	idB := identity.FromSeed(8402).NodeID().String()
	args := []string{
		"-listen", "127.0.0.1:0", "-store", store, "-validator",
		"-min-bond", "256K", "-min-bond-floor", "0", "-mature-validators", "2",
		"-anchors", idA + "," + idB, "-quorum", "1",
		"-bond", "1M", "-capacity", "1G", "-mdns=false", "-id-seed", seed,
	}
	return append(args, extra...)
}

func TestAnObjectiveStackedNetworkWithoutFinalityRefusesToStart(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "nofinality", beaconFinalityArgs(t.TempDir(), "8401", "-byzantine-quorum=false")...)
	line := a.waitFor(t, regexp.MustCompile(`byzantine-quorum=false with stacked bonds.*`), 60*time.Second)
	if !strings.Contains(line[0], "init-challenge beacon") {
		t.Fatalf("the refusal must say why: %q", line[0])
	}
	err := a.wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("the daemon must EXIT on an objective stacked network without finality; got err=%v\n--- output ---\n%s", err, a.out.dump())
	}
}

// TestAnObjectiveStackedNetworkWithFinalityStarts is the positive control: the same daemon with the
// Byzantine quorum (the shipped default) starts. TestStackedBondsInitializeOverTCP shows such a
// network bonding.
func TestAnObjectiveStackedNetworkWithFinalityStarts(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "finality", beaconFinalityArgs(t.TempDir(), "8401")...)
	a.waitFor(t, rePeer, 60*time.Second)
	if m := a.out.find(regexp.MustCompile(`byzantine-quorum=false with stacked bonds`)); m != nil {
		t.Fatalf("the default configuration was refused: %q", m[0])
	}
}

// TestATrustedSwarmWithoutFinalityStarts: -min-rep 0 is a trusted swarm on the legacy path (no
// objective chain, so no beacon); opting out of the Byzantine quorum there is allowed, and the
// daemon starts and commits. A trusted validator runs alone, so it takes -quorum 0.
func TestATrustedSwarmWithoutFinalityStarts(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "trusted", beaconFinalityArgs(t.TempDir(), "8401", "-min-rep", "0", "-quorum", "0", "-byzantine-quorum=false")...)
	a.waitFor(t, rePeer, 60*time.Second)
	if m := a.out.find(regexp.MustCompile(`byzantine-quorum=false with stacked bonds`)); m != nil {
		t.Fatalf("a trusted swarm was refused: %q", m[0])
	}
}
