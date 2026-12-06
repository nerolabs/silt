package e2e

// The hand-off freezes the bonded set, and nothing in its bar (a coefficient and a byte floor over
// NON-ANCHOR bonds) requires the anchors' own bonds. With stacked initialization, bonds land in a
// variable order, so a network can hand off while some or all of its anchors have not bonded:
// the frozen set then omits them. Whatever rule decides that order (deploy/pq/HANDOFF-ORDER.md),
// the chain must not stop at the hand-off. This drives that order deterministically: the
// unbonded anchors run with a bond below the minimum, so they attest as anchors before the
// hand-off and never bond.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

var reDebugLog = regexp.MustCompile(`log: info and above → (\S+)`)

var reSavedRegime = regexp.MustCompile(`chain: saved \d+ block\(s\) \[commit\] head=(\d+):\S+ \(everMature=(\w+) matureEpoch=(\w+) .*bonded=(\d+) `)

func TestAHandOffBeforeTheAnchorsBondStillCommits(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	if os.Getenv("SILT_E2E_HANDOFF_ORDER") == "" {
		// Red by design until the council and Andrew choose the hand-off order rule
		// (deploy/pq/HANDOFF-ORDER.md); its expectations then follow that rule. Its unbonded
		// anchors also still need to model honest-but-slow anchors rather than ones that never
		// bond. Set SILT_E2E_HANDOFF_ORDER=1 to run it.
		t.Skip("pending the hand-off order rule; set SILT_E2E_HANDOFF_ORDER=1 to run")
	}
	for _, tc := range []struct {
		name         string
		bondedAnchor int // how many of the three anchors bond (the first ones)
	}{
		{"no anchor bonded", 0},
		{"one of three anchors bonded", 1},
	} {
		t.Run(tc.name, func(t *testing.T) { handOffBeforeTheAnchorsBond(t, tc.bondedAnchor) })
	}
}

func handOffBeforeTheAnchorsBond(t *testing.T, bondedAnchors int) {
	const anchorsN, joinersN = 3, 2
	N := anchorsN + joinersN
	ids := make([]string, N)
	port := make([]string, N)
	for i := 0; i < N; i++ {
		ids[i] = identity.FromSeed(int64(4961 + i)).NodeID().String()
		port[i] = reservePort(t)
	}
	anchors := strings.Join(ids[:anchorsN], ",")
	nowhere := identity.FromSeed(4999).NodeID().String() // a peer no node runs
	var ds []*daemon
	for i := 0; i < N; i++ {
		var att, persistent []string
		for j := 0; j < N; j++ {
			if j != i {
				att = append(att, ids[j])
				persistent = append(persistent, ids[j]+"@"+port[j])
			}
		}
		bond := []string{"-bond", "8M"}
		if i < anchorsN && i >= bondedAnchors {
			// An anchor that never bonds: a bond below the minimum (a whole MiB, as a strict network
			// requires) can never complete a stacked initialization. The daemon starts one only under
			// the harness flag, aimed at a peer no node runs, so it sends nothing anyone receives.
			bond = []string{"-bond", "1M", "-lowbond-propose", nowhere}
		}
		args := append([]string{
			"-id-seed", strconv.Itoa(4961 + i),
			"-listen", port[i], "-advertise", port[i], "-store", t.TempDir(),
			"-validator", "-objective", "-min-bond", "2M", "-min-bond-floor", "0",
			// Hand off as soon as the two joiners bond (the cloud MATURING posture).
			"-mature-validators", "1", "-operator-margin", "1",
			"-mature-bonded", "0", "-mature-window", "0", "-epoch-blocks", "4",
			"-anchors", anchors, "-attesters", strings.Join(att, ","),
			"-persistent-peers", strings.Join(persistent, ","),
			"-quorum", "2", "-bond-audit", "2s", "-capacity", "1G", "-mdns=false",
		}, bond...)
		if i == 0 {
			args = append(args, "-serve-registry", "127.0.0.1:0")
		} else {
			args = append(args, "-bootstrap", ids[0]+"@"+port[0])
		}
		ds = append(ds, startDaemon(t, fmt.Sprintf("v%d", i), args...))
	}
	a := ds[0]
	regRef := a.waitFor(t, reRegistry, 30*time.Second)[1]
	var all []string
	for i := 0; i < N; i++ {
		all = append(all, ids[i]+"@"+port[i])
	}
	publishOne := func(k int) { // an idle chain commits nothing, so keep it busy
		src := filepath.Join(t.TempDir(), "p.bin")
		if err := os.WriteFile(src, []byte(fmt.Sprintf("hand-off order %d %d", k, time.Now().UnixNano())), 0o600); err != nil {
			t.Fatal(err)
		}
		runClientAllowErr(t, "swarm", "add", src, "-peers", strings.Join(all, ","), "-registry", regRef, "-token-quorum", "2")
	}
	// The joiners' stacked bonds take about 2 min at a 5 s draw window (Try silt, 6 Dec 2026, after
	// the drain fix), and the hand-off follows at the next epoch boundary; then the chain must
	// commit past it. 6 min for margin.
	deadline := time.Now().Add(6 * time.Minute)
	handedOffAt := uint64(0)
	for k := 0; ; k++ {
		publishOne(k)
		head, everMature, matureEpoch, bonded := uint64(0), false, false, 0
		for _, m := range a.out.findAll(reSavedRegime) {
			head, _ = strconv.ParseUint(m[1], 10, 64)
			everMature, matureEpoch = m[2] == "true", m[3] == "true"
			bonded, _ = strconv.Atoi(m[4])
		}
		if matureEpoch && handedOffAt == 0 {
			handedOffAt = head
			t.Logf("handed off at height %d with %d bonded (%d of %d anchors bonded)", head, bonded, bondedAnchors, anchorsN)
		}
		if handedOffAt > 0 && head >= handedOffAt+8 {
			t.Logf("committed to height %d, 8 past the hand-off", head)
			return
		}
		if time.Now().After(deadline) {
			keepDaemonLogs(t, ds) // before the cleanups delete the stores that hold the nodes' own logs
			t.Fatalf("the chain did not commit 8 blocks past the hand-off: head %d, everMature %v, matureEpoch %v, handed off at %d, bonded %d",
				head, everMature, matureEpoch, handedOffAt, bonded)
		}
		time.Sleep(5 * time.Second)
	}
}

// keepDaemonLogs logs each daemon's last lines and, when SILT_E2E_LOG_DIR is set, writes every
// daemon's whole output and its node log there. Call it before failing: the test's cleanups delete
// the stores the node logs live in.
func keepDaemonLogs(t *testing.T, ds []*daemon) {
	dir := os.Getenv("SILT_E2E_LOG_DIR")
	for _, d := range ds {
		lines := d.out.snapshot()
		if dir != "" {
			name := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+"-"+d.name)
			_ = os.WriteFile(name+".log", []byte(strings.Join(lines, "\n")), 0o644)
			// The node's own log (its steps, refusals and proposals) goes to a file in its store,
			// which the test's cleanup deletes: keep a copy.
			if m := d.out.find(reDebugLog); m != nil {
				if raw, err := os.ReadFile(m[1]); err == nil {
					_ = os.WriteFile(name+".debug.log", raw, 0o644)
				}
			}
		}
		from := max(0, len(lines)-40)
		t.Logf("--- %s, last %d lines ---\n%s", d.name, len(lines)-from, strings.Join(lines[from:], "\n"))
	}
}
