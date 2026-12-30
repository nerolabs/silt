package tcpnet_test

import (
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// lossyFirstConn forwards to target, except that its first swallow connections are accepted and
// never answered: what a client sees when the packets of its first handshake are lost.
func lossyFirstConn(t *testing.T, target string, swallow int32) (addr string, seen *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	seen = new(atomic.Int32)
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			if seen.Add(1) <= swallow {
				go func() { io.Copy(io.Discard, in); in.Close() }()
				continue
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer out.Close()
				go func() { io.Copy(out, in); out.Close() }()
				io.Copy(in, out)
			}()
		}
	}()
	return l.Addr().String(), seen
}

// ONE LOST CONNECTION ATTEMPT DOES NOT CUT A CLIENT OFF FROM THE ONLY PEER IT WAS GIVEN.
//
// A command run with one -peers entry has one way into the network. Its first dial times out and
// the next one would connect. The client's ladder has attempts left, so the join must reach the
// peer. Before, the timed-out dial cooled the peer and dropped it from the table, and every later
// request failed at once with "no peer served the genesis block".
func TestALostFirstDialDoesNotLoseAClientsOnlyPeer(t *testing.T) {
	server := startRealNode(t, 7351, node.DefaultConfig())
	serverID := identity.FromSeed(7351).NodeID()
	addr, seen := lossyFirstConn(t, server.tr.Addr(), 1)

	client := startRealNode(t, 7352, node.SwarmClientConfig())
	client.tr.AddPeer(serverID, addr)
	var found []ports.NodeID
	client.call(t, 30*time.Second, func(done func()) {
		client.nd.Bootstrap([]ports.NodeID{serverID}, func() {
			client.nd.IterativeFindNode(serverID, func(ids []ports.NodeID) { found = ids; done() })
		})
	})
	if seen.Load() < 2 {
		t.Fatalf("the client dialled its only peer %d time(s): it never tried again", seen.Load())
	}
	if len(found) != 1 || found[0] != serverID {
		t.Fatalf("the client lost its only peer after one failed dial: lookup found %v", found)
	}
}

// AN ONLY PEER THAT IS REALLY GONE IS STILL GIVEN UP ON after one ladder. The next request costs at
// most one more dial (the report of the ladder's last dial may still be on its way), not a ladder.
func TestAClientsOnlyPeerIsGivenUpOnAfterItsLadder(t *testing.T) {
	addr, seen := lossyFirstConn(t, "", 1<<30)
	gone := identity.FromSeed(7362).NodeID()
	cfg := node.SwarmClientConfig()
	client := startRealNode(t, 7361, cfg)
	client.tr.AddPeer(gone, addr)

	posture := time.Duration(node.DeriveFetchPosture(cfg, 0).PerRPC)
	start := time.Now()
	client.call(t, 60*time.Second, func(done func()) { client.nd.Bootstrap([]ports.NodeID{gone}, done) })
	if took := time.Since(start); took > posture+2*time.Second {
		t.Fatalf("the join took %v; one ladder is %v", took, posture)
	}
	if n := seen.Load(); n < 2 || n > int32(cfg.RequestRetries)+1 {
		t.Fatalf("the ladder dialled the peer %d times, want 2 to %d", n, cfg.RequestRetries+1)
	}
	var err error
	start = time.Now()
	client.call(t, 30*time.Second, func(done func()) {
		client.nd.FetchNetworkIdentity([]ports.NodeID{gone}, func(_ node.PeerNetwork, e error) { err = e; done() })
	})
	if took := time.Since(start); err == nil || took > 3500*time.Millisecond {
		t.Fatalf("the next request to a peer given up on moments ago ran another ladder: err=%v after %v", err, took)
	}
}
