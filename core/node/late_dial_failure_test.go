package node

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/ports"
)

// TestLateDialFailureCoolsThePeer: a request to a departed host times out, and the transport's
// report that the dial failed arrives after that, for a request no longer pending. The report
// still cools the peer, so the next request to it fails at once instead of dialling the dead
// address again. A failed delivery that matches no request this node sent changes nothing.
func TestLateDialFailureCoolsThePeer(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	me, gone, other := identity.FromSeed(951), identity.FromSeed(952), identity.FromSeed(953)
	cfg := DefaultConfig()
	cfg.RequestRetries = 0
	n := New(me.NodeID(), cfg, sched, net.Endpoint(me.NodeID()), memstore.New())
	New(gone.NodeID(), DefaultConfig(), sched, net.Endpoint(gone.NodeID()), memstore.New())
	net.Kill(gone.NodeID()) // departed: frames to it vanish, and the request times out

	ask := func(to ports.NodeID) error {
		var got error
		done := false
		n.request(to, ports.Message{Kind: ports.MsgFindNode}, func(_ ports.Message, err error) { got, done = err, true })
		sched.Run()
		if !done {
			t.Fatal("the request never finished")
		}
		return got
	}

	if err := ask(gone.NodeID()); !errors.Is(err, ErrTimeout) {
		t.Fatalf("premise: a request to a host that is gone times out, got %v", err)
	}
	rid := n.rid
	n.onUndeliverable(ports.Undeliverable{To: gone.NodeID(), RID: rid, Kind: ports.MsgFindNode, Err: errors.New("dial tcp: i/o timeout")})

	sent := n.Stats.QueriesSent
	if err := ask(gone.NodeID()); !errors.Is(err, ErrPeerUnreachable) {
		t.Fatalf("after a late dial failure the next request must fail at once, got %v", err)
	}
	if n.Stats.QueriesSent != sent {
		t.Fatal("the next request dialled the dead address again")
	}

	// A report that matches no request this node sent (a reply it could not deliver) cools nothing.
	n.onUndeliverable(ports.Undeliverable{To: other.NodeID(), RID: rid + 100, Kind: ports.MsgFindNodeReply, Err: errors.New("dial tcp: i/o timeout")})
	if _, cooled := n.refusedUntil[other.NodeID()]; cooled {
		t.Fatal("an undelivered frame that was not this node's request cooled the peer")
	}
}
