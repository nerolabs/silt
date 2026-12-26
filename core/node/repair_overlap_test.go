package node

import (
	"context"
	"testing"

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
