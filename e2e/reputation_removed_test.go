package e2e

import (
	"errors"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

var reReputationRemoved = regexp.MustCompile(`reputation mode \(-objective=false with -min-rep > 0\) is removed`)

// reputationRefused starts a daemon that must refuse reputation mode and exit non-zero before it
// becomes a peer.
func reputationRefused(t *testing.T, name string, args ...string) {
	t.Helper()
	d := startDaemon(t, name, args...)
	if _, err := d.waitForErr(t, reReputationRemoved, 20*time.Second); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, d.out.dump())
	}
	var ee *exec.ExitError
	if err := d.wait(); !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("%s: the daemon must exit non-zero, got %v\n%s", name, err, d.out.dump())
	}
	if m := d.out.find(rePeer); m != nil {
		t.Fatalf("%s: the daemon became a peer before refusing: %q", name, m[0])
	}
}

// TestReputationModeIsRefusedAtMintJoinAndRestart: -objective=false with -min-rep > 0 is refused
// when a validator mints a network, when one joins a running network (-join adopts the genesis,
// which never encoded the mode), and when one restarts on a store that already holds a chain.
// Controls: the trusted founder (-min-rep 0) mints and runs, and so does an objective founder.
func TestReputationModeIsRefusedAtMintJoinAndRestart(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	legacy := []string{"-validator", "-objective=false", "-min-rep", "100", "-capacity", "1G", "-mdns=false"}

	// MINT.
	reputationRefused(t, "rep-mint", append([]string{"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-id-seed", "4901"}, legacy...)...)

	// CONTROL: a trusted founder mints and runs; its store is the one the restart reuses.
	store := t.TempDir()
	trusted := startDaemon(t, "rep-trusted", "-listen", "127.0.0.1:0", "-store", store, "-validator",
		"-quorum", "0", "-min-rep", "0", "-capacity", "1G", "-mdns=false", "-id-seed", "4902")
	peer := trusted.waitFor(t, rePeer, 20*time.Second)
	trusted.waitFor(t, regexp.MustCompile(`consensus: trusted self-commit`), 20*time.Second)

	// JOIN, from the running trusted network.
	reputationRefused(t, "rep-join", append([]string{"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-id-seed", "4903",
		"-join", "-bootstrap", peer[1] + "@" + peer[2]}, legacy...)...)

	// RESTART on the trusted founder's store, now asking for reputation mode.
	trusted.cmd.Process.Kill()
	_ = trusted.wait()
	reputationRefused(t, "rep-restart", append([]string{"-listen", "127.0.0.1:0", "-store", store, "-id-seed", "4902"}, legacy...)...)

	// CONTROL: an objective founder (two launch anchors, itself and a second) mints and runs.
	obj := startDaemon(t, "rep-objective", "-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator",
		"-anchors", identity.FromSeed(4904).NodeID().String()+","+identity.FromSeed(4905).NodeID().String(), "-mature-validators", "3", "-bond", "8M", "-min-bond-floor", "0",
		"-capacity", "1G", "-mdns=false", "-id-seed", "4904")
	obj.waitFor(t, regexp.MustCompile(`consensus: OBJECTIVE fork-choice`), 30*time.Second)
}
