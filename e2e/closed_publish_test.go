package e2e

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	rePublishKey  = regexp.MustCompile(`(?m)^publish-key: (\S+)$`)
	reTokenIssuer = regexp.MustCompile(`(?m)^token-issuer: ([0-9a-f]+)$`)
	reEndorsed    = regexp.MustCompile(`publish tokens: publishing is closed to this network's 1 token issuers`)
)

// TestClosedPublishCarriesIssuerEndorsementsOverTCP: on a strict closed-publishing network whose
// genesis pins its issuer's keys (the Flixz/Aslan shape), `silt swarm add` gathers the issuer's
// endorsement beside its token, and the entry commits over real TCP: the whole path, from
// `silt id -publish-key` to the founder's genesis flags to the publisher's gather. The unit tests
// hold each refusal; core/chain TestEndorsedEntriesOnBothPaths is the refusal of an entry without
// them.
func TestClosedPublishCarriesIssuerEndorsementsOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	storeA := t.TempDir()
	idOut := runClient(t, "id", "-store", storeA, "-id-seed", "1201", "-publish-key")
	pk, issuer := rePublishKey.FindStringSubmatch(idOut), reTokenIssuer.FindStringSubmatch(idOut)
	if pk == nil || issuer == nil {
		t.Fatalf("silt id -publish-key must print the publish key and the token-issuer ID:\n%s", idOut)
	}

	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", storeA,
		"-serve-registry", "127.0.0.1:0",
		"-validator", "-quorum", "0", "-min-rep", "0",
		"-strict-payloads", "-token-issuers", issuer[1], "-token-issuer-keys", pk[1],
		"-capacity", "1G", "-mdns=false", "-id-seed", "1201")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	a.waitFor(t, reEndorsed, 20*time.Second)
	bootstrapA := peer[1] + "@" + peer[2]
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]
	for i, name := range []string{"B", "C"} {
		d := startDaemon(t, name,
			"-listen", "127.0.0.1:0", "-store", t.TempDir(),
			"-bootstrap", bootstrapA, "-capacity", "1G", "-mdns=false",
			"-id-seed", fmt.Sprintf("%d", 1202+i))
		d.waitFor(t, reBootstrap, 20*time.Second)
	}

	src := filepath.Join(t.TempDir(), "closed.bin")
	want := make([]byte, 256<<10)
	rand.New(rand.NewSource(0x1201)).Read(want)
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}
	out := runClient(t, "swarm", "add", src, "-peers", bootstrapA, "-registry", regRef, "-chunk-size", "65536")
	if reLink.FindString(strings.TrimSpace(out)) == "" {
		t.Fatalf("swarm add printed no silt link:\n%s", out)
	}
	a.waitFor(t, reCommitted, 20*time.Second)
}
