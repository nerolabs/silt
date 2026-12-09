package tcpnet_test

import (
	"sync"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/eventloop"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/tcpnet"
	"github.com/nerolabs/silt/adapters/walltime"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// A PEER THAT IS STILL STARTING IS REACHED ON THE REQUEST'S RETRIES.
//
// A refused port is final for a peer that is down, but not for one that is starting: its process
// has not bound its port yet, and in a moment it will. That is what a whole-swarm restart looks
// like (the cross-NAT restart drill, integration/nat with RESTART=1): a node came up before its
// relay was listening, its bootstrap FindNode and its reprovide AddProvider to the relay were
// refused, and both were failed at once, so the node announced nothing and its content stayed
// undiscoverable. So a refusal ends the attempt at once, and the request retries on its ladder.
// CONTROL: the same peer, listening from the start, is reached on the first attempt.
func TestAPeerThatIsStillStartingIsReachedOnTheRequestsRetries(t *testing.T) {
	join := func(delay time.Duration) (inTable bool, took time.Duration) {
		addr := refusedAddr(t)
		lateIdent := identity.FromSeed(7332)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(delay)
			loop := eventloop.New()
			go loop.Run()
			tr, err := tcpnet.New(loop, lateIdent, addr)
			if err != nil {
				t.Error(err)
				return
			}
			// The node is built on its loop: the joiner is already re-dialling this address, so a
			// frame can arrive while node.New is still setting the transport's handler.
			built := make(chan struct{})
			loop.Post("build", func() {
				node.New(lateIdent.NodeID(), daemonRequestConfig(), walltime.New(loop), tr, memstore.New())
				close(built)
			})
			<-built
			t.Cleanup(func() {
				tr.Close()
				loop.Stop()
			})
		}()
		if delay == 0 {
			wg.Wait()
		}
		b := startRealNode(t, 7331, daemonRequestConfig())
		b.tr.AddPeer(lateIdent.NodeID(), addr)
		start := time.Now()
		b.call(t, 30*time.Second, func(done func()) {
			b.nd.Bootstrap([]ports.NodeID{lateIdent.NodeID()}, done)
		})
		took = time.Since(start)
		wg.Wait()
		b.call(t, 5*time.Second, func(done func()) {
			for _, id := range b.nd.Table().Closest(lateIdent.NodeID(), 8) {
				inTable = inTable || id == lateIdent.NodeID()
			}
			done()
		})
		return inTable, took
	}
	if in, _ := join(0); !in {
		t.Fatal("CONTROL: a peer listening from the start must be in the table after the join")
	}
	in, took := join(400 * time.Millisecond)
	t.Logf("the join to a peer that started 400 ms late took %v", took.Round(time.Millisecond))
	if !in {
		t.Fatal("a peer whose port refused only while it was starting must be reached on the request's retries, not failed at once and dropped")
	}
}
