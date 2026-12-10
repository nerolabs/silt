package e2e

import (
	"errors"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

var (
	reTrustedHasPeers = regexp.MustCompile(`a trusted network \(-min-rep 0\) runs exactly one validator, so a trusted validator takes no -quorum and no -attesters`)
	reOtherValidator  = regexp.MustCompile(`consensus: another validator ([0-9a-f]{64}) is proposing on this network`)
	reNamesAnother    = regexp.MustCompile(`this trusted network's genesis names another validator`)
	rePeersServeOther = regexp.MustCompile(`genesis: REFUSING TO START — this node's chain is .*, but its -bootstrap peers serve`)
	reOwnFirstCommit  = regexp.MustCompile(`chain: saved \d+ block\(s\) \[commit\] head=1:([0-9a-f]{64})`)
	reTrustedLine     = regexp.MustCompile(`consensus: trusted self-commit`)
	reReorged         = regexp.MustCompile(`adopted a competing fork`)
	reStatusHead      = regexp.MustCompile(`head hash:\s+([0-9a-f]{64})`)
)

// trustedArgs is a trusted validator's command line: -min-rep 0, -quorum 0, no -attesters.
func trustedArgs(listen, store, seed string, extra ...string) []string {
	return append([]string{"-listen", listen, "-store", store, "-validator",
		"-min-rep", "0", "-quorum", "0", "-bond", "8M", "-capacity", "1G", "-mdns=false", "-id-seed", seed}, extra...)
}

// trustedRefused starts a daemon that must refuse the one-validator rule and exit non-zero before
// it becomes a peer.
func trustedRefused(t *testing.T, name string, args ...string) {
	t.Helper()
	d := startDaemon(t, name, args...)
	if _, err := d.waitForErr(t, reTrustedHasPeers, 20*time.Second); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, d.out.dump())
	}
	var ee *exec.ExitError
	if err := d.wait(); !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("%s: the daemon must exit non-zero, got %v\n%s", name, err, d.out.dump())
	}
	if m := d.out.find(rePeer); m != nil {
		t.Fatalf("%s: the daemon became a peer before refusing: %q", name, m[0])
	}
}

// storeHead is the head hash `silt chain-status` reads from a stopped daemon's store.
func storeHead(t *testing.T, store string) string {
	t.Helper()
	out, _ := runClientAllowErr(t, "chain-status", "-store", store)
	m := reStatusHead.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("chain-status shows no head:\n%s", out)
	}
	return m[1]
}

// TestTrustedValidatorRefusesAQuorumOrAttesters: a trusted validator runs alone, so one whose
// flags name a quorum (explicit, or the default 3 left in place) or attesters is refused when it
// mints a network, when it -joins a running one, and when it restarts on a store that holds a
// chain. Controls: the founder with -quorum 0 and no -attesters mints and runs, and restarts on
// its own store with the same flags.
func TestTrustedValidatorRefusesAQuorumOrAttesters(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	other := identity.FromSeed(5203).NodeID().String()
	base := []string{"-validator", "-min-rep", "0", "-capacity", "1G", "-mdns=false"}

	// MINT: an explicit quorum, the default quorum, and attesters.
	trustedRefused(t, "one-mint-quorum", append([]string{"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-id-seed", "5201", "-quorum", "1"}, base...)...)
	trustedRefused(t, "one-mint-default-quorum", append([]string{"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-id-seed", "5201"}, base...)...)
	trustedRefused(t, "one-mint-attesters", append([]string{"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-id-seed", "5201", "-quorum", "0", "-attesters", other}, base...)...)

	// CONTROL: the founder mints and runs.
	store := t.TempDir()
	a := startDaemon(t, "one-founder", trustedArgs("127.0.0.1:0", store, "5202")...)
	peer := a.waitFor(t, rePeer, 20*time.Second)
	a.waitFor(t, reTrustedLine, 20*time.Second)

	// JOIN: a validator joining the running trusted network names attesters.
	trustedRefused(t, "one-join-attesters", append([]string{"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-id-seed", "5203",
		"-join", "-bootstrap", peer[1] + "@" + peer[2], "-attesters", a.out.find(rePeer)[1]}, base...)...)

	// RESTART on the founder's store with a quorum, then with attesters.
	a.cmd.Process.Kill()
	_ = a.wait()
	trustedRefused(t, "one-restart-quorum", append([]string{"-listen", "127.0.0.1:0", "-store", store, "-id-seed", "5202", "-quorum", "1"}, base...)...)
	trustedRefused(t, "one-restart-attesters", append([]string{"-listen", "127.0.0.1:0", "-store", store, "-id-seed", "5202", "-quorum", "0", "-attesters", other}, base...)...)

	// CONTROL: the same store restarts with the founder's own flags.
	r := startDaemon(t, "one-restart-ok", trustedArgs("127.0.0.1:0", store, "5202")...)
	r.waitFor(t, reTrustedLine, 20*time.Second)
	r.waitFor(t, rePeer, 20*time.Second)
}

// refusedWith starts a daemon that must print re and exit non-zero before it becomes a peer.
func refusedWith(t *testing.T, name string, re *regexp.Regexp, args ...string) {
	t.Helper()
	d := startDaemon(t, name, args...)
	if _, err := d.waitForErr(t, re, 20*time.Second); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, d.out.dump())
	}
	var ee *exec.ExitError
	if err := d.wait(); !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("%s: the daemon must exit non-zero, got %v\n%s", name, err, d.out.dump())
	}
	if m := d.out.find(rePeer); m != nil {
		t.Fatalf("%s: the daemon became a peer before refusing: %q", name, m[0])
	}
}

// TestASecondTrustedValidatorIsRefused: a trusted network's genesis names its one validator, so a
// second validator cannot run on it. One that -joins the running network is refused (the genesis
// names another validator), and one that founds its own network and bootstraps to the first is
// refused too: its genesis names itself, so it is a different network. The first validator keeps
// its chain, reorgs nothing and reports no other validator.
func TestASecondTrustedValidatorIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	sA := t.TempDir()
	a := startDaemon(t, "second-A", trustedArgs("127.0.0.1:0", sA, "5211")...)
	peer := a.waitFor(t, rePeer, 20*time.Second)
	ownA := a.waitFor(t, reOwnFirstCommit, 90*time.Second)[1]
	boot := peer[1] + "@" + peer[2]

	refusedWith(t, "second-B-join", reNamesAnother, trustedArgs("127.0.0.1:0", t.TempDir(), "5212", "-join", "-bootstrap", boot)...)
	refusedWith(t, "second-B-found", rePeersServeOther, trustedArgs("127.0.0.1:0", t.TempDir(), "5212", "-bootstrap", boot)...)

	a.cmd.Process.Kill()
	_ = a.wait()
	if m := a.out.find(reReorged); m != nil {
		t.Fatalf("A reorged: %q", m[0])
	}
	if m := a.out.find(reOtherValidator); m != nil {
		t.Fatalf("A reported another validator, but none ran on its network: %q", m[0])
	}
	if got := storeHead(t, sA); got != ownA {
		t.Fatalf("A's head is %s, want its own first block %s: its chain changed", got, ownA)
	}
}

// TestOneTrustedValidatorWithFollowersRunsNormally is the control: one trusted validator and two
// followers that -join it. The followers take the validator's chain, and nobody reports another
// validator.
func TestOneTrustedValidatorWithFollowersRunsNormally(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA := identity.FromSeed(5221).NodeID().String()
	a := startDaemon(t, "solo-A", trustedArgs("127.0.0.1:0", t.TempDir(), "5221")...)
	peer := a.waitFor(t, rePeer, 20*time.Second)
	own := a.waitFor(t, reOwnFirstCommit, 90*time.Second)[1]
	boot := peer[1] + "@" + peer[2]
	var fs []*daemon
	for i, seed := range []string{"5222", "5223"} {
		f := startDaemon(t, "solo-follower-"+seed, "-listen", "127.0.0.1:0", "-store", t.TempDir(), "-economy",
			"-min-rep", "0", "-join", "-bootstrap", boot, "-attesters", idA, "-capacity", "1G", "-mdns=false", "-id-seed", seed)
		f.waitFor(t, regexp.MustCompile(`chain: saved \d+ block\(s\) \[catch-up\] head=1:`+own), 90*time.Second)
		fs = append(fs, f)
		_ = i
	}
	for _, d := range append(fs, a) {
		if m := d.out.find(reOtherValidator); m != nil {
			t.Fatalf("%s reported another validator on a one-validator network: %q", d.name, m[0])
		}
		if m := d.out.find(reReorged); m != nil {
			t.Fatalf("%s reorged on a one-validator network: %q", d.name, m[0])
		}
	}
}
