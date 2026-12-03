package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/node"
)

// TestChainlessReceiptBanksAfterTheHandOff is 13b after the network has handed off from its launch
// anchors: a chainless client walks the validators' epoch records from the genesis to the frozen
// weight set that commits the current head, verifies the issuer's binding there, and banks. Its
// saved state must show it walked (a verified boundary and set), so a launch-mode pass cannot
// satisfy this test.
func TestChainlessReceiptBanksAfterTheHandOff(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	const anchorsN, joinersN = 3, 2
	N := anchorsN + joinersN
	ids := make([]string, N)
	port := make([]string, N)
	for i := 0; i < N; i++ {
		ids[i] = identity.FromSeed(int64(4911 + i)).NodeID().String()
		port[i] = reservePort(t)
	}
	anchors := strings.Join(ids[:anchorsN], ",")
	var a *daemon
	var ds []*daemon
	for i := 0; i < N; i++ {
		var att, persistent []string
		for j := 0; j < N; j++ {
			if j != i {
				att = append(att, ids[j])
				persistent = append(persistent, ids[j]+"@"+port[j])
			}
		}
		args := []string{
			"-id-seed", fmt.Sprintf("%d", 4911+i),
			"-listen", port[i], "-advertise", port[i], "-store", t.TempDir(),
			"-validator", "-objective",
			"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M",
			// Hand off as soon as the two joiners bond (the cloud MATURING posture).
			"-mature-validators", "1", "-operator-margin", "1", // two equal joiners: a Nakamoto coefficient of 1
			"-mature-bonded", "0", "-mature-window", "0", "-epoch-blocks", "4",
			"-anchors", anchors, "-attesters", strings.Join(att, ","),
			"-persistent-peers", strings.Join(persistent, ","),
			"-quorum", "2", "-bond-audit", "2s", "-capacity", "1G", "-mdns=false",
		}
		if i == 0 {
			args = append(args, "-serve-registry", "127.0.0.1:0",
				"-accept-delivery-receipts", "-delivery-idle-window", "24m", "-grant-capacity", "64", "-grant-per-hour", "64")
		} else {
			args = append(args, "-bootstrap", ids[0]+"@"+port[0])
		}
		d := startDaemon(t, fmt.Sprintf("mature-val%d", i), args...)
		ds = append(ds, d)
		if i == 0 {
			a = d
		}
	}
	genesis := a.waitFor(t, regexp.MustCompile(`genesis: block ([0-9a-f]{64})`), 60*time.Second)[1]
	a.waitFor(t, regexp.MustCompile(`delivery receipts: ACCEPTING`), 20*time.Second)
	regRef := a.waitFor(t, reRegistry, 30*time.Second)[1]
	peer := a.waitFor(t, rePeer, 20*time.Second)
	server := peer[1] + "@" + peer[2]
	var all []string
	for i := 0; i < N; i++ {
		all = append(all, ids[i]+"@"+port[i])
	}
	// An idle chain commits no blocks, so it never reaches the boundary where it hands off: keep
	// publishing small objects while the client tries.
	publishOne := func(k int) {
		src := filepath.Join(t.TempDir(), "p.bin")
		if err := os.WriteFile(src, []byte(fmt.Sprintf("light mature payload %d %d", k, time.Now().UnixNano())), 0o600); err != nil {
			t.Fatal(err)
		}
		runClientAllowErr(t, "swarm", "add", src, "-peers", strings.Join(all, ","), "-registry", regRef,
			"-token-quorum", "2", "-chunk-size", "65536")
	}
	root := strings.Repeat("ef", 32)
	state := t.TempDir()
	statePath := filepath.Join(state, genesis+".cbor")

	walked := func() (node.LightSeen, bool) {
		raw, err := os.ReadFile(statePath)
		if err != nil {
			return node.LightSeen{}, false
		}
		var s node.LightSeen
		if cbor.Unmarshal(raw, &s) != nil {
			return node.LightSeen{}, false
		}
		return s, s.SetHeight > 0 && len(s.Set) > 0
	}
	var out string
	var first uint64
	deadline := time.Now().Add(5 * time.Minute)
	for k := 0; ; k++ {
		publishOne(k)
		var err error
		out, err = runClientAllowErr(t, "swarm", "receipt", root, "-peers", server, "-chain-id", genesis,
			"-light-state", state, "-increments", "4")
		// Done once the client has banked with a set at least three epochs past the first boundary:
		// each of those boundaries was verified by the set frozen before it, not by the anchors.
		if s, ok := walked(); ok && err == nil && strings.Contains(out, "delivery receipt banked by") {
			if first == 0 {
				first = s.SetHeight
			}
			if s.SetHeight >= first+3*4 {
				t.Logf("banked after the hand-off: first boundary %d, walked to %d (%d members), hand-off seen by %d", first, s.SetHeight, len(s.Set), s.HandedOffBy)
				return
			}
		}
		if time.Now().After(deadline) {
			s, _ := walked()
			var lines []string
			re := regexp.MustCompile(`(?i)matur|hand.?off|qualif|bonded|refus|training wheels`)
			for i, d := range ds {
				for _, l := range strings.Split(d.out.dump(), "\n") {
					if re.MatchString(l) {
						lines = append(lines, fmt.Sprintf("[%d] %.240s", i, l))
					}
				}
			}
			if len(lines) > 120 {
				lines = lines[len(lines)-120:]
			}
			t.Fatalf("no banked receipt after the hand-off within the deadline: state=%+v\nlast client output:\n%s\nvalidator 0, last lines:\n%s", s, out, strings.Join(lines, "\n"))
		}
		time.Sleep(5 * time.Second)
	}
}
