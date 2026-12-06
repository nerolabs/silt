package e2e

import (
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	rePublishKeysOnChain = regexp.MustCompile(`publish keys: committed on chain`)
	reOwnKeyCommitted    = regexp.MustCompile(`publish keys: this node's key is committed`)
)

// TestOpenStrictPublishUsesOnlyCommittedKeysOverTCP: on a strict network that names no token
// issuers, the validator registers its publish key on chain, and `silt swarm add`, a chainless
// client, learns the committed key with the signer list, blinds against it, and the entry commits
// over real TCP. The unit tests hold each refusal: core/chain TestATokenCountsOnlyUnderACommittedKey
// (validator, cold-cache follower and floor box) and core/node
// TestAPublisherBlindsOnlyAgainstTheCommittedKey (a served key that is not the committed one).
func TestOpenStrictPublishUsesOnlyCommittedKeysOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0",
		"-validator", "-quorum", "0", "-min-rep", "0",
		"-strict-payloads", "-require-tokens", "1",
		"-capacity", "1G", "-mdns=false", "-id-seed", "1301")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	a.waitFor(t, rePublishKeysOnChain, 20*time.Second)
	bootstrapA := peer[1] + "@" + peer[2]
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]
	// No publish can carry a valid token before a key is committed, so the validator proposes its
	// own registration first.
	a.waitFor(t, reOwnKeyCommitted, 30*time.Second)

	src := filepath.Join(t.TempDir(), "open.bin")
	want := make([]byte, 64<<10)
	rand.New(rand.NewSource(0x1301)).Read(want)
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}
	out := runClient(t, "swarm", "add", src, "-peers", bootstrapA, "-registry", regRef, "-chunk-size", "65536")
	if reLink.FindString(strings.TrimSpace(out)) == "" {
		t.Fatalf("swarm add printed no silt link:\n%s", out)
	}
	a.waitFor(t, reCommitted, 30*time.Second)
}
