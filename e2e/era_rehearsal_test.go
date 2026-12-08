package e2e

// THE ERA REHEARSAL: a validator-activated era keeps the catalog.
//
// A launched network can only improve if a later release can change its consensus rules without a
// new genesis. TENETS Part IX says how: a new era, shipped in a release, activated on each network
// when more than two-thirds of its frozen epoch's bonded weight signals readiness, after one
// finalized epoch of notice. This test drives that path on real processes, end to end:
//
//  1. Five validators (three anchors, two joiners) start on the shipped binary and hand off.
//  2. The shipped client publishes a catalog.
//  3. A second binary is built: the shipped source with a rehearsal era (block v6) patched in.
//     Its only rule change is the version: it signals 6 in its bond registrations, counts the
//     era-5 readiness tally the way the era-4 tally is counted, mints v6 once that tally locks in
//     and its notice epoch passes, and refuses a v6 block before then.
//  4. Four of the five validators restart on it. The fifth, an anchor, stays on the shipped
//     binary: after the hand-off the anchors count for under a third of every tally
//     (countedWeights), so the four hold about 89% of the counted weight. A joiner left behind
//     would hold a third of it (each joiner bonds as much as an anchor), and the >2/3 tally could
//     never lock in.
//  5. The tally locks in from the signals the shipped validators accepted, and v6 blocks commit.
//  6. Every file published before the boundary still fetches bit-perfect.
//  7. The validator left behind stalls at the boundary, says why, and does not crash or fork.
//
// WHY AN OVERLAY AND NOT A BUILD TAG. The rehearsal era must not be shippable by accident, and the
// default build's sources carry digest pins. `go build -overlay` swaps patched copies in for this one
// build, so the shipped source is byte-for-byte what main holds. Each patch must match its anchor
// exactly once; when the code it patches moves, the build fails here and names the anchor, rather
// than the rehearsal silently proving something about code that no longer exists.
//
// WHAT THE REHEARSAL ERA DOES NOT DO, so nothing reads more into a pass than it proves:
//   - It does not commit its activation state into the state root. era-4 committed its lock-in
//     scalars as v5-only leaves so a witness-validating floor box can follow the boundary; this era
//     leaves them derived, so a floor box stalls on a v6 block (a stall, never a wrong accept).
//     A real era must commit them.
//   - It changes no committed genesis value. Changing one through an era is not built.
//
// Before the hand-off the launch anchors govern, so the rehearsal era counts them there (enough
// anchors to commit on their own); TestAnEraActivatesBeforeTheHandOffAndKeepsTheCatalog drives that path.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// rehearsalPatch replaces old with new in one shipped source file, for the rehearsal build only.
type rehearsalPatch struct{ file, old, new string }

var rehearsalPatches = []rehearsalPatch{
	// The binary validates and decodes v6.
	{"core/chain/chain.go",
		"func versionSupported(v uint64) bool { return v >= 1 && v <= BlockVersionWitnessable }",
		"func versionSupported(v uint64) bool { return v >= 1 && v <= BlockVersionRehearsal }"},
	{"core/chain/chain.go",
		"func (e *VersionError) Newer() bool { return e.Got > BlockVersionWitnessable }",
		"func (e *VersionError) Newer() bool { return e.Got > BlockVersionRehearsal }"},
	{"core/chain/validate_v5.go",
		"\tif b.Version > BlockVersionWitnessable {\n\t\treturn Reject, ErrAboveCurrentEraVersion",
		"\tif b.Version > BlockVersionRehearsal {\n\t\treturn Reject, ErrAboveCurrentEraVersion"},
	{"core/chain/eradeclared.go",
		"const DeclaredMaxBlockVersion = BlockVersionWitnessable",
		"const DeclaredMaxBlockVersion = BlockVersionRehearsal"},
	{"core/chain/eradeclared.go",
		"\tcase BlockVersionWitnessable: // 5\n\t\treturn 4, true\n",
		"\tcase BlockVersionWitnessable: // 5\n\t\treturn 4, true\n\tcase BlockVersionRehearsal: // 6\n\t\treturn 5, true\n"},
	// Every bond registration this binary signs signals 6: the readiness signal is the binary's.
	{"core/chain/chain.go",
		"\t\tVersion: BlockVersionRegGate,\n",
		"\t\tVersion: BlockVersionRehearsal,\n"},
	// The era-5 activation state, held, cloned and adopted beside era-4's.
	{"core/chain/chain.go",
		"\tera4Height   uint64\n",
		"\tera4Height   uint64\n\tera5LockedIn bool\n\tera5Height   uint64\n"},
	{"core/chain/era3validity.go",
		"\t\tera4Height:   c.era4Height,\n",
		"\t\tera4Height:   c.era4Height,\n\t\tera5LockedIn: c.era5LockedIn,\n\t\tera5Height:   c.era5Height,\n"},
	{"core/chain/chain.go",
		"\tc.era4Height = t.era4Height     // the replayed fork re-ran every rotation (4d)\n",
		"\tc.era4Height = t.era4Height     // the replayed fork re-ran every rotation (4d)\n\tc.era5LockedIn = t.era5LockedIn\n\tc.era5Height = t.era5Height\n"},
	// Before the hand-off the anchors govern, so the era-5 tally counts them: enough anchors
	// signalling 6 to commit a block on their own.
	{"core/chain/chain.go",
		"\tc.freezeEpochKeys()\n\tif !c.everMature {\n\t\treturn\n\t}\n",
		"\tc.freezeEpochKeys()\n\tif !c.everMature {\n\t\tc.tallyEra5Anchors(h)\n\t\treturn\n\t}\n"},
	// After the hand-off the era-5 tally runs at every boundary, after the era-4 tally.
	{"core/chain/chain.go",
		"\t\t\tc.era4Height = h + c.cfg.EpochBlocks\n\t\t}\n\t}\n}\n",
		"\t\t\tc.era4Height = h + c.cfg.EpochBlocks\n\t\t}\n\t}\n\tc.tallyEra5(set, h)\n}\n"},
	// Mint v6 at and above the boundary.
	{"core/chain/chain.go",
		"func (c *Chain) MintVersion(h uint64) uint64 {\n",
		"func (c *Chain) MintVersion(h uint64) uint64 {\n\tif c.era5Active(h) {\n\t\treturn BlockVersionRehearsal\n\t}\n"},
	{"core/chain/chain.go",
		"\tb.Version = BlockVersionWitnessable // select the v5 leaf set for the recompute below\n",
		"\tb.Version = c.MintVersion(b.Height) // v5, or v6 at and above the era-5 boundary\n"},
	// The version rules: v6 required at and above the boundary, refused below it.
	{"core/chain/validate_v5_predicates.go",
		"ErrEra4VersionRequired, b.Height, b.Version)\n\t}\n\treturn Accept, nil\n}\n",
		"ErrEra4VersionRequired, b.Height, b.Version)\n\t}\n\treturn rehearsalEraVersion(v, b)\n}\n"},
	{"core/chain/validate_v5_predicates.go",
		"func v5EraFloorAt(v StateView, h uint64) (uint64, FloorBoxOutcome, error) {\n",
		"func v5EraFloorAt(v StateView, h uint64) (uint64, FloorBoxOutcome, error) {\n\tif f, ok := rehearsalEraFloor(v, h); ok {\n\t\treturn f, Accept, nil\n\t}\n"},
}

// rehearsalEraFile is added to core/chain for the rehearsal build only.
const rehearsalEraFile = `package chain

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/ports"
)

// BlockVersionRehearsal is the rehearsal era's block version.
const BlockVersionRehearsal = 6

var errRehearsalEraVersion = errors.New("chain: era-5 (v6) version rule")

func (c *Chain) era5Active(h uint64) bool { return c.era5LockedIn && h >= c.era5Height }

// tallyEra5 is the era-4 tally one readiness level up: the frozen set's bonded weight signalling
// 6, the same >2/3 super-quorum, one epoch of notice, one-way.
func (c *Chain) tallyEra5(set map[ports.NodeID]int64, h uint64) {
	if c.era5LockedIn || c.cfg.EpochBlocks == 0 || !c.era4Active(h) {
		return
	}
	var total, ready int64
	for id, w := range set {
		total += w
		if c.regVersion[id] >= BlockVersionRehearsal {
			ready += w
		}
	}
	if total > 0 && 3*ready > 2*total {
		c.era5LockedIn = true
		c.era5Height = h + c.cfg.EpochBlocks
	}
}

// tallyEra5Anchors is the tally before the hand-off, when the launch anchors govern. It locks in
// only when the anchors signalling 6 could commit a block by themselves: the proposer plus
// bftThreshold(anchors) attestations, and never fewer than the strict anchor majority the commit
// also needs. A bare strict majority is not enough: with three anchors a commit needs all three
// (bftThreshold(3) = 2 attestations beside the proposer), so an era locked in by two of them
// would leave the chain unable to commit once the third stalls at the boundary. Like every tally
// it reads committed registrations only, so a replay locks in at the same boundary or not at all.
func (c *Chain) tallyEra5Anchors(h uint64) {
	if c.era5LockedIn || c.cfg.EpochBlocks == 0 || !c.era4Active(h) || len(c.cfg.Anchors) == 0 {
		return
	}
	need := bftThreshold(len(c.cfg.Anchors)) + 1
	if m := c.requiredLaunchAnchors(); m > need {
		need = m
	}
	ready := 0
	for id := range c.cfg.Anchors {
		if c.regVersion[id] >= BlockVersionRehearsal {
			ready++
		}
	}
	if ready >= need {
		c.era5LockedIn = true
		c.era5Height = h + c.cfg.EpochBlocks
	}
}

func rehearsalEraFloor(v StateView, h uint64) (uint64, bool) {
	if lv, ok := v.(liveView); ok && lv.c.era5Active(h) {
		return BlockVersionRehearsal, true
	}
	return 0, false
}

func rehearsalEraVersion(v StateView, b *Block) (FloorBoxOutcome, error) {
	lv, ok := v.(liveView)
	if !ok {
		if b.Version > BlockVersionWitnessable {
			return IndeterminateTrustlessly, fmt.Errorf("%w: the era-5 activation state is not committed, so a witness-validating box cannot check height %d", errRehearsalEraVersion, b.Height)
		}
		return Accept, nil
	}
	active := lv.c.era5Active(b.Height)
	if active && b.Version < BlockVersionRehearsal {
		return Reject, fmt.Errorf("%w: height %d is at or above the boundary and must be v6, got v%d", errRehearsalEraVersion, b.Height, b.Version)
	}
	if !active && b.Version > BlockVersionWitnessable {
		return Reject, fmt.Errorf("%w: height %d is below the boundary and must not be v6", errRehearsalEraVersion, b.Height)
	}
	return Accept, nil
}
`

// buildRehearsalBinary builds the shipped silt with the rehearsal era overlaid.
func buildRehearsalBinary(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	patched := map[string]string{} // repo-relative file -> its patched text
	for _, p := range rehearsalPatches {
		src, ok := patched[p.file]
		if !ok {
			raw, err := os.ReadFile(filepath.Join(root, p.file))
			if err != nil {
				t.Fatal(err)
			}
			src = string(raw)
		}
		if n := strings.Count(src, p.old); n != 1 {
			t.Fatalf("rehearsal patch anchor in %s matches %d times, want exactly 1 — the code it patches has moved; re-derive the patch:\n%s", p.file, n, p.old)
		}
		patched[p.file] = strings.Replace(src, p.old, p.new, 1)
	}
	replace := map[string]string{}
	for file, text := range patched {
		out := filepath.Join(dir, strings.ReplaceAll(file, "/", "_"))
		if err := os.WriteFile(out, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		replace[filepath.Join(root, file)] = out
	}
	added := filepath.Join(dir, "era_rehearsal.go")
	if err := os.WriteFile(added, []byte(rehearsalEraFile), 0o644); err != nil {
		t.Fatal(err)
	}
	replace[filepath.Join(root, "core/chain/zz_era_rehearsal.go")] = added
	overlay, _ := json.Marshal(map[string]any{"Replace": replace})
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "silt-v6")
	build := exec.Command("go", "build", "-overlay", overlayPath, "-o", bin, "github.com/nerolabs/silt/cmd/silt")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the rehearsal binary: %v\n%s", err, out)
	}
	return bin
}

// eraDaemon is a daemon whose exit the test observes, so "stalled" can be told from "crashed".
type eraDaemon struct {
	*daemon
	exited chan struct{}
	err    error
}

func startEraDaemon(t *testing.T, bin, name string, args ...string) *eraDaemon {
	t.Helper()
	out := &lineBuffer{}
	pre := []string{"daemon", "-draw-window=5"} // as startDaemon: a 5-second draw window
	cmd := exec.Command(bin, append(pre, args...)...)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start daemon %s: %v", name, err)
	}
	exited := make(chan struct{})
	// The embedded daemon shares the exit signal, so its waitFor fails fast on an early exit.
	// It has no args, so waitFor never relaunches an era daemon: the rehearsal owns its lifecycle.
	d := &eraDaemon{daemon: &daemon{name: name, cmd: cmd, out: out, exited: exited}, exited: exited}
	go func() { d.err = cmd.Wait(); d.daemon.exitErr = d.err; close(exited) }()
	t.Cleanup(func() { d.stop() })
	return d
}

func (d *eraDaemon) stop() {
	select {
	case <-d.exited:
	default:
		d.cmd.Process.Kill()
		<-d.exited
	}
}

func (d *eraDaemon) running() bool {
	select {
	case <-d.exited:
		return false
	default:
		return true
	}
}

var reCommitN = regexp.MustCompile(`chain: committed block (\d+)`)

// headSeen is the highest committed height the daemon has logged.
func (d *eraDaemon) headSeen() uint64 {
	d.out.mu.Lock()
	defer d.out.mu.Unlock()
	var max uint64
	for _, ln := range d.out.lines {
		if m := reCommitN.FindStringSubmatch(ln); m != nil {
			if h, _ := strconv.ParseUint(m[1], 10, 64); h > max {
				max = h
			}
		}
	}
	return max
}

func runBin(bin string, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// chainStatus reads a stopped validator's store with the rehearsal binary, which decodes every era.
type chainStatus struct {
	head      uint64
	headHash  string
	versions  string
	firstV6   uint64 // 0 when the store holds no v6 block
	hashAt    string
	statusRaw string
}

var (
	reHeadHeight = regexp.MustCompile(`head height:\s+(\d+)`)
	reHeadHash   = regexp.MustCompile(`head hash:\s+([0-9a-f]{64})`)
	reVersions   = regexp.MustCompile(`versions:\s+(.*)`)
	reFirstV6    = regexp.MustCompile(`highest v6, first at height (\d+)`)
	reHashAt     = regexp.MustCompile(`hash at \d+: ([0-9a-f]{64})`)
)

func readChainStatus(t *testing.T, bin, store string, at uint64) chainStatus {
	t.Helper()
	out, err := runBin(bin, "chain-status", "-store", store, "-epoch-blocks", "0", "-at", strconv.FormatUint(at, 10))
	if err != nil {
		t.Fatalf("chain-status %s: %v\n%s", store, err, out)
	}
	s := chainStatus{statusRaw: out}
	if m := reHeadHeight.FindStringSubmatch(out); m != nil {
		s.head, _ = strconv.ParseUint(m[1], 10, 64)
	}
	if m := reHeadHash.FindStringSubmatch(out); m != nil {
		s.headHash = m[1]
	}
	if m := reVersions.FindStringSubmatch(out); m != nil {
		s.versions = m[1]
	}
	if m := reFirstV6.FindStringSubmatch(out); m != nil {
		s.firstV6, _ = strconv.ParseUint(m[1], 10, 64)
	}
	if m := reHashAt.FindStringSubmatch(out); m != nil {
		s.hashAt = m[1]
	}
	return s
}

// reHandedOff is a committed block's save line once the network has handed off: the frozen epoch
// set governs from that block on.
var reHandedOff = regexp.MustCompile(`chain: saved \d+ block\(s\) \[\w+\] head=\d+:\S+ \(everMature=true matureEpoch=true `)

// reEpochSetOfFive is a save line once the frozen epoch set holds all five validators.
var reEpochSetOfFive = regexp.MustCompile(`chain: saved \d+ block\(s\) \[\w+\] head=\d+:\S+ \(everMature=true matureEpoch=true .*epochSet=5 `)

func TestAValidatorActivatedEraKeepsTheCatalog(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	v6 := buildRehearsalBinary(t)

	const anchorsN, joinersN, epoch = 3, 2, 4
	const holdout = 2 // an anchor stays on the shipped binary (see step 4 above)
	N := anchorsN + joinersN
	ids := make([]string, N)
	port := make([]string, N)
	stores := make([]string, N)
	regPort := map[int]string{0: reservePort(t), 1: reservePort(t)}
	for i := 0; i < N; i++ {
		ids[i] = identity.FromSeed(int64(5311 + i)).NodeID().String()
		port[i] = reservePort(t)
		stores[i] = t.TempDir()
	}
	anchors := strings.Join(ids[:anchorsN], ",")
	argsFor := func(i int) []string {
		var att, persistent []string
		for j := 0; j < N; j++ {
			if j != i {
				att = append(att, ids[j])
				persistent = append(persistent, ids[j]+"@"+port[j])
			}
		}
		args := []string{
			"-id-seed", fmt.Sprintf("%d", 5311+i),
			"-listen", port[i], "-advertise", port[i], "-store", stores[i],
			"-validator", "-objective",
			"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M",
			// Hand off as soon as the joiners bond, so the frozen epoch set (all five, equal
			// weight) is what the readiness tally counts.
			"-mature-validators", "1", "-operator-margin", "1",
			"-mature-bonded", "0", "-mature-window", "0", "-epoch-blocks", strconv.Itoa(epoch),
			// Renew every 8 blocks, so a restarted validator's signal commits within a few epochs.
			"-bond-ttl", "16",
			"-anchors", anchors, "-attesters", strings.Join(att, ","),
			"-persistent-peers", strings.Join(persistent, ","),
			"-quorum", "2", "-bond-audit", "2s", "-capacity", "1G", "-mdns=false",
		}
		if rp, ok := regPort[i]; ok {
			args = append(args, "-serve-registry", rp)
		}
		if i != 0 {
			args = append(args, "-bootstrap", ids[0]+"@"+port[0])
		}
		return args
	}
	ds := make([]*eraDaemon, N)
	for i := 0; i < N; i++ {
		ds[i] = startEraDaemon(t, siltBin, fmt.Sprintf("v5-val%d", i), argsFor(i)...)
	}
	ds[0].waitFor(t, regexp.MustCompile(`genesis: block ([0-9a-f]{64})`), 60*time.Second)
	regRef := ds[0].waitFor(t, reRegistry, 30*time.Second)[1]
	regRef1 := ds[1].waitFor(t, reRegistry, 30*time.Second)[1]
	var all []string
	for i := 0; i < N; i++ {
		all = append(all, ids[i]+"@"+port[i])
	}
	peers := strings.Join(all, ",")

	// An idle chain commits no blocks, and the tally only runs at boundaries: keep work flowing.
	// The traffic client is the rehearsal binary, so traffic never depends on what is under test.
	stopTraffic := make(chan struct{})
	var trafficWG sync.WaitGroup
	trafficWG.Add(1)
	go func() {
		defer trafficWG.Done()
		for k := 0; ; k++ {
			select {
			case <-stopTraffic:
				return
			default:
			}
			src := filepath.Join(os.TempDir(), fmt.Sprintf("era-traffic-%d-%d.bin", os.Getpid(), k))
			os.WriteFile(src, []byte(fmt.Sprintf("era traffic %d %d", k, time.Now().UnixNano())), 0o600)
			reg := regRef
			if k%2 == 1 {
				reg = regRef1
			}
			runBin(v6, "swarm", "add", src, "-peers", peers, "-registry", reg, "-token-quorum", "2", "-chunk-size", "65536")
			os.Remove(src)
			time.Sleep(2 * time.Second)
		}
	}()
	defer func() {
		select {
		case <-stopTraffic:
		default:
			close(stopTraffic)
		}
		trafficWG.Wait()
	}()

	// The catalog, published by the shipped client before anything is upgraded.
	type item struct {
		link string
		want []byte
	}
	var catalog []item
	for f := 0; f < 4; f++ {
		want := make([]byte, 192<<10+f*4096)
		rand.New(rand.NewSource(int64(0xE7A0 + f))).Read(want)
		src := filepath.Join(t.TempDir(), fmt.Sprintf("catalog-%d.bin", f))
		if err := os.WriteFile(src, want, 0o644); err != nil {
			t.Fatal(err)
		}
		var link, last string
		deadline := time.Now().Add(90 * time.Second)
		for link == "" {
			out, err := runClientAllowErr(t, "swarm", "add", src, "-peers", peers, "-registry", regRef,
				"-token-quorum", "2", "-chunk-size", "65536")
			last = out
			if err == nil {
				link = regexp.MustCompile(`silt:v1:\S+`).FindString(out)
			}
			if link == "" {
				if time.Now().After(deadline) {
					t.Fatalf("the shipped network never committed catalog file %d:\n%s", f, last)
				}
				time.Sleep(2 * time.Second)
			}
		}
		catalog = append(catalog, item{link: link, want: want})
	}
	t.Logf("catalog: %d files published on the shipped binary, head %d", len(catalog), ds[0].headSeen())

	// Upgrade only after the hand-off: the tally counts the frozen epoch set, which exists only
	// once the network is mature. The hand-off is the block whose save first reports
	// matureEpoch=true; under rule (i) it waits for a strict majority of the anchors' bonds too.
	// Measured on the integrated launch stack (6 Dec 2026): 25 s and 26 s after the catalog, at
	// head 36, in two runs. The 4-minute wait is about ten times that, and the run logs how long
	// it took so the margin stays visible.
	//
	// The test needs the frozen set to be all five: the restarts below take one member away at a
	// time and expect the rest to carry the chain, and the tally counts the frozen set. The hand-off
	// can freeze a smaller set on a loaded machine (the first bonds to land, CI 7 Dec 2026: a set of
	// 2); a later boundary re-freezes once every bond is in. So wait for a save line that shows the
	// set at five, and log the set the hand-off itself froze.
	handOffStart := time.Now()
	first := ds[0].waitFor(t, reHandedOff, 4*time.Minute)
	t.Logf("handed off after %s (head %d): %s", time.Since(handOffStart).Round(time.Second), ds[0].headSeen(), first[0])
	ds[0].waitFor(t, reEpochSetOfFive, 4*time.Minute)
	t.Logf("the frozen set is all five after %s (head %d)", time.Since(handOffStart).Round(time.Second), ds[0].headSeen())

	// Four of five validators restart on the rehearsal binary, one at a time, the registry node
	// last. While a joiner restarts its third of the counted weight is away and the network
	// pauses; it commits again when the joiner is back, which the loop below waits for.
	upgraded := []int{1, 3, 4, 0} // every validator but the holdout; the registry node (0) last
	for _, i := range upgraded {
		before := ds[i].headSeen()
		ds[i].stop()
		ds[i] = startEraDaemon(t, v6, fmt.Sprintf("v6-val%d", i), argsFor(i)...)
		ds[i].waitFor(t, rePeer, 30*time.Second)
		ds[i].waitFor(t, regexp.MustCompile(`this BUILD declares era-5 \(v6\)`), 30*time.Second)
		deadline := time.Now().Add(3 * time.Minute)
		for ds[i].headSeen() <= before {
			if time.Now().After(deadline) {
				t.Fatalf("validator %d never committed past height %d on the rehearsal binary:\n%s", i, before, ds[i].out.dump())
			}
			time.Sleep(time.Second)
		}
		t.Logf("validator %d upgraded at height %d; now at %d", i, before, ds[i].headSeen())
	}
	upgradedAt := ds[0].headSeen()
	if regRef0 := ds[0].waitFor(t, reRegistry, 30*time.Second)[1]; regRef0 != regRef {
		t.Fatalf("the registry moved across the restart: %s, was %s", regRef0, regRef)
	}

	// The shipped validator refuses the first v6 block it is sent: the era has activated.
	// It narrates to its store's debug.log, where a validator logs at info by default.
	holdLog := filepath.Join(stores[holdout], "debug.log")
	reRefusedV6 := regexp.MustCompile(`foreign-format: refused a block in a format this build cannot validate format=6 `)
	waitForInLog(t, holdLog, reRefusedV6, 8*time.Minute)
	activeSeen := ds[0].headSeen()
	t.Logf("the shipped validator refused v6 at upgraded-head %d", activeSeen)

	// The upgraded network keeps committing past the boundary.
	deadline := time.Now().Add(3 * time.Minute)
	for ds[0].headSeen() < activeSeen+2*epoch {
		if time.Now().After(deadline) {
			t.Fatalf("the upgraded validators stopped committing after the era activated: head %d, needed %d", ds[0].headSeen(), activeSeen+2*epoch)
		}
		time.Sleep(time.Second)
	}

	// THE CATALOG: every file published before the boundary fetches bit-perfect after it, through
	// the shipped client and through the upgraded one.
	for _, client := range []struct{ name, bin string }{{"shipped", siltBin}, {"upgraded", v6}} {
		for f, it := range catalog {
			dst := filepath.Join(t.TempDir(), fmt.Sprintf("fetched-%s-%d.bin", client.name, f))
			out, err := runBin(client.bin, "swarm", "get", it.link, "-o", dst, "-peers", peers, "-registry", regRef)
			if err != nil {
				t.Fatalf("the %s client could not fetch catalog file %d after the era activated: %v\n%s", client.name, f, err, out)
			}
			got, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, it.want) {
				t.Fatalf("catalog file %d came back different through the %s client: %d bytes, want %d", f, client.name, len(got), len(it.want))
			}
		}
	}

	// THE HOLDOUT: alive, stalled below the boundary, and saying why.
	if !ds[holdout].running() {
		t.Fatalf("the validator left on the shipped binary exited (%v) instead of stalling:\n%s", ds[holdout].err, ds[holdout].out.dump())
	}
	if ds[holdout].out.find(regexp.MustCompile(`panic:|fatal error:`)) != nil {
		t.Fatalf("the validator left on the shipped binary crashed:\n%s", ds[holdout].out.dump())
	}
	if findInLog(t, holdLog, regexp.MustCompile(`network may have activated a newer era`)) == nil {
		t.Fatalf("the stalled validator never told its operator to upgrade (%s)", holdLog)
	}

	close(stopTraffic)
	trafficWG.Wait()
	for _, d := range ds {
		d.stop()
	}

	// THE RECORD, read from each store after the processes stop.
	hold := readChainStatus(t, v6, stores[holdout], 0)
	var ref chainStatus
	for _, i := range upgraded {
		s := readChainStatus(t, v6, stores[i], hold.head)
		if s.firstV6 == 0 {
			t.Fatalf("upgraded validator %d holds no v6 block:\n%s", i, s.statusRaw)
		}
		if i == upgraded[0] {
			ref = s
		} else if s.firstV6 != ref.firstV6 {
			t.Fatalf("upgraded validators disagree on the boundary: validator %d says %d, validator %d says %d", i, s.firstV6, upgraded[0], ref.firstV6)
		}
		// No fork: the holdout's head is a block every upgraded validator holds.
		if s.hashAt != hold.headHash {
			t.Fatalf("the holdout forked: its head %d is %s, validator %d holds %s there", hold.head, hold.headHash, i, s.hashAt)
		}
	}
	F := ref.firstV6
	if F%epoch != 0 {
		t.Fatalf("v6 first committed at height %d, which is not an epoch boundary (epoch %d)", F, epoch)
	}
	if F <= upgradedAt {
		t.Fatalf("v6 first committed at height %d, at or below the height %d by which the fourth validator had upgraded: the era activated without its notice epoch", F, upgradedAt)
	}
	if hold.head >= F {
		t.Fatalf("the holdout's head %d is at or past the boundary %d: it accepted a block it cannot validate", hold.head, F)
	}
	// THE LAUNCH-BINARY QUESTION: does a shipped validator accept a registration signalling a future
	// era? The tally that set the boundary F counted the frozen set at the boundary F-epoch, from
	// registrations committed at or below it. The holdout validated and committed every one of those
	// blocks, so it accepted every signal that locked the era in.
	if hold.head < F-epoch {
		t.Fatalf("the holdout stopped at %d, below the lock-in boundary %d: this run does not show a shipped validator accepting the v6 signals", hold.head, F-epoch)
	}
	if hold.firstV6 != 0 {
		t.Fatalf("the holdout's store holds a v6 block:\n%s", hold.statusRaw)
	}
	t.Logf("era-5 (v6) activated at height %d (validators upgraded by %d, epoch %d); upgraded head %d; versions %s; holdout stalled at %d; %d catalog files fetched bit-perfect by both clients",
		F, upgradedAt, epoch, ref.head, ref.versions, hold.head, len(catalog))
}
