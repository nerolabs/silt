package tcpnet_test

import (
	"errors"
	"net"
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

// startRealNode runs a node on its own loop over real TCP on loopback.
func startRealNode(t *testing.T, seed int64, cfg node.Config) *realNode {
	t.Helper()
	ident := identity.FromSeed(seed)
	loop := eventloop.New()
	go loop.Run()
	tr, err := tcpnet.New(loop, ident, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	nd := node.New(ident.NodeID(), cfg, walltime.New(loop), tr, memstore.New())
	t.Cleanup(func() {
		tr.Close()
		loop.Stop()
	})
	return &realNode{loop: loop, tr: tr, nd: nd}
}

// refusedAddr is a loopback address nothing listens on: a dial to it is refused at once.
func refusedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// daemonRequestConfig is the request ladder the daemon runs with (-request-timeout 2s, retries 3,
// backoff 250ms): what a node restarting with warm peers actually waits out.
func daemonRequestConfig() node.Config {
	cfg := node.DefaultConfig()
	cfg.RequestTimeout = ports.Duration(2 * time.Second)
	cfg.RequestRetries = 3
	cfg.RequestBackoff = ports.Duration(250 * time.Millisecond)
	return cfg
}

// A NODE RESTARTING WITH WARM PEERS THAT ARE DOWN BOOTSTRAPS WITHIN ITS BACKOFFS, NOT ITS TIMEOUTS.
//
// Its peers.json names one live peer and two whose ports refuse the connection. Every dial to
// those two fails at once, so each attempt ends at once and the next follows after the backoff:
// the join completes in the ladder's backoffs (250 + 500 + 1000 ms on this ladder). Before, the
// dropped frames left each attempt to wait out its timeout (about 10 s on this ladder, about 20 s
// under netem's loss arm), which is what stalled the seizure drill's restarted holder. The
// backoffs are kept, not skipped, because a refused port also means a peer that is still starting
// (TestAPeerThatIsStillStartingIsReachedOnTheRequestsRetries).
func TestARestartWithDownWarmPeersBootstrapsWithinItsBackoffs(t *testing.T) {
	cfg := daemonRequestConfig()
	live := startRealNode(t, 7301, cfg)
	b := startRealNode(t, 7302, cfg)
	down1, down2 := identity.FromSeed(7303).NodeID(), identity.FromSeed(7304).NodeID()
	b.tr.AddPeer(live.nd.ID(), live.tr.Addr())
	b.tr.AddPeer(down1, refusedAddr(t))
	b.tr.AddPeer(down2, refusedAddr(t))

	start := time.Now()
	b.call(t, 30*time.Second, func(done func()) {
		b.nd.Bootstrap([]ports.NodeID{live.nd.ID(), down1, down2}, done)
	})
	took := time.Since(start)

	var undeliverable, timeouts int
	var table int
	b.call(t, 5*time.Second, func(done func()) {
		undeliverable, timeouts, table = b.nd.Stats.Undeliverable, b.nd.Stats.Timeouts, b.nd.Table().Size()
		done()
	})
	t.Logf("bootstrapped in %v: %d attempts ended at once for want of a path, %d timeouts, table %d", took.Round(time.Millisecond), undeliverable, timeouts, table)
	if took > 3*time.Second {
		t.Fatalf("the join took %v with two refused warm peers: their attempts waited out timeouts instead of ending at once", took)
	}
	if want := 2 * (cfg.RequestRetries + 1); undeliverable != want || timeouts != 0 {
		t.Fatalf("each attempt to both refused peers must end at once, none by timeout: undeliverable=%d (want %d) timeouts=%d", undeliverable, want, timeouts)
	}
	if table < 1 {
		t.Fatal("the join must still reach the live peer")
	}

	// The refused peer is not dialled again at once: a second request fails without a dial.
	var err error
	b.call(t, 5*time.Second, func(done func()) {
		b.nd.FetchIssuerKey(down1, func(e error) { err = e; done() })
	})
	if !errors.Is(err, node.ErrPeerUnreachable) {
		t.Fatalf("a request to a peer refused moments ago must fail at once with ErrPeerUnreachable, got %v", err)
	}
}

// CONTROL: A PEER THAT IS UP BUT DOES NOT ANSWER STILL GETS ITS RETRIES.
//
// Its port accepts the connection and the frame is delivered, so nothing is undeliverable: the
// request times out and is retried on the ladder, as it should be for loss.
func TestALiveButSilentPeerStillGetsItsRetries(t *testing.T) {
	cfg := node.DefaultConfig()
	cfg.RequestTimeout = ports.Duration(300 * time.Millisecond)
	cfg.RequestRetries = 2
	cfg.RequestBackoff = ports.Duration(50 * time.Millisecond)
	silent := startRealNode(t, 7311, cfg)
	silent.tr.SetHandler(func(ports.NodeID, ports.Message) {}) // receives, never answers
	b := startRealNode(t, 7312, cfg)
	b.tr.AddPeer(silent.nd.ID(), silent.tr.Addr())

	var err error
	start := time.Now()
	b.call(t, 30*time.Second, func(done func()) {
		b.nd.FetchIssuerKey(silent.nd.ID(), func(e error) { err = e; done() })
	})
	took := time.Since(start)
	var undeliverable, timeouts int
	b.call(t, 5*time.Second, func(done func()) {
		undeliverable, timeouts = b.nd.Stats.Undeliverable, b.nd.Stats.Timeouts
		done()
	})
	if !errors.Is(err, node.ErrTimeout) || undeliverable != 0 || timeouts != cfg.RequestRetries+1 {
		t.Fatalf("a live, silent peer must be retried to the end of the ladder: err=%v undeliverable=%d timeouts=%d (want %d)", err, undeliverable, timeouts, cfg.RequestRetries+1)
	}
	if took < time.Duration(cfg.RequestRetries+1)*300*time.Millisecond {
		t.Fatalf("the ladder ended after %v, before its %d attempts could time out", took, cfg.RequestRetries+1)
	}
}

// CONTROL: A PEER REACHED ONLY THROUGH A RELAY THAT FAILS IS NOT FAILED AT ONCE.
//
// A relay that cannot splice to its target says nothing final about the peer: a NATed peer that
// has not re-registered after a restart is back within seconds, and the request's retries are what
// reach it (the cross-NAT restart drill, integration/nat with RESTART=1). So that frame drops as before and its request waits
// out its ladder; only the peer's own port refusing is undeliverable.
func TestARelayPathThatFailsStillGetsTheRequestsRetries(t *testing.T) {
	cfg := node.DefaultConfig()
	cfg.RequestTimeout = ports.Duration(300 * time.Millisecond)
	cfg.RequestRetries = 1
	cfg.RequestBackoff = ports.Duration(50 * time.Millisecond)
	b := startRealNode(t, 7322, cfg)
	natted := identity.FromSeed(7323).NodeID()
	relayID := identity.FromSeed(7324).NodeID()
	b.tr.AddPeer(natted, "relay:"+relayID.String()+"@"+refusedAddr(t))

	var err error
	b.call(t, 30*time.Second, func(done func()) {
		b.nd.FetchIssuerKey(natted, func(e error) { err = e; done() })
	})
	var undeliverable, timeouts int
	b.call(t, 5*time.Second, func(done func()) {
		undeliverable, timeouts = b.nd.Stats.Undeliverable, b.nd.Stats.Timeouts
		done()
	})
	if !errors.Is(err, node.ErrTimeout) || undeliverable != 0 || timeouts != cfg.RequestRetries+1 {
		t.Fatalf("a relay-only peer whose relay fails must keep its retries: err=%v undeliverable=%d timeouts=%d", err, undeliverable, timeouts)
	}
}
