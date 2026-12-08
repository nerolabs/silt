package node

import (
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nerolabs/silt/core/relaypay"
)

// TestRelayPaidHandleBindsOneSplice: a paid session's forward ceiling is
// session-wide, but each paid splice counts its own forwarded bytes from zero. If a
// fetcher can resolve the same handle for two concurrent splices, every revealed
// increment is forwarded once per splice while the relay is paid for it once. The
// resolver must hand a session's authorizer to one splice only, and the bytes
// forwarded across every splice of one session must stay within what was paid.
func TestRelayPaidHandleBindsOneSplice(t *testing.T) {
	n := newLoopNode(t, 8811)
	n.EnableRelayAccept()

	const S = 8
	c, _ := relaypay.BuildChain([]byte("double-bind-fresh-random-tip-32b!")[:32], S)
	handle := openSessionOnLoop(t, n, 0x31, c.Root(), S)
	owner := newEphemeral(0x31).id

	first, ok := n.ResolveRelayAuthorizer(owner, handle)
	if !ok {
		t.Fatalf("owner could not resolve its own handle")
	}
	// The fetcher pays for exactly one increment.
	if err := first.Pay(c.Preimage(1)); err != nil {
		t.Fatalf("pay 1: %v", err)
	}
	second, secondOK := n.ResolveRelayAuthorizer(owner, handle)

	// Drive one pump per resolved authorizer, each against an origin that offers
	// more than one increment, and count what reaches the fetcher.
	auths := []*RelaySession{first}
	if secondOK {
		auths = append(auths, second)
	}
	var total int64
	var mu sync.Mutex
	var wg sync.WaitGroup
	var conns []io.Closer
	for _, a := range auths {
		ao, originEnd := relayTCPPair(t)
		bf, fetchEnd := relayTCPPair(t)
		conns = append(conns, ao, originEnd, bf, fetchEnd)
		go func() { originEnd.Write(make([]byte, 2*relaypay.RelayIncrementBytes)) }()
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, _ := io.Copy(io.Discard, fetchEnd)
			mu.Lock()
			total += got
			mu.Unlock()
		}()
		go relaypaidPumpForTest(bf, ao, a, int64(S)*relaypay.RelayIncrementBytes)
	}
	// Let the pumps forward what the ceiling allows, then tear every leg down.
	time.Sleep(time.Second)
	first.closeSession()
	for _, c := range conns {
		c.Close()
	}
	wg.Wait()

	paid := int64(first.verifier.Count()) * relaypay.RelayIncrementBytes
	if secondOK || total > paid {
		t.Fatalf("one paid increment (%d B) delivered %d B to the fetcher; second resolve of a bound handle ok=%v", paid, total, secondOK)
	}
}
