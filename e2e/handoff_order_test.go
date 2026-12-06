package e2e

// THE HAND-OFF WAITS FOR SLOW ANCHORS, AND THE CHAIN COMMITS PAST IT (rule (i),
// deploy/pq/HANDOFF-ORDER.md). The hand-off freezes the bonded set. With stacked initialization
// bonds land in a variable order, so the joiners can be bonded while the anchors are not. Rule (i)
// holds the hand-off until a strict majority of the genesis anchors is bonded, at the latch and at
// the freeze; until then the anchors govern and the chain keeps committing.
//
// The anchors here are honest and slow. An anchor that has not bonded yet runs with no bond at all
// (-bond 0): it seals nothing and offers no initialization step, and attests as a launch anchor
// throughout. The daemon starts an objective validator below -min-bond only under the harness flag
// -lowbond-propose, aimed here at a peer no node runs, so its probe sends nothing anyone receives. A late anchor then restarts on the same store with a real bond, as
// an operator who bonds late would. Three orders:
//   - all three bond late: the hand-off commits once two have bonded;
//   - two bond late and one never: the smallest frozen set rule (i) allows (two anchors, two
//     joiners), which must not stall at the boundary;
//   - one bonds: the hand-off stays held, and the anchors keep the chain live.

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

var reHandOffHeld = regexp.MustCompile(`hand-off held: (\d+) of (\d+) anchors bonded`)

func TestTheHandOffWaitsForSlowAnchorsAndThenCommits(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	for _, tc := range []struct {
		name        string
		lateAnchors int // how many anchors bond late (the last ones); the rest never bond
		handsOff    bool
	}{
		{"all three anchors bond late", 3, true},
		{"two of three bond late, one never (the minimal frozen set)", 2, true},
		{"one of three bonds (the hand-off stays held)", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) { slowAnchors(t, tc.lateAnchors, tc.handsOff) })
	}
}

// regime is the newest committed save line's head and regime.
type regime struct {
	head                    uint64
	everMature, matureEpoch bool
	bonded                  int
}

func regimeOf(d *daemon) regime {
	var r regime
	for _, m := range d.out.findAll(reSavedRegime) {
		r.head, _ = strconv.ParseUint(m[1], 10, 64)
		r.everMature, r.matureEpoch = m[2] == "true", m[3] == "true"
		r.bonded, _ = strconv.Atoi(m[4])
	}
	return r
}

func slowAnchors(t *testing.T, lateAnchors int, handsOff bool) {
	const anchorsN, joinersN, epoch = 3, 2, 4
	N := anchorsN + joinersN
	ids := make([]string, N)
	port := make([]string, N)
	stores := make([]string, N)
	regPort := reservePort(t)
	for i := 0; i < N; i++ {
		ids[i] = identity.FromSeed(int64(4961 + i)).NodeID().String()
		port[i] = reservePort(t)
		stores[i] = t.TempDir()
	}
	anchors := strings.Join(ids[:anchorsN], ",")
	nowhere := identity.FromSeed(4999).NodeID().String() // a peer no node runs
	argsFor := func(i int, bonded bool) []string {
		var att, persistent []string
		for j := 0; j < N; j++ {
			if j != i {
				att = append(att, ids[j])
				persistent = append(persistent, ids[j]+"@"+port[j])
			}
		}
		args := []string{
			"-id-seed", strconv.Itoa(4961 + i),
			"-listen", port[i], "-advertise", port[i], "-store", stores[i],
			"-validator", "-objective", "-min-bond", "2M", "-min-bond-floor", "0",
			// Hand off as soon as the maturity bar allows (the cloud MATURING posture), so rule (i)
			// is the only thing holding it.
			"-mature-validators", "1", "-operator-margin", "1",
			"-mature-bonded", "0", "-mature-window", "0", "-epoch-blocks", strconv.Itoa(epoch),
			"-anchors", anchors, "-attesters", strings.Join(att, ","),
			"-persistent-peers", strings.Join(persistent, ","),
			"-quorum", "2", "-bond-audit", "2s", "-capacity", "1G", "-mdns=false",
		}
		if bonded {
			args = append(args, "-bond", "8M")
		} else {
			args = append(args, "-bond", "0", "-lowbond-propose", nowhere) // not bonded yet (see above)
		}
		if i == 0 {
			args = append(args, "-serve-registry", regPort)
		} else {
			args = append(args, "-bootstrap", ids[0]+"@"+port[0])
		}
		return args
	}
	ds := make([]*daemon, N)
	for i := 0; i < N; i++ {
		ds[i] = startDaemon(t, fmt.Sprintf("v%d", i), argsFor(i, i >= anchorsN)...) // anchors not bonded yet
	}
	watch := ds[anchorsN] // a joiner: it runs throughout, so its log is one unbroken record
	regRef := ds[0].waitFor(t, reRegistry, 30*time.Second)[1]
	var all []string
	for i := 0; i < N; i++ {
		all = append(all, ids[i]+"@"+port[i])
	}
	k := 0
	publish := func() { // an idle chain commits nothing, so keep it busy
		k++
		src := filepath.Join(t.TempDir(), "p.bin")
		if err := os.WriteFile(src, []byte(fmt.Sprintf("hand-off order %d %d", k, time.Now().UnixNano())), 0o600); err != nil {
			t.Fatal(err)
		}
		runClientAllowErr(t, "swarm", "add", src, "-peers", strings.Join(all, ","), "-registry", regRef, "-token-quorum", "2")
	}
	fail := func(format string, args ...any) {
		t.Helper()
		keepDaemonLogs(t, ds)
		t.Fatalf(format, args...)
	}
	// until publishes and polls until ok holds of the watcher's regime, or fails at the limit.
	until := func(what string, limit time.Duration, ok func(regime) bool) regime {
		t.Helper()
		start := time.Now()
		for {
			publish()
			if r := regimeOf(watch); ok(r) {
				t.Logf("%s after %s: head %d, bonded %d, matureEpoch %v", what, time.Since(start).Round(time.Second), r.head, r.bonded, r.matureEpoch)
				return r
			}
			if time.Since(start) > limit {
				r := regimeOf(watch)
				fail("%s: not within %s: head %d, bonded %d, everMature %v, matureEpoch %v", what, limit, r.head, r.bonded, r.everMature, r.matureEpoch)
			}
			time.Sleep(3 * time.Second)
		}
	}

	// 1. The joiners bond; the anchors have not. Two joiners' stacked bonds at a 5 s draw window take
	//    about 2 minutes (Try silt, 6 Dec 2026); 5 for margin.
	r := until("the joiners bonded", 5*time.Minute, func(r regime) bool { return r.bonded >= joinersN })
	// 2. The hand-off is HELD, visibly, and the anchors keep the chain committing: two epoch
	//    boundaries pass with the maturity bar met and no hand-off.
	held := until("two boundaries held", 3*time.Minute, func(x regime) bool { return x.head >= r.head+2*epoch })
	if held.matureEpoch {
		fail("the network handed off with no anchor bonded (rule (i) holds it until 2 of 3)")
	}
	if m := watch.out.find(reHandOffHeld); m == nil || m[1] != "0" || m[2] != "3" {
		fail("no node said why the hand-off is held (want %q): got %v", "hand-off held: 0 of 3 anchors bonded", m)
	}

	// 3. The late anchors bond: each restarts on its store with a real bond, one at a time.
	for i := anchorsN - lateAnchors; i < anchorsN; i++ {
		ds[i].cmd.Process.Kill()
		ds[i].cmd.Wait()
		ds[i] = restartDaemon(t, fmt.Sprintf("v%d-bonded", i), argsFor(i, true)...)
	}
	if lateAnchors == anchorsN {
		regRef = ds[0].waitFor(t, reRegistry, 30*time.Second)[1]
	}
	// Their stacked bonds, like the joiners', take about 2 minutes; 6 for margin with three at once.
	bonded := until("the late anchors bonded", 6*time.Minute, func(x regime) bool { return x.bonded >= joinersN+lateAnchors })

	if !handsOff {
		// 4a. One of three is not a majority: the hand-off stays held, and the chain stays live.
		after := until("two more boundaries held", 3*time.Minute, func(x regime) bool { return x.head >= bonded.head+2*epoch })
		if after.matureEpoch {
			fail("the network handed off with %d of 3 anchors bonded", lateAnchors)
		}
		return
	}
	// 4b. A majority is bonded: the hand-off commits at a boundary, then the chain commits past it.
	ho := until("handed off", 2*time.Minute, func(x regime) bool { return x.matureEpoch })
	until("8 blocks past the hand-off", 3*time.Minute, func(x regime) bool { return x.head >= ho.head+8 })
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
