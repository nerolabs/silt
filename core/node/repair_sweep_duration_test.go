package node

// measurement rig: how long does ONE repair sweep take when holders die, and
// where does the time go? The field attribution (runs the field run / the field
// run) measured ~2.1s healthy → ~3-4 min after killing 2 holders, and named the
// suspect coarsely: probe/lookup timeouts toward the dead. This rig reproduces
// the shape deterministically in sim time (instant wall clock) under
// DAEMON-faithful transport settings (cmd/silt/daemon.go flag defaults, not the
// sim's 500ms/no-retry DefaultConfig), and attributes the duration by phase via
// the sweep narration plus request-layer counters. The eventual fix turns the
// measured numbers into a bound assertion here.

import (
	"bytes"
	"fmt"
	"sort"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/erasure"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/core/registry"
	"github.com/nerolabs/silt/ports"
)

// captureLog records every narration line so the test can read the phase
// fields (manifest-heal-ms / probe-ms / repair-ms) off the sweep-complete lines.
type captureLog struct {
	clock  ports.Clock
	events []string
	kvs    [][]any
	at     []ports.Time
}

func (c *captureLog) Enabled(ports.LogLevel) bool { return true }
func (c *captureLog) Log(_ ports.LogLevel, event string, kv ...any) {
	c.events = append(c.events, event)
	c.kvs = append(c.kvs, append([]any(nil), kv...))
	c.at = append(c.at, c.clock.Now())
}

// dumpSince prints every captured transport-verdict line (timeout / abandon /
// retry-exhaustion) after mark, with sim-time offsets — the walk-wall autopsy.
func (c *captureLog) dumpSince(t *testing.T, mark int, origin ports.Time) {
	t.Helper()
	for i := mark; i < len(c.events); i++ {
		switch c.events[i] {
		case "request timeout", "request abandoned: peer negative-cached mid-ladder",
			"repair sweep complete", "repair pass complete", "repair below k", "stripe repaired":
			t.Logf("  +%6dms %s %v", msBetween(origin, c.at[i]), c.events[i], c.kvs[i])
		}
	}
}

// last returns the kv map of the most recent occurrence of event, or nil.
func (c *captureLog) last(event string) map[string]any {
	for i := len(c.events) - 1; i >= 0; i-- {
		if c.events[i] == event {
			m := map[string]any{}
			kv := c.kvs[i]
			for j := 0; j+1 < len(kv); j += 2 {
				if k, ok := kv[j].(string); ok {
					m[k] = kv[j+1]
				}
			}
			return m
		}
	}
	return nil
}

// daemonFaithfulConfig mirrors cmd/silt/daemon.go's transport flag defaults —
// the settings the field runs actually ran under (the fleet raises
// request-timeout to 8s; 5s is the shipped default). The sim DefaultConfig's
// 500ms/no-retry timeouts would hide the walk-ladder cost entirely.
func daemonFaithfulConfig() Config {
	cfg := DefaultConfig()
	cfg.RequestTimeout = 5 * ports.Second
	cfg.RequestRetries = 3
	cfg.RequestBackoff = 250 * ports.Millisecond
	cfg.HolderDialTimeout = 2 * ports.Second
	cfg.HolderCooldown = 30 * ports.Second
	cfg.DHTDomainCap = 2 // the daemon/client always run the diversity sweep leg
	// Field-faithful placement: the measured runs published at replication 1
	// (30 placements for 30 chunks — the economy wire-loop fact "a killed node
	// takes ALL its columns"). Higher replication masks the kill entirely: the
	// survivors still cover every shard and no repair ever fires.
	cfg.Replication = 1
	return cfg
}

type sweepRig struct {
	sched *simclock.Scheduler
	net   *simnet.Network
	nodes []*Node
	reg   ports.Registry
	m     *manifest.Manifest
	h     link.Handle
	care  *Node
	log   *captureLog
}

func newSweepRig(t *testing.T) *sweepRig {
	t.Helper()
	return newSweepRigAt(t, 2000)
}

// newSweepRigAt is newSweepRig with its identities drawn from seeds base, base+1, … Which nodes
// end up holding which shards is a function of the IDs, so a bound measured on one base holds for
// that placement only.
func newSweepRigAt(t *testing.T, base int64) *sweepRig {
	t.Helper()
	const N = 24
	sched := simclock.New()
	net := simnet.New(sched, 42, simnet.DefaultConfig())
	reg := registry.New()
	cfg := daemonFaithfulConfig()

	var nodes []*Node
	for i := 0; i < N; i++ {
		id := identity.FromSeed(base + int64(i)).NodeID()
		nodes = append(nodes, New(id, cfg, sched, net.Endpoint(id), memstore.New()))
	}
	for i, nd := range nodes {
		if i == 0 {
			continue
		}
		var seeds []ports.NodeID
		for j := 0; j < i && j < 3; j++ {
			seeds = append(seeds, nodes[j].ID())
		}
		nd.Bootstrap(seeds, func() {})
	}
	sched.Run()

	// Field-scale object: the measured runs published ~30 chunks (29 shards +
	// manifest). 80 KiB at 4 KiB chunks = 20 data + 12 parity = 32 shards over
	// k=10/n=16 — big enough for two stripes, small enough that every column
	// finds a distinct closest holder and the healthy baseline probes clean.
	data := make([]byte, 80<<10)
	for i := range data {
		data[i] = byte(i*7 + 3)
	}
	h, err := pipeline.Add(bg(), nodes[0].Store(), reg, bytes.NewReader(data),
		pipeline.Options{ChunkSize: 4 << 10, Mode: crypto.Convergent, Erasure: erasure.DefaultParams})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	entry, _, _ := reg.Lookup(bg(), h.Root)
	m, err := pipeline.LoadFull(bg(), nodes[0].Store(), entry, h)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	nodes[0].Distribute(entry, m, false, func(int, error) {})
	sched.Run()

	care := nodes[1]
	care.reg = reg
	lg := &captureLog{clock: sched}
	care.SetLogger(lg)
	return &sweepRig{sched: sched, net: net, nodes: nodes, reg: reg, m: m, h: h, care: care, log: lg}
}

// sweepOnce drives exactly one repair sweep of the cared root to completion and
// returns its sim-time duration in milliseconds.
func (r *sweepRig) sweepOnce(t *testing.T) int64 {
	t.Helper()
	r.care.sweepEpoch++ // one driven sweep = one tick, exactly as repairTick does
	start := r.sched.Now()
	var end ports.Time
	finished := false
	r.care.repairRoot(r.h.Care(), func() { end, finished = r.sched.Now(), true })
	r.sched.Run()
	if !finished {
		t.Fatal("repair sweep never completed")
	}
	return msBetween(start, end)
}

// shardHolders ranks the nodes (publisher and caretaker excluded) by how many
// of the object's data+parity shards they physically hold.
func (r *sweepRig) shardHolders() []int {
	ids := append(append([]ports.ChunkID(nil), r.m.ChunkIDs()...), r.m.ParityIDs()...)
	type held struct{ idx, count int }
	var hs []held
	for i, nd := range r.nodes {
		if i <= 1 {
			continue
		}
		c := 0
		for _, id := range ids {
			if ok, _ := nd.Store().Has(bg(), id); ok {
				c++
			}
		}
		if c > 0 {
			hs = append(hs, held{i, c})
		}
	}
	sort.Slice(hs, func(a, b int) bool { return hs[a].count > hs[b].count })
	out := make([]int, len(hs))
	for i, h := range hs {
		out[i] = h.idx
	}
	return out
}

// stripeSurvivors counts, per stripe, the shards still held by a node outside killed (what a
// repair could reconstruct from after the kill) and how many it needs. A short final stripe's
// missing data positions are implicit zeros the decoder already knows, so it needs only as many
// stored shards as it has real data shards.
func (r *sweepRig) stripeSurvivors(killed []int) (have, need []int) {
	p := erasure.DefaultParams
	dataIDs, parityIDs := r.m.ChunkIDs(), r.m.ParityIDs()
	dead := map[int]bool{}
	for _, i := range killed {
		dead[i] = true
	}
	held := func(id ports.ChunkID) bool {
		for i, nd := range r.nodes {
			if dead[i] {
				continue
			}
			if ok, _ := nd.Store().Has(bg(), id); ok {
				return true
			}
		}
		return false
	}
	for j := 0; j < p.Stripes(len(dataIDs)); j++ {
		lo, hi := j*p.K, min((j+1)*p.K, len(dataIDs))
		c := 0
		for _, id := range dataIDs[lo:hi] {
			if held(id) {
				c++
			}
		}
		for _, id := range parityIDs[j*p.ParityShards() : (j+1)*p.ParityShards()] {
			if held(id) {
				c++
			}
		}
		have, need = append(have, c), append(need, hi-lo)
	}
	return have, need
}

// pickKill chooses two shard holders to kill, the heaviest pair first. recoverable selects whether
// every stripe must keep at least k survivors (the object heals) or some stripe must fall below k
// (the stripe is lost). Which pair does which is a fact about placement, and placement is a
// function of the node IDs: killing "the top two holders" healed the object on some seed bases
// and destroyed a stripe on others, so the same assertion measured two different scenarios.
func (r *sweepRig) pickKill(t *testing.T, recoverable bool) []int {
	t.Helper()
	holders := r.shardHolders()
	if len(holders) < 3 {
		t.Fatalf("distribution too concentrated to stage the kill: %d shard holders", len(holders))
	}
	for a := 0; a < len(holders); a++ {
		for b := a + 1; b < len(holders); b++ {
			pair := []int{holders[a], holders[b]}
			lost := false
			have, need := r.stripeSurvivors(pair)
			for j := range have {
				if have[j] < need[j] {
					lost = true
				}
			}
			if lost != recoverable {
				return pair
			}
		}
	}
	t.Skipf("no pair of holders gives a %s kill on this placement", map[bool]string{true: "recoverable", false: "stripe-losing"}[recoverable])
	return nil
}

// phaseReport pulls the phase attribution off the caretaker's narration.
func (r *sweepRig) phaseReport(t *testing.T) (manifestMS, probeMS, repairMS, reachable any) {
	t.Helper()
	sweep := r.log.last("repair sweep complete")
	pass := r.log.last("repair pass complete")
	if sweep == nil || pass == nil {
		t.Fatal("sweep narration lines missing (repair sweep complete / repair pass complete)")
	}
	return sweep["manifest-heal-ms"], sweep["probe-ms"], pass["repair-ms"], sweep["reachable"]
}

// TestMeasure_SweepDurationUnderDeadHolders is the attribution
// instrument: one healthy sweep, then the FIRST sweep after two shard holders
// die (empty negative cache — every dead contact pays its full discovery cost),
// then an immediate second sweep (caches warm, inside HolderCooldown). It
// prints durations, phase attribution, and request-layer counters. Measurement,
// not yet a bound: the fix adds the assertion.
func TestMeasure_SweepDurationUnderDeadHolders(t *testing.T) {
	sweepDurationUnderDeadHolders(t, newSweepRig(t), true)
}

// TestSweepDurationUnderDeadHoldersAcrossPlacements runs the same bounds on twelve placements.
// Placement is a function of the node IDs, so one seed base is one placement: on main, nine of
// these twelve failed, seven on the bound's phase and two on a real defect the default base never
// staged (a shard whose only holders were corpses).
func TestSweepDurationUnderDeadHoldersAcrossPlacements(t *testing.T) {
	if testing.Short() {
		t.Skip("twelve placements: the unshortened job runs them")
	}
	for base := int64(2000); base <= 3100; base += 100 {
		t.Run(fmt.Sprint(base), func(t *testing.T) { sweepDurationUnderDeadHolders(t, newSweepRigAt(t, base), true) })
	}
}

// TestSweepsDecayWhenAStripeIsLost kills a pair of holders that takes a stripe below k. Every
// sweep then meets shards whose ONLY holders are corpses. The caretaker's probe and repair fetch
// used to dial a sole candidate whatever its cooldown said, so each sweep re-paid a retry ladder
// per such shard, forever (77-121 s per sweep at a 35 s tick on base 2700), and the decaying
// cooldown never engaged. The bounds are the same as for a recoverable kill.
func TestSweepsDecayWhenAStripeIsLost(t *testing.T) {
	sweepDurationUnderDeadHolders(t, newSweepRigAt(t, 2700), false)
}

func sweepDurationUnderDeadHolders(t *testing.T, r *sweepRig, recoverable bool) {
	t.Helper()

	// Census: is every shard physically SOMEWHERE? Separates a distribution
	// shortfall (shards never placed) from a discovery shortfall (placed but
	// the probe can't find them) — the two pollute the baseline differently.
	ids := append(append([]ports.ChunkID(nil), r.m.ChunkIDs()...), r.m.ParityIDs()...)
	present := 0
	for _, id := range ids {
		for _, nd := range r.nodes {
			if ok, _ := nd.Store().Has(bg(), id); ok {
				present++
				break
			}
		}
	}
	t.Logf("census after distribute: %d/%d shards physically present in the swarm", present, len(ids))

	// Converge the healthy baseline: sweep until reachability stops improving
	// (early sweeps may repair a distribution shortfall; the field baseline was
	// a stable 29/29 at ~2.1s). The LAST converged sweep is the healthy number.
	var healthyMS int64
	var mh, pr, rp, reach any
	prevReach := -1
	for i := 0; i < 6; i++ {
		healthyMS = r.sweepOnce(t)
		mh, pr, rp, reach = r.phaseReport(t)
		t.Logf("healthy sweep %d: %d ms (manifest-heal=%v probe=%v repair=%v reachable=%v)", i, healthyMS, mh, pr, rp, reach)
		cur, _ := reach.(int)
		if cur == prevReach {
			break
		}
		prevReach = cur
	}

	// The field run killed 2 holders (3 columns, 7 shards) and the object healed. Stage that (the
	// heaviest pair whose loss every stripe survives), or, when recoverable is false, the heaviest
	// pair that takes a stripe below k.
	killed := r.pickKill(t, recoverable)
	killedShards := 0
	for _, i := range killed {
		for _, id := range ids {
			if ok, _ := r.nodes[i].Store().Has(bg(), id); ok {
				killedShards++
			}
		}
		r.net.Kill(r.nodes[i].ID())
	}
	t.Logf("killed %d holders carrying %d/%d shards", len(killed), killedShards, len(ids))

	statsBefore := r.care.Stats
	mark := len(r.log.events)
	origin := r.sched.Now()
	firstDeadMS := r.sweepOnce(t)
	mh, pr, rp, reach = r.phaseReport(t)
	d := r.care.Stats
	t.Logf("first sweep after kill: %d ms (manifest-heal=%v probe=%v repair=%v reachable=%v)", firstDeadMS, mh, pr, rp, reach)
	t.Logf("  queries=%d timeouts=%d dials-skipped=%d probes=%d",
		d.QueriesSent-statsBefore.QueriesSent, d.Timeouts-statsBefore.Timeouts,
		d.HolderDialsSkipped-statsBefore.HolderDialsSkipped, d.Probes-statsBefore.Probes)
	r.log.dumpSince(t, mark, origin)

	statsBefore = d
	warmDeadMS := r.sweepOnce(t)
	mh, pr, rp, reach = r.phaseReport(t)
	d = r.care.Stats
	t.Logf("second (cache-warm) sweep: %d ms (manifest-heal=%v probe=%v repair=%v reachable=%v)", warmDeadMS, mh, pr, rp, reach)
	t.Logf("  queries=%d timeouts=%d dials-skipped=%d probes=%d",
		d.QueriesSent-statsBefore.QueriesSent, d.Timeouts-statsBefore.Timeouts,
		d.HolderDialsSkipped-statsBefore.HolderDialsSkipped, d.Probes-statsBefore.Probes)

	statsBefore = d
	steadyMS := r.sweepOnce(t)
	mh, pr, rp, reach = r.phaseReport(t)
	d = r.care.Stats
	t.Logf("third (steady-state, object healed) sweep: %d ms (manifest-heal=%v probe=%v repair=%v reachable=%v)", steadyMS, mh, pr, rp, reach)
	t.Logf("  queries=%d timeouts=%d dials-skipped=%d probes=%d",
		d.QueriesSent-statsBefore.QueriesSent, d.Timeouts-statsBefore.Timeouts,
		d.HolderDialsSkipped-statsBefore.HolderDialsSkipped, d.Probes-statsBefore.Probes)

	if healthyMS <= 0 {
		t.Fatal("healthy sweep reported no duration — the phase clocks are broken")
	}

	// bound 1 — the first sweep after a kill is BOUNDED: ≤ one full
	// discovery ladder per corpse (~22s each at these settings, phases meet
	// the corpses disjointly). Measured pre-fix: 159.2s (intra-sweep
	// cooldown lapses re-paid ladders five times over); post-fix with the
	// confirmation gate: 45.3s (walls only — the repair itself fires on the
	// SECOND consecutive observation, measured 72.8s with warm caches). The
	// bound sits between, with headroom for seed drift.
	if firstDeadMS > 100_000 {
		t.Fatalf("first sweep after kill took %d ms — the sweep-scoped corpse gate is not bounding it (pre-fix behavior was ~159s)", firstDeadMS)
	}

	// bound 2 — the re-discovery tax DECAYS. Pre-fix, any sweep starting
	// past the flat 30s cooldown re-paid the full double ladder wall (~45s,
	// ~40 timeouts), forever, even on a fully healed object. With the decaying
	// cooldown each re-discovery doubles the quiet period, so driving sweeps at
	// a fixed 35s gap must go quiet within a few rounds and STAY quiet.
	gap := func() {
		fired := false
		r.sched.AfterFunc(35*ports.Second, func() { fired = true })
		r.sched.Run()
		if !fired {
			t.Fatal("sim gap never elapsed")
		}
	}
	// THE WINDOW IS 18 ROUNDS, AND THE LOUD COUNT IS HALVED — a 2026-09-11 correction,
	// measured, not tuned. The bound used to drive SIX rounds and assert that indices 4 and 5
	// cost <= 10s. That is not the decay claim; it is two samples of a cycle whose PHASE is set
	// by which nodes hold which shards, and the placement key moves whenever an object's chunk
	// IDs move. Driving the SAME pre-change tree to 18 rounds shows the re-discovery tax landing
	// at indices 2 and 8 — so the old window closed two rounds before the second loud sweep, and
	// its green was the sampling, not the property:
	//
	//	pre-change tree, 18 rounds: loud at 2, 8 (quiet runs 2, 5, 9+)
	//	this branch, 18 rounds: loud at 0, 1, 3, 4, 9, 10 (quiet runs 1, 3, 7+)
	//
	// Both decay — the quiet runs double — and neither is quiet at a FIXED index. The 2026-09-11
	// fix asserted a quiet tail of six rounds and fewer loud sweeps in the second half; both were
	// still phase samples, and the assertion below replaced them.
	const rounds = 18
	var ms [rounds]int64
	deadIDs := map[ports.NodeID]bool{}
	for _, i := range killed {
		deadIDs[r.nodes[i].ID()] = true
	}
	// paidBy[id] lists the sweeps in which the caretaker paid at least one timed-out request to the
	// corpse id: that corpse's re-discoveries.
	paidBy := map[ports.NodeID][]int{}
	var startAt [rounds]ports.Time
	for i := 0; i < rounds; i++ {
		gap()
		before := r.care.Stats.Timeouts
		mark := len(r.log.events)
		startAt[i] = r.sched.Now()
		ms[i] = r.sweepOnce(t)
		hit := map[ports.NodeID]bool{}
		for e := mark; e < len(r.log.events); e++ {
			if r.log.events[e] != "request timeout" {
				continue
			}
			kv := r.log.kvs[e]
			for j := 0; j+1 < len(kv); j += 2 {
				if to, ok := kv[j+1].(ports.NodeID); ok && kv[j] == "to" && deadIDs[to] {
					hit[to] = true
				}
			}
		}
		for id := range hit {
			paidBy[id] = append(paidBy[id], i)
		}
		t.Logf("decay-drive sweep %d (35s gap): %d ms, %d timeouts, corpses re-dialled %d", i, ms[i], r.care.Stats.Timeouts-before, len(hit))
	}
	// THE DECAY, STATED SO NO PHASE CAN PASS OR FAIL IT (2026-12-05). The last-six-quiet arm was
	// still a sample of a cycle: across twelve seed bases the loud sweeps landed at, for example,
	// 1, 5 and 12 — quiet runs of 3 then 6, the doubling working exactly as designed — and index 12
	// fell inside the last six. Counting loud SWEEPS has a second blind spot: each corpse runs its
	// own cooldown, so two corpses on different phases interleave (loud at 1, 3, 4, 9, 10 is one
	// corpse at 1, 4, 10 and another at 3, 9) and the merged sequence looks periodic when both are
	// decaying. So the claim is held per corpse, from who the timed-out requests went to. For each
	// corpse: each quiet run between its re-discoveries is LONGER than the one before (the
	// doubling) until the interval reaches the cooldown's cap, and from there no shorter than the
	// cap. Measured in simulated time from each sweep's start, because a sweep that meets a lost
	// stripe runs for tens of seconds and a count of sweeps would read its length as decay.
	capped := daemonFaithfulConfig().HolderCooldown << (corpseStreakCap - 1)
	for id, at := range paidBy {
		var prev int64 = -1
		for i := 1; i < len(at); i++ {
			iv := msBetween(startAt[at[i-1]], startAt[at[i]])
			if iv < int64(capped/ports.Millisecond) && iv <= prev {
				t.Fatalf("corpse %x re-dialled at sweeps %v: the interval before sweep %d (%d ms) is no longer "+
					"than the one before it (%d ms) and is under the %v cap — its re-discovery tax is "+
					"periodic, not DECAYING (pre-fix: a shard whose only holders were corpses re-paid its "+
					"ladders every sweep, 77-121 s each)", id[:4], at, at[i], iv, prev, capped)
			}
			prev = iv
		}
		t.Logf("corpse %x re-dialled at %v of %d", id[:4], at, rounds)
	}
}
