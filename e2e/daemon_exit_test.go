package e2e

import (
	"net"
	"strings"
	"testing"
	"time"
)

func plainDaemonArgs(t *testing.T, listen string) []string {
	return []string{"-listen", listen, "-store", t.TempDir(), "-mdns=false", "-capacity", "1G"}
}

// TestWaitForFailsFastWhenTheDaemonExits: a daemon that exits early fails the wait within a second
// or two, naming the exit, instead of running out a 30-second timeout on a dead process.
// CONTROL: the same daemon, started normally, reaches its peer line.
func TestWaitForFailsFastWhenTheDaemonExits(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	d := startDaemon(t, "early-exit", append(plainDaemonArgs(t, "127.0.0.1:0"), "-no-such-flag")...)
	start := time.Now()
	_, err := d.waitForErr(t, rePeer, 30*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited (exit status") {
		t.Fatalf("a daemon that exited at once did not fail the wait with its exit: %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the wait took %v to notice the exit; it must fail fast", took)
	}
	ok := startDaemon(t, "normal", plainDaemonArgs(t, "127.0.0.1:0")...)
	if _, err := ok.waitForErr(t, rePeer, 30*time.Second); err != nil {
		t.Fatalf("CONTROL FAILED: a normal start did not reach its peer line: %v", err)
	}
}

// TestADaemonWhoseAddressWasTakenIsRelaunched: a daemon that exits with "bind: address already in
// use" is relaunched on the same command line, at most twice. Freed after the first exit, the
// address is bound by a relaunch; held throughout, the wait fails after two relaunches, naming the
// exit.
func TestADaemonWhoseAddressWasTakenIsRelaunched(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	hold := func() (net.Listener, string) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l, l.Addr().String()
	}

	l, addr := hold()
	d := startDaemon(t, "freed", plainDaemonArgs(t, addr)...)
	for !d.exitedNow() { // the first attempt finds the address taken
		time.Sleep(20 * time.Millisecond)
	}
	l.Close()
	if _, err := d.waitForErr(t, rePeer, 30*time.Second); err != nil || d.relaunches == 0 {
		t.Fatalf("a daemon whose address was freed was not relaunched onto it: relaunches=%d err=%v", d.relaunches, err)
	}

	l2, addr2 := hold()
	defer l2.Close()
	held := startDaemon(t, "held", plainDaemonArgs(t, addr2)...)
	_, err := held.waitForErr(t, rePeer, 30*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited") || held.relaunches != maxBindRelaunches {
		t.Fatalf("an address held throughout must fail after %d relaunches, naming the exit: relaunches=%d err=%v", maxBindRelaunches, held.relaunches, err)
	}
}
