package e2e

import (
	"regexp"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// TestAnEqualHeightReorgIsPersisted: a replica whose head is replaced at the same height (a reorg
// that adds no block) saves the new head, so a restart loads it rather than the dropped block.
//
// The fixture is the one place an equal-height reorg still happens by design: a follower, which
// keeps fork-choice (height, then the lower head hash), watching two trusted validators that each
// committed their own first block. The follower first follows only the validator with the higher
// head hash, then restarts following both, reorgs onto the lower hash at the same height, and is
// stopped. Its store must hold the lower hash. Before the fix the catch-up save ran only when
// blocks were added, so the store kept the dropped block and a restart brought the old fork back.
func TestAnEqualHeightReorgIsPersisted(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA, idB := identity.FromSeed(5231).NodeID().String(), identity.FromSeed(5232).NodeID().String()
	pA, pB := reservePort(t), reservePort(t)
	sA, sB := t.TempDir(), t.TempDir()
	a := startDaemon(t, "reorg-A", trustedArgs(pA, sA, "5231", "-bootstrap", idB+"@"+pB)...)
	b := startDaemon(t, "reorg-B", trustedArgs(pB, sB, "5232", "-bootstrap", idA+"@"+pA)...)
	hA := a.waitFor(t, reOwnFirstCommit, 90*time.Second)[1]
	hB := b.waitFor(t, reOwnFirstCommit, 90*time.Second)[1]
	if hA == hB {
		t.Fatalf("setup: both validators committed the same first block %s", hA)
	}
	// The low validator stops, so the follower's first sync can only see the high one.
	high, low := hA, hB
	highAddr, lowID, lowPort, lowStore, lowSeed, lowD := idA+"@"+pA, idB, pB, sB, "5232", b
	if hB > hA {
		high, low = hB, hA
		highAddr, lowID, lowPort, lowStore, lowSeed, lowD = idB+"@"+pB, idA, pA, sA, "5231", a
	}
	lowD.cmd.Process.Kill()
	_ = lowD.wait()

	store := t.TempDir()
	follower := func(name string, boot string) *daemon {
		return startDaemon(t, name, "-listen", "127.0.0.1:0", "-store", store, "-economy",
			"-min-rep", "0", "-join", "-bootstrap", boot,
			"-capacity", "1G", "-mdns=false", "-id-seed", "5233")
	}
	f := follower("reorg-follower", highAddr)
	if _, err := f.waitForErr(t, regexp.MustCompile(`chain: saved \d+ block\(s\) \[catch-up\] head=1:`+high), 90*time.Second); err != nil {
		t.Fatalf("%v\n%s", err, f.out.dump())
	}
	f.cmd.Process.Kill()
	_ = f.wait()
	if got := storeHead(t, store); got != high {
		t.Fatalf("setup: the follower's store holds %s, want the higher hash %s", got, high)
	}

	// The low validator returns on its own chain, and the follower restarts seeing both.
	startDaemon(t, "reorg-low-again", trustedArgs(lowPort, lowStore, lowSeed, "-bootstrap", highAddr)...).waitFor(t, rePeer, 20*time.Second)
	g := follower("reorg-follower-both", highAddr+","+lowID+"@"+lowPort)
	// The reorg replaces the head at height 1 and adds no block; the save that records it is the fix.
	if _, err := g.waitForErr(t, regexp.MustCompile(`chain: saved \d+ block\(s\) \[catch-up\] head=1:`+low), 120*time.Second); err != nil {
		t.Fatalf("%v\n%s", err, g.out.dump())
	}
	g.cmd.Process.Kill()
	_ = g.wait()
	if got := storeHead(t, store); got != low {
		t.Fatalf("after the reorg the store holds %s, want the adopted head %s: a restart would load the dropped block", got, low)
	}
}
