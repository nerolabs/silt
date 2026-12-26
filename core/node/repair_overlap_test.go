package node

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nerolabs/silt/core/erasure"
	"github.com/nerolabs/silt/core/manifest"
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
		r.layout(t) // before Care, whose repair timer never lets the simulator run dry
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
		entry, _, _ := r.reg.Lookup(bg(), r.h.Root)
		if ch, ok := r.care.careHandleThatOpens(entry); !ok || ch != right {
			t.Fatalf("wrong link first=%v: the node judges repairs with the wrong link", wrongFirst)
		}
	}
}

// The same for one piece: found in scratch, it must still be there when its reader's turn comes.
func TestAPieceFoundInScratchIsStillThereWhenItIsRead(t *testing.T) {
	r := newConfirmRig(t)
	c := ports.Chunk{ID: ports.ChunkID(ports.HashBytes([]byte("piece"))), Data: []byte("piece")}
	ids := []ports.ChunkID{c.ID}
	r.care.wantWorking(ids)
	if err := r.care.putPulled(c); err != nil {
		t.Fatal(err)
	}
	read := false
	r.care.fetchFromPolicy(c.ID, nil, gateSoleCandidate, func(ok bool) {
		_, err := (workingStore{r.care}).Get(bg(), c.ID)
		read = ok && err == nil
	})
	r.care.releasePulled(ids, true) // the user's fetch ends first
	r.sched.Run()
	if !read {
		t.Fatal("a piece counted as arrived was gone when it was read")
	}
	if len(r.care.workingWant) != 0 || len(r.care.workingPulled) != 0 {
		t.Fatal("the claim on the piece was never released")
	}
}

// A judge stops fetching at k pieces, and still counts the ones past k that it already holds: the
// fewer it counts, the more it pays for the repair.
func TestAJudgeCountsThePiecesItHolds(t *testing.T) {
	r := newConfirmRig(t)
	var others []shardRef
	for _, ref := range storedShards(r.layout(t), erasure.DefaultParams) {
		if ref.stripe != 0 || ref.pos == 15 {
			continue
		}
		others = append(others, ref)
		for _, nd := range r.nodes {
			if c, err := nd.store.Get(bg(), ref.id); err == nil {
				if err := r.care.store.Put(bg(), c); err != nil {
					t.Fatal(err)
				}
				break
			}
		}
	}
	got := 0
	r.care.fetchSurvivors(r.h.Root, erasure.DefaultParams.K, others, func(_ map[int][]byte, reachable int) { got = reachable })
	r.sched.Run()
	if got != 15 || len(others) != 15 {
		t.Fatalf("the judge counted %d of the %d pieces it holds", got, len(others))
	}
}

// A caretaker whose pledge is full can't keep the manifest, and must not go on as though it had.
func TestAManifestTheStoreRefusesIsNotKept(t *testing.T) {
	r := newConfirmRig(t)
	entry, _, _ := r.reg.Lookup(bg(), r.h.Root)
	for _, id := range manifestPieces(entry) {
		r.care.dropHosted(id)
	}
	r.care.store = refusingStore{r.care.store}
	var err error
	r.care.fetchManifestToKeep(entry, func(e error) { err = e })
	r.sched.Run()
	if !errors.Is(err, ports.ErrStoreFull) {
		t.Fatalf("got %v, want the store's refusal", err)
	}
}

func (r *confirmRig) layout(t *testing.T) *manifest.Layout {
	t.Helper()
	entry, _, _ := r.reg.Lookup(bg(), r.h.Root)
	r.care.fetchManifestToKeep(entry, func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	})
	r.sched.Run()
	l, err := pipeline.LoadLayout(bg(), r.care.store, entry, r.h.Care())
	if err != nil {
		t.Fatal(err)
	}
	return l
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
