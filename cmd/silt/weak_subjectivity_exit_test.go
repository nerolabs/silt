package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/chainstore"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestAWeakSubjectivityGapExitsWithTheRemedy: the daemon's answer to a proven gap is fatal and clear:
// it prints the weak-subjectivity remedy on stderr and exits non-zero, for both situations (nothing
// past genesis, history offline longer than the period). Run in a child process so the exit is real.
func TestAWeakSubjectivityGapExitsWithTheRemedy(t *testing.T) {
	if which := os.Getenv("SILT_WS_EXIT_CHILD"); which != "" {
		weakSubjectivityExit(fmt.Errorf("%w (%s)", chain.ErrWeakSubjectivityGap, which))
		return // unreachable if the handler exits
	}
	for _, which := range []string{"this node holds nothing past its genesis", "offline longer than the period"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAWeakSubjectivityGapExitsWithTheRemedy$")
		cmd.Env = append(os.Environ(), "SILT_WS_EXIT_CHILD="+which)
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() == 0 {
			t.Fatalf("%s: the daemon must exit non-zero on a weak-subjectivity gap, got %v\n%s", which, err, out)
		}
		for _, want := range []string{"refusing to sync", "weak subjectivity", "-ws-checkpoint", "any node that keeps the chain prints one", which} {
			if !strings.Contains(string(out), want) {
				t.Fatalf("%s: the exit must print the remedy (missing %q):\n%s", which, want, out)
			}
		}
	}
}

// TestTheDaemonInstallsTheWeakSubjectivityExit is a SOURCE GATE: it checks only that daemon.go
// contains the string that installs weakSubjectivityExit as the node's handler.
// RUNTIME GATE: TestAWeakSubjectivityGapExitsWithTheRemedy runs the handler in a child process, and
// core/node TestANodeTooFarBehindStopsWithTheRemedy observes the node calling its handler once.
// UNGATED: no test runs a whole daemon past the period, so the wiring between the two is seen only
// as text here.
func TestTheDaemonInstallsTheWeakSubjectivityExit(t *testing.T) {
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "nd.SetOnWeakSubjectivity(weakSubjectivityExit)") {
		t.Fatal("SOURCE GATE: daemon.go does not contain the string nd.SetOnWeakSubjectivity(weakSubjectivityExit)")
	}
}

// TestChainStatusPrintsACheckpoint: the join docs' "any node that keeps the chain prints one" is `silt chain-status`'s
// checkpoint line, HEIGHT:HASH of the head, in the form -ws-checkpoint parses.
func TestChainStatusPrintsACheckpoint(t *testing.T) {
	dir := t.TempDir()
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g"))}}}
	b1 := chain.Block{Version: 1, Height: 1, Prev: g.Hash()}
	if err := chainstore.Save(filepath.Join(dir, "chain.cbor"), []chain.Block{g, b1}); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := cmdChainStatus([]string{"-store", dir}); err != nil {
			t.Fatal(err)
		}
	})
	want := fmt.Sprintf("checkpoint:   1:%s", b1.Hash())
	if !strings.Contains(out, want) {
		t.Fatalf("chain-status must print the head as a checkpoint (%q):\n%s", want, out)
	}
	if h, hash, err := parseCheckpoint(fmt.Sprintf("1:%s", b1.Hash())); err != nil || h != 1 || hash != b1.Hash() {
		t.Fatalf("control: the printed line must parse as -ws-checkpoint: %d %v %v", h, hash, err)
	}
}

// TestOneWeakSubjectivityPeriod: the light client's launch-trust window and set-staleness both use
// the chain's one period, so the full node and the light client refuse at the same age.
func TestOneWeakSubjectivityPeriod(t *testing.T) {
	period := time.Duration(chain.WeakSubjectivityPeriodSeconds) * time.Second
	for name, d := range map[string]time.Duration{"30 days": 30 * 24 * time.Hour, "launch trust": launchTrustWindow, "set staleness": lightSetStaleAfter} {
		if d != period {
			t.Fatalf("one period: %s is %v, the chain's period %v", name, d, period)
		}
	}
	if chain.PrepareQCShedDepth <= chain.WeakSubjectivityBlocks {
		t.Fatal("the archive's whole window must exceed the period, so every block above an acceptable checkpoint is whole")
	}
}
