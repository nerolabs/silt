package e2e

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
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

// TestAReservedPortSkipsAHeldOneAndADaemonComesUpOnIt: reservePort hands out ports below every
// ephemeral range, where no outbound connection can borrow one, and skips a port another process
// holds. Holding the very port it would hand out next, it returns another, and a daemon binds it
// on its first launch.
func TestAReservedPortSkipsAHeldOneAndADaemonComesUpOnIt(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	heldAddr := fmt.Sprintf("127.0.0.1:%d", peekReservedPort())
	l, err := net.Listen("tcp", heldAddr)
	if err != nil {
		t.Fatalf("setup: could not hold the next reserved port %s: %v", heldAddr, err)
	}
	defer l.Close()
	addr := reservePort(t)
	if addr == heldAddr {
		t.Fatalf("reservePort handed out %s, which another listener holds", addr)
	}
	_, portStr, _ := net.SplitHostPort(addr)
	if port, _ := strconv.Atoi(portStr); port >= 32768 {
		t.Fatalf("reservePort handed out %s, inside an ephemeral range a local dial can borrow", addr)
	}
	d := startDaemon(t, "reserved", plainDaemonArgs(t, addr)...)
	m, err := d.waitForErr(t, rePeer, 30*time.Second)
	if err != nil || d.relaunches != 0 {
		t.Fatalf("a daemon on a reserved port must come up on its first launch: relaunches=%d err=%v", d.relaunches, err)
	}
	if m[2] != addr {
		t.Fatalf("the daemon bound %s, not the reserved %s", m[2], addr)
	}
}

// TestADaemonThatWarnedOfABindAndExitedOtherwiseIsNotRelaunched: only a startup bind failure (exit
// status exitStartupBind) is relaunched. A daemon whose pprof server could not bind prints the same
// "address already in use" text and keeps going; when it then exits for another reason, the wait
// fails at once, naming that exit. CONTROL: a taken listen address exits with exitStartupBind.
func TestADaemonThatWarnedOfABindAndExitedOtherwiseIsNotRelaunched(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	taken := l.Addr().String()

	// The pprof server's bind fails (a warning), then the unpinned registry ref fails startup.
	d := startDaemon(t, "warned", append(plainDaemonArgs(t, "127.0.0.1:0"),
		"-debug-addr", taken, "-registry", "https://registry.invalid:4100")...)
	_, err = d.waitForErr(t, rePeer, 30*time.Second)
	if d.out.find(regexp.MustCompile(`debug pprof server: .*address already in use`)) == nil {
		t.Fatalf("setup: the daemon did not print the pprof bind warning before exiting\n%s", d.out.dump())
	}
	if err == nil || !strings.Contains(err.Error(), "exit status 1") || d.relaunches != 0 {
		t.Fatalf("a daemon that exited for another reason after a bind warning must not be relaunched: relaunches=%d err=%v", d.relaunches, err)
	}

	ctl := startDaemon(t, "taken-listen", plainDaemonArgs(t, taken)...)
	for !ctl.exitedNow() {
		time.Sleep(20 * time.Millisecond)
	}
	if !ctl.exitedOnStartupBind() {
		t.Fatalf("CONTROL FAILED: a taken listen address must exit with status %d, got %v", exitStartupBind, ctl.exitErr)
	}
}
