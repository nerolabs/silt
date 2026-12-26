package e2e

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// TestAFollowerNodesUIPublishCarriesAToken: a follower, and a storage node with no chain, each
// publish through their own web UI. A non-validator -economy node follows the chain as a
// non-voting replica, and only a validator sets the token requirement on its chain, so the
// follower's replica reports quorum 0. The web UI trusted that 0 and published with no token,
// which the validators refused ("entry has no publish token (required)") — found by the cloud
// sheet's 11-unlinkability row whenever ECONOMY=1 made store-1 a follower.
var regexpFollowing = regexp.MustCompile(`chain: FOLLOWING`)

func TestAFollowerNodesUIPublishCarriesAToken(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	ids := []string{identity.FromSeed(9881).NodeID().String(), identity.FromSeed(9882).NodeID().String(), identity.FromSeed(9883).NodeID().String()}
	anchors := strings.Join(ids, ",")
	others := func(i int) string {
		var o []string
		for j, id := range ids {
			if j != i {
				o = append(o, id)
			}
		}
		return strings.Join(o, ",")
	}
	val := func(i int, extra ...string) []string {
		return append([]string{"-id-seed", fmt.Sprint(9881 + i), "-listen", "127.0.0.1:0", "-store", t.TempDir(), "-mdns=false",
			"-validator", "-anchors", anchors, "-attesters", others(i), "-mature-validators", "3", "-quorum", "2",
			"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M", "-capacity", "1G"}, extra...)
	}
	a := startDaemon(t, "fol-A", val(0, "-serve-registry", "127.0.0.1:0")...)
	peer := a.waitFor(t, rePeer, 30*time.Second)
	bootA := peer[1] + "@" + peer[2]
	reg := a.waitFor(t, reRegistry, 30*time.Second)[1]
	for i := 1; i < 3; i++ {
		d := startDaemon(t, fmt.Sprintf("fol-%c", 'A'+i), val(i, "-bootstrap", bootA)...)
		d.waitFor(t, rePeer, 30*time.Second)
	}
	// The follower JOINS the validators' network (adopting its genesis). Started from its own flags
	// it minted a different genesis, and a publish token is bound to its network, so its UI bound
	// tokens to a network the validators are not on.
	f := startDaemon(t, "follower",
		"-id-seed", "9889", "-listen", "127.0.0.1:0", "-store", t.TempDir(), "-mdns=false",
		"-join", "-anchors", anchors, "-economy", "-bootstrap", bootA, "-registry", reg,
		"-capacity", "1G", "-ui", "127.0.0.1:0")
	f.waitFor(t, regexpFollowing, 60*time.Second)
	publishThroughUI(t, "follower", f)

	// A plain storage node keeps no chain and serves no genesis, so the publish client that joins
	// through it learned no network, bound no token, and every publish from its page failed.
	st := startDaemon(t, "storage",
		"-id-seed", "9890", "-listen", "127.0.0.1:0", "-store", t.TempDir(), "-mdns=false",
		"-join", "-bootstrap", bootA, "-registry", reg, "-capacity", "1G", "-ui", "127.0.0.1:0")
	publishThroughUI(t, "storage node", st)
}

// publishThroughUI publishes a file through d's web UI until it commits, and fails if the UI ever
// sends it without a token.
func publishThroughUI(t *testing.T, who string, d *daemon) {
	t.Helper()
	ui := d.waitFor(t, reUI, 20*time.Second)
	base, token := "http://"+ui[1], ui[2]

	payload := []byte(strings.Repeat(who, 4096))
	var last string
	deadline := time.Now().Add(150 * time.Second)
	for time.Now().Before(deadline) {
		status, body, err := uiPublish(base, token, "f.bin", payload)
		if err == nil && status == http.StatusOK && strings.Contains(body, "silt:v1:") {
			return
		}
		last = fmt.Sprintf("status=%d err=%v body=%s", status, err, body)
		if strings.Contains(body, "no publish token") {
			t.Fatalf("the %s's UI published with no token: %s", who, last)
		}
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("the %s's UI publish never committed: %s\n%s", who, last, d.out.dump())
}
