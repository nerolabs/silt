package node

import (
	"context"
	"slices"
	"testing"

	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/ports"
)

// A caretaker that is also fetching the file, for its user, still repairs it. The pieces a repair
// pulls while a fetch wants them go to the fetch's scratch store, and the repair must read them
// there: it used to look only among hosted pieces and give up as "below k" with every survivor
// one hop away.
func TestARepairSucceedsWhileTheNodeFetchesTheSameFile(t *testing.T) {
	r := newConfirmRig(t)
	r.sweep(t)
	r.net.Kill(r.victim.ID())
	leaves := r.m.Leaves()
	r.care.wantWorking(leaves) // as an in-flight NetGet of the file does
	r.sweep(t)
	r.sweep(t)
	if r.care.Stats.RepairFailures != 0 || r.count("stripe repaired") == 0 {
		t.Fatalf("with a fetch running: %d repairs failed, %d stripes repaired", r.care.Stats.RepairFailures, r.count("stripe repaired"))
	}
	r.care.releasePulled(leaves, true)
}

// The user's fetch can also end in the middle of the repair, and it drops its scratch copies then. The
// repair must already hold the bytes it counted as arrived.
func TestARepairSurvivesAFetchThatEndsDuringIt(t *testing.T) {
	r := newConfirmRig(t)
	r.sweep(t)
	r.net.Kill(r.victim.ID())
	r.sweep(t)
	leaves := r.m.Leaves()
	r.care.wantWorking(leaves)
	ended := false
	var watch func()
	watch = func() {
		if len(r.care.workingPulled) >= r.m.K {
			ended = true
			r.care.releasePulled(leaves, true)
			return
		}
		r.sched.AfterFunc(ports.Millisecond, watch)
	}
	r.sched.AfterFunc(0, watch)
	r.sweep(t)
	if !ended {
		t.Fatal("rig: the fetch never ended during the repair, so the test shows nothing")
	}
	if r.care.Stats.RepairFailures != 0 || r.count("stripe repaired") == 0 {
		t.Fatalf("a fetch ended during the repair: %d repairs failed, %d stripes repaired", r.care.Stats.RepairFailures, r.count("stripe repaired"))
	}
}

// A caretaker that does not hold the manifest yet gets one it can keep, even while a user's fetch
// wants the same pieces and has them sent to scratch.
func TestACaretakerKeepsTheManifestWhileTheNodeFetchesTheSameFile(t *testing.T) {
	r := newConfirmRig(t)
	entry, _, _ := r.reg.Lookup(bg(), r.h.Root)
	pieces := manifestPieces(entry)
	for _, id := range pieces {
		r.care.dropHosted(id)
	}
	r.care.wantWorking(pieces) // as an in-flight NetGet of the file does
	r.sweep(t)
	if r.count("repair sweep complete") == 0 {
		t.Fatal("the caretaker's sweep never got past the manifest while a fetch was running")
	}
	r.care.releasePulled(pieces, true)
	if _, err := pipeline.LoadLayout(bg(), r.care.store, entry, r.h.Care()); err != nil {
		t.Fatalf("the caretaker did not keep the manifest: %v", err)
	}
}

// A second care link for the same file with a wrong key must not take the place of the working one.
func TestAWrongCareLinkDoesNotDisableTheRightOne(t *testing.T) {
	for _, wrongFirst := range []bool{true, false} {
		r := newConfirmRig(t)
		right, wrong := r.h.Care(), r.h.Care()
		wrong.LayoutKey[0] ^= 1
		if wrongFirst {
			r.care.Care(r.reg, wrong)
		}
		r.care.Care(r.reg, right)
		r.care.Care(r.reg, wrong)
		if !slices.Contains(r.care.care, right) {
			t.Fatalf("wrong link first=%v: the working care link is gone", wrongFirst)
		}
	}
}

type refusingStore struct{ ports.ChunkStore }

func (refusingStore) Put(context.Context, ports.Chunk) error { return ports.ErrStoreFull }

// "stripe repaired" is what an operator, and the churn test, read as redundancy restored. When no
// node takes the rebuilt pieces the log must not say it.
func TestARebuiltStripeNobodyTookIsNotCalledRepaired(t *testing.T) {
	r := newConfirmRig(t)
	r.sweep(t)
	r.net.Kill(r.victim.ID())
	for _, nd := range r.nodes {
		if nd != r.care {
			nd.store = refusingStore{nd.store}
		}
	}
	r.sweep(t)
	r.sweep(t)
	if r.count("stripe rebuilt") == 0 {
		t.Fatal("rig: nothing was rebuilt, so the test shows nothing")
	}
	if r.count("stripe repaired") != 0 || r.count("stripe rebuilt but not all placed") == 0 {
		t.Fatal("a stripe whose rebuilt pieces no node took was logged as repaired")
	}
}

// Two sweeps must agree before a repair, and they must be two moments in time. A file listed twice
// would be swept twice in one tick.
func TestAFileIsCaredForOnce(t *testing.T) {
	r := newConfirmRig(t)
	r.care.Care(r.reg, r.h.Care())
	r.care.Care(r.reg, r.h.Care())
	if len(r.care.care) != 1 {
		t.Fatalf("the caretaker lists the file %d times", len(r.care.care))
	}
}
