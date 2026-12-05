package e2e

// THE ERA REHEARSAL BEFORE THE HAND-OFF. A launched network spends its first months governed by its
// launch anchors, below the hand-off bar. If an era could activate only after the hand-off, such a
// network could change its rules only through a new genesis, and lose its catalog doing so. Here the
// rehearsal era counts the governing anchors before the hand-off. It locks in only when the anchors
// signalling 6 could commit a block by themselves (the proposer plus bftThreshold(anchors)
// attestations). A bare strict majority is not enough: with three anchors a commit needs all three,
// and an era locked in by two would stall the chain when the third stops at the boundary. An earlier
// cut of this test locked in on a strict majority of three and stalled exactly so. See
// era_rehearsal_test.go for the build.
//
// The network never matures. Four anchors and one joiner start on the shipped binary, and the
// shipped client publishes a catalog. With four anchors a commit needs three. Then:
//
//  1. NEGATIVE: two of the four anchors restart on the rehearsal binary. Their bond registrations
//     now signal 6. With a 16-block TTL, a signalling registration from each is committed within 16
//     blocks, by renewal or by re-registering after a lapse. The chain then runs two more epochs,
//     and nothing locks in: half the anchors cannot commit alone, no shipped node ever sees a v6
//     block, and v6 first appears only after the next step.
//  2. A third anchor restarts on it. The era locks in at the next boundary after its signal
//     commits, and v6 commits one epoch later.
//  3. The upgraded anchor is restarted again after the boundary. It replays its whole history,
//     including the boundary, and keeps committing on the same chain: the lock-in is a function of
//     committed history, so a replay finds it at the same height and nowhere earlier.
//  4. Every catalog file fetches bit-perfect through the shipped and the upgraded client.
//  5. The anchor and the joiner left on the shipped binary stall below the boundary, tell their
//     operators to upgrade, and neither crash nor fork.

import (
	"bytes"
	"fmt"
	"math/rand"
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

func TestAnEraActivatesBeforeTheHandOffAndKeepsTheCatalog(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	v6 := buildRehearsalBinary(t)

	const anchorsN, epoch, ttl = 4, 4, 16
	const N = anchorsN + 1 // node 4 is a joiner
	ids := make([]string, N)
	port := make([]string, N)
	stores := make([]string, N)
	regPort := map[int]string{1: reservePort(t), 2: reservePort(t)} // on the anchors that upgrade
	for i := 0; i < N; i++ {
		ids[i] = identity.FromSeed(int64(5411 + i)).NodeID().String()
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
			"-id-seed", fmt.Sprintf("%d", 5411+i),
			"-listen", port[i], "-advertise", port[i], "-store", stores[i],
			"-validator", "-objective",
			"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M",
			// Never mature: the anchors govern for the whole run.
			"-mature-validators", "10", "-mature-bonded", "0", "-mature-window", "0",
			"-epoch-blocks", strconv.Itoa(epoch), "-bond-ttl", strconv.Itoa(ttl),
			"-anchors", anchors, "-attesters", strings.Join(att, ","),
			"-persistent-peers", strings.Join(persistent, ","),
			// Three of four anchors (the proposer and two attesters) commit, so the three upgraded
			// anchors carry the chain once the other two nodes stall.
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
		ds[i] = startEraDaemon(t, siltBin, fmt.Sprintf("v5-node%d", i), argsFor(i)...)
	}
	ds[0].waitFor(t, regexp.MustCompile(`genesis: block ([0-9a-f]{64})`), 60*time.Second)
	regRef1 := ds[1].waitFor(t, reRegistry, 30*time.Second)[1]
	regRef2 := ds[2].waitFor(t, reRegistry, 30*time.Second)[1]
	var all []string
	for i := 0; i < N; i++ {
		all = append(all, ids[i]+"@"+port[i])
	}
	peers := strings.Join(all, ",")

	// Keep work flowing: an idle chain commits no blocks, and the tally runs only at boundaries.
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
			src := filepath.Join(os.TempDir(), fmt.Sprintf("era-pre-traffic-%d-%d.bin", os.Getpid(), k))
			os.WriteFile(src, []byte(fmt.Sprintf("era pre traffic %d %d", k, time.Now().UnixNano())), 0o600)
			reg := regRef1
			if k%2 == 1 {
				reg = regRef2
			}
			runBin(v6, "swarm", "add", src, "-peers", peers, "-registry", reg, "-token-quorum", "2", "-chunk-size", "65536")
			os.Remove(src)
			time.Sleep(2 * time.Second)
		}
	}()
	stop := func() {
		select {
		case <-stopTraffic:
		default:
			close(stopTraffic)
		}
		trafficWG.Wait()
	}
	defer stop()

	type item struct {
		link string
		want []byte
	}
	var catalog []item
	for f := 0; f < 4; f++ {
		want := make([]byte, 160<<10+f*4096)
		rand.New(rand.NewSource(int64(0xE7B0 + f))).Read(want)
		src := filepath.Join(t.TempDir(), fmt.Sprintf("catalog-%d.bin", f))
		if err := os.WriteFile(src, want, 0o644); err != nil {
			t.Fatal(err)
		}
		var link, last string
		deadline := time.Now().Add(90 * time.Second)
		for link == "" {
			out, err := runClientAllowErr(t, "swarm", "add", src, "-peers", peers, "-registry", regRef1,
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
	t.Logf("catalog: %d files published on the shipped binary, head %d", len(catalog), ds[1].headSeen())

	upgrade := func(i int) uint64 {
		before := ds[i].headSeen()
		ds[i].stop()
		ds[i] = startEraDaemon(t, v6, fmt.Sprintf("v6-node%d", i), argsFor(i)...)
		ds[i].waitFor(t, rePeer, 30*time.Second)
		ds[i].waitFor(t, regexp.MustCompile(`this BUILD declares era-5 \(v6\)`), 30*time.Second)
		deadline := time.Now().Add(3 * time.Minute)
		for ds[i].headSeen() <= before {
			if time.Now().After(deadline) {
				t.Fatalf("node %d never committed past height %d on the rehearsal binary:\n%s", i, before, ds[i].out.dump())
			}
			time.Sleep(time.Second)
		}
		return ds[i].headSeen()
	}
	waitHead := func(i int, h uint64, why string) {
		deadline := time.Now().Add(6 * time.Minute)
		for ds[i].headSeen() < h {
			if time.Now().After(deadline) {
				var tails []string
				for j := range ds {
					tails = append(tails, fmt.Sprintf("--- node %d stdout (last 25) ---\n%s\n--- node %d debug.log (last 40) ---\n%s",
						j, lastLines(ds[j].out.dump(), 25), j, lastLines(readFileString(filepath.Join(stores[j], "debug.log")), 40)))
				}
				t.Fatalf("node %d stopped at height %d before %d (%s)\n%s", i, ds[i].headSeen(), h, why, strings.Join(tails, "\n"))
			}
			time.Sleep(time.Second)
		}
	}
	reRefusedV6 := regexp.MustCompile(`foreign-format: refused a block in a format this build cannot validate format=6 `)
	logOf := func(i int) string { return filepath.Join(stores[i], "debug.log") }

	// 1. NEGATIVE: half the anchors signal 6. Their signals commit within one TTL (a renewal, or a
	// re-registration after a lapse), and two more epochs pass with nothing locked in.
	upgrade(1)
	minorityAt := upgrade(2)
	negEnd := minorityAt + ttl + 4 + 2*epoch
	waitHead(1, negEnd, "the two-of-four phase")
	for _, i := range []int{0, 3, 4} {
		if findInLog(t, logOf(i), reRefusedV6) != nil {
			t.Fatalf("node %d was sent a v6 block while only two of four anchors had upgraded: anchors that cannot commit alone locked the era in", i)
		}
	}
	negEnd = ds[1].headSeen()
	t.Logf("two of four: anchors 1 and 2 upgraded by %d; through height %d no node saw a v6 block", minorityAt, negEnd)

	// 2. A third anchor signals 6: three of four can commit alone.
	majorityAt := upgrade(3)
	waitForInLog(t, logOf(0), reRefusedV6, 8*time.Minute)
	activeSeen := ds[1].headSeen()
	t.Logf("three of four: anchor 3 upgraded at %d; the shipped anchor refused v6 at upgraded-head %d", majorityAt, activeSeen)
	waitHead(1, activeSeen+2*epoch, "after the era activated")

	// 3. Replay across the boundary: restart an upgraded anchor on the same binary.
	replayBefore := ds[1].headSeen()
	ds[1].stop()
	ds[1] = startEraDaemon(t, v6, "v6-node1-replayed", argsFor(1)...)
	ds[1].waitFor(t, rePeer, 30*time.Second)
	waitHead(1, replayBefore+epoch, "after replaying across the boundary")

	// 4. THE CATALOG, through the shipped client and the upgraded one.
	for _, client := range []struct{ name, bin string }{{"shipped", siltBin}, {"upgraded", v6}} {
		for f, it := range catalog {
			dst := filepath.Join(t.TempDir(), fmt.Sprintf("fetched-%s-%d.bin", client.name, f))
			out, err := runBin(client.bin, "swarm", "get", it.link, "-o", dst, "-peers", peers, "-registry", regRef2)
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

	// 5. THE HOLDOUTS: the anchor and the joiner left on the shipped binary.
	for _, i := range []int{0, 4} {
		if !ds[i].running() {
			t.Fatalf("node %d, left on the shipped binary, exited (%v) instead of stalling:\n%s", i, ds[i].err, ds[i].out.dump())
		}
		if ds[i].out.find(regexp.MustCompile(`panic:|fatal error:`)) != nil {
			t.Fatalf("node %d, left on the shipped binary, crashed:\n%s", i, ds[i].out.dump())
		}
		if findInLog(t, logOf(i), regexp.MustCompile(`network may have activated a newer era`)) == nil {
			t.Fatalf("node %d stalled without telling its operator to upgrade (%s)", i, logOf(i))
		}
	}
	for i, d := range ds {
		if d.out.find(regexp.MustCompile(`matureEpoch=true`)) != nil {
			t.Fatalf("node %d reports a mature epoch: this run did not stay before the hand-off", i)
		}
	}

	stop()
	for _, d := range ds {
		d.stop()
	}

	// THE RECORD, read from each store after the processes stop.
	var ref chainStatus
	for k, i := range []int{1, 2, 3} {
		s := readChainStatus(t, v6, stores[i], 0)
		if s.firstV6 == 0 {
			t.Fatalf("upgraded anchor %d holds no v6 block:\n%s", i, s.statusRaw)
		}
		if k == 0 {
			ref = s
		} else if s.firstV6 != ref.firstV6 {
			t.Fatalf("the upgraded anchors disagree on the boundary: anchor %d says %d, anchor 1 (replayed) says %d", i, s.firstV6, ref.firstV6)
		}
	}
	F := ref.firstV6
	if F%epoch != 0 {
		t.Fatalf("v6 first committed at height %d, which is not an epoch boundary (epoch %d)", F, epoch)
	}
	if F <= negEnd {
		t.Fatalf("v6 first committed at height %d, inside the two-of-four phase (through %d): anchors that cannot commit alone activated the era", F, negEnd)
	}
	if F <= majorityAt {
		t.Fatalf("v6 first committed at height %d, at or below the height %d by which the third anchor had upgraded: no notice epoch", F, majorityAt)
	}
	for _, i := range []int{0, 4} {
		hold := readChainStatus(t, v6, stores[i], 0)
		if hold.firstV6 != 0 || hold.head >= F {
			t.Fatalf("node %d, left on the shipped binary, holds height %d (first v6 %d) at or past the boundary %d", i, hold.head, hold.firstV6, F)
		}
		// It validated every block whose signals locked the era in, so the shipped binary accepted them.
		if hold.head < F-epoch {
			t.Fatalf("node %d stopped at %d, below the lock-in boundary %d", i, hold.head, F-epoch)
		}
		for _, j := range []int{1, 2, 3} {
			if up := readChainStatus(t, v6, stores[j], hold.head); up.hashAt != hold.headHash {
				t.Fatalf("node %d forked: its head %d is %s, anchor %d holds %s there", i, hold.head, hold.headHash, j, up.hashAt)
			}
		}
	}
	t.Logf("before the hand-off: two of four anchors signalled through height %d without locking in; the third upgraded by %d; era-5 (v6) activated at %d; upgraded head %d; versions %s; %d catalog files fetched bit-perfect by both clients; the shipped anchor and joiner stalled below the boundary",
		negEnd, majorityAt, F, ref.head, ref.versions, len(catalog))
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

func readFileString(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}
