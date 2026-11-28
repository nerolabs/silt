package e2e

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// TestADailyServeCeilingCutsOffAFetch: a daemon started with -serve-daily serves a small file,
// then refuses the pieces of a larger one once the day's ceiling is spent — the egress stop that
// lets a network open to strangers without an open-ended bill.
func TestADailyServeCeilingCutsOffAFetch(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "ceiling",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-serve-registry", "127.0.0.1:0",
		"-validator", "-quorum", "0", "-min-rep", "0", "-capacity", "1G", "-mdns=false",
		"-id-seed", "1601", "-serve-daily", "1M")
	a.waitFor(t, regexp.MustCompile(`serve limits: no limit per peer per second, 1M per UTC day, for every peer`), 30*time.Second)
	peer := a.waitFor(t, rePeer, 30*time.Second)
	reg := a.waitFor(t, reRegistry, 30*time.Second)[1]
	peers := peer[1] + "@" + peer[2]
	publish := func(name string, size int) (string, []byte) {
		data := make([]byte, size)
		rand.New(rand.NewSource(int64(size))).Read(data)
		src := filepath.Join(t.TempDir(), name)
		os.WriteFile(src, data, 0o644)
		out := runClient(t, "swarm", "add", src, "-peers", peers, "-registry", reg, "-mode", "convergent")
		return regexp.MustCompile(`silt:v1:[A-Za-z0-9_:-]+`).FindString(out), data
	}
	small, smallData := publish("small.bin", 200<<10)
	big, _ := publish("big.bin", 3<<20)
	dst := filepath.Join(t.TempDir(), "got.bin")
	if _, err := runClientAllowErr(t, "swarm", "get", small, "-o", dst, "-peers", peers, "-registry", reg); err != nil {
		t.Fatalf("CONTROL: a fetch under the day's ceiling failed: %v", err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, smallData) {
		t.Fatal("CONTROL: the small fetch returned the wrong bytes")
	}
	if out, err := runClientAllowErr(t, "swarm", "get", big, "-o", filepath.Join(t.TempDir(), "big.out"), "-peers", peers, "-registry", reg); err == nil {
		t.Fatalf("a 3 MB fetch succeeded past a 1 MB daily ceiling:\n%s", out)
	}
}
