// Package e2e drives the real `silt` binary as separate OS processes
// over real TCP — the layer the in-process sim deliberately skips. It
// exists because the class of bug the sim cannot see is exactly the one
// that bit us in the field (a reply that could never reach a NATed
// peer, invisible until real sockets carried it). Here a built binary
// runs actual daemons, publishes through the chain-backed registry over
// pinned HTTPS, and fetches back across the swarm — asserting the file
// returns bit-perfect.
//
// The test builds the binary once (TestMain) and is guarded by
// -short so `go test -short` skips the process-spawning cost; CI runs
// The full form.
package e2e

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/link"
)

var siltBin string

func TestMain(m *testing.M) {
	// Build once for the whole package. -short still builds (cheap
	// when cached) but the tests themselves skip, so `go test
	// -short ./e2e` is fast and never spawns a process.
	dir, err := os.MkdirTemp("", "silt-e2e-bin")
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e: tempdir:", err)
		os.Exit(1)
	}
	siltBin = filepath.Join(dir, "silt")
	build := exec.Command("go", "build", "-o", siltBin, "github.com/nerolabs/silt/cmd/silt")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e: build silt:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// lineBuffer collects a process's merged stdout+stderr as whole lines,
// so a test can wait for a specific line (a printed address, a commit)
// without racing the reader.
type lineBuffer struct {
	mu    sync.Mutex
	pend  []byte
	lines []string
}

func (b *lineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pend = append(b.pend, p...)
	for {
		i := bytes.IndexByte(b.pend, '\n')
		if i < 0 {
			break
		}
		b.lines = append(b.lines, string(b.pend[:i]))
		b.pend = b.pend[i+1:]
	}
	return len(p), nil
}

func (b *lineBuffer) find(re *regexp.Regexp) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ln := range b.lines {
		if m := re.FindStringSubmatch(ln); m != nil {
			return m
		}
	}
	return nil
}

// findAll returns every line's submatches for re, in order.
func (b *lineBuffer) findAll(re *regexp.Regexp) [][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out [][]string
	for _, ln := range b.lines {
		if m := re.FindStringSubmatch(ln); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// snapshot returns a copy of every complete line so far.
func (b *lineBuffer) snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.lines...)
}

func (b *lineBuffer) dump() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return "\t" + strings.Join(b.lines, "\n\t")
}

type daemon struct {
	name string
	cmd  *exec.Cmd
	out  *lineBuffer
	// exited closes when the process has exited, and exitErr is then its exit status. A daemon
	// built outside startDaemon may leave exited nil; waitFor then cannot see an early exit.
	exited  chan struct{}
	exitErr error
	// args is the command line startDaemon launched; nil for a daemon it did not launch, which
	// waitFor never relaunches.
	args       []string
	relaunches int
}

// startDaemon launches `silt daemon <args>` and streams its output into
// a lineBuffer. It is killed on test cleanup.
func startDaemon(t *testing.T, name string, args ...string) *daemon {
	t.Helper()
	d := &daemon{name: name, args: args}
	d.launch(t)
	return d
}

// launch starts the process for d.args, with a fresh output buffer, and reaps it in the
// background so waitFor can see an early exit.
func (d *daemon) launch(t *testing.T) {
	t.Helper()
	out := &lineBuffer{}
	// Every network bonds through stacked initialization, whose challenge draws open once per draw
	// window (12 hours by default). The e2e networks use a 5-second window so a validator bonds in
	// minutes; a test that needs another sets the flag itself (a later flag wins). It is genesis
	// config, so every daemon of one network must carry the same value.
	pre := []string{"daemon", "-draw-window=5"}
	cmd := exec.Command(siltBin, append(pre, d.args...)...)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start daemon %s: %v", d.name, err)
	}
	exited := make(chan struct{})
	d.cmd, d.out, d.exited, d.exitErr = cmd, out, exited, nil
	go func() {
		err := cmd.Wait()
		d.exitErr = err
		close(exited)
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-exited
		saveFailedDaemonLogs(t, d)
	})
}

// wait blocks until the daemon's process has exited and returns its exit status. It replaces
// cmd.Wait, which the background reaper has already called.
func (d *daemon) wait() error {
	if d.exited == nil {
		return d.cmd.Wait()
	}
	<-d.exited
	return d.exitErr
}

// exitedNow reports whether the process has exited, without blocking.
func (d *daemon) exitedNow() bool {
	if d.exited == nil {
		return false
	}
	select {
	case <-d.exited:
		return true
	default:
		return false
	}
}

// maxBindRelaunches is how many times waitFor relaunches a daemon that exited because its listen
// address was taken (restartDaemon says how a local dial can briefly take it). Any other exit
// fails the wait at once.
const maxBindRelaunches = 2

var (
	rePeerLine = regexp.MustCompile(`^peer: `)
	reBindBusy = regexp.MustCompile(`bind: address already in use`)
)

// restartDaemon relaunches a daemon on the address it held before it was stopped.
//
// While a node is down its peers keep redialing its address. On Linux a dial to a
// closed loopback port inside the ephemeral range can pick that same port as its own
// source and connect to itself (TCP simultaneous open); the dialer drops the socket at
// once, but for that instant the port is taken and the restart's bind fails. The race
// is the test rig's — a real node restarts on a routable address no local dial borrows
// — so a bind collision is retried, and any other failure is left to the caller. The
// daemon binds every listener before it prints its `peer:` line.
func restartDaemon(t *testing.T, name string, args ...string) *daemon {
	t.Helper()
	const attempts = 5
	for i := 1; ; i++ {
		d := startDaemon(t, name, args...)
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if d.out.find(rePeerLine) != nil {
				return d
			}
			if d.out.find(reBindBusy) != nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if d.out.find(reBindBusy) == nil || i == attempts {
			return d // listening, or failing for a reason the caller's own wait reports
		}
		t.Logf("restart %s: its address was briefly taken (attempt %d of %d), retrying", name, i, attempts)
		d.cmd.Process.Kill()
		d.wait()
		time.Sleep(time.Duration(i) * 250 * time.Millisecond)
	}
}

// waitFor waits for a line matching re. It fails at once, naming the exit, if the daemon exits
// first, instead of waiting out the timeout on a dead process; a daemon that exited because its
// listen address was taken is relaunched on the same command line, at most maxBindRelaunches
// times, each logged.
func (d *daemon) waitFor(t *testing.T, re *regexp.Regexp, timeout time.Duration) []string {
	t.Helper()
	m, err := d.waitForErr(t, re, timeout)
	if err != nil {
		t.Fatalf("%v\n--- output ---\n%s", err, d.out.dump())
	}
	return m
}

// waitForErr is waitFor returning its failure instead of failing the test.
func (d *daemon) waitForErr(t *testing.T, re *regexp.Regexp, timeout time.Duration) ([]string, error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if m := d.out.find(re); m != nil {
			return m, nil
		}
		if d.exitedNow() {
			if m := d.out.find(re); m != nil { // printed just before it exited
				return m, nil
			}
			if d.args != nil && d.relaunches < maxBindRelaunches && d.out.find(reBindBusy) != nil {
				d.relaunches++
				t.Logf("daemon %s: its listen address was taken (%v); relaunching, %d of %d", d.name, d.exitErr, d.relaunches, maxBindRelaunches)
				time.Sleep(time.Duration(d.relaunches) * 250 * time.Millisecond)
				d.launch(t)
				continue
			}
			return nil, fmt.Errorf("daemon %s: exited (%v) while waiting for /%s/", d.name, d.exitErr, re)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("daemon %s: timed out waiting for /%s/", d.name, re)
}

var (
	rePeer      = regexp.MustCompile(`peer: ([0-9a-f]{64})@(\S+)`)
	reRegistry  = regexp.MustCompile(`registry: chain-backed, serving ([0-9a-f]{64}@https://[^ ]+) \(quorum`)
	reBootstrap = regexp.MustCompile(`bootstrapped \((\d+) table entries\)`)
	reCommitted = regexp.MustCompile(`chain: committed block (\d+)`)
	reLink      = regexp.MustCompile(`^silt:v1:\S+`)
	reFreeload  = regexp.MustCompile(`freeload: ON`)
	reArchive   = regexp.MustCompile(`archive: ON`)
	reRefuse    = regexp.MustCompile(`refusing to start`)
)

// TestFreeloadRoleSeparation: a daemon started with -freeload announces the
// role and still comes up as a routing peer — it serves registry/relay/routing but
// refuses to host content. Role separation for public-infra operators, not a broken
// node.
func TestFreeloadRoleSeparation(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	d := startDaemon(t, "freeloader",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-freeload", "-mdns=false", "-id-seed", "4700")
	d.waitFor(t, reFreeload, 20*time.Second) // the role is announced
	d.waitFor(t, rePeer, 20*time.Second)     // and it still runs as a routing peer
}

// TestServeContentFlagIsTheFreeloadInverse: the positive spelling
// of the content axis reaches the same state as the legacy negative one. A tier
// profile composes as `-serve-content=false` without the operator having to think
// in double negatives, and the announced line keeps the legacy `freeload: ON`
// marker so existing tooling and this harness keep working.
func TestServeContentFlagIsTheFreeloadInverse(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	d := startDaemon(t, "no-serve-content",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-content=false", "-mdns=false", "-id-seed", "4701")
	d.waitFor(t, reFreeload, 20*time.Second) // same announced state as -freeload
	d.waitFor(t, rePeer, 20*time.Second)     // still a routing peer
}

// TestContradictoryContentFlagsRefused (S3): -freeload with an EXPLICIT
// -serve-content=true states two opposite intents. The daemon must refuse to
// start rather than silently pick one and hand the operator a node doing the
// opposite of half their command line.
func TestContradictoryContentFlagsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	d := startDaemon(t, "contradictory-flags",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-freeload", "-serve-content=true", "-mdns=false", "-id-seed", "4702")
	d.waitFor(t, regexp.MustCompile(`contradict each other`), 20*time.Second)
}

// findInLog reads a daemon's LOG FILE once and returns the submatches, or nil. It is
// the NEGATIVE counterpart of waitForInLog: used to assert a line is ABSENT, where
// polling would only wait for a timeout that proves nothing extra.
func findInLog(t *testing.T, path string, re *regexp.Regexp) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read daemon log %s: %v", path, err)
	}
	return re.FindStringSubmatch(string(b))
}

// waitForInLog polls a daemon's LOG FILE (node/chain narration goes there, not to
// stdout) until re matches, returning the submatches. The daemon prints the path
// as "log: info and above → <path>".
func waitForInLog(t *testing.T, path string, re *regexp.Regexp, timeout time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil {
			if m := re.FindStringSubmatch(string(b)); m != nil {
				return m
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for /%s/ in daemon log %s", re, path)
	return nil
}

// TestPaidDeliveryLaneRefusesWithoutACommittedKeyBinding is the e2e tier for the
// PoD neutral lane, verifies 2026-08-26.
//
// This test asserted the POSITIVE arm — a receipt banked over a real socket,
// settling positive credit. From
// C3 onward a withdrawal is only sound against a key that resolves to a
// COMMITTED E->key_E binding, and a binding needs an era-4/v5 chain. This fixture
// cannot produce one, so the positive arm cannot pass here and this test now asserts
// the REFUSAL instead — which is the honest e2e observable today, and a
// real contract of its own: the client must refuse legibly rather than buy a token
// the bank will never honour.
//
// WHY THE FIXTURE REACHES NO v5 BLOCK — MEASURED, not traced. Booted on this exact argv with
// the store kept and read afterwards, `silt chain-status` reports "no chain yet (0 blocks)"
// (2026-09-11, still 0 after a 75 s settle). Nothing commits here at all, so there is no block
// of any version and no committed binding for a withdrawal to resolve against — which is the
// condition this test asserts the refusal for.
//
// AND THE REFUSAL IS NOT ATTRIBUTABLE TO THAT CONDITION — MEASURED 2026-09-11, and this is
// the thing to know before trusting this test's NAME. `silt swarm receipt` resolves keys on
// the EPHEMERAL node joinSwarm builds (cmd/silt/daemon.go), which never calls EnableChain —
// the daemon's is the only EnableChain call site outside tests in cmd/. So
// pinDemandIssuerKey returns false at its FIRST guard, `n.chain == nil`, before the
// committed-binding check this test is named for ever runs. ABLATION: delete the commitment
// check from pinDemandIssuerKey AND from DemandIssuerKeyset's Retain — this test and
// TestPaidDeliveryLaneArmsInTheHarnessPosture both stay GREEN, exit 0. What this test
// genuinely gates is therefore the OPERATOR-FACING contract — the dark-lane banner, the
// announced "NOT banked" marker, the lane-on/lane-off refusals staying distinct, and the
// server banking nothing — not the binding predicate.
//
// THE PREDICATE'S OWN GATE, both arms, is core/node
// TestIssuerKeyBindingResolvesInTheObjectiveBondedEpochPosture: an objective + bonded +
// epoch-enabled chain that commits the binding at a NON-ZERO epoch in a v5 block through the
// real validateIssuerKeys, with a CHAIN-BEARING fetcher in every arm (accept / absent /
// mismatch). It reddens under both ablations above. That is the posture half. What stays
// OWED is the OS-process positive arm, and it is blocked on a question this brief does not
// decide: whether the one-shot client should carry a chain at all.
//
// THE OLDER REASON, AND WHY IT NO LONGER GOVERNS. This note used to say the era-4 READINESS
// TALLY is what keeps the fixture below v5: a non-objective (trusted) validator has chain.objective false, so
// epochsEnabled is false, so apply never calls rotateEpoch, and the tally lives inside
// rotateEpoch. That trace is still correct and still pinned by core/chain
// TestNonObjectiveTopologyCanNeverLatchEra4. It is no longer the operative gate, because
// era4Active takes its genesis-override branch whenever cfg.Era4ActivationHeight is non-zero and
// -era4-activation-height DEFAULTS TO 1 (cmd/silt/daemon.go, assigned into chain.Config and
// pinned by cmd/silt TestTheThreeGenesisFlagsAreDeclaredAndWired. This test passes no override,
// so it takes that default, and the tally — reached only when that CONFIGURED HEIGHT is 0, not at
// any particular block height — is never consulted here. Raising the readiness stamp 3 -> 5 still
// does not green the old assertion.
//
// RESTORING THE POSITIVE ARM. Making this fixture commit blocks is necessary and NOT
// sufficient, and the second half is what the measurement added: even on a topology that commits and mints v5, the CLIENT
// still holds no chain, so the withdrawal still refuses at the nil guard. The positive arm
// needs a chain-bearing fetcher over a real OS process, and no shipped process is one — `silt
// client` has no chain either (cmd/silt/client.go). The D3 architecture's answer is a DURABLE
// PARENT resolving the key and handing the pair down (Node.ResolvedDemandIssuerKey,
// AcquireDemandTokenWithCredit), which `swarm receipt` does not use. Wiring one is a
// production change, not a fixture change; it is an OPEN OWNER CALL and is not decided here.
//
// The note here also warned "never by exposing Config.Era4ActivationHeight to the harness — that
// is the one branch that skips every readiness predicate the tally embodies". The branch is not
// the harness's to expose any more: the shipped daemon default already takes it. So the warning
// no longer separates a bought green from an earned one, and the thing that does is whether the
// topology commits at all.
//
// WHAT COVERS THE POSITIVE ARM MEANWHILE. sim TestPaidDeliveryLaneThreeCallComposition
// drives the three shipped client calls in the order cmd/silt/swarm.go makes them —
// FetchDemandIssuerKeys -> AcquireDemandTokenInWindow -> OpenDeliverySessionRemote /
// SubmitDeliverySettle (the flat SubmitDeliveryReceipt is deleted) — on an
// in-process v5 chain with a real committed binding, through the real wire handlers,
// TWICE, asserting positive settled credit both times. core/node
// TestRestartDoesNotRePayTheSameWireReceipt covers the same positive settlement
// plus the replay and durable-restart refusals this test never asserted. What is
// genuinely uncovered until the fixture upgrade is real tcpnet framing and OS-process
// boot on the paid lane, and that is recorded as coverage debt, not as closed.
func TestPaidDeliveryLaneRefusesWithoutACommittedKeyBinding(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "receipt-banker",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-accept-delivery-receipts", "-delivery-idle-window", "10m", "-epoch-blocks", "8", // a paid lane needs an epoch clock
		"-grant-capacity", "256", "-grant-per-hour", "256", // and a configured faucet
		"-min-rep", "0", "-quorum", "0",
		"-bond", "8M", "-min-bond-floor", "0",
		"-capacity", "1G", "-mdns=false", "-id-seed", "4801")
	a.waitFor(t, regexp.MustCompile(`delivery receipts: ACCEPTING`), 20*time.Second)

	// (1) THE BANNER ANNOUNCES THE LANE IS DARK. The operator contract: a daemon that
	// arms the lane on a chain that cannot commit a binding must SAY the binding is
	// what it is waiting for, or "ACCEPTING" followed by silence forever is the only
	// signal it gives. S5 — this string is a contract.
	a.waitFor(t, regexp.MustCompile(
		`key_E is resolved against the committed E→key binding \(needs an era-4/v5 chain\)`),
		20*time.Second)
	logPath := a.waitFor(t, regexp.MustCompile(`log: info and above → (\S+)`), 20*time.Second)[1]
	peer := a.waitFor(t, rePeer, 20*time.Second)
	bootstrapA := peer[1] + "@" + peer[2]

	root := strings.Repeat("ab", 32)

	// (2) THE CLIENT REFUSES, and names the missing binding. A withdrawal against an
	// unpinned key is the refused behaviour, not a bug: with no committed binding
	// there is no anti-fingerprinting anchor, so buying the token is unsafe AND the
	// bank would never honour it (core/node/demandkeys.go pinDemandIssuerKey).
	out, err := runClientAllowErr(t, "swarm", "receipt", root, "-peers", bootstrapA)
	if err == nil {
		t.Fatalf("the client BANKED a receipt on a chain with no committed E->key binding; "+
			"got: %s", out)
	}
	// The CLI runs on a chain-less ephemeral node, so the refusal names THAT: it holds no
	// chain to check the served keys against. Reporting a missing binding on the issuer's
	// chain instead would blame the wrong party.
	if !strings.Contains(out, "holds no chain replica") || !strings.Contains(out, "committed E->key binding") {
		t.Fatalf("the refusal must say this client holds no chain to resolve against the "+
			"committed E->key binding. Got: %s", out)
	}
	// The lane-off sentence must NOT appear: this server IS running the lane.
	if strings.Contains(out, "serves no demand issuer key") {
		t.Fatalf("a daemon running -accept-delivery-receipts was reported as not running "+
			"the lane — the two refusals are conflated: %s", out)
	}

	// (3) THE SERVER BANKED NOTHING. Not merely "the client said no": the daemon's own
	// log must carry no settlement at all. A banked-and-settled line here would mean
	// the client refused a payout the server had already made.
	if m := findInLog(t, logPath, regexp.MustCompile(`delivery receipt banked`)); m != nil {
		t.Fatalf("the server banked a receipt the client never submitted: %q", m[0])
	}
}

// TestDeliveryReceiptRefusedWhenLaneOff: the lane is OFF by default, so a daemon
// that never opted in refuses to bank — and the client says so plainly instead
// of reporting a success it did not get.
func TestDeliveryReceiptRefusedWhenLaneOff(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "no-receipts",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-min-rep", "0", "-quorum", "0",
		"-bond", "8M", "-min-bond-floor", "0",
		"-capacity", "1G", "-mdns=false", "-id-seed", "4802")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	bootstrapA := peer[1] + "@" + peer[2]

	out, err := runClientAllowErr(t, "swarm", "receipt", strings.Repeat("cd", 32), "-peers", bootstrapA)
	if err == nil {
		t.Fatalf("a daemon without -accept-delivery-receipts must not bank a receipt; client succeeded with: %s", out)
	}
	if !strings.Contains(out, "NOT banked") {
		t.Fatalf("the refusal must be legible to the caller, got: %s", out)
	}
	// The lane-OFF sentence is an announced observable (observable_contract.go): the cloud
	// sheet's lane-off control grades on it, and it must stay DISTINCT from the
	// committed-binding refusal a lane-ON server gives on a dark chain.
	if !strings.Contains(out, "serves no demand issuer key") {
		t.Fatalf("the lane-off refusal must say the server serves no demand issuer key, got: %s", out)
	}
	if strings.Contains(out, "committed E->key binding") {
		t.Fatalf("the lane-off refusal is conflated with the committed-binding refusal: %s", out)
	}
}

// TestArchiveTierAnnouncesRetention: an archival node announces
// the tier it is running, so an operator can see from the log that this box is
// carrying O(all history) heavy payload deliberately — not by accident.
func TestArchiveTierAnnouncesRetention(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	d := startDaemon(t, "archival",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-archive", "-mdns=false", "-id-seed", "4703")
	d.waitFor(t, reArchive, 20*time.Second)
	d.waitFor(t, rePeer, 20*time.Second) // and it is an ordinary peer otherwise
}

// runClient runs a one-shot `silt <args>` (swarm add/get) to completion,
// returning its stdout. Diagnostics on stderr are folded into the
// failure message only.
func runClient(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(siltBin, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("client %v: %v\n--- stdout ---\n%s\n--- stderr ---\n%s", args, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

// runClientStderr runs a one-shot client that must SUCCEED and returns its
// stderr, which is where the client narrates — the posture it is holding the
// network to, and what an operation actually cost against it. runClient
// discards that half.
func runClientStderr(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(siltBin, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("client %v: %v\n--- stdout ---\n%s\n--- stderr ---\n%s", args, err, stdout.String(), stderr.String())
	}
	return stderr.String()
}

// runClientAllowErr runs a one-shot client and returns its combined output
// and exit error (nil on success) instead of failing the test — for
// asserting a command MUST fail (e.g. a publish the safe defaults refuse).
func runClientAllowErr(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := exec.Command(siltBin, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// TestDefaultsRefuseRubberStampCommit is the OUTCOME test for the safe consensus
// defaults. Use case: an operator runs a LONE validator with DEFAULT flags no
// -quorum / -min-rep override, so the untrusted objective path) and no cold-start
// scaffolding. Outcome required, the adversary: the daemon must REFUSE TO START —
// a lone untrusted objective validator with no anchor launch set and no
// weak-subjectivity checkpoint would latch everMature at genesis and run with no
// anchor co-sign, so a young/Sybil quorum could self-certify and capture.
// Refuse-to-start is strictly stronger than the old "starts but refuses to
// rubber-stamp": a node that will not run cannot rubber-stamp anything.
// TestPublishCommitFetchOverTCP is the positive control — with the explicit
// -quorum 0 trusted-deployment setting the same publish commits;
// TestBondEarnedStandingCommitsOverTCP shows the earned-standing objective path
// with an anchor launch set.
func TestDefaultsRefuseRubberStampCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		// Opt OUT of the anti-release floor an untrusted validator gets by default
		// (a local test box plots a small bond, not the 1 GiB a real deployment
		// needs). The CONSENSUS defaults under test here (untrusted objective path,
		// no anchors) are untouched — that is what must refuse to start.
		"-min-bond-floor", "0",
		"-capacity", "1G", "-mdns=false", "-id-seed", "2001")
	// The daemon must print the cold-start refusal and exit, not come up as a peer.
	a.waitFor(t, reRefuse, 20*time.Second)
}

// TestBondEarnedStandingCommitsOverTCP is the e2e tier for the trust pivot
// (T1b): two validators earn consensus standing by proving their storage
// bonds to EACH OTHER over TCP (gossip → challenge → verify → ledger), and a
// publish then commits on the SAFE min-rep path — no `-quorum 0` trusted-
// deployment shortcut. Standing is earned, not granted; a publish that commits
// here means real held storage bought the write.
func TestBondEarnedStandingCommitsOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	// Deterministic ids so A can name B as its attester before B exists.
	idB := identity.FromSeed(1002).NodeID().String()

	// A: registry + validator + bond; min-rep 100 (earned standing required),
	// quorum 1, and B is its attester. Fast bond audit so the test is quick.
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-objective=false", "-min-rep", "100", "-quorum", "1", "-attesters", idB,
		"-bond", "8M", "-bond-audit", "1s",
		"-capacity", "1G", "-mdns=false", "-id-seed", "1001")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	idA, addrA := peer[1], peer[2]
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]
	bootstrapA := idA + "@" + addrA

	// B: validator + bond, joined to A. Both run bond audits, so each earns
	// the other's standing in its own ledger.
	b := startDaemon(t, "B",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-bootstrap", bootstrapA, "-validator",
		"-objective=false", "-min-rep", "100", "-quorum", "1",
		"-bond", "8M", "-bond-audit", "1s",
		"-capacity", "1G", "-mdns=false", "-id-seed", "1002")
	b.waitFor(t, reBootstrap, 20*time.Second)

	src := filepath.Join(t.TempDir(), "payload.bin")
	want := make([]byte, 256<<10)
	rand.New(rand.NewSource(0xB0AD)).Read(want)
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}

	// Publish, retrying until the bond audit has earned standing on both sides
	// (a few 1s rounds). A success here is a real quorum commit on min-rep 100.
	// runClientAllowErr returns combined stdout+stderr, so match the link
	// anywhere (not the ^-anchored, stdout-only reLink). "silt:v1:" does not
	// occur inside the "siltcare:v1:" care link, so this finds the real link.
	reAnyLink := regexp.MustCompile(`silt:v1:\S+`)
	var link, lastOut string
	deadline := time.Now().Add(30 * time.Second)
	for {
		// Bond-earned-standing CONSENSUS test, not encryption: pin convergent so each
		// retry re-proposes the SAME root while the two validators earn mutual
		// standing (the private default mints a fresh root per attempt — H6).
		out, err := runClientAllowErr(t, "swarm", "add", src,
			"-peers", bootstrapA, "-registry", regRef, "-chunk-size", "65536", "-mode", "convergent")
		lastOut = out
		if err == nil {
			if link = reAnyLink.FindString(out); link != "" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("bonded validators never earned committable standing:\n%s", lastOut)
		}
		time.Sleep(1 * time.Second)
	}
	// The publish drove a real quorum commit (not a self-commit).
	a.waitFor(t, reCommitted, 10*time.Second)

	// And the file round-trips bit-perfect.
	dst := filepath.Join(t.TempDir(), "fetched.bin")
	runClient(t, "swarm", "get", link, "-o", dst, "-peers", bootstrapA, "-registry", regRef)
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || !bytes.Equal(got, want) {
		t.Fatalf("round-trip corrupted the file: got %d bytes, want %d", len(got), len(want))
	}
	_ = b
}

// TestChainRevocationCommitsOverTCP is the e2e tier for the accountability fix:
// a validator proposes an on-chain takedown of a published root, and it COMMITS
// through a real quorum over real TCP. The per-operator honoring (a subscribing
// node denies it, a non-subscribing node does not) is proven at the integration
// tier (sim/revocation_test.go); this proves the daemon can actually drive a
// quorum revocation end to end — the runtime capability that tier could not
// exercise.
func TestChainRevocationCommitsOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	// Objective consensus: three launch anchors, so a commit takes two of them (a real quorum), and
	// C, the revoker, is an anchor too: before the hand-off only anchors propose. Tokens are not
	// under test here, so the founder opts out of them (-require-tokens 0).
	idA0 := identity.FromSeed(3001).NodeID().String()
	idB := identity.FromSeed(3002).NodeID().String()
	idC := identity.FromSeed(3003).NodeID().String()
	revAnchors := idA0 + "," + idB + "," + idC
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-anchors", revAnchors, "-mature-validators", "3", "-require-tokens", "0", "-attesters", idB+","+idC,
		"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M", "-bond-audit", "1s",
		"-capacity", "1G", "-mdns=false", "-id-seed", "3001")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	idA, addrA := peer[1], peer[2]
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]
	bootstrapA := idA + "@" + addrA

	b := startDaemon(t, "B",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-bootstrap", bootstrapA, "-validator",
		"-anchors", revAnchors, "-mature-validators", "3", "-require-tokens", "0", "-attesters", idA+","+idC,
		"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M", "-bond-audit", "1s",
		"-capacity", "1G", "-mdns=false", "-id-seed", "3002")
	b.waitFor(t, reBootstrap, 20*time.Second)
	// C runs from the start, so all three anchors commit the publish; it restarts on its own store
	// below with the root to revoke.
	storeC := t.TempDir()
	cArgs := func(extra ...string) []string {
		return append([]string{"-listen", "127.0.0.1:0", "-store", storeC,
			"-bootstrap", bootstrapA, "-validator",
			"-anchors", revAnchors, "-mature-validators", "3", "-require-tokens", "0", "-attesters", idA + "," + idB,
			"-min-bond", "1M", "-min-bond-floor", "0", "-bond", "8M", "-bond-audit", "1s",
			"-capacity", "1G", "-mdns=false", "-id-seed", "3003"}, extra...)
	}
	c0 := startDaemon(t, "C", cArgs()...)
	c0.waitFor(t, reBootstrap, 20*time.Second)

	// Publish a root, retrying until the anchors' quorum can commit it.
	src := filepath.Join(t.TempDir(), "payload.bin")
	want := make([]byte, 128<<10)
	rand.New(rand.NewSource(0xF5)).Read(want)
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}
	reAnyLink := regexp.MustCompile(`silt:v1:\S+`)
	var linkStr, lastOut string
	deadline := time.Now().Add(60 * time.Second)
	for {
		// Consensus/revocation test, not encryption: pin convergent so each retry
		// re-proposes the SAME root as the quorum forms (private mints a fresh root
		// per attempt — H6).
		out, err := runClientAllowErr(t, "swarm", "add", src, "-peers", bootstrapA, "-registry", regRef, "-chunk-size", "65536", "-mode", "convergent")
		lastOut = out
		if err == nil {
			if linkStr = reAnyLink.FindString(out); linkStr != "" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("publish never committed:\n%s", lastOut)
		}
		time.Sleep(1 * time.Second)
	}
	h, err := link.Parse(linkStr)
	if err != nil {
		t.Fatalf("parse link %q: %v", linkStr, err)
	}

	// The third anchor is told to REVOKE that root: restarted on its store with the root, once it
	// has seen the root committed it proposes an on-chain takedown that commits through the quorum,
	// signed by its own key as the curator. It follows itself (F5).
	c0.cmd.Process.Kill()
	_ = c0.wait()
	c := startDaemon(t, "C-revoker", cArgs("-revoke", h.Root.String(), "-honor-curators", "self")...)
	c.waitFor(t, reBootstrap, 20*time.Second)

	reRevoked := regexp.MustCompile(`proposed on-chain revocation of ` + h.Root.String())
	c.waitFor(t, reRevoked, 60*time.Second)
	_ = b
}

// TestObjectiveConsensusCommitsOverTCP is the e2e tier for objective fork-choice
// (F6): two validators run `-objective`, so eligibility, quorum, and fork-choice
// weight are decided by on-chain bond registrations rather than the local
// reputation view. The launch set bootstraps via -anchors; each validator
// registers its real bond LIVE as it proposes. A `swarm add` drives a real
// objective quorum commit over real TCP, and the file round-trips bit-perfect —
// the fixed protocol (bond registration + verification on the wire) works end to
// end, not just in the sim.
func TestObjectiveConsensusCommitsOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA := identity.FromSeed(2001).NodeID().String()
	idB := identity.FromSeed(2002).NodeID().String()
	anchors := idA + "," + idB // the declared launch set that bootstraps objective mode

	// Note: NO -objective flag — it is the DEFAULT for an untrusted validator, so
	// this also proves the default path is objective. The objective config is the
	// launch anchors + min-bond + mature-validators.
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0", "-validator",
		"-min-bond", "1M", "-mature-validators", "2",
		"-anchors", anchors, "-quorum", "1", "-attesters", idB,
		// A local test swarm deliberately uses tiny bonds, so it opts OUT of the
		// anti-release floor that an untrusted swarm gets by default (G4-residual).
		"-min-bond-floor", "0",
		"-bond", "8M", "-bond-audit", "1s",
		"-capacity", "1G", "-mdns=false", "-id-seed", "2001")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	addrA := peer[2]
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]
	bootstrapA := idA + "@" + addrA

	b := startDaemon(t, "B",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-bootstrap", bootstrapA, "-validator",
		"-min-bond", "1M", "-mature-validators", "2",
		"-anchors", anchors, "-quorum", "1",
		"-min-bond-floor", "0",
		"-bond", "8M", "-bond-audit", "1s",
		"-capacity", "1G", "-mdns=false", "-id-seed", "2002")
	b.waitFor(t, reBootstrap, 20*time.Second)

	src := filepath.Join(t.TempDir(), "payload.bin")
	want := make([]byte, 256<<10)
	rand.New(rand.NewSource(0x0B1EC)).Read(want)
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}

	// Publish → a real objective quorum commit (A proposes + self-registers its
	// bond, B attests as a launch anchor). Retry a few rounds while B joins.
	reAnyLink := regexp.MustCompile(`silt:v1:\S+`)
	var link, lastOut string
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, err := runClientAllowErr(t, "swarm", "add", src,
			"-peers", bootstrapA, "-registry", regRef, "-chunk-size", "65536")
		lastOut = out
		if err == nil {
			if link = reAnyLink.FindString(out); link != "" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("objective validators never committed a publish:\n%s", lastOut)
		}
		time.Sleep(1 * time.Second)
	}
	a.waitFor(t, reCommitted, 10*time.Second)

	dst := filepath.Join(t.TempDir(), "fetched.bin")
	runClient(t, "swarm", "get", link, "-o", dst, "-peers", bootstrapA, "-registry", regRef)
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || !bytes.Equal(got, want) {
		t.Fatalf("objective-committed file round-trip corrupted: got %d bytes, want %d", len(got), len(want))
	}
	_ = b
}

// TestUnlinkablePublishOverTCP is the e2e tier for publisher privacy (T3,
// persona 14 / F1): three validators issue and REQUIRE publish tokens; a `swarm add`
// acquires a 2-of-3 token over real TCP (paying the fee with its identity, the
// issuers never seeing the serial) and publishes — the entry commits and the
// file round-trips, with no Publisher identity gating it.
func TestUnlinkablePublishOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}
	idA := identity.FromSeed(3001).NodeID().String()
	idB := identity.FromSeed(3002).NodeID().String()
	idC := identity.FromSeed(3003).NodeID().String()

	// Three validators, the objective network's launch anchors: each a token issuer (a launch
	// anchor is a qualified signer before the hand-off), requiring a 2-of-3 token.
	common := func(seed string, others string) []string {
		return []string{
			"-listen", "127.0.0.1:0", "-store", t.TempDir(), "-validator",
			"-anchors", idA + "," + idB + "," + idC, "-mature-validators", "3", "-attesters", others,
			"-min-bond", "1M", "-min-bond-floor", "0",
			"-require-tokens", "2", "-bond", "8M", "-bond-audit", "1s",
			"-capacity", "1G", "-mdns=false", "-id-seed", seed,
		}
	}
	a := startDaemon(t, "A", append([]string{"-serve-registry", "127.0.0.1:0"}, common("3001", idB+","+idC)...)...)
	pa := a.waitFor(t, rePeer, 20*time.Second)
	bootA := pa[1] + "@" + pa[2]
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]

	b := startDaemon(t, "B", append([]string{"-bootstrap", bootA}, common("3002", idA+","+idC)...)...)
	pb := b.waitFor(t, rePeer, 20*time.Second)
	bootB := pb[1] + "@" + pb[2]
	b.waitFor(t, reBootstrap, 20*time.Second)

	c := startDaemon(t, "C", append([]string{"-bootstrap", bootA}, common("3003", idA+","+idB)...)...)
	pc := c.waitFor(t, rePeer, 20*time.Second)
	bootC := pc[1] + "@" + pc[2]
	c.waitFor(t, reBootstrap, 20*time.Second)

	src := filepath.Join(t.TempDir(), "payload.bin")
	want := make([]byte, 256<<10)
	rand.New(rand.NewSource(0x70CE)).Read(want)
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}

	// Publish with a 2-of-3 token, retrying while the issuer keys warm up.
	allPeers := strings.Join([]string{bootA, bootB, bootC}, ",")
	reAnyLink := regexp.MustCompile(`silt:v1:\S+`)
	var link, lastOut string
	deadline := time.Now().Add(60 * time.Second)
	for {
		out, err := runClientAllowErr(t, "swarm", "add", src,
			"-peers", allPeers, "-registry", regRef, "-token-quorum", "2", "-chunk-size", "65536")
		lastOut = out
		if err == nil {
			if link = reAnyLink.FindString(out); link != "" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("token-gated publish never succeeded:\n%s", lastOut)
		}
		time.Sleep(1 * time.Second)
	}
	a.waitFor(t, reCommitted, 10*time.Second)

	dst := filepath.Join(t.TempDir(), "fetched.bin")
	runClient(t, "swarm", "get", link, "-o", dst, "-peers", allPeers, "-registry", regRef)
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("round-trip corrupted the token-published file: got %d bytes, want %d", len(got), len(want))
	}
	_ = c
}

// TestPublishCommitFetchOverTCP is the whole real-network path in one
// test: three daemons in three processes, a chain-backed registry over
// pinned HTTPS, a publish that must reach quorum and commit a block, and
// a fetch that reassembles the file from chunks scattered across the
// swarm — bit-perfect or bust.
func TestPublishCommitFetchOverTCP(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e spawns processes; skipped under -short")
	}

	// A: validator + registry host. -quorum 0 is the lone-validator
	// self-commit (Quorum counts attestations EXCLUDING the proposer, so
	// a single node can never gather one — 0 is the honest trusted-
	// deployment setting the runbook uses for a one-box swarm).
	a := startDaemon(t, "A",
		"-listen", "127.0.0.1:0", "-store", t.TempDir(),
		"-serve-registry", "127.0.0.1:0",
		"-validator", "-quorum", "0", "-min-rep", "0",
		"-capacity", "1G", "-mdns=false", "-id-seed", "1001")
	peer := a.waitFor(t, rePeer, 20*time.Second)
	idA, addrA := peer[1], peer[2]
	regRef := a.waitFor(t, reRegistry, 20*time.Second)[1]
	bootstrapA := idA + "@" + addrA

	// B, C: plain storage nodes in their own processes, joined to A.
	for i, name := range []string{"B", "C"} {
		d := startDaemon(t, name,
			"-listen", "127.0.0.1:0", "-store", t.TempDir(),
			"-bootstrap", bootstrapA,
			"-capacity", "1G", "-mdns=false",
			"-id-seed", fmt.Sprintf("%d", 1002+i))
		d.waitFor(t, reBootstrap, 20*time.Second)
	}

	// A file of many small chunks so it genuinely stripes and scatters.
	src := filepath.Join(t.TempDir(), "payload.bin")
	want := make([]byte, 1<<20) // 1 MiB
	rand.New(rand.NewSource(0x5117)).Read(want)
	if err := os.WriteFile(src, want, 0o644); err != nil {
		t.Fatal(err)
	}

	// Publish: chunk → encrypt → erasure → scatter → chain-commit.
	out := runClient(t, "swarm", "add", src,
		"-peers", bootstrapA, "-registry", regRef, "-chunk-size", "65536")
	link := reLink.FindString(strings.TrimSpace(out))
	if link == "" {
		t.Fatalf("swarm add printed no silt link:\n%s", out)
	}
	// The publish must have driven a real consensus round to commit.
	a.waitFor(t, reCommitted, 20*time.Second)

	// Fetch from a fresh client: registry lookup → manifest → data
	// chunks pulled across the swarm over TCP → verify → decode →
	// decrypt.
	dst := filepath.Join(t.TempDir(), "fetched.bin")
	fetchErr := runClientStderr(t, "swarm", "get", link, "-o", dst,
		"-peers", bootstrapA, "-registry", regRef)

	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("round-trip corrupted the file: got %d bytes, want %d", len(got), len(want))
	}

	// The retrieval narrated the deadline structure it ran under and what it
	// spent against it. Both halves are load-bearing: a field harness derives
	// its bound on a cross-region fetch from the posture line rather than from a
	// number someone typed, and the elapsed line is what that bound is checked
	// against. Asserted here so a rename cannot take the bound's source away
	// while every unit test stays green.
	if !strings.Contains(fetchErr, "fetch posture: ") {
		t.Fatalf("the retrieval narrated no fetch posture, so a bound derived from the deployed\nconfiguration has nothing to read:\n%s", fetchErr)
	}
	if !strings.Contains(fetchErr, "operation ceiling ") {
		t.Fatalf("the fetch posture named no operation ceiling — the outer bound every other\nnumber in it has to fit inside:\n%s", fetchErr)
	}
	m := regexp.MustCompile(`fetch elapsed: ([0-9.]+)s of a ([0-9.]+)s operation ceiling`).FindStringSubmatch(fetchErr)
	if m == nil {
		t.Fatalf("the retrieval reported no elapsed-against-ceiling pair:\n%s", fetchErr)
	}
	elapsed, _ := strconv.ParseFloat(m[1], 64)
	ceiling, _ := strconv.ParseFloat(m[2], 64)
	if ceiling <= 0 {
		t.Fatalf("the reported operation ceiling is %v — a bound of zero grades nothing", ceiling)
	}
	if elapsed > ceiling {
		t.Fatalf("the retrieval succeeded after %.3fs, past its own %.3fs ceiling: the client is\nnot enforcing the bound it reports", elapsed, ceiling)
	}
}

var reNodeLog = regexp.MustCompile(`log: \w+ and above → (\S+)`)

// saveFailedDaemonLogs, when the test failed and SILT_E2E_LOG_DIR is set, writes the daemon's
// output and its node log (a file in its store) there. It runs from the daemon's own cleanup,
// which comes before the cleanup that deletes a store the test created earlier.
func saveFailedDaemonLogs(t *testing.T, d *daemon) {
	dir := os.Getenv("SILT_E2E_LOG_DIR")
	if dir == "" || !t.Failed() {
		return
	}
	name := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+"-"+strings.NewReplacer("/", "_", " ", "_", "(", "", ")", "").Replace(d.name))
	_ = os.WriteFile(name+".log", []byte(d.out.dump()), 0o644)
	if m := d.out.find(reNodeLog); m != nil {
		if raw, err := os.ReadFile(m[1]); err == nil {
			_ = os.WriteFile(name+".debug.log", raw, 0o644)
		}
	}
}
