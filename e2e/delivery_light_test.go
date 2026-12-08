package e2e

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// TestChainlessReceiptBanksByLightVerification is field row 13b at the e2e tier: a client that
// holds NO chain banks a paid delivery receipt, because it verifies the issuer's committed
// E->key binding itself, from the network's genesis (-chain-id), with nothing taken on a peer's
// word. The network is a launch-mode one: an anchored validator whose launch set has not handed
// off. A wrong -chain-id is refused before any token is withdrawn.
func TestChainlessReceiptBanksByLightVerification(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	const N = 3 // a launch set: two anchors are a strict majority
	ids := make([]string, N)
	port := make([]string, N)
	for i := 0; i < N; i++ {
		ids[i] = identity.FromSeed(int64(4901 + i)).NodeID().String()
		port[i] = reservePort(t)
	}
	var a *daemon
	for i := 0; i < N; i++ {
		var att, persistent []string
		for j := 0; j < N; j++ {
			if j != i {
				att = append(att, ids[j])
				persistent = append(persistent, ids[j]+"@"+port[j])
			}
		}
		args := []string{
			"-id-seed", fmt.Sprintf("%d", 4901+i),
			"-listen", port[i], "-advertise", port[i], "-store", t.TempDir(),
			"-validator", "-objective",
			"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M",
			"-mature-validators", "99", // stays in launch mode: the anchors govern
			"-anchors", strings.Join(ids, ","), "-attesters", strings.Join(att, ","),
			"-persistent-peers", strings.Join(persistent, ","),
			"-quorum", "2", "-bond-audit", "2s", "-capacity", "1G", "-mdns=false",
		}
		if i == 0 {
			args = append(args, "-serve-registry", "127.0.0.1:0",
				"-accept-delivery-receipts", "-delivery-idle-window", "24m", "-grant-capacity", "64", "-grant-per-hour", "64")
		} else {
			args = append(args, "-bootstrap", ids[0]+"@"+port[0])
		}
		d := startDaemon(t, fmt.Sprintf("light-val%d", i), args...)
		if i == 0 {
			a = d
		}
	}
	genesis := a.waitFor(t, regexp.MustCompile(`genesis: block ([0-9a-f]{64})`), 60*time.Second)[1]
	a.waitFor(t, regexp.MustCompile(`delivery receipts: ACCEPTING`), 20*time.Second)
	logPath := a.waitFor(t, regexp.MustCompile(`log: info and above → (\S+)`), 20*time.Second)[1]
	peer := a.waitFor(t, rePeer, 20*time.Second)
	server := peer[1] + "@" + peer[2]
	root := strings.Repeat("cd", 32)
	state := t.TempDir()

	// A wrong identity: the genesis the server serves does not hash to it, so nothing is withdrawn.
	wrong := strings.Repeat("0", 63) + "1"
	out, err := runClientAllowErr(t, "swarm", "receipt", root, "-peers", server, "-chain-id", wrong, "-light-state", state)
	if err == nil || !strings.Contains(out, "delivery receipt was NOT banked by") || !strings.Contains(out, "nothing was spent") {
		t.Fatalf("a wrong -chain-id must be refused before any withdrawal: err=%v out=%s", err, out)
	}

	// The binding lands a block or more after the issuer stages it; retry until it is committed.
	// Polls for the banked receipt, which needs the validators bonded: three anchors bond in about
	// 91 s at a 5 s draw window (Try silt, 6 Dec 2026, after the drain fix); 5 min for margin.
	deadline := time.Now().Add(5 * time.Minute)
	for {
		out, err = runClientAllowErr(t, "swarm", "receipt", root, "-peers", server, "-chain-id", genesis,
			"-light-state", state, "-increments", "4")
		if err == nil && strings.Contains(out, "delivery receipt banked by") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a chainless client with the genesis hash never banked a receipt: err=%v out=%s", err, out)
		}
		time.Sleep(3 * time.Second)
	}
	if m := findInLog(t, logPath, regexp.MustCompile(`delivery receipt banked`)); m == nil {
		t.Fatalf("the client reported banked but the server's log has no banked line")
	}
	t.Logf("banked: %s", strings.TrimSpace(out))
}
