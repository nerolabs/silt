package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/ports"
)

// A peer that stops counts as known for ever, and as heard recently only until the window passes.
func TestHeardRecentlyForgetsAPeerThatStopped(t *testing.T) {
	var id, stayed, left ports.NodeID
	id[0], stayed[0], left[0] = 1, 2, 3
	sched := simclock.New()
	n := New(id, DefaultConfig(), sched, simnet.New(sched, 9, simnet.DefaultConfig()).Endpoint(id), memstore.New())
	hear := func(from ports.NodeID) {
		n.handle(from, ports.Message{Kind: ports.MsgFindNode, CapUsed: 1, CapTotal: 2})
	}

	hear(stayed)
	hear(left)
	if est := n.EstimateNetwork(); est.KnownPeers != 2 || est.HeardRecently != 2 {
		t.Fatalf("both peers just reported: %+v", est)
	}
	sched.RunUntil(sched.Now() + ports.Time(heardRecentlyWindow) + 1)
	hear(stayed)
	if est := n.EstimateNetwork(); est.KnownPeers != 2 || est.HeardRecently != 1 {
		t.Fatalf("only one peer reported inside the window: %+v", est)
	}
}
