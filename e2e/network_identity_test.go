package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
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
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-objective=false", "-quorum", "1", "-network-name", name,
		"-capacity", "1G", "-mdns=false", "-id-seed", "8401")
	shown := regexp.MustCompile(`network: ` + regexp.QuoteMeta(name) + ` \[[0-9a-f]+\] \(genesis [0-9a-f]{64}\)`)
	a.waitFor(t, shown, 30*time.Second)
	peer := a.waitFor(t, rePeer, 20*time.Second)
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]

	src := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(src, []byte("hello, Aslan"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _ := runClientAllowErr(t, "swarm", "add", src, "-peers", peer[1]+"@"+peer[2], "-registry", regRef)
	if !shown.MatchString(out) {
		t.Fatalf("the client did not show the network it joined, with its tag:\n%s", out)
	}
}
