package e2e

import (
	"errors"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	rePeerGenesisRefusal = regexp.MustCompile(`genesis: REFUSING TO START — .*`)
	reNetworkGenesis     = regexp.MustCompile(`network: .*\(genesis ([0-9a-f]{64})\)`)
)

// TestAFollowerOnAnotherGenesisRefusesToStart: a chain-holder started with -bootstrap peers but no
// -join, whose own flags mint a genesis different from the peers', refuses to start, naming both
// networks; it never runs alone on a network of one. The controls are elsewhere and run on every
// suite: the founder with no peers mints and runs (every e2e network's first node), and a follower
// with -join follows (TestAFollowerNodesUIPublishCarriesAToken).
func TestAFollowerOnAnotherGenesisRefusesToStart(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "pg-A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-mdns=false",
		"-validator", "-quorum", "0", "-min-rep", "0", "-capacity", "1G", "-id-seed", "1401")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	f := startDaemon(t, "pg-follower",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-mdns=false",
		// A trusted follower (-min-rep 0), its flags differing from the founder's by a network name,
		// so its own genesis is a different network.
		"-economy", "-min-rep", "0", "-quorum", "0", "-network-name", "another-net", "-bootstrap", peer[1]+"@"+peer[2],
		"-sole-proposer", peer[1], // names the founder, as a trusted follower must
		"-capacity", "1G", "-id-seed", "1402")
	founder := a.waitFor(t, reNetworkGenesis, 20*time.Second)[1]
	line := f.waitFor(t, rePeerGenesisRefusal, 30*time.Second)
	if strings.Count(line[0], "(genesis ") < 2 || !strings.Contains(line[0], founder) {
		t.Fatalf("the refusal must name both networks, the peers' (%s) among them: %q", founder, line[0])
	}
	err := f.wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("the follower must exit non-zero, got %v\n%s", err, f.out.dump())
	}
}
