package e2e

import (
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// The two ValidateProposal defences of, proven over the REAL WIRE: an honest
// validator, on receiving a proposal, refuses to attest it if the proposer signature
// is forged (forged-block→reject) or the proposer lacks a qualifying bond
// (low-bond→reject). Both are single-message exchanges — the honest node replies
// "won't attest", which the red-team daemon observes and reports.

// rejectVal is a trusted validator (-min-rep 0, -quorum 0): a forged signature is refused in every
// mode. -strict-payloads=false keeps it from registering a publish key, so no block is ever
// committed and the forger's block, built on the genesis, chains to the target's head: the
// signature is then the only thing wrong with it.
func rejectVal(store string, extra ...string) []string {
	return append([]string{
		"-listen", "127.0.0.1:0", "-store", store, "-validator",
		"-min-rep", "0", "-quorum", "0", "-strict-payloads=false",
		"-bond", "8M", "-bond-audit", "1s",
		"-capacity", "1G", "-mdns=false",
	}, extra...)
}

// TestForgedBlockRejectedOverTCP: a validator proposes a block whose proposer signature
// has been corrupted; the honest target's ValidateProposal verify fails and it refuses
// to attest — over real TCP.
func TestForgedBlockRejectedOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA := identity.FromSeed(8001).NodeID().String()

	storeA := t.TempDir()
	a := startDaemon(t, "A(honest)", rejectVal(storeA, "-id-seed", "8001", "-log", "debug")...)
	pa := a.waitFor(t, rePeer, 20*time.Second)
	bootA := pa[1] + "@" + pa[2]

	f := startDaemon(t, "F(forger)", rejectVal(t.TempDir(),
		"-bootstrap", bootA, "-forge-block", idA, "-id-seed", "8002")...)
	f.waitFor(t, reBootstrap, 20*time.Second)

	// The forger reports that the honest validator refused its forged proposal.
	f.waitFor(t, regexp.MustCompile(`forge-block proposal correctly REJECTED by `+idA), 30*time.Second)
	// ...and the refusal is the signature, not something incidental (a wrong parent, a second
	// validator on a trusted network).
	waitForInLog(t, filepath.Join(storeA, "debug.log"),
		regexp.MustCompile(`gather/prepare: REJECTED \(ValidateProposal\).*reason="?chain: bad signature: proposer`), 30*time.Second)
	if m := a.out.find(reOtherValidator); m != nil {
		t.Fatalf("a forged block was reported as another validator: %q", m[0])
	}
}

// TestLowBondProposerRejectedObjectiveOverTCP is the low-bond drill under objective
// consensus, the posture the field runs. An honest validator refuses to start with a
// bond below -min-bond, so the adversary flag -lowbond-propose lifts that start-up
// refusal for the adversary alone: it joins with a 1M bond under a 4M minimum and a
// fresh identity, so it can never qualify, and its well-formed proposal must be
// refused by the honest anchor whatever the timing.
func TestLowBondProposerRejectedObjectiveOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA := identity.FromSeed(8101).NodeID().String()
	idB := identity.FromSeed(8102).NodeID().String()
	objective := func(store, seed string, extra ...string) []string {
		return append([]string{
			"-listen", "127.0.0.1:0", "-store", store, "-validator",
			"-min-bond", "4M", "-mature-validators", "2",
			"-anchors", idA + "," + idB, "-quorum", "1",
			"-min-bond-floor", "0", "-bond-audit", "1s",
			"-capacity", "1G", "-mdns=false", "-id-seed", seed,
		}, extra...)
	}
	storeA := t.TempDir()
	a := startDaemon(t, "A(anchor)", objective(storeA, "8101", "-bond", "8M", "-attesters", idB, "-log", "debug")...)
	pa := a.waitFor(t, rePeer, 20*time.Second)
	bootA := idA + "@" + pa[2]
	b := startDaemon(t, "B(anchor)", objective(t.TempDir(), "8102", "-bond", "8M", "-bootstrap", bootA)...)
	b.waitFor(t, reBootstrap, 20*time.Second)

	l := startDaemon(t, "L(low-bond)", objective(t.TempDir(), "8103",
		"-bond", "1M", "-bootstrap", bootA, "-lowbond-propose", idA)...)
	l.waitFor(t, regexp.MustCompile(`lowbond-propose proposal correctly REJECTED by `+idA), 60*time.Second)
	// ...and the refusal is the launch-set rule, not something incidental: the drill builds its
	// block at A's head (it waits for that), so a wrong parent cannot be the reason.
	waitForInLog(t, filepath.Join(storeA, "debug.log"),
		regexp.MustCompile(`gather/prepare: REJECTED \(ValidateProposal\).*is not a launch anchor`), 30*time.Second)
}
