package tcpnet_test

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// blackholeAddr is an address in TEST-NET-1 (RFC 5737): nothing answers a connect to it, so a
// dial times out, as a dial to a host that has left the network does. The test is skipped where
// the host refuses or rejects it at once instead (no route), since then it tests nothing.
func blackholeAddr(t *testing.T) string {
	t.Helper()
	const addr = "192.0.2.1:4001"
	_, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Skipf("a dial to %s does not time out on this host (%v)", addr, err)
	}
	return addr
}

// A HOST THAT HAS LEFT IS GIVEN UP ON AT ITS FIRST TIMED-OUT DIAL, NOT AFTER ITS WHOLE LADDER.
//
// Its only address (no relay form) answers nothing. The transport reports the dial as final and
// the node does not retry it: the request fails with ErrPeerUnreachable after one dial budget,
// and the next request to that host fails at once without a dial. Before, each request re-dialled
// it on every rung of its ladder, which is what made a fresh fetch after 6 of 16 holders left
// spend 40-55 s on the departed ones.
func TestADepartedHostIsGivenUpOnAtItsFirstTimedOutDial(t *testing.T) {
	addr := blackholeAddr(t)
	cfg := node.DefaultConfig()
	cfg.RequestTimeout = ports.Duration(3 * time.Second) // longer than the 2 s dial budget: the report arrives while pending
	cfg.RequestRetries = 3
	cfg.RequestBackoff = ports.Duration(250 * time.Millisecond)
	b := startRealNode(t, 7331, cfg)
	gone := identity.FromSeed(7332).NodeID()
	b.tr.AddPeer(gone, addr)

	var err error
	start := time.Now()
	b.call(t, 30*time.Second, func(done func()) {
		b.nd.FetchIssuerKey(gone, func(e error) { err = e; done() })
	})
	took := time.Since(start)
	var undeliverable, timeouts int
	b.call(t, 5*time.Second, func(done func()) {
		undeliverable, timeouts = b.nd.Stats.Undeliverable, b.nd.Stats.Timeouts
		done()
	})
	t.Logf("gave up after %v: undeliverable=%d timeouts=%d", took.Round(time.Millisecond), undeliverable, timeouts)
	if !errors.Is(err, node.ErrPeerUnreachable) || undeliverable != 1 || timeouts != 0 {
		t.Fatalf("a departed host must be given up on at its first timed-out dial: err=%v undeliverable=%d timeouts=%d", err, undeliverable, timeouts)
	}
	if took > 2900*time.Millisecond {
		t.Fatalf("the request took %v: it waited past the first dial budget", took)
	}

	start = time.Now()
	b.call(t, 5*time.Second, func(done func()) {
		b.nd.FetchIssuerKey(gone, func(e error) { err = e; done() })
	})
	if !errors.Is(err, node.ErrPeerUnreachable) || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("the next request to a host given up on moments ago must fail at once: err=%v after %v", err, time.Since(start))
	}
}

// THE LATE REPORT. With a request timeout shorter than the dial budget, the attempt times out
// before the transport reports the dial. The report still cools the host, so the request's
// next rung, and the next request, fail at once instead of dialling it again.
func TestALateTimedOutDialStillCoolsTheDepartedHost(t *testing.T) {
	addr := blackholeAddr(t)
	cfg := node.DefaultConfig()
	cfg.RequestTimeout = ports.Duration(1500 * time.Millisecond) // shorter than the 2 s dial budget
	cfg.RequestRetries = 3
	cfg.RequestBackoff = ports.Duration(250 * time.Millisecond)
	b := startRealNode(t, 7341, cfg)
	gone := identity.FromSeed(7342).NodeID()
	b.tr.AddPeer(gone, addr)

	var err error
	start := time.Now()
	b.call(t, 30*time.Second, func(done func()) {
		b.nd.FetchIssuerKey(gone, func(e error) { err = e; done() })
	})
	took := time.Since(start)
	t.Logf("the ladder ended after %v with %v", took.Round(time.Millisecond), err)
	// Without the late report the ladder runs 4 attempts of 1.5 s plus backoffs (about 7.75 s).
	if took > 5*time.Second {
		t.Fatalf("the ladder took %v: the late dial failure did not cool the host", took)
	}
	start = time.Now()
	b.call(t, 5*time.Second, func(done func()) {
		b.nd.FetchIssuerKey(gone, func(e error) { err = e; done() })
	})
	if !errors.Is(err, node.ErrPeerUnreachable) || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("the next request must fail at once: err=%v after %v", err, time.Since(start))
	}
}
