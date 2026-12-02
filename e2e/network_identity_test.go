package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// TestANamedNetworkIsShownToItsClients: a daemon founds a network named "Aslan: The Silt Demo
// Network" (committed in its genesis). The daemon reports it, and a chainless client that only
// bootstraps to it learns it from the peer's genesis and shows it, always with its tag, never the
// bare name.
func TestANamedNetworkIsShownToItsClients(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	const name = "Aslan: The Silt Demo Network"
	// Two validators, each the other's attester, so a publish commits (as TestBondEarnedStandingCommitsOverTCP).
	idA2 := identity.FromSeed(8401).NodeID().String()
	idB2 := identity.FromSeed(8403).NodeID().String()
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-objective=false", "-min-rep", "100", "-quorum", "1", "-bond", "8M", "-bond-audit", "1s", "-attesters", idB2, "-network-name", name,
		"-capacity", "1G", "-mdns=false", "-id-seed", "8401")
	shown := regexp.MustCompile(`network: ` + regexp.QuoteMeta(name) + ` \[[0-9a-f]+\] \(genesis [0-9a-f]{64}\)`)
	a.waitFor(t, shown, 30*time.Second)
	peer := a.waitFor(t, rePeer, 20*time.Second)
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]
	a2 := startDaemon(t, "A2",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-bootstrap", peer[1]+"@"+peer[2], "-validator",
		"-objective=false", "-min-rep", "100", "-quorum", "1", "-bond", "8M", "-bond-audit", "1s", "-attesters", idA2, "-network-name", name,
		"-capacity", "1G", "-mdns=false", "-id-seed", "8403")
	a2.waitFor(t, reBootstrap, 20*time.Second)

	src := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(src, []byte("hello, Aslan"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out string
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
		out, _ = runClientAllowErr(t, "swarm", "add", src, "-peers", peer[1]+"@"+peer[2], "-registry", regRef, "-mode", "convergent")
		if strings.Contains(out, "silt:v1:") || time.Now().After(deadline) {
			break
		}
	}
	if !shown.MatchString(out) {
		t.Fatalf("the client did not show the network it joined, with its tag:\n%s", out)
	}

	// The link it minted names the network: a third segment, the same tag the display shows.
	tag := regexp.MustCompile(`network: ` + regexp.QuoteMeta(name) + ` \[([0-9a-f]+)\]`).FindStringSubmatch(out)[1]
	lk := regexp.MustCompile(`silt:v1:\S+`).FindString(out)
	if !strings.HasSuffix(lk, ":"+tag) {
		t.Fatalf("the minted link does not carry its network's tag [%s]: %q\n%s", tag, lk, out)
	}
	// It fetches back on its own network...
	dst := filepath.Join(t.TempDir(), "back.txt")
	runClient(t, "swarm", "get", lk, "-o", dst, "-peers", peer[1]+"@"+peer[2], "-registry", regRef)
	if got, _ := os.ReadFile(dst); string(got) != "hello, Aslan" {
		t.Fatalf("the link did not fetch back on its own network: %q", got)
	}
	// ...and is refused, naming both networks, by peers that serve another one.
	b := startDaemon(t, "B",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-objective=false", "-quorum", "1", "-network-name", "Narnia: Some Other Network",
		"-capacity", "1G", "-mdns=false", "-id-seed", "8402")
	pb := b.waitFor(t, rePeer, 20*time.Second)
	regB := b.waitFor(t, reRegistry, 20*time.Second)[1]
	refused, err := runClientAllowErr(t, "swarm", "get", lk, "-o", filepath.Join(t.TempDir(), "x"),
		"-peers", pb[1]+"@"+pb[2], "-registry", regB)
	if err == nil || !strings.Contains(refused, "this link is from the network tagged ["+tag+"]") || !strings.Contains(refused, "Narnia: Some Other Network") {
		t.Fatalf("a link from Aslan was not refused on another network, naming both:\n%s", refused)
	}
}
