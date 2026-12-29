package e2e

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// TestJoinAdoptsTheNetworksRulesFromItsGenesis: a founder starts "Aslan: The Silt Demo Network"
// with non-default rules. A joiner (a follower: a trusted network runs one validator) that types
// only -join, -bootstrap and its own role adopts every
// committed rule from the genesis (name included) and builds the identical genesis block. A wrong
// -expect-network, and a typed genesis flag that disagrees with the network, each refuse to start,
// naming the network. A restart reads the saved genesis without asking any peer.
func TestJoinAdoptsTheNetworksRulesFromItsGenesis(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	const name = "Aslan: The Silt Demo Network"
	a := startDaemon(t, "founder",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator",
		"-min-rep", "0", "-quorum", "0",
		"-bond-label-k", "32", "-epoch-blocks", "64", "-network-name", name,
		"-capacity", "1G", "-mdns=false", "-id-seed", "8501")
	reGenesis := regexp.MustCompile(`genesis: block ([0-9a-f]{64})`)
	founded := a.waitFor(t, reGenesis, 30*time.Second)[1]
	peer := a.waitFor(t, rePeer, 20*time.Second)
	boot := peer[1] + "@" + peer[2]
	tag := founded[:12]

	store := t.TempDir()
	j := startDaemon(t, "joiner",
		// A follower: a trusted network runs one validator, so the joiner keeps a non-voting replica.
		"-listen", "127.0.0.1:0", "-store", store, "-economy", "-min-rep", "0", // trusted, as the founder (node-local)
		"-join", "-bootstrap", boot, "-expect-network", tag,
		"-capacity", "1G", "-mdns=false", "-id-seed", "8502")
	j.waitFor(t, regexp.MustCompile(`join: adopting the rules committed in the genesis of `+regexp.QuoteMeta(name)+` \[`+tag+`\]`), 30*time.Second)
	if got := j.waitFor(t, reGenesis, 30*time.Second)[1]; got != founded {
		t.Fatalf("the joiner built genesis %s, not the network's %s", got, founded)
	}
	j.waitFor(t, reBootstrap, 20*time.Second)

	// A wrong pin refuses, naming the network the peers actually serve.
	out, err := runClientAllowErr(t, "daemon", "-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator",
		"-join", "-bootstrap", boot, "-expect-network", "000000000000", "-mdns=false", "-id-seed", "8503")
	if err == nil || !strings.Contains(out, "not the expected network [000000000000]") || !strings.Contains(out, name) {
		t.Fatalf("a wrong -expect-network did not refuse, naming the network:\n%s", out)
	}
	// A typed genesis flag that disagrees refuses, naming the flag and the committed value.
	out, err = runClientAllowErr(t, "daemon", "-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator",
		"-join", "-bootstrap", boot, "-network-name", "Narnia", "-mdns=false", "-id-seed", "8504")
	if err == nil || !strings.Contains(out, `-network-name=Narnia (the network commits "`+name+`")`) {
		t.Fatalf("a disagreeing genesis flag was not refused:\n%s", out)
	}
	// While the joiner runs, a second process on its store is refused.
	out, err = runClientAllowErr(t, "daemon", "-listen", "127.0.0.1:0", "-store", store, "-economy", "-min-rep", "0",
		"-join", "-expect-network", tag, "-mdns=false", "-id-seed", "8502")
	if err == nil || !strings.Contains(out, "another silt process is already using the store") {
		t.Fatalf("a second daemon on a store in use was not refused:\n%s", out)
	}
	_ = j.cmd.Process.Kill()
	_ = j.wait()
	// A restart reads the saved genesis: no -bootstrap needed, and the pin is checked against it.
	out, err = runClientAllowErr(t, "daemon", "-listen", "127.0.0.1:0", "-store", store, "-economy", "-min-rep", "0",
		"-join", "-expect-network", "111111111111", "-mdns=false", "-id-seed", "8502")
	if err == nil || !strings.Contains(out, "not the expected network [111111111111]") || !strings.Contains(out, tag) {
		t.Fatalf("a restart did not read the saved genesis (%s):\n%s", filepath.Join(store, "joined-genesis.cbor"), out)
	}
}

// TestJoinAdoptsAnObjectiveNetworksDerivedRules: the launch network is objective (bonded), where
// the daemon DERIVES much of its genesis (maturity thresholds, re-proof cadence, epoch, Byzantine
// sizing, operator margin) from whether flags were typed. A joiner that types none of them must
// still build the founder's genesis exactly, and a storage-only joiner must start.
func TestJoinAdoptsAnObjectiveNetworksDerivedRules(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	founderID := identity.FromSeed(8601).NodeID().String()
	a := startDaemon(t, "founder",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator", "-objective",
		"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M",
		"-anchors", founderID+","+identity.FromSeed(8603).NodeID().String(), "-mature-validators", "2", "-quorum", "1",
		"-network-name", "Aslan: The Silt Demo Network",
		"-capacity", "1G", "-mdns=false", "-id-seed", "8601")
	reGenesis := regexp.MustCompile(`genesis: block ([0-9a-f]{64})`)
	founded := a.waitFor(t, reGenesis, 60*time.Second)[1]
	peer := a.waitFor(t, rePeer, 20*time.Second)

	j := startDaemon(t, "joiner",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator", "-bond", "8M",
		"-join", "-bootstrap", peer[1]+"@"+peer[2],
		"-capacity", "1G", "-mdns=false", "-id-seed", "8602")
	if got := j.waitFor(t, reGenesis, 60*time.Second)[1]; got != founded {
		t.Fatalf("the joiner built genesis %s, not the objective network's %s", got, founded)
	}
	// A storage-only joiner registers no bond, so the network's adopted bond floor must not refuse
	// it (it did: the floor check judged -bond on nodes that never bond).
	s := startDaemon(t, "storage",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-join", "-bootstrap", peer[1]+"@"+peer[2],
		"-capacity", "1G", "-mdns=false", "-id-seed", "8604")
	s.waitFor(t, reBootstrap, 30*time.Second)
}

// TestASubFloorValidatorBondStillRefuses: limiting the anti-release floor check to nodes that bond
// (so a storage-only joiner starts) must not let a VALIDATOR start on a bond that earns nothing.
func TestASubFloorValidatorBondStillRefuses(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	out, err := runClientAllowErr(t, "daemon", "-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-validator", "-objective", "-bond", "64M", "-mdns=false", "-id-seed", "8701")
	if err == nil || !strings.Contains(out, "is below the anti-release floor") {
		t.Fatalf("a validator with a sub-floor -bond was not refused:\n%s", out)
	}
}
