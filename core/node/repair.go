// The repair loop — the behavior that makes churn survivable. A
// caretaker node periodically sweeps each file it cares about: probe
// every shard's availability in the swarm, and when a stripe has lost
// more than RepairSlack shards, fetch any k survivors, reconstruct the
// missing shards from parity math, verify each rebuilt shard against
// the Merkle-committed hash, and push the rebuilt shards back out to
// fresh nodes. Redundancy decays with every node death; repair pumps it
// back up. Files stay alive not because nodes are reliable but because
// the loop outruns the failures.
package node

import (
	"slices"

	"github.com/nerolabs/silt/core/dht"
	"github.com/nerolabs/silt/core/erasure"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/core/por"
	"github.com/nerolabs/silt/ports"
)

// repairProbeConcurrency bounds how many shard-availability probes a single
// repair sweep keeps in flight. A serial sweep pays a full RequestTimeout for
// each dead holder in series, so a large file under churn can't finish a sweep
// within a repair interval — the caretaker never reaches repairStripes and never
// repairs. Fanning the probes out lets dead-holder timeouts overlap, so a sweep
// completes in seconds. Safe on the single-threaded event loop: probe callbacks
// mutate sweep state on the loop, never concurrently (same model as the DHT
// walk's in-flight fan-out).
const repairProbeConcurrency = 32

// Care makes this node a caretaker of root: the repair loop starts
// unconditionally (a sweep that finds nothing fetchable just retries
// next interval — an earlier version gated the loop on the first
// manifest fetch succeeding, and a node death in that window silently
// disabled repair forever). The warm start fetches the manifest chunks
// now — caretakers ARE the manifest's redundancy in v1 — and announces
// the copies so the swarm can find them: the caretaker is usually
// nowhere near the chunk IDs, so without records planted on the nodes
// that ARE near, its copies are invisible to provider walks.
func (n *Node) Care(reg ports.Registry, ch link.CareHandle) {
	n.reg = reg
	// Once per file: a second handle would sweep the file twice in one tick, and the two sweeps
	// that confirm a loss must be separated in time.
	// Two handles for one file with different keys are both kept. Only one can open the layout, this
	// node cannot tell which until it has it, and the wrong one's sweep ends there, before any probe.
	if !slices.Contains(n.care, ch) {
		n.care = append(n.care, ch)
	}
	if !n.repairRunning {
		n.repairRunning = true
		n.clock.AfterFunc(n.cfg.RepairInterval, n.repairTick)
	}
	n.announceRepairQuorum(ch.Root) // become discoverable as a caretaker-judge (H7)
	n.lookupEntryAsync(reg, ch.Root, func(entry ports.Entry, ok bool, err error) {
		if err != nil || !ok {
			return
		}
		n.fetchManifestToKeep(entry, func(ferr error) {
			if ferr == nil {
				// Hold the WHOLE coded manifest, rebuilding any piece the swarm lost, so this
				// caretaker can re-seed every piece (healManifest) and not just the ones it found.
				if _, herr := pipeline.HealManifest(bg(), n.store, entry); herr != nil {
					n.logf(ports.LogWarn, "caretaker could not rebuild the manifest's lost pieces", "root", ch.Root, "err", herr)
				}
				var kept []ports.ChunkID
				for _, id := range manifestPieces(entry) {
					if ok, _ := n.store.Has(bg(), id); ok {
						kept = append(kept, id)
					}
				}
				n.announceAll(kept, func() {})
				n.reconcileWorkingSet(entry, ch)
			}
		})
	})
}

// reconcileWorkingSet drops a crashed repair's orphaned survivor fetches at
// boot. A repairing caretaker (or judging caretaker-judge) pulls up to
// k×stripes survivor chunks and drops them only in the post-reconstruction
// cleanup continuation — a restart in that window kills the chain, and the
// pulls otherwise sit in the store forever: record-less bytes counting against
// the pledge and read as local by the next sweep's includeLocal probe.
//
// The rule: a LEAF of this cared root, present in the store, with no proof in
// the PERSISTED backing, is an orphan. Every legitimate leaf holding carries a
// persisted proof (MsgStoreChunk refuses proof-less coded shards; the repair
// self-hold and NetGetRetain mint one; plain NetGet drops its working set,
// which this rule depends on). Manifest chunks are exempt — caretakers hold
// them bare by design (the warm start above). n.proofs (durable truth) is
// consulted, never proofMeta, which is rebuilt lazily at boot and would race.
// Runs from Care's warm-start continuation: at boot nothing is in flight, so
// the rule has no false positives.
func (n *Node) reconcileWorkingSet(entry ports.Entry, ch link.CareHandle) {
	m, err := pipeline.LoadLayout(bg(), n.store, entry, ch)
	if err != nil || m.K == 0 && len(m.Chunks) == 0 {
		return // layout not loadable: nothing to reconcile against
	}
	dropped := 0
	for _, id := range m.Leaves() {
		if ok, _ := n.store.Has(bg(), id); !ok {
			continue
		}
		if _, ok, _ := n.proofs.Get(id); ok {
			continue // proof-backed: a legitimate holding, keep it
		}
		n.dropHosted(id)
		dropped++
	}
	if dropped > 0 {
		n.logf(ports.LogInfo, "repair working set reconciled", "root", ch.Root, "dropped", dropped)
	}
}

// AnnounceHeld re-plants provider records for every chunk in the local
// store. Records live in peers' memories and die with processes — a
// daemon restarting with a disk full of chunks is invisible until it
// re-announces. Call after bootstrap; done receives the chunk count.
func (n *Node) AnnounceHeld(done func(int)) {
	if n.freeload {
		done(0) // it refuses to serve, so a record would only send readers to a refusal
		return
	}
	n.retryUnreadProofs()
	ids, err := n.store.List(bg())
	if err != nil {
		done(0)
		return
	}
	dht.SortByDistance(n.id, ids) // List order is map-random; sort for determinism
	// Announce under each chunk's PLACEMENT key — its column key when
	// coded, its own id otherwise — since that's where readers look. A
	// whole column shares one key, so we announce it once.
	seen := make(map[ports.Hash]bool)
	var keys []ports.Hash
	held := 0
	for _, id := range ids {
		if n.announceDenied(id) {
			continue // don't advertise taken-down content
		}
		key := ports.Hash(id)
		if m, ok := n.proofMeta[id]; ok { // resident: Root+Column, no paging in this all-held sweep
			key = placementKey(m.Root, id, m.Column)
		}
		// No local record is signed here. Signing one per held piece up front — 300k hybrid
		// signatures per sweep, on the loop — was 60% of a storage node's CPU on the test
		// network. The node answers for what it holds on demand (withSelfIfHeld), and the paced
		// announce below refreshes the local record as it reaches each key.
		held++
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	n.announceAll(keys, func() { done(held) })
}

// StartReprovide begins a self-rescheduling re-announce of all held content so a
// holder's provider records never lapse. Records carry a ProviderRecordTTL freshness
// lease and GetProviders serves ONLY Live records; AnnounceHeld runs once, at
// startup, and nothing else refreshes a general holder's records (repair re-plants
// only for -care'd roots). So without this a node holding content past the TTL goes
// silently undiscoverable ~TTL after boot — every GetProviders returns empty and its
// held content fails to fetch ("manifest chunks unreachable") while the daemon looks
// healthy (the residual; confirmed dark ~30 min after every restart under a real
// streaming load test). Re-announce at ProviderRecordTTL/2 (floored 60 s): a full
// AnnounceHeld re-stamps this node's OWN records AND re-plants them on near-nodes, so
// multi-holder discovery survives too — safe over a large held set now that the walk
// terminal is trampolined (no synchronous-continuation stack overflow). No-op when
// ProviderRecordTTL is 0 (records never expire). Call once after the initial
// AnnounceHeld; the next cycle is scheduled only after the previous completes, so a
// slow announce never overlaps itself.
func (n *Node) StartReprovide() {
	if n.cfg.ProviderRecordTTL <= 0 {
		return
	}
	every := n.cfg.ProviderRecordTTL / 2
	if every < 60*ports.Second {
		every = 60 * ports.Second
	}
	var tick func()
	tick = func() {
		n.AnnounceHeld(func(int) { n.clock.AfterFunc(every, tick) })
	}
	n.clock.AfterFunc(every, tick)
}

// announceAll plants "I have this" records on the nodes near each placement key.
// With domain diversity on (H5-B) the target set is the K NodeID-closest PLUS a
// domain-SPREAD near set, so the record also lands on honest nodes in domains an
// adversary surrounding the closest NodeIDs doesn't control — keeping it findable.
// An announce sweep is PACED. A storage node holds ~10^5 keys, each a lookup plus an
// announcement to each of its closest nodes; sweeping that as fast as the network answers
// starved the test network's whole VM — six nodes on two vCPUs, a sweep every 15 minutes —
// until its own network interface timed out. Discoverability does not ride on the sweep: a
// holder answers for what it holds (withSelfIfHeld), and placement puts pieces on the nodes a
// lookup asks. The sweep only refreshes records elsewhere, so it can take its time.
const (
	announceInFlight  = 4
	announcePerSecond = 5 // 20 still kept six nodes on two vCPUs at ~27% CPU each: each key is ~10 RPCs
)

func (n *Node) announceAll(ids []ports.ChunkID, done func()) {
	if len(ids) == 0 {
		done()
		return
	}
	next, finished := 0, 0
	var start func()
	one := func(id ports.ChunkID) {
		n.IterativeFindNode(id, func(closest []ports.NodeID) {
			var targets []ports.NodeID
			for _, t := range n.announceTargets(id, closest) {
				if t == n.id {
					continue
				}
				if n.corpseGated(t, n.clock.Now()) {
					n.Stats.HolderDialsSkipped++
					continue
				}
				targets = append(targets, t)
			}
			finish := func() {
				finished++
				if finished == len(ids) {
					done()
					return
				}
				start()
			}
			rec := n.providerRecord(id) // self-certifying announcement (H5)
			n.provs.Add(rec)            // and this node's own record, refreshed at the paced rate
			if len(targets) == 0 {
				finish()
				return
			}
			pending := len(targets)
			for _, t := range targets { // a key's targets in parallel too
				n.request(t, ports.Message{Kind: ports.MsgAddProvider, Target: id, Provider: &rec},
					func(ports.Message, error) {
						if pending--; pending == 0 {
							finish()
						}
					})
			}
		})
	}
	// At most announceInFlight keys at once, and at most announcePerSecond started per second.
	gap := ports.Second / announcePerSecond
	paused := false
	start = func() {
		if paused || next >= len(ids) || next-finished >= announceInFlight {
			return
		}
		id := ids[next]
		next++
		one(id)
		paused = true
		n.clock.AfterFunc(gap, func() {
			paused = false
			start()
		})
	}
	start()
}

// announceTargets is the set of nodes to plant a provider record on: the distance-
// closest, plus (when domain diversity is on) a domain-spread near set, deduped.
func (n *Node) announceTargets(key ports.Hash, closest []ports.NodeID) []ports.NodeID {
	if n.cfg.DHTDomainCap <= 0 {
		return closest
	}
	seen := make(map[ports.NodeID]bool, len(closest))
	out := make([]ports.NodeID, 0, len(closest)+n.cfg.K)
	for _, id := range append(append([]ports.NodeID(nil), closest...), n.diverseNear(key, n.cfg.K)...) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// repairTick sweeps all cared-for roots sequentially, then reschedules
// itself. Rescheduling only after the sweep finishes means sweeps never
// overlap, however long probing takes.
func (n *Node) repairTick() {
	// New tick, new corpse epoch: a peer whose retry ladder exhausts
	// anywhere in THIS tick is skipped by every gated leg for the tick's
	// remainder, so one sweep pays at most one discovery ladder per corpse
	// however long the sweep runs relative to the cooldown.
	n.sweepEpoch++
	// Age out lapsed provider records once per sweep so a departed holder's stale
	// record is reclaimed (not just filtered on read) even for keys never fetched
	// again — the memory half of the lifecycle. Cheap: O(records) per interval.
	n.provs.Evict(int64(n.clock.Now()))
	handles := append([]link.CareHandle(nil), n.care...)
	var nextRoot func(i int)
	nextRoot = func(i int) {
		if i == len(handles) {
			n.clock.AfterFunc(n.cfg.RepairInterval, n.repairTick)
			return
		}
		// The root advance posts through the loop: a root that
		// completes synchronously (denied, or a failed registry lookup) would
		// otherwise chain the whole cared set inline in one loop task.
		n.repairRoot(handles[i], func() { n.clock.AfterFunc(0, func() { nextRoot(i + 1) }) })
	}
	nextRoot(0)
}

// msBetween is a sweep-narration helper: the span from a to b in whole
// milliseconds of sim/wall time.
func msBetween(a, b ports.Time) int64 {
	return int64(b-a) / int64(ports.Millisecond)
}

// shardRef locates one stored shard of a file: which stripe, which
// position within it (0.k-1 data, k.n-1 parity), and which Merkle
// leaf it is (for re-attaching storage proofs on redistribution).
type shardRef struct {
	id      ports.ChunkID
	stripe  int
	pos     int
	leafIdx int
}

// rebuiltShardMatchesCommitment recomputes a reconstructed shard's spot-check root
// and compares it with the one the publisher committed for that leaf. An object
// with no commitment cannot be checked and is allowed through unchanged — the audit
// reports it as unaudited rather than this path refusing to repair it.
func (n *Node) rebuiltShardMatchesCommitment(m *manifest.Layout, r shardRef, data []byte) bool {
	if m.LeafBytes <= 0 || r.leafIdx < 0 || r.leafIdx >= len(m.ShardRoots) {
		return true
	}
	var want ports.Hash
	copy(want[:], m.ShardRoots[r.leafIdx])
	if got := por.ShardRoot(data, m.LeafBytes); got != want {
		n.logf(ports.LogWarn, "rebuilt shard does not match its committed spot-check root — not placing",
			"root", m.Root(), "shard", r.id, "column", r.pos, "want", want, "got", got)
		return false
	}
	return true
}

func (n *Node) repairRoot(ch link.CareHandle, done func()) {
	if n.isDenied(ch.Root) {
		done() // taken down: stop keeping it alive
		return
	}
	n.lookupEntryAsync(n.reg, ch.Root, func(entry ports.Entry, ok bool, err error) {
		if err != nil || !ok {
			// Observability: a silent skip here hid a caretaker that could
			// not even resolve the entry — indistinguishable from a healthy sweep.
			n.logf(ports.LogInfo, "repair sweep skipped: registry lookup failed", "root", ch.Root, "err", err)
			done()
			return
		}
		n.repairRootEntry(entry, ch, done)
	})
}

// repairRootEntry continues repairRoot once the registry entry is resolved
// (asynchronously: the lookup must not hold the loop on a chainless
// caretaker pointed at a network registry).
func (n *Node) repairRootEntry(entry ports.Entry, ch link.CareHandle, done func()) {
	// (Re)acquire the manifest each sweep: mostly local cache hits, but
	// a caretaker that missed its warm-start fetch keeps trying rather
	// than sitting out the crisis.
	n.fetchManifestToKeep(entry, func(ferr error) {
		if ferr != nil {
			// Observability: this silent return is the churn stall — a
			// caretaker that never reassembles the manifest never reaches the
			// probe/repair stage, and before this log it did so invisibly (the
			// sweep produced no output, indistinguishable from all-healthy).
			n.logf(ports.LogInfo, "repair sweep waiting: manifest not yet reassembled",
				"root", ch.Root, "err", ferr)
			done() // swarm can't supply it right now; retry next sweep
			return
		}
		if _, herr := pipeline.HealManifest(bg(), n.store, entry); herr != nil {
			n.logf(ports.LogWarn, "caretaker could not rebuild the manifest's lost pieces", "root", ch.Root, "err", herr)
		}
		n.repairRootWithLayout(entry, ch, done)
	})
}

// repairRootWithLayout is where the M11 privilege separation earns its
// keep: everything below runs on the LAYOUT alone. A caretaker repairs
// stripes, verifies rebuilt shards against the Merkle root, and re-seeds
// the swarm — while the content keys, and the bytes they unlock, remain
// sealed to it.
func (n *Node) repairRootWithLayout(entry ports.Entry, ch link.CareHandle, done func()) {
	m, err := pipeline.LoadLayout(bg(), n.store, entry, ch)
	if err != nil || m.K == 0 || len(m.Chunks) == 0 {
		n.logf(ports.LogInfo, "repair sweep skipped: layout not loadable", "root", entry.Root, "err", err)
		done()
		return
	}
	p := erasure.Params{K: m.K, N: m.N}
	refs := storedShards(m, p)

	// Phase clocks: sweep DURATION under dead holders is the unbounded
	// quantity — `-repair-interval` bounds only the idle gap — so every completed
	// sweep names where its time went (manifest-heal / probe / repair), making a
	// minutes-long sweep self-attributing in any run's journal.
	sweepStart := n.clock.Now()

	// Manifest chunks first: they have no parity, so the caretaker's
	// local copy is their only spare. Probe REMOTE availability (a
	// local copy would mask the swarm having lost it) and re-seed any
	// chunk the swarm no longer holds.
	n.healManifest(manifestPieces(entry), 0, func() {
		manifestDone := n.clock.Now()
		reachable := make(map[ports.ChunkID]bool, len(refs))
		// shardDoms records the failure domains each shard's providers span,
		// so repairStripes can spot a stripe whose shards have concentrated
		// into too few domains (the dispersion audit) even when the raw
		// count is fine.
		shardDoms := make(map[ports.ChunkID]map[uint64]bool, len(refs))
		next, inFlight, completed, finished := 0, 0, 0, false
		finishSweep := func() {
			if finished {
				return
			}
			finished = true
			reach := 0
			for _, r := range refs {
				if reachable[r.id] {
					reach++
				}
			}
			// Observability: a completed sweep now says what it saw, so a
			// healthy sweep is distinguishable from one that silently did nothing.
			// The "shards=… reachable=…" pair is parsed adjacently by the harness
			// (integration/durability/run.sh care_reachable); new fields append after.
			probeDone := n.clock.Now()
			n.logf(ports.LogInfo, "repair sweep complete", "root", m.Root(), "shards", len(refs), "reachable", reach,
				"manifest-heal-ms", msBetween(sweepStart, manifestDone), "probe-ms", msBetween(manifestDone, probeDone))
			n.repairStripes(m, p, refs, reachable, shardDoms, 0, func() {
				n.logf(ports.LogInfo, "repair pass complete", "root", m.Root(),
					"repair-ms", msBetween(probeDone, n.clock.Now()), "total-ms", msBetween(sweepStart, n.clock.Now()))
				done()
			})
		}
		var pump func()
		pump = func() {
			for !finished && inFlight < repairProbeConcurrency && next < len(refs) {
				r := refs[next]
				next++
				inFlight++
				n.probeShard(r.id, colKey(m.Root(), r.pos), true, func(ok bool, domains map[uint64]bool, holders map[ports.NodeID]bool) {
					reachable[r.id] = ok
					if ok {
						shardDoms[r.id] = domains
						n.noteHolders(bountyPosKey{root: m.Root(), stripe: r.stripe, pos: r.pos}, holders)
					}
					inFlight--
					completed++
					if completed == len(refs) {
						finishSweep()
						return
					}
					pump() // fill the freed slot
				})
			}
		}
		if len(refs) == 0 {
			finishSweep()
		} else {
			pump()
		}
	})
}

func (n *Node) healManifest(ids []ports.ChunkID, i int, done func()) {
	if i == len(ids) {
		done()
		return
	}
	id := ids[i]
	next := func() { n.healManifest(ids, i+1, done) }
	n.probeShard(id, id, false, func(ok bool, _ map[uint64]bool, _ map[ports.NodeID]bool) {
		if ok {
			next()
			return
		}
		c, err := n.store.Get(bg(), id)
		if err != nil {
			next() // we lost our copy too; nothing to re-seed from
			return
		}
		n.IterativeFindNode(id, func(closest []ports.NodeID) {
			n.placeAt(id, c.Data, nil, closest, n.cfg.Replication, nil, func(placed int) {
				if placed > 0 {
					n.Stats.ShardsRebuilt++
				}
				next()
			})
		})
	})
}

// storedShards lists every shard that physically exists for the file,
// in stripe order. (A short final stripe stores fewer than n — its
// implicit zero shards are math, not storage, and never need repair.)
func storedShards(m *manifest.Layout, p erasure.Params) []shardRef {
	dataIDs, parityIDs := m.ChunkIDs(), m.ParityIDs()
	var refs []shardRef
	for j := 0; j < p.Stripes(len(dataIDs)); j++ {
		lo, hi := j*p.K, min((j+1)*p.K, len(dataIDs))
		for i, id := range dataIDs[lo:hi] {
			refs = append(refs, shardRef{id: id, stripe: j, pos: i, leafIdx: lo + i})
		}
		for q, id := range parityIDs[j*p.ParityShards() : (j+1)*p.ParityShards()] {
			refs = append(refs, shardRef{
				id: id, stripe: j, pos: p.K + q,
				leafIdx: len(dataIDs) + j*p.ParityShards() + q,
			})
		}
	}
	return refs
}

// probeShard answers "does anyone have this chunk?" and reports the set
// of failure domains that actually HOLD it (each provider confirmed with a
// HasChunk round-trip — a bare provider record isn't trusted, so a stale
// record can't fool the dispersion audit into thinking a column is spread
// when it isn't). The audit uses that set to tell a column living in one
// domain (fragile) from one already across two (safe), and to see the
// difference after it adds a copy. includeLocal counts our own store; the
// manifest-heal path sets it false to ask whether the SWARM still holds it.
func (n *Node) probeShard(id ports.ChunkID, key ports.Hash, includeLocal bool, done func(ok bool, domains map[uint64]bool, holders map[ports.NodeID]bool)) {
	n.Stats.Probes++
	domains := map[uint64]bool{}
	holders := map[ports.NodeID]bool{} // the PEERS that confirmed the bytes (never this node)
	found := false
	if includeLocal && !n.transient(id) { // a borrowed or fetch-only piece is not a holder
		if ok, _ := n.store.Has(bg(), id); ok {
			found = true
			if n.domainID != 0 {
				domains[n.domainID] = true
			}
		}
	}
	n.resolveProviders(key, func(provs []ports.NodeID) {
		// Skip holders we recently failed to reach. A stale record to a dead
		// node otherwise costs a full RequestTimeout here, every column, every
		// sweep — the same dial-storm the fetch path fixed. Unfixed on
		// the probe path it stalls a repair sweep so badly it never completes,
		// so the caretaker never registers the loss and never repairs (the churn
		// field-test stall). Only the caretaker's sweep probes here, so a SOLE
		// cooled holder is skipped too (gateSoleCandidate, file.go): the cooldown
		// is capped and cleared by any inbound message, so a lone holder that
		// restarted is re-probed once its cooldown lapses.
		now := n.clock.Now()
		var try func(i int)
		try = func(i int) {
			if i >= len(provs) {
				done(found, domains, holders)
				return
			}
			if provs[i] == n.id {
				try(i + 1)
				return
			}
			// A cooldown skip reports this holder as absent for this sweep; a
			// later sweep past its cooldown re-probes in case it recovered.
			if n.corpseGated(provs[i], now) {
				n.Stats.HolderDialsSkipped++
				try(i + 1)
				return
			}
			pr := provs[i]
			n.request(pr, ports.Message{Kind: ports.MsgHasChunk, ChunkID: id},
				func(resp ports.Message, err error) {
					if err == nil && resp.Found {
						found = true
						holders[pr] = true
						if d := n.domainOf(pr); d != 0 {
							domains[d] = true
						}
						// Debug narration: name WHO confirmed each shard, so a
						// "reachable" verdict is attributable to a specific holder — a
						// probe-vs-holders-view divergence (real bytes on a node one
						// walk found and another didn't) is diagnosable from the
						// journal instead of reading as flicker.
						n.logf(ports.LogDebug, "shard confirmed", "chunk", id, "by", pr)
					}
					try(i + 1)
				})
		}
		try(0)
	})
}

// repairStripes walks the stripes, repairing each one whose losses exceed
// the slack — and, as the dispersion audit, also re-spreading any stripe
// whose reachable shards have concentrated so far into one failure domain
// that losing that domain would drop it below k (the same n-k budget that
// guards shard loss, applied to domain loss).
func (n *Node) repairStripes(m *manifest.Layout, p erasure.Params, refs []shardRef,
	reachable map[ports.ChunkID]bool, shardDoms map[ports.ChunkID]map[uint64]bool, stripe int, done func()) {

	// Group refs by stripe ONCE: the per-stripe walk below used to
	// rescan the whole refs slice every stripe — O(stripes × refs) work per sweep,
	// all of it monopolizing the loop on a large healthy file.
	numStripes := p.Stripes(len(m.Chunks))
	byStripe := make([][]shardRef, numStripes)
	for _, r := range refs {
		byStripe[r.stripe] = append(byStripe[r.stripe], r)
	}
	n.repairStripesFrom(m, p, byStripe, reachable, shardDoms, stripe, done)
}

func (n *Node) repairStripesFrom(m *manifest.Layout, p erasure.Params, byStripe [][]shardRef,
	reachable map[ports.ChunkID]bool, shardDoms map[ports.ChunkID]map[uint64]bool, stripe int, done func()) {

	if stripe == len(byStripe) {
		done()
		return
	}
	stripeRefs := byStripe[stripe]
	missing := 0
	// exclusive[d] counts this stripe's columns whose only known domain is
	// d — those a failure of domain d would take out. A column already
	// spread across ≥2 domains survives any single one and isn't counted.
	exclusive := map[uint64]int{}
	for _, r := range stripeRefs {
		if !reachable[r.id] {
			missing++
			n.noteLoss(bountyPosKey{root: m.Root(), stripe: stripe, pos: r.pos})
		} else if doms := shardDoms[r.id]; len(doms) == 1 {
			for d := range doms {
				exclusive[d]++
			}
		}
	}
	worst, dominant := 0, uint64(0)
	for d, c := range exclusive {
		if c > worst {
			worst, dominant = c, d
		}
	}
	// Losing the dominant domain would cost more than the n-k budget →
	// re-spread its exclusive columns even though the shard count is fine.
	var disperseShards map[ports.ChunkID]bool
	if worst > p.N-p.K {
		disperseShards = map[ports.ChunkID]bool{}
		for _, r := range stripeRefs {
			if doms := shardDoms[r.id]; len(doms) == 1 && doms[dominant] {
				disperseShards[r.id] = true
			}
		}
	}

	// Post the stripe advance through the loop: a HEALTHY stripe — the common
	// case, every sweep — continues synchronously, so an inline next walked
	// every stripe of a large file O(stripes) deep on one stack, in one loop
	// task. One tick per stripe bounds depth to O(1) and keeps the loop live.
	next := func() {
		n.clock.AfterFunc(0, func() { n.repairStripesFrom(m, p, byStripe, reachable, shardDoms, stripe+1, done) })
	}
	if missing > n.cfg.RepairSlack || len(disperseShards) > 0 {
		// Confirmation gate (network-durability §3: never trust one
		// sample). A probe verdict is a walk over provider records — a
		// noisy signal, and maximally noisy on a caretaker's FIRST
		// sweep after arming, when the publish's records may not have
		// converged to its fresh vantage: the captured run's first
		// sweep read 3 shards as missing that were never lost,
		// "repaired" them, and placed the rebuilds at replication N —
		// false copies nobody paid to place. So a repair (or
		// dispersion re-spread) fires only when the over-slack
		// observation PERSISTS across two consecutive sweeps; a clean
		// sweep resets. Costs one repair interval of latency on a true
		// loss. The counter stays ≥2 while the condition persists, so
		// a repair that fails (below k) retries every sweep without
		// re-confirming what the failed attempt just verified.
		key := stripeKey{root: m.Root(), stripe: stripe}
		n.repairConfirm[key]++
		if n.repairConfirm[key] < 2 {
			n.logf(ports.LogInfo, "stripe repair pending confirmation — one more sweep must agree",
				"root", m.Root(), "stripe", stripe, "missing", missing, "overexposed", len(disperseShards))
			next()
			return
		}
		if len(disperseShards) > 0 && missing <= n.cfg.RepairSlack {
			n.Stats.Dispersals++
			n.logf(ports.LogInfo, "dispersion re-spread", "root", m.Root(), "overexposed", len(disperseShards))
		}
		n.repairStripe(m, p, stripeRefs, disperseShards, dominant, next)
		return
	}
	delete(n.repairConfirm, stripeKey{root: m.Root(), stripe: stripe})
	// Degraded but still within the repair slack: parity/replication still
	// covers the loss, so reconstructing now would be premature — but narrate
	// it, so an operator who just killed a holder sees the caretaker NOTICE the
	// loss rather than apparent silence (acceptance F2). Repair fires only once
	// losses exceed the slack, which with the default replication takes more
	// than "a couple" of deaths.
	if missing > 0 {
		n.logf(ports.LogInfo, "stripe degraded, within repair slack — watching",
			"root", m.Root(), "stripe", stripe, "missing", missing, "slack", n.cfg.RepairSlack)
	}
	next()
}

// repairStripe fetches whatever shards of the stripe it can get — deliberately
// trying ALL of them, since the probe map may be stale by the time we act —
// reconstructs the rest, verifies every rebuilt shard against the manifest's
// hashes, and re-distributes the missing ones to fresh nodes. The caretaker keeps
// nothing afterward — it's a paramedic, not a hoarder. A failed attempt (below k
// fetchable) is counted and simply retried on the next sweep. selfHoldEligible
// reports whether the paramedic may KEEP a shard it rebuilt rather than push it to
// a remote holder — the (a-domain-fresh) gate. Two conditions, both required: the
// repair economy is ON (off ⇒ the exact prior remote-placement behavior), AND this
// node's own failure domain is not already holding a shard of the stripe
// (usedDomains, seeded from the survivors). The second is the S2-safety invariant:
// self-hold ONLY when it cannot reduce failure-domain diversity. Domain 0
// (unset/unknown) is never eligible — an unplaced node can't prove its domain is
// fresh, so it stays on the remote path.
func (n *Node) selfHoldEligible(usedDomains map[uint64]int) bool {
	if !n.cfg.RepairEconomy {
		return false
	}
	sd := n.domainOf(n.id)
	return sd != 0 && usedDomains[sd] == 0
}

func (n *Node) repairStripe(m *manifest.Layout, p erasure.Params, stripeRefs []shardRef, disperseShards map[ports.ChunkID]bool, avoidDomain uint64, done func()) {
	// One cached Merkle tree for the whole stripe repair: place/spread below build
	// a proof per shard, and the standalone manifest.Prove is O(n) per call, so this
	// was O(shards·n) on the loop. The tree makes each proof O(log n) and gives the
	// root without a second O(n) MerkleRoot recompute.
	tree := manifest.BuildTree(m.Leaves())
	root := tree.Root()
	realData := 0
	for _, r := range stripeRefs {
		if r.pos < p.K {
			realData++
		}
	}
	// What we already hold as a provider (a caretaker can be the closest
	// node to a column key, making it the legitimate host of that column)
	// must survive the paramedic cleanup below — otherwise repair would
	// delete the very shards it is meant to preserve. Only the copies we
	// fetch for THIS repair are temporary.
	heldBefore := make(map[ports.ChunkID]bool, len(stripeRefs))
	for _, r := range stripeRefs {
		if ok, _ := n.store.Has(bg(), r.id); ok {
			heldBefore[r.id] = true
		}
	}
	// The caretaker-judge quorum for this root: rebuilt shards PREFER holders
	// outside it. A claim excludes both the paramedic and the named
	// holder from judging, so with two caretakers a rebuilt shard placed on
	// the OTHER one leaves zero eligible judges — the claim dies silently and
	// the bounty starves (captured: all four of a repair's claims naming the
	// other caretaker as holder, quorum=2). Preference, never veto: a shard on
	// a judge still beats a shard nowhere, and the self-hold path is exempt
	// (claimant==holder is excluded once, the other judges still judge).
	// Resolved per repaired stripe — repairs are rare, the walk is cheap.
	n.resolveProviders(ports.ChunkID(careKey(root)), func(quorum []ports.NodeID) {
		judges := make(map[ports.NodeID]bool, len(quorum))
		for _, j := range quorum {
			judges[j] = true
		}
		n.repairStripeFetch(m, p, stripeRefs, disperseShards, avoidDomain, root, tree, realData, heldBefore, judges, done)
	})
}

func (n *Node) repairStripeFetch(m *manifest.Layout, p erasure.Params, stripeRefs []shardRef, disperseShards map[ports.ChunkID]bool, avoidDomain uint64, root ports.Hash, tree *manifest.Tree, realData int, heldBefore map[ports.ChunkID]bool, judges map[ports.NodeID]bool, done func()) {
	// Fetch by column: a stripe's shards register under their column key,
	// not their own id, so a plain fetchAll (which resolves by id) would
	// find nothing and every repair would fail to reconstruct.
	// nil budget: repair wants EVERY surviving column, because usedDomains is a
	// census the re-seed reads and a partial one would place a rebuilt shard into a
	// domain the walk simply never looked at.
	shards := make([][]byte, p.N) // built from whatever actually arrives
	arrived := func(r shardRef, data []byte) { shards[r.pos] = data }
	n.fetchStripeByColumn(root, stripeRefs, nil, gateSoleCandidate, arrived, func(unfetched []ports.ChunkID, usedDomains map[uint64]int) {
		cleanup := func() {
			for _, r := range stripeRefs {
				if !heldBefore[r.id] { // keep what we host; drop only fetched copies
					n.dropHosted(r.id)
				}
			}
			done()
		}
		if err := erasure.ReconstructStripe(p, shards, realData); err != nil {
			n.Stats.RepairFailures++ // below k fetchable right now; retry next sweep
			n.logf(ports.LogWarn, "repair below k", "root", root, "err", err)
			cleanup()
			return
		}
		// Trust the math, verify the bytes: every rebuilt shard must
		// hash to the ID the Merkle root committed to.
		for _, r := range stripeRefs {
			if ports.HashBytes(shards[r.pos]) != r.id {
				n.Stats.RepairFailures++
				n.logf(ports.LogWarn, "rebuilt shard hash mismatch", "root", root, "shard", r.id)
				cleanup()
				return
			}
		}
		n.Stats.Repairs++
		n.logf(ports.LogInfo, "stripe rebuilt", "root", root, "missing", len(unfetched))
		missing := make(map[ports.ChunkID]bool, len(unfetched))
		for _, id := range unfetched {
			missing[id] = true
		}
		var toPlace []shardRef
		for _, r := range stripeRefs {
			if missing[r.id] {
				toPlace = append(toPlace, r)
			}
		}
		// Re-seed each rebuilt shard onto its COLUMN — the nodes
		// closest to colKey(root, pos) — so it rejoins the hosts its
		// column-siblings already live on. Within-column anti-affinity
		// is then structural. Steer the rebuilt columns into failure
		// domains the surviving columns aren't already using
		// (usedDomains, seeded from the survivors), so repair rebuilds
		// spread rather than converging onto a few hosts as churn
		// shrinks the network. (r.pos is the shard's column: 0.k-1
		// data, k.n-1 parity.) Dispersion audit: after rebuilding,
		// place ONE extra copy of each over-exposed column (those
		// living in only the crowded domain) on a domain the stripe
		// isn't already using. The pinned column stays put; this just
		// adds diversity, so next sweep sees it spread across ≥2
		// domains and stops flagging it.
		var toSpread []shardRef
		for _, r := range stripeRefs {
			if disperseShards[r.id] && shards[r.pos] != nil {
				toSpread = append(toSpread, r)
			}
		}
		var spread func(i int)
		spread = func(i int) {
			if i == len(toSpread) {
				cleanup()
				return
			}
			r := toSpread[i]
			var proof *ports.StorageProof
			if pr, perr := tree.Prove(r.leafIdx); perr == nil {
				proof = &ports.StorageProof{Root: root, Index: pr.Index, Total: pr.Total,
					Path: pr.Path, Column: r.pos, LeafBytes: m.LeafBytes}
			}
			n.IterativeFindNode(colKey(root, r.pos), func(closest []ports.NodeID) {
				// Steer the extra copy AWAY from the crowded domain specifically,
				// so an over-exposed column gains a holder in a different one.
				candidates := n.preferFreshDomain(closest, map[uint64]int{avoidDomain: 1})
				n.placeAt(r.id, shards[r.pos], proof, candidates, 1, nil,
					func(int) { spread(i + 1) })
			})
		}

		// "stripe repaired" means the rebuilt pieces are on nodes again, not only reconstructed.
		reseeded := 0
		var place func(i int)
		place = func(i int) {
			if i == len(toPlace) {
				if reseeded == len(toPlace) {
					n.logf(ports.LogInfo, "stripe repaired", "root", root, "placed", reseeded)
				} else {
					n.logf(ports.LogWarn, "stripe rebuilt but not all placed", "root", root, "placed", reseeded, "of", len(toPlace))
				}
				spread(0)
				return
			}
			r := toPlace[i]
			// A REBUILT SHARD IS CHECKED AGAINST THE COMMITMENT BEFORE IT IS
			// PLACED. Reconstruction is arithmetic over shards other nodes
			// supplied, so "the stripe decoded" is not the same claim as "these
			// are the committed bytes" (B7: our own prior steps lie until proven
			// otherwise). Placing a shard whose spot-check root does not match
			// would seat bytes that fail every future audit and slash the honest
			// host that accepted them — a silent-loss shape (S3) that surfaces
			// only as an unexplained audit failure much later.
			if !n.rebuiltShardMatchesCommitment(m, r, shards[r.pos]) {
				place(i + 1)
				return
			}
			var proof *ports.StorageProof
			auditable := false
			if pr, perr := tree.Prove(r.leafIdx); perr == nil {
				proof = &ports.StorageProof{Root: root, Index: pr.Index, Total: pr.Total,
					Path: pr.Path, Column: r.pos, LeafBytes: m.LeafBytes}
				auditable = m.LeafBytes > 0
			}
			// The bounty pays the NEW HOLDER, so name the FIRST node that accepts
			// the rebuilt shard as the claim's payee (design §8b).
			var holder ports.NodeID
			n.IterativeFindNode(colKey(root, r.pos), func(closest []ports.NodeID) {
				candidates := preferNonJudges(n.preferFreshDomain(closest, usedDomains), judges)
				want := n.cfg.Replication
				// Domain-fresh self-hold. With the economy on, the paramedic KEEPS
				// the shard it rebuilt (becoming the payee) IFF its own
				// failure domain is unused by this stripe: it funds the node
				// that bore the reconstruction (bandwidth + the ~640MiB-1GiB
				// RAM peak) WITHOUT reducing failure-domain diversity —
				// self-hold only when it cannot. Economy off, or domain
				// already used, falls straight through to the remote placement
				// exactly as before.
				if n.selfHoldEligible(usedDomains) &&
					n.hostShardLocally(r.id, shards[r.pos], proof) {
					holder = n.id
					// Announce the self-held position now, for the reason a stored
					// placement announces (MsgStoreChunk): unannounced, the next sweep
					// cannot see it and rebuilds it again.
					n.announceAll([]ports.ChunkID{ports.ChunkID(colKey(root, r.pos))}, func() {})
					usedDomains[n.domainOf(n.id)]++
					heldBefore[r.id] = true // now genuinely held — cleanup must not drop it
					want--
				}
				finish := func(placed int) {
					// A repair landed if we placed remotely OR self-held; either way
					// name the holder and claim the bounty, verified by the quorum.
					if placed > 0 || holder != (ports.NodeID{}) {
						n.Stats.ShardsRebuilt++
						reseeded++
						n.emitRepairClaim(root, r, holder, auditable)
					}
					place(i + 1)
				}
				if want <= 0 {
					finish(0) // self-hold already satisfied the replication target
					return
				}
				n.placeAt(r.id, shards[r.pos], proof, candidates, want,
					func(target ports.NodeID) {
						if holder == (ports.NodeID{}) {
							holder = target
						}
						if d := n.domainOf(target); d != 0 {
							usedDomains[d]++
						}
					},
					finish)
			})
		}
		place(0)
	})
}

// preferNonJudges stably reorders placement candidates so nodes OUTSIDE the
// caretaker-judge quorum come first: a repair claim excludes both the
// paramedic and the named holder from judging, so a rebuilt shard placed on
// the only other judge leaves the claim with nobody to judge it. Stable, so
// the domain-diversity preference order is preserved within each class; a
// judge still accepts when no civilian will (preference, not veto — the
// residual starvation stays narrated by emitRepairClaim).
func preferNonJudges(candidates []ports.NodeID, judges map[ports.NodeID]bool) []ports.NodeID {
	if len(judges) == 0 {
		return candidates
	}
	out := make([]ports.NodeID, 0, len(candidates))
	var deferred []ports.NodeID
	for _, id := range candidates {
		if judges[id] {
			deferred = append(deferred, id)
		} else {
			out = append(out, id)
		}
	}
	return append(out, deferred...)
}

// stripeKey names one erasure stripe of one cared root — the unit the
// repair-confirmation gate counts observations over.
type stripeKey struct {
	root   ports.Hash
	stripe int
}
