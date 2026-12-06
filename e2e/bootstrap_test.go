package e2e

import (
	"fmt"
	"math/rand"
	"net"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// reservePort returns a loopback address no listener holds, for a daemon to be told to dial (and
// later another to bind). Its port comes from reservedPorts, below every ephemeral range, so no
// outbound connection on this host can take it as its source port between this probe and the
// daemon's bind, which an ephemeral port freed by a probe allowed. Ports are handed out once per
// test binary; one another process holds is skipped.
func reservePort(t *testing.T) string {
	t.Helper()
	for i := 0; i < reservedPortSpan; i++ {
		addr := fmt.Sprintf("127.0.0.1:%d", nextReservedPort())
		l, err := net.Listen("tcp", addr)
		if err != nil {
			continue // held elsewhere
		}
		l.Close()
		return addr
	}
	t.Fatalf("reserve port: every port in %d..%d is held", reservedPortBase, reservedPortBase+reservedPortSpan-1)
	return ""
}

// The ports reservePort hands out: below Linux's ephemeral range (32768 and up by default) and
// macOS's (49152 and up), so only a deliberate bind can hold one.
const (
	reservedPortBase = 20000
	reservedPortSpan = 10000
)

var (
	reservedPortMu   sync.Mutex
	reservedPortNext = -1
)

// nextReservedPort is the next port in the reserved range, starting at a random offset so two test
// binaries on one host rarely walk the same ports, and wrapping.
func nextReservedPort() int {
	reservedPortMu.Lock()
	defer reservedPortMu.Unlock()
	if reservedPortNext < 0 {
		reservedPortNext = rand.Intn(reservedPortSpan)
	}
	p := reservedPortBase + reservedPortNext
	reservedPortNext = (reservedPortNext + 1) % reservedPortSpan
	return p
}

// peekReservedPort is the port nextReservedPort hands out next, without taking it.
func peekReservedPort() int {
	reservedPortMu.Lock()
	defer reservedPortMu.Unlock()
	if reservedPortNext < 0 {
		reservedPortNext = rand.Intn(reservedPortSpan)
	}
	return reservedPortBase + reservedPortNext
}

var reReBootstrap = regexp.MustCompile(`re-bootstrapped: recovered from an empty routing table \((\d+) table entries\)`)

// over real TCP: silt's Kademlia join is ONE-SHOT, so a node that starts
// before its bootstrap target is listening lands with an EMPTY routing table and,
// without a retry, stays isolated forever. Here B joins through A's address while A
// is DOWN (comes up with 0 table entries), then A starts and B re-bootstraps on its
// own — no restart, no manual intervention.
func TestBootstrapRetryRecoversColdStartRace(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	// A's id is deterministic (id-seed) and its port is reserved, so B can name
	// A@addr before A exists.
	idA := identity.FromSeed(2810).NodeID().String()
	addrA := reservePort(t)
	bootstrapA := idA + "@" + addrA

	// B joins through A — but A is not up yet. Fast retry so the test is quick, and
	// fast RPC failure (-request-timeout small, -request-retries 0) so B notices the
	// dead bootstrap target quickly rather than riding out the adverse-network
	// retry-backoff (this test is about the re-bootstrap self-heal, not RPC retry).
	b := startDaemon(t, "B",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-bootstrap", bootstrapA, "-bootstrap-retry", "1s",
		"-request-timeout", "500ms", "-request-retries", "0",
		"-capacity", "1G", "-mdns=false", "-id-seed", "2811")
	if m := b.waitFor(t, reBootstrap, 20*time.Second); m[1] != "0" {
		t.Fatalf("precondition: B should come up isolated (0 table entries), got %s", m[1])
	}

	// A's listener comes up on the reserved address.
	a := startDaemon(t, "A",
		"-listen", addrA, "-store", t.TempDir(),
		"-capacity", "1G", "-mdns=false", "-id-seed", "2810")
	a.waitFor(t, rePeer, 20*time.Second)

	// Without the retry B would be stranded forever. With it, it recovers on its own.
	b.waitFor(t, reReBootstrap, 30*time.Second)
}
