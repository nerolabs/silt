package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// After the hand-off the frozen-weight rule is the bar, and the operator's -quorum no longer floors
// the proposer's gather (chain.GatherFloor). These drive the real daemon through the two shapes
// where the floor used to stop the chain for good: a frozen set too small for -quorum at the
// hand-off, and a set that shrinks below it later.

// handOffNet is a small objective network: anchorsN launch anchors and joiners, all validators,
// with the hand-off allowed as soon as one non-anchor bonds. Members listed in neverQualify hold a
// 1M bond under the 4M -min-bond, so they attest before the hand-off (as anchors) and are never in
// a frozen epoch set.
type handOffNet struct {
	t       *testing.T
	ids     []string
	port    []string
	stores  []string
	ds      []*eraDaemon
	argsFor func(i int) []string
	stop    func()
}

var reHandOffSet = regexp.MustCompile(`chain: saved \d+ block\(s\) \[\w+\] head=(\d+):\S+ \(everMature=true matureEpoch=true .*epochSet=(\d+)`)

func startHandOffNet(t *testing.T, seedBase int64, n, anchorsN, quorum, bondTTL int, neverQualify map[int]bool) *handOffNet {
	t.Helper()
	const epoch = 4
	h := &handOffNet{t: t, ids: make([]string, n), port: make([]string, n), stores: make([]string, n), ds: make([]*eraDaemon, n)}
	for i := 0; i < n; i++ {
		h.ids[i] = identity.FromSeed(seedBase + int64(i)).NodeID().String()
		h.port[i] = reservePort(t)
		h.stores[i] = t.TempDir()
	}
	regPort := reservePort(t)
	h.argsFor = func(i int) []string {
		var att, persistent []string
		for j := 0; j < n; j++ {
			if j != i {
				att = append(att, h.ids[j])
				persistent = append(persistent, h.ids[j]+"@"+h.port[j])
			}
		}
		bond := "8M"
		var extra []string
		if neverQualify[i] {
			bond = "1M"
			// lifts the start-up -min-bond refusal; aimed at a peer no node runs, so it sends nothing
			extra = []string{"-lowbond-propose", identity.FromSeed(99999).NodeID().String()}
		}
		args := []string{
			"-id-seed", strconv.FormatInt(seedBase+int64(i), 10),
			"-listen", h.port[i], "-advertise", h.port[i], "-store", h.stores[i],
			"-validator", "-objective",
			"-min-bond", "4M", "-min-bond-floor", "0", "-bond", bond,
			"-mature-validators", "1", "-operator-margin", "1",
			"-mature-bonded", "0", "-mature-window", "0", "-epoch-blocks", strconv.Itoa(epoch),
			"-bond-ttl", strconv.Itoa(bondTTL), "-require-tokens", "0",
			"-anchors", strings.Join(h.ids[:anchorsN], ","), "-attesters", strings.Join(att, ","),
			"-persistent-peers", strings.Join(persistent, ","),
			"-quorum", strconv.Itoa(quorum), "-bond-audit", "2s", "-capacity", "1G", "-mdns=false",
		}
		if os.Getenv("SILT_E2E_KEEP_LOGS") != "" {
			args = append(args, "-log", "debug")
		}
		args = append(args, extra...)
		if i == 0 {
			args = append(args, "-serve-registry", regPort)
		} else {
			args = append(args, "-bootstrap", h.ids[0]+"@"+h.port[0])
		}
		return args
	}
	for i := 0; i < n; i++ {
		h.ds[i] = startEraDaemon(t, siltBin, fmt.Sprintf("val%d", i), h.argsFor(i)...)
	}
	regRef := h.ds[0].waitFor(t, reRegistry, 60*time.Second)[1]
	var all []string
	for i := 0; i < n; i++ {
		all = append(all, h.ids[i]+"@"+h.port[i])
	}
	peers := strings.Join(all, ",")
	// An idle chain commits no blocks; keep work flowing so the head is a liveness signal.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for k := 0; ; k++ {
			select {
			case <-stop:
				return
			default:
			}
			src := filepath.Join(os.TempDir(), fmt.Sprintf("hqf-traffic-%d-%d.bin", os.Getpid(), k))
			os.WriteFile(src, []byte(fmt.Sprintf("hqf %d %d", k, time.Now().UnixNano())), 0o600)
			runBin(siltBin, "swarm", "add", src, "-peers", peers, "-registry", regRef, "-chunk-size", "65536")
			os.Remove(src)
			time.Sleep(2 * time.Second)
		}
	}()
	var once sync.Once
	h.stop = func() { once.Do(func() { close(stop); wg.Wait() }) }
	t.Cleanup(h.stop)
	return h
}

// handOff waits for the hand-off on val0 and returns the head and the frozen set's size.
func (h *handOffNet) handOff() (uint64, int) {
	m := h.ds[0].waitFor(h.t, reHandOffSet, 6*time.Minute)
	head, _ := strconv.ParseUint(m[1], 10, 64)
	set, _ := strconv.Atoi(m[2])
	return head, set
}

// mark is the number of lines node i has printed so far; waitAfter matches only lines after it.
func (h *handOffNet) mark(i int) int {
	h.ds[i].out.mu.Lock()
	defer h.ds[i].out.mu.Unlock()
	return len(h.ds[i].out.lines)
}

// waitAfter waits for a line from node i, printed after mark, that matches re.
func (h *handOffNet) waitAfter(i, mark int, re *regexp.Regexp, within time.Duration, what string) string {
	h.t.Helper()
	deadline := time.Now().Add(within)
	for {
		h.ds[i].out.mu.Lock()
		lines := h.ds[i].out.lines
		for k := mark; k < len(lines); k++ {
			if re.MatchString(lines[k]) {
				ln := lines[k]
				h.ds[i].out.mu.Unlock()
				return ln
			}
		}
		h.ds[i].out.mu.Unlock()
		if time.Now().After(deadline) {
			h.t.Fatalf("%s: no line matching %s from val%d within %s", what, re, i, within)
		}
		time.Sleep(time.Second)
	}
}

// advances waits until node i's committed head passes from+by, or fails naming what stalled.
func (h *handOffNet) advances(i int, from, by uint64, within time.Duration, what string) {
	h.t.Helper()
	deadline := time.Now().Add(within)
	for h.ds[i].headSeen() < from+by {
		if time.Now().After(deadline) {
			if out := os.Getenv("SILT_E2E_KEEP_LOGS"); out != "" {
				for j := range h.ds {
					b, _ := os.ReadFile(filepath.Join(h.stores[j], "debug.log"))
					os.WriteFile(filepath.Join(out, fmt.Sprintf("val%d-debug.log", j)), b, 0o644)
					os.WriteFile(filepath.Join(out, fmt.Sprintf("val%d-stdout.log", j)), []byte(h.ds[j].out.dump()), 0o644)
				}
			}
			h.t.Fatalf("%s: val%d's head stayed at %d (needed %d) for %s", what, i, h.ds[i].headSeen(), from+by, within)
		}
		time.Sleep(time.Second)
	}
}

// (a) A frozen set too small for -quorum at the hand-off. Five anchors, of which three ever bond,
// and one joiner: rule (i) is met and the set freezes at four, so a proposer has three possible
// attesters against -quorum 4. Before GatherFloor every proposer logged "NO PREPARE QUORUM
// gathered=3 needed=4" in every round and the chain never moved past the hand-off. Control:
// -quorum 3, which the set can supply, commits before and after.
func TestAHandOffSetBelowTheQuorumFloorKeepsCommitting(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	for _, c := range []struct {
		name   string
		quorum int
	}{{"quorum-4", 4}, {"control-quorum-3", 3}} {
		t.Run(c.name, func(t *testing.T) {
			h := startHandOffNet(t, 7311, 6, 5, c.quorum, 16, map[int]bool{3: true, 4: true})
			head, set := h.handOff()
			t.Logf("handed off at head %d with a frozen set of %d; -quorum %d", head, set, c.quorum)
			if set != 4 {
				t.Fatalf("premise: the frozen set must be the three bonded anchors and the joiner (4), got %d", set)
			}
			h.advances(0, head, 8, 3*time.Minute, "after the hand-off")
		})
	}
}

// (b) A set that shrinks after the hand-off. Four anchors and one joiner, -quorum 3, a short bond
// TTL; the set freezes at five. The members that stop are anchors: the counted weight caps the
// anchors together below half the strangers' weight (countedWeights), so the joiner alone carries
// two-thirds and the weight rule holds with any anchors gone. One anchor stops: a proposer still
// has three other live members, its bond lapses, and a later boundary re-freezes the set at four.
// A second anchor stops: the weight rule still holds, but under the old floor a proposer needed
// three other members and only two answered, so the chain stopped for good, and the lapse that
// would shrink the set could never commit. Now it keeps committing, and the set re-freezes at
// three. Control (the first loss): the chain keeps committing with one member gone, before and
// after.
func TestASetThatShrinksBelowTheQuorumFloorKeepsCommitting(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	const ttl = 8
	h := startHandOffNet(t, 7411, 5, 4, 3, ttl, nil)
	head, set := h.handOff()
	t.Logf("handed off at head %d with a frozen set of %d", head, set)
	// The hand-off can freeze the first bonds to land; a later boundary re-freezes once all five
	// are in. The claim starts from a set of five.
	if set != 5 {
		ln := h.waitAfter(0, 0, regexp.MustCompile(`matureEpoch=true .*epochSet=5 `), 4*time.Minute, "waiting for a set of five")
		t.Logf("the set re-froze at five: %s", ln)
	}
	h.advances(0, h.ds[0].headSeen(), 2, 3*time.Minute, "after the hand-off")

	// CONTROL: one anchor down. The weight rule holds, and -quorum 3 still fits (three others live).
	// A round whose designee is the stopped anchor waits out its timeout, so the chain is slower
	// here; the claim is that it keeps committing until the stopped anchor's bond lapses and a
	// boundary re-freezes the set without it.
	m := h.mark(0)
	h.ds[3].stop()
	shrunk := h.waitAfter(0, m, regexp.MustCompile(`matureEpoch=true .*epochSet=4 `), 12*time.Minute, "with one anchor down")
	t.Logf("first anchor's bond lapsed; the set re-froze at 4 (head %d): %s", h.ds[0].headSeen(), shrunk)

	// THE CLAIM: a second anchor down. The weight rule holds; -quorum 3 is more than the two other
	// live members can supply. Under the old floor the chain stopped here for good, so the set never
	// re-froze at three.
	m = h.mark(0)
	h.ds[2].stop()
	at := h.ds[0].headSeen()
	h.advances(0, at, 2, 6*time.Minute, "with a second anchor down (set of 4, two other members live, -quorum 3)")
	shrunk = h.waitAfter(0, m, regexp.MustCompile(`matureEpoch=true .*epochSet=3 `), 12*time.Minute, "with a second anchor down")
	t.Logf("second anchor's bond lapsed; the set re-froze at 3 (head %d): %s", h.ds[0].headSeen(), shrunk)
	h.advances(0, h.ds[0].headSeen(), 2, 6*time.Minute, "on the set of three")
}

// (d) CONTROL: a restart in a small set still resumes. Two anchors and one joiner freeze a set of
// three where every member is needed (f = 0); one member restarts on the rehearsal binary and the
// chain commits again once it is back. Green before and after the floor change.
func TestASmallSetResumesAfterAMemberRestarts(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	v6 := buildRehearsalBinary(t)
	h := startHandOffNet(t, 7511, 3, 2, 1, 16, nil)
	head, set := h.handOff()
	t.Logf("handed off at head %d with a frozen set of %d", head, set)
	if set != 3 {
		t.Fatalf("premise: a set of three, got %d", set)
	}
	before := h.ds[0].headSeen()
	h.ds[2].stop()
	time.Sleep(5 * time.Second)
	h.ds[2] = startEraDaemon(t, v6, "val2-again", h.argsFor(2)...)
	h.ds[2].waitFor(t, regexp.MustCompile(`chain: restored \d+ block`), 30*time.Second)
	h.advances(0, before, 2, 3*time.Minute, "after the member's restart")
	h.advances(2, before, 1, 3*time.Minute, "on the restarted member")
}
