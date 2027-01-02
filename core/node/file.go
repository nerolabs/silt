// File-level behaviors: pushing a freshly-added file out into the swarm
// (Distribute) and pulling one back from it (NetGet).
//
// NetGet's trick is reuse: it does the networking — resolve providers,
// fetch chunks, verify each on receipt — into the node's LOCAL store,
// then hands the final assembly (Merkle verification, erasure repair,
// decryption, joining) to pipeline.Get, the exact same code path the
// single-store CLI uses. The network layer moves bytes; the pipeline
// decides if they're true.
package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/nerolabs/silt/core/dht"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/ports"
)

// Distribute pushes every chunk of a locally-added file out to the swarm,
// making the receiving nodes providers. An erasure-coded file is placed
// by COLUMN — all shards of one shard-position across every stripe land
// together on the cfg.Replication nodes closest to that column's key
// (hash(root‖col)), so one host holds one shard of each stripe and a
// reader finds a whole column in one lookup. Manifest chunks and uncoded
// files fall back to per-chunk placement under each chunk's own id. If
// keepLocal is false the local copies are deleted afterward: the publisher
// walks away and the swarm alone carries the file. done receives the
// number of chunk-replica placements that succeeded and, per tenet B7 (no
// optimistic operations), a non-nil error if the file was not placed
// durably enough to be retrievable: any MANIFEST chunk (or any chunk of an
// uncoded file, which carries no parity) that landed on no node, OR any
// erasure STRIPE left with fewer placed shards than reconstruction needs
// A link is unretrievable in all three cases, so the caller must NOT
// register/return one for it.
func (n *Node) Distribute(entry ports.Entry, m *manifest.Manifest, keepLocal bool, done func(placed int, err error)) {
	n.distributeFrom(n.store, entry, m, keepLocal, done)
}

// DistributeFrom scatters a file staged in an external scratch store —
// how the daemon's UI publishes without the staging ever touching the
// node's storage pledge (the M9 rule: pledges bound hosting, not
// staging). The scratch copies are deleted as they ship.
func (n *Node) DistributeFrom(src ports.ChunkStore, entry ports.Entry, m *manifest.Manifest, done func(placed int, err error)) {
	n.distributeFrom(src, entry, m, false, done)
}

func (n *Node) distributeFrom(src ports.ChunkStore, entry ports.Entry, m *manifest.Manifest, keepLocal bool, done func(placed int, err error)) {
	leaves := m.Leaves()
	// One cached Merkle tree for the whole distribution: a proof is built per
	// shard below, and the standalone manifest.Prove is O(n) per call (it
	// rehashes subtrees), so proving S shards over an n-leaf manifest was
	// O(S·n) ≈ O(n²) on the loop — seconds for a large file. The tree makes
	// each proof O(log n), and tree.Root reuses the same build instead of
	// recomputing the root O(n).
	tree := manifest.BuildTree(leaves)
	root := tree.Root()
	ml, mlErr := pipeline.ParseManifestLayout(entry)
	if mlErr != nil {
		done(0, fmt.Errorf("distribute: %w", mlErr))
		return
	}
	mpieces := ml.All() // the format tag is not a chunk: it is never placed
	manifestN := len(mpieces)
	ids := append(append([]ports.ChunkID{}, mpieces...), leaves...)
	placed := 0
	// B7: a chunk we actively tried to place but no node accepted (all
	// candidates full or unreachable) can strand content behind an
	// unretrievable link. We track placement so publish fails loudly instead
	// of returning a dangling link. (A convergent-dedup SKIP — chunk already
	// in the swarm, not re-shipped — never reaches placeAt, so it can't trip
	// this.)
	var distErr error
	// shardPlaced[i] records whether ids[i] landed on at least one node, so
	// after distribution we can verify every erasure stripe kept enough
	// placed shards to be reconstructable — the data-shard analogue of
	// the required-chunk (manifest / uncoded) check below.
	shardPlaced := make([]bool, len(ids))
	placedByID := map[ports.ChunkID]bool{} // manifest pieces that landed on at least one node
	// usedDomains counts how many of this file's columns already live in
	// each failure domain, so the next column prefers a domain not yet
	// used — spreading columns across AS/rack/geo/operator, not just node
	// IDs, so one domain failing costs a stripe at most one shard.
	usedDomains := map[uint64]int{}

	// Placement groups: each is one DHT key and the chunks that share it.
	// Manifest chunks and uncoded data are one-per-group under their own
	// id; an erasure-coded file's shards group by COLUMN under colKey, so
	// a whole column lands on the same hosts — one shard per stripe each,
	// making anti-affinity structural rather than a placement heuristic.
	type group struct {
		key      ports.Hash
		members  []int // indices into ids
		column   bool  // a coded column (domain-spread); vs manifest/uncoded
		required bool  // no redundancy (manifest chunk or uncoded data): every one MUST place, or the file is unretrievable (B7)
	}
	var groups []group
	// Manifest pieces are placed one per group under their own id, on the nodes closest to it,
	// because that is where a fetcher walking to the id finds them: they travel without a storage
	// proof, so they register under their id, not a column key. A coded manifest's pieces each get
	// their own copies like any shard, and any k of a stripe's n rebuild it (manifestcode.go).
	// Every piece must place, or the publish fails loud (B7), as for an uncoded frame. Two pieces
	// can be the same bytes (a one-frame stripe's frame recurs among its parity), so each distinct
	// id is placed once; placing it twice would find the publisher's copy already shipped and gone.
	seenManifest := map[ports.ChunkID]bool{}
	for i := 0; i < manifestN; i++ {
		if seenManifest[ids[i]] {
			continue
		}
		seenManifest[ids[i]] = true
		groups = append(groups, group{key: ids[i], members: []int{i}, required: true})
	}
	byCol := map[int][]int{}
	var cols []int
	addToCol := func(col, i int) {
		if _, seen := byCol[col]; !seen {
			cols = append(cols, col)
		}
		byCol[col] = append(byCol[col], i)
	}
	if m.K == 0 {
		for i := manifestN; i < len(ids); i++ {
			groups = append(groups, group{key: ids[i], members: []int{i}, required: true})
		}
	} else {
		for i := manifestN; i < len(ids); i++ {
			addToCol(columnOfLeaf(m, i-manifestN), i)
		}
	}
	sort.Ints(cols) // deterministic order
	for _, col := range cols {
		groups = append(groups, group{key: colKey(root, col), members: byCol[col], column: true})
	}

	// A redundancy-free chunk (manifest / uncoded data) gets no second copy,
	// so a single transient placement failure — common on the relay path once
	// the nearest nodes cap out and load shifts onto NATed hosts — strands the
	// whole file; a coded column landing nowhere costs every stripe one shard.
	// Retry a group that lands NOWHERE, with a fresh lookup each time
	// (reachability may have recovered, or a still-open node surfaces), before
	// failing loud per B7.
	const placeAttempts = 4

	// Groups are independent — each has its own key, its own lookup and its
	// own holders — so up to placeGroupsInFlight of them run at once. Run one
	// after another, a small file's eight groups cost eight lookups and
	// twenty-four sends end to end; overlapped, the publish waits for roughly
	// the slowest single group. The cap bounds the chunk bytes in flight for a
	// large file. Every callback lands on the node's loop, so the shared
	// counters below need no locking.
	const placeGroupsInFlight = 8

	started, finished, ended := 0, 0, false
	var startGroup func(g, attempt int)
	var pump func()
	groupDone := func() {
		finished++
		pump()
	}
	pump = func() {
		for started < len(groups) && started-finished < placeGroupsInFlight {
			started++
			startGroup(started-1, 0)
		}
		if finished < len(groups) || ended {
			return
		}
		ended = true
		// B7 / before returning a link, verify every erasure stripe
		// kept enough placed shards to reconstruct. Column placement means
		// a shard-position that landed on no node is missing from EVERY
		// stripe; if that leaves a stripe with fewer stored shards than it
		// needs, the file is unrecoverable and we must fail loud — never
		// register a link for content the swarm can't rebuild.
		if ml.Coded && distErr == nil {
			if ok, s, cnt, need := pipeline.ManifestRecoverable(ml, func(id ports.ChunkID) bool { return placedByID[id] }); !ok {
				distErr = fmt.Errorf("manifest stripe %d unrecoverable: only %d pieces placed, need %d (network full or unreachable)", s, cnt, need)
			}
		}
		if m.K != 0 && distErr == nil {
			if s, cnt, stored, need := understockedStripe(m, manifestN, shardPlaced); s >= 0 {
				distErr = fmt.Errorf("stripe %d unrecoverable: only %d of %d shards placed, need %d (network full or unreachable)",
					s, cnt, stored, need)
			}
		}
		n.logf(ports.LogInfo, "file distributed", "root", root, "chunks", len(ids), "placements", placed)
		done(placed, distErr)
	}
	startGroup = func(g, attempt int) {
		grp := groups[g]
		n.IterativeFindNode(grp.key, func(closest []ports.NodeID) {
			// Steer a coded column onto a domain no other column has used
			// yet. Manifest chunks and uncoded files place on raw closest —
			// they carry no column anti-affinity to preserve.
			//
			// Columns in flight together have not landed yet, so steering on
			// landed holders alone would let them all pick the same domain.
			// A column instead claims the domains of the holders it is about
			// to ask as soon as it chooses them; a holder that accepts in
			// place of one of those counts when it lands.
			candidates := closest
			claimed := map[ports.NodeID]bool{}
			if grp.column {
				candidates = n.preferFreshDomain(closest, usedDomains)
				for _, id := range candidates {
					if len(claimed) == n.cfg.Replication {
						break
					}
					if id == n.id {
						continue
					}
					claimed[id] = true
					if d := n.domainOf(id); d != 0 {
						usedDomains[d]++
					}
				}
			}
			groupPlaced := 0
			var nextMember func(k int)
			nextMember = func(k int) {
				if k == len(grp.members) {
					// A group that landed nowhere: retry with a fresh lookup,
					// then decide. A REQUIRED group (manifest chunk / uncoded
					// data, no parity) failing is fatal on its own — fail loud
					// (B7). A coded COLUMN landing nowhere isn't necessarily
					// fatal (a stripe survives losing up to n-k shards), so we
					// retry it too but let the per-stripe check above be judge.
					if groupPlaced == 0 && (grp.required || grp.column) {
						if attempt+1 < placeAttempts {
							startGroup(g, attempt+1)
							return
						}
						if grp.required && distErr == nil {
							kind := "manifest"
							if grp.members[0] >= manifestN {
								kind = "data"
							}
							distErr = fmt.Errorf("%s chunk %s placed on no node after %d attempts (network full or unreachable)",
								kind, ids[grp.members[0]], placeAttempts)
						}
					}
					groupDone()
					return
				}
				id := ids[grp.members[k]]
				c, err := src.Get(bg(), id)
				if err != nil { // convergent dedup can mean it already shipped
					// Defer: a column whose members all dedup away
					// otherwise skips through them inline, O(members) deep.
					n.clock.AfterFunc(0, func() { nextMember(k + 1) })
					return
				}
				// Shards travel with their Merkle inclusion proof (so hosts
				// can answer storage challenges) tagged with their column,
				// plus the spot-check leaf width the object was committed at,
				// so a host can open a challenge against the geometry the
				// publisher used; manifest chunks aren't tree leaves, go bare,
				// and aren't audited.
				var proof *ports.StorageProof
				if li := grp.members[k] - manifestN; li >= 0 {
					if p, perr := tree.Prove(li); perr == nil {
						proof = &ports.StorageProof{Root: root, Index: p.Index,
							Total: p.Total, Path: p.Path, Column: columnOfLeaf(m, li),
							LeafBytes: m.LeafBytes}
					}
				}
				n.placeAt(id, c.Data, proof, candidates, n.cfg.Replication,
					func(target ports.NodeID) {
						placed++
						groupPlaced++
						n.Stats.ShardsPlaced++
						if grp.column && !claimed[target] {
							claimed[target] = true
							if d := n.domainOf(target); d != 0 {
								usedDomains[d]++
							}
						}
					},
					func(np int) {
						shardPlaced[grp.members[k]] = np > 0
						if grp.members[k] < manifestN && np > 0 {
							placedByID[id] = true
						}
						// Keep the local copy of any redundancy-free chunk or
						// coded shard that still has no home (a retry may yet
						// ship it, or the publish fails loud); otherwise the
						// publisher walks away and the swarm alone carries it.
						if !((grp.required || grp.column) && np == 0) && !keepLocal {
							src.Delete(bg(), id)
						}
						nextMember(k + 1)
					})
			}
			nextMember(0)
		})
	}
	pump()
}

// understockedStripe returns the first erasure stripe left with too few
// placed shards to reconstruct (or -1 if every stripe is safe), plus counts
// for a diagnostic. shardPlaced is indexed over ids = [manifest chunks ‖
// data leaves ‖ parity leaves]. A stripe reconstructs from any k of its n
// coded shards; in a short final stripe the k−r missing data positions are
// known-zero padding, free to the decoder, so that stripe needs only its r
// real-data-shard count placed among stored (real-data + parity) shards — a
// full stripe therefore needs k, the last may need fewer.
func understockedStripe(m *manifest.Manifest, manifestN int, shardPlaced []bool) (stripe, placed, stored, need int) {
	dataN, k, nn := len(m.Chunks), m.K, m.N
	parPer := nn - k
	stripes := (dataN + k - 1) / k
	for s := 0; s < stripes; s++ {
		r := k
		if rem := dataN - s*k; rem < r {
			r = rem
		}
		cnt := 0
		for i := s * k; i < s*k+r; i++ {
			if shardPlaced[manifestN+i] {
				cnt++
			}
		}
		for pj := s * parPer; pj < (s+1)*parPer; pj++ {
			if idx := manifestN + dataN + pj; idx < len(shardPlaced) && shardPlaced[idx] {
				cnt++
			}
		}
		if cnt < r {
			return s, cnt, r + parPer, r
		}
	}
	return -1, 0, 0, 0
}

// placeAt walks candidates in order (skipping self) until want have
// accepted or the list runs out. A full node's refusal (ErrStoreFull →
// OK=false) just means the next candidate gets asked — spill-over is
// how a capacity-bounded network fills evenly. accepted (optional)
// fires per accepting node; done receives the acceptance count.
//
// The first want candidates are asked at once, and each refusal or error
// hands its slot to the next candidate in line. So the copies cost one round
// trip rather than want of them, no more than want sends are ever
// outstanding, and the holders are the ones a one-at-a-time walk would reach.
func (n *Node) placeAt(id ports.ChunkID, data []byte, proof *ports.StorageProof,
	candidates []ports.NodeID, want int, accepted func(ports.NodeID), done func(placed int)) {

	placed, inFlight, next, ended := 0, 0, 0, false
	var fill func()
	fill = func() {
		for placed+inFlight < want && next < len(candidates) {
			target := candidates[next]
			next++
			if target == n.id {
				continue
			}
			inFlight++
			msg := ports.Message{Kind: ports.MsgStoreChunk, ChunkID: id, Data: data, Proof: proof}
			n.request(target, msg, func(resp ports.Message, err error) {
				// Debug narration: an errored/refused attempt walks to the NEXT
				// candidate, but the store may have completed on this one — a lost ack
				// mints a silent extra copy. Name every attempt so the disk census can
				// be correlated with the sender's view.
				n.logf(ports.LogDebug, "place attempt", "chunk", id, "target", target, "ok", err == nil && resp.OK, "err", err)
				inFlight--
				if err == nil && resp.OK {
					placed++
					if accepted != nil {
						accepted(target)
					}
				}
				fill()
			})
		}
		// A reply that arrives inside n.request re-enters fill, so the outer
		// call can find the walk already finished.
		if inFlight == 0 && !ended {
			ended = true
			done(placed)
		}
	}
	fill()
}

// resolveProviders finds nodes claiming to hold id: local records plus
// a GetProviders walk toward the key, run to convergence so EVERY
// discoverable record is collected. An earlier version stopped at the
// first record found — and the audit scenario's liars exposed that as a
// real fragility: the one record you stop on may be a fake provider
// while honest replicas sit undiscovered. Results are deduped and
// sorted by distance to the key so retrieval order is deterministic.
func (n *Node) resolveProviders(id ports.ChunkID, done func([]ports.NodeID)) {
	seen := make(map[ports.NodeID]bool)
	var acc []ports.NodeID
	add := func(ids []ports.NodeID) {
		for _, p := range ids {
			if !seen[p] {
				seen[p] = true
				acc = append(acc, p)
			}
		}
	}
	add(n.acceptedProviderIDs(id, n.provs.Get(id)))
	finish := func() {
		dht.SortByDistance(id, acc)
		// Non-globality signal (R-2 /): if a key's whole discoverable provider
		// set has collapsed into ONE failure domain, it is one key-surround from
		// being censorable at the routing layer for a fetcher who consented to no
		// takedown. Surface it — silent routing censorship becomes a measurable
		// event. Only bites when domains are actually declared (a domainless
		// swarm reads every provider as its own group, so this never
		// false-fires). Warn only on a genuine COLLAPSE: several providers all
		// sharing one declared failure domain (sn==1 with >1 provider). A single
		// provider, or a domainless swarm (every provider its own group), is not
		// a collapse and stays quiet.
		if len(acc) > 1 {
			if sn := n.survivorNakamoto(acc); sn <= 1 {
				n.logf(ports.LogWarn, "provider set collapsed to one failure domain — near-censorable (non-globality)",
					"key", id, "providers", len(acc), "survivor-nakamoto", sn)
			}
		}
		done(acc)
	}
	w := n.newWalk(ports.MsgGetProviders, id,
		func(recs []ports.ProviderRecord) bool {
			add(n.acceptedProviderIDs(id, recs)) // verify each re-served record (H5)
			return false                         // keep walking: we want all records, not the first
		},
		func([]ports.NodeID) {
			// After the distance walk (which converges onto the NodeIDs nearest the
			// key — the ones an adversary would surround), also sweep a domain-SPREAD
			// near set (H5-B), so honest cross-domain record-holders are queried and
			// key-surround can't suppress discovery. No-op when diversity is off.
			if n.cfg.DHTDomainCap <= 0 {
				finish()
				return
			}
			n.sweepProviders(id, n.diverseNear(id, n.cfg.K),
				func(recs []ports.ProviderRecord) { add(n.acceptedProviderIDs(id, recs)) },
				finish)
		})
	w.step()
}

// survivorNakamoto counts the distinct failure domains represented in a resolved
// provider set — the raw non-globality metric (immutable #5 /). It is the survivor
// Nakamoto-coefficient over failure domains: a censor must eclipse THIS MANY
// independent domains to make the content undiscoverable, so a set spread across many
// domains is censorship-resistant and one collapsed to a single domain is one
// key-surround from dark. Mirrors the C2 convention — each distinct declared domain
// is one group, and a provider whose domain this node has not learned counts as its
// own (an unknown position, conservatively treated as independent). The RAW scalar
// ships in M0 (the data — signed provider records + gossiped domains — already
// exists); the ZK/PIR wrapper that verifies it as a lower bound ≥ t WITHOUT revealing
// which domains is post-M0 (H9). Observability, never enforcement.
func (n *Node) survivorNakamoto(ids []ports.NodeID) int {
	domains := map[uint64]bool{}
	unknown := 0
	for _, id := range ids {
		if d := n.domainOf(id); d != 0 {
			domains[d] = true
		} else {
			unknown++
		}
	}
	return len(domains) + unknown
}

// SurvivorNakamoto reports the failure-domain diversity of the providers this node
// currently knows for key — the raw survivor Nakamoto-coefficient over failure
// domains (non-globality metric, immutable #5 /). 1 = one key-surround from
// dark. Computed over the LOCALLY-known, accepted (signed, verified) providers; a
// live query (resolveProviders) widens the set first for a fetch-time reading.
func (n *Node) SurvivorNakamoto(key ports.ChunkID) int {
	return n.survivorNakamoto(n.acceptedProviderIDs(key, n.provs.Get(key)))
}

// fetchFrom pulls one chunk from a known provider set into the local
// store, trying them in order and hash-verifying every byte before it is
// kept (a provider serving garbage is just skipped). Reports whether the
// chunk is now held. Shared by per-chunk and per-column fetch.
//
// A whole sweep of the provider set can fail *transiently* rather than
// because nobody has the chunk: once the public rendezvous node caps out,
// every byte to a NATed provider funnels through the relay, whose per-peer
// splice slots saturate under concurrent fan-out and return "relay at
// capacity". Those slots free within moments, so a backed-off re-sweep
// usually succeeds — the fetch-side analogue of the placement retry.
// We re-sweep only when at least one provider failed with a transport error
// (timeout / relay refusal); a sweep where every provider cleanly answered
// "don't have it" is a real miss and retrying it would just burn time.
func (n *Node) fetchFrom(id ports.ChunkID, provs []ports.NodeID, done func(bool)) {
	n.fetchFromPolicy(id, provs, dialSoleCandidate, done)
}

// soleCandidatePolicy says what a corpse-gated holder means when it is the ONLY candidate left.
type soleCandidatePolicy int

const (
	// dialSoleCandidate: dial it anyway. The negative cache is an optimization and must never be
	// the reason a foreground fetch, or a repair-claim judge's evidence, comes up empty.
	dialSoleCandidate soleCandidatePolicy = iota
	// gateSoleCandidate: skip it like any other cooled corpse. Only the caretaker's own repair
	// sweep uses this. A shard whose only holders are corpses costs that sweep a full retry
	// ladder per shard (and a FetchAttempts re-sweep on top), and the sweep re-runs every tick, so
	// without the gate a lost stripe, or one whose sole holder died, re-paid the ladders on every
	// sweep forever: measured at 77-121 s per sweep at a 35 s tick, with the decaying cooldown
	// never engaging. Skipping is bounded: the cooldown is capped (corpseStreakCap), any inbound
	// message from the holder clears it, and a sweep past the cooldown dials it again. The worst
	// case is a live sole holder written off for one cooldown, so the caretaker rebuilds a shard
	// that existed; a judge never takes this path, so no bounty is paid on that verdict.
	gateSoleCandidate
)

func (n *Node) fetchFromPolicy(id ports.ChunkID, provs []ports.NodeID, sole soleCandidatePolicy, done func(bool)) {
	attempt := 0
	var sweep func()
	sweep = func() {
		if ok, _ := (workingStore{n}).Has(bg(), id); ok {
			// Defer: the first sweep runs on the caller's stack, so an
			// inline done here recurses a per-column chain O(ids) deep when the
			// column is already held.
			// A copy only a user's fetch holds is claimed until then, or that fetch could end first
			// and take it away.
			if n.workingWant[id] > 0 {
				claim := []ports.ChunkID{id}
				n.wantWorking(claim)
				n.clock.AfterFunc(0, func() { done(true); n.releasePulled(claim, true) })
				return
			}
			n.clock.AfterFunc(0, func() { done(true) })
			return
		}
		transient := false
		// Only skip cooled-down holders if a live alternative exists this sweep.
		// The negative cache is an optimization — it must NEVER be the reason a
		// fetch fails. A required chunk (e.g. a manifest chunk)
		// can have a single provider that timed out transiently — a node that
		// restarted and is already re-announcing — and if it's the only
		// candidate we must dial it, not report the content unreachable.
		now := n.clock.Now()
		anyLive := false
		for _, p := range provs {
			if p == n.id {
				continue
			}
			if n.corpseGated(p, now) {
				continue
			}
			anyLive = true
			break
		}
		var try func(i int)
		try = func(i int) {
			if i >= len(provs) {
				attempt++
				if transient && attempt < n.cfg.FetchAttempts {
					n.clock.AfterFunc(ports.Duration(attempt)*n.cfg.FetchBackoff, sweep)
					return
				}
				// Defer: with an empty (or all-skipped) provider set this
				// exit is reached synchronously — the fresh-root condition — and an
				// inline done recurses the calling chain on this stack.
				n.clock.AfterFunc(0, func() { done(false) })
				return
			}
			if provs[i] == n.id {
				try(i + 1)
				return
			}
			// Skip a holder we recently failed to reach: a stale record to a
			// dead node otherwise costs a full RequestTimeout here, every
			// column, every sweep. A cooldown skip is NOT transient —
			// it must not trigger the FetchAttempts re-sweep amplification;
			// the shard just goes unfetched this round and a later sweep, past
			// the holder's cooldown, re-probes in case it recovered. Guarded by
			// anyLive so we never skip our only remaining candidate, unless the caller is the
			// caretaker's sweep (gateSoleCandidate).
			if anyLive || sole == gateSoleCandidate {
				if n.corpseGated(provs[i], now) {
					n.Stats.HolderDialsSkipped++
					try(i + 1)
					return
				}
			}
			n.request(provs[i], ports.Message{Kind: ports.MsgFetchChunk, ChunkID: id},
				func(resp ports.Message, err error) {
					if err == nil && resp.Found {
						c := ports.Chunk{ID: id, Data: resp.Data}
						if c.Verify() && n.putPulled(c) == nil { // a node that trusts is a bug
							n.Stats.PiecesPulled++
							// Debug narration: fetch-pulls write bytes with NO
							// provider record — name them so a disk census can tell a
							// pulled copy from a placed one.
							n.logf(ports.LogDebug, "chunk pulled", "chunk", id, "from", provs[i])
							done(true)
							return
						}
					}
					if err != nil {
						transient = true // timeout or relay-at-capacity: worth a re-sweep
					}
					try(i + 1)
				})
		}
		try(0)
	}
	sweep()
}

// FetchChunk gets one chunk into the local store, resolving its providers
// by its own id (manifest chunks and uncoded files). Column shards are
// fetched via fetchColumn instead.
func (n *Node) FetchChunk(id ports.ChunkID, done func(error)) {
	if ok, _ := (workingStore{n}).Has(bg(), id); ok { // hosted, or already pulled into scratch
		// Defer the held fast path through the loop: fetchAll /
		// fetchColumn advance their chains from this callback, so an inline
		// return here recurses O(ids) deep over a fully-held list.
		n.clock.AfterFunc(0, func() { done(nil) })
		return
	}
	n.resolveProviders(id, func(provs []ports.NodeID) {
		n.fetchFrom(id, provs, func(ok bool) {
			if ok {
				done(nil)
				return
			}
			done(fmt.Errorf("chunk %s: no reachable provider (of %d known)", id, len(provs)))
		})
	})
}

// fetchColumn resolves a column's providers once and pulls every shard of
// that column from them — the whole column in a single lookup instead of
// one lookup per shard. Reports which ids couldn't be fetched.
func (n *Node) fetchColumn(root ports.Hash, col int, ids []ports.ChunkID, done func(missing []ports.ChunkID)) {
	n.resolveProviders(colKey(root, col), func(provs []ports.NodeID) {
		n.fetchEach(ids, provs, done)
	})
}

// fetchEach pulls ids one after another from a known provider set, reporting the ones it couldn't.
func (n *Node) fetchEach(ids []ports.ChunkID, provs []ports.NodeID, done func(missing []ports.ChunkID)) {
	var missing []ports.ChunkID
	var next func(i int)
	next = func(i int) {
		if i == len(ids) {
			done(missing)
			return
		}
		n.fetchFrom(ids[i], provs, func(ok bool) {
			if !ok {
				missing = append(missing, ids[i])
			}
			next(i + 1)
		})
	}
	next(0)
}

// fetchStripeByColumn pulls each shard of one stripe from its own
// column's providers (each shard sits in a different column), verifying
// on receipt. Reports which ids couldn't be fetched, plus the failure
// domains the surviving columns live in — so repair can re-seed the
// rebuilt columns into domains the survivors aren't already using.
//
// enough, when non-nil, ENDS THE WALK EARLY once the caller has what it came for.
// It is called with the number of shards fetched so far and returns true to stop.
// Repair passes nil — it wants every surviving column, because usedDomains is a
// census and a partial one would re-seed into a domain it failed to notice. The
// repair-claim judge passes a k-budget, because its verifier needs k survivors and
// nothing more: see fetchSurvivors.
//
// EARLY EXIT IS NOT THE SAME AS A SHORTER REF LIST, and the difference is the point.
// Trimming refs to k up front would make any k shards being unreachable a failure
// the judge could have avoided by asking one more holder. The walk still traverses
// as far as it must; it just stops paying once the need is met.
func (n *Node) fetchStripeByColumn(root ports.Hash, refs []shardRef, enough func(fetched int) bool, sole soleCandidatePolicy, arrived func(r shardRef, data []byte), done func(unfetched []ports.ChunkID, usedDomains map[uint64]int)) {
	var unfetched []ports.ChunkID
	usedDomains := map[uint64]int{}
	fetched := 0
	var next func(i int)
	next = func(i int) {
		if i == len(refs) || (enough != nil && enough(fetched)) {
			// The refs never reached are not "unfetched" — nobody asked for them.
			// Reporting them as missing would turn a satisfied budget into a
			// durability alarm.
			done(unfetched, usedDomains)
			return
		}
		r := refs[i]
		n.resolveProviders(colKey(root, r.pos), func(provs []ports.NodeID) {
			n.fetchFromPolicy(r.id, provs, sole, func(ok bool) {
				if ok && arrived != nil {
					// Read now, in the turn it arrived. A user's fetch of the same file may hold the
					// only copy, in scratch, and drops it when it ends.
					c, err := (workingStore{n}).Get(bg(), r.id)
					if ok = err == nil; ok {
						arrived(r, c.Data)
					}
				}
				if !ok {
					unfetched = append(unfetched, r.id)
				} else {
					fetched++
					for _, p := range provs { // note the surviving column's domain
						if d := n.domainOf(p); d != 0 {
							usedDomains[d]++
							break
						}
					}
				}
				next(i + 1)
			})
		})
	}
	next(0)
}

// columnsOf groups a manifest's shard ids by column (0.n-1), each list
// in stripe order — the shape retrieval and repair fetch in.
func columnsOf(m *manifest.Manifest) map[int][]ports.ChunkID {
	cols := map[int][]ports.ChunkID{}
	for li, id := range m.Leaves() {
		j := columnOfLeaf(m, li)
		cols[j] = append(cols[j], id)
	}
	return cols
}

// fetchAll fetches ids sequentially, reporting which ones could not be
// retrieved. Sequential keeps ordering deterministic and the code
// simple; M3 files are small. (Pipelining is a later optimization.)
func (n *Node) fetchAll(ids []ports.ChunkID, done func(missing []ports.ChunkID)) {
	var missing []ports.ChunkID
	var next func(i int)
	next = func(i int) {
		if i == len(ids) {
			done(missing)
			return
		}
		n.FetchChunk(ids[i], func(err error) {
			if err != nil {
				missing = append(missing, ids[i])
			}
			next(i + 1)
		})
	}
	next(0)
}

// NetGet retrieves the file named root from the swarm and writes it to
// w. Phases: manifest chunks (must all arrive — they have no parity in
// v1), then data shards (misses tolerated), then parity shards for any
// stripe that has misses. Final verification/repair/decryption is
// pipeline.Get against the local store.
//
// The pulled chunks are a WORKING SET: they are dropped once assembly
// finishes, success or failure — the same paramedic discipline as both repair
// paths. Before this, NetGet retained everything it pulled, forever, with no
// provider record: bytes that counted against the capacity pledge while being
// undiscoverable to every fetcher (the records-vs-bytes divergence).
// Chunks the node already hosted are never touched. A caller that WANTS to
// keep serving what it consumed uses NetGetRetain.
func (n *Node) NetGet(reg ports.Registry, h link.Handle, w io.Writer, done func(error)) {
	n.netGet(reg, h, w, false, done)
}

// NetGetRetain is NetGet with the consumer==provider promise wired: the
// chunks this call pulled are kept as REAL hosting — each coded shard gets its
// full StorageProof + PoR tags minted from the manifest tree and the link's
// layout key (the caller holds LayoutKey, so the retainer can defend an audit
// exactly like a MsgStoreChunk recipient — never host what a later audit can't
// defend, B3/B7), registered under its placement key, and announced to the
// nodes near that key so fetchers can actually discover this provider. Retained
// copies then ride the normal AnnounceHeld/StartReprovide lifecycle. A FAILED
// retrieval retains nothing (the working set drops, as in NetGet).
func (n *Node) NetGetRetain(reg ports.Registry, h link.Handle, w io.Writer, done func(error)) {
	n.netGet(reg, h, w, true, done)
}

func (n *Node) netGet(reg ports.Registry, h link.Handle, w io.Writer, retain bool, done func(error)) {
	n.lookupEntryAsync(reg, h.Root, func(entry ports.Entry, ok bool, err error) {
		if err != nil || !ok {
			done(fmt.Errorf("netget %s: %w", h.Root, ports.ErrNoSuchEntry))
			return
		}
		n.netGetEntry(reg, entry, h, w, retain, done)
	})
}

// netGetEntry is netGet past the (async) registry resolution. The final verification reads
// the entry netGet already resolved (resolvedEntry), never reg again: it runs on the node's
// loop, where a second reg.Lookup is either a blocking HTTP round-trip (a chainless node) or,
// on a validator whose registry is the chainhost adapter, a task posted to this same loop and
// waited on, which holds the thread for the adapter's whole timeout and fails the fetch.
func (n *Node) netGetEntry(_ ports.Registry, entry ports.Entry, h link.Handle, w io.Writer, retain bool, done func(error)) {
	// Held-before snapshot (the repairStripe discipline): only what THIS call
	// pulls may be dropped or retained — a chunk the node already hosted stays
	// exactly as it was, proofs and records included.
	held := make(map[ports.ChunkID]bool)
	snapshot := func(ids []ports.ChunkID) {
		for _, id := range ids {
			if ok, _ := n.store.Has(bg(), id); ok {
				held[id] = true
			}
		}
	}
	mpieces := manifestPieces(entry)
	snapshot(mpieces)
	n.wantWorking(mpieces)
	var wantedLeaves []ports.ChunkID
	// settle disposes of the working set (drop, or host+announce on a retained
	// success), then reports err. leaves is nil on the early error paths.
	settle := func(m *manifest.Manifest, getErr error, after func(error)) {
		// Only the pieces this fetch pulled are its own to drop or retain (releasePulled). The
		// in-memory overflow is never hosted, so it is released whatever happens next.
		keep := retain && getErr == nil && m != nil
		pulled := n.releasePulled(append(append([]ports.ChunkID(nil), mpieces...), wantedLeaves...), !keep)
		if keep {
			n.retainPulled(m, h, pulled, func() { after(nil) })
			return
		}
		if len(pulled) > 0 {
			n.logf(ports.LogDebug, "netget working set dropped", "root", h.Root, "chunks", len(pulled))
		}
		after(getErr)
	}
	n.fetchManifest(entry, func(ferr error) {
		if ferr != nil {
			settle(nil, fmt.Errorf("netget: %w", ferr), done)
			return
		}
		m, err := pipeline.LoadFull(bg(), workingStore{n}, entry, h)
		if err != nil {
			settle(nil, fmt.Errorf("netget: %w", err), done)
			return
		}
		snapshot(m.Leaves())
		wantedLeaves = m.Leaves()
		n.wantWorking(wantedLeaves)
		// Whatever ends up in the local store, the pipeline is the judge:
		// it verifies every hash against the root and repairs from parity
		// where it can.
		finish := func() {
			err := pipeline.Get(bg(), workingStore{n}, resolvedEntry{entry}, h, w)
			if err == nil {
				// No root: an INFO line is written to this node's disk by default,
				// and a dated list of the roots it read is a reading history.
				n.logf(ports.LogInfo, "file retrieved", "chunks", len(m.Leaves()))
			}
			settle(m, err, done)
		}

		if m.K == 0 { // uncoded: per-chunk; an uncoded file has no parity to fall back to
			n.fetchAll(m.ChunkIDs(), func([]ports.ChunkID) { finish() })
			return
		}

		// Erasure-coded: fetch by column. Pull the k data columns first.
		// Only the STRIPES that lost a data shard need parity, and each
		// needs exactly as many parity shards as it lost (the pipeline
		// reconstructs any K of N per stripe). The parity fallback is
		// therefore a DEFICIT WALK: per stripe, deficit = data shards of
		// that stripe − data shards present; walk the parity columns in
		// order, pull from each only the shards of stripes still in
		// deficit, decrement as they land, and stop at the first column
		// that clears every deficit — typically ONE parity column
		// lookup, and never more parity than the damage. Before
		// 2026-09-06 any missing data shard pulled EVERY parity column
		// of the WHOLE object (a 1.6× draw on one withheld chunk); the
		// 64 GiB grant/r pin's floor still carries that N/K factor as
		// the WORST case, because a provider that returns a CORRUPT
		// shard has already transferred the bytes before fetchFrom's
		// verify rejects it — this walk changes the honest and the
		// withholding cases, not the corrupting one. The floor's N/K
		// factor (sentence decision) is therefore untouched by
		// this walk. Each column is one provider lookup.
		//
		// PRESENCE IS VERIFIED, NOT STAT'ED: the disk store's Has is an os.Stat
		// while Get verifies the bytes, so a bit-rotten local shard would count
		// as present here and then fail in the pipeline — the old whole-column
		// fetch masked that by accident. present reads the shard through Get,
		// which re-verifies by contract (ports.ChunkStore.Get, honoured by
		// diskstore and memstore), and keeps a belt Verify because cachestore.Get
		// does not re-verify. THE COST, MEASURED: Has
		// 2.5 µs · Get 25.5 ms · Get+Verify 46.3 ms — retrieval now pays two reads and three
		// hashes over the data instead of one read and one hash, ~21 s at S_max = 30
		// GB here and more on a pony without SHA acceleration. Taken knowingly: the
		// alternative (trust Has, pay on pipeline failure) is the pay-on-failure
		// redesign filed as; correctness first, the cheaper shape second.
		cols := columnsOf(m)
		present := func(id ports.ChunkID) bool {
			c, err := workingStore{n}.Get(bg(), id) // hosted, scratch, or overflow
			return err == nil && c.Verify()
		}
		// The data columns in parallel, as a ranged read does: each is its own provider
		// lookup and holder, so a fetch waits for its slowest column, not for the sum of them.
		// One after another, a stranger 170 ms from the network paid ten lookups in a row —
		// 24 s for a 15 KB poster on the test network (29 Nov 2026).
		fetchCols := func(list []int, after func()) {
			if len(list) == 0 {
				n.clock.AfterFunc(0, after)
				return
			}
			pending := len(list)
			for _, c := range list {
				n.fetchColumn(h.Root, c, cols[c], func([]ports.ChunkID) {
					if pending--; pending == 0 {
						after()
					}
				})
			}
		}
		dataIDs := m.ChunkIDs()
		stripes := (len(dataIDs) + m.K - 1) / m.K
		// deficit[s] = data shards of stripe s NOT present after the data pass. A short final
		// stripe has fewer real data shards; its deficit counts only those (K − present would
		// over-fetch, never under-fetch — the fatal direction is under-fetch).
		deficit := func() []int {
			d := make([]int, stripes)
			for i, id := range dataIDs {
				if !present(id) {
					d[i/m.K]++
				}
			}
			return d
		}
		dataCols := make([]int, m.K)
		for j := range dataCols {
			dataCols[j] = j
		}
		fetchCols(dataCols, func() {
			d := deficit()
			remaining := 0
			for _, x := range d {
				remaining += x
			}
			if remaining == 0 {
				finish()
				return
			}
			var walk func(j int)
			walk = func(j int) {
				if remaining <= 0 || j >= m.N {
					finish()
					return
				}
				// This parity column's shards for the stripes still in deficit. cols[j] is in
				// stripe order (columnsOf), so cols[j][s] is stripe s's shard in column j.
				// A parity shard this node already holds (verified) settles its stripe's deficit
				// without a fetch and without counting as pulled (the counter is TRANSFERS).
				var want []ports.ChunkID
				stripeOf := map[ports.ChunkID]int{}
				for s := 0; s < stripes && s < len(cols[j]); s++ {
					if d[s] <= 0 {
						continue
					}
					id := cols[j][s]
					if present(id) {
						d[s]--
						remaining--
						continue
					}
					want = append(want, id)
					stripeOf[id] = s
				}
				if len(want) == 0 {
					walk(j + 1) // nothing to ask this column for; the next may still be needed
					return
				}
				n.Stats.ParityColumnLookups++
				n.fetchColumn(h.Root, j, want, func(missing []ports.ChunkID) {
					gone := make(map[ports.ChunkID]bool, len(missing))
					for _, id := range missing {
						gone[id] = true
					}
					for _, id := range want {
						if gone[id] {
							continue
						}
						n.Stats.ParityShardsPulled++
						if s := stripeOf[id]; d[s] > 0 {
							d[s]--
							remaining--
						}
					}
					walk(j + 1)
				})
			}
			walk(m.K)
		})
	})
}

// retainPulled converts a successful NetGetRetain's working set into real,
// audit-answerable hosting. Each pulled leaf gets its StorageProof
// minted from the manifest tree (O(log n) per shard off one build) with
// PoR tags from the link's layout key — the identical artifacts a
// MsgStoreChunk recipient receives — and is hosted via hostShardLocally (the
// repair self-hold primitive: verify, store, record, persist proof). Manifest
// chunks are not tree leaves and host bare under their own id, exactly like
// the MsgStoreChunk path. One announceAll then plants the records on the nodes
// near each placement key: without it the records exist only in this node's
// own memory, and a provider walk toward the key would never find them (the
// same reason Care's warm start announces).
func (n *Node) retainPulled(m *manifest.Manifest, h link.Handle, pulled []ports.ChunkID, done func()) {
	tree := manifest.BuildTree(m.Leaves())
	root := tree.Root()
	leafIdx := make(map[ports.ChunkID]int, len(m.Leaves()))
	for li, id := range m.Leaves() {
		leafIdx[id] = li
	}
	hosted := 0
	seen := make(map[ports.Hash]bool)
	var keys []ports.ChunkID
	for _, id := range pulled {
		c, err := n.scratchStore().Get(bg(), id)
		n.dropScratch(id) // hosted below, or not at all: the scratch copy is done either way
		if err != nil {
			continue
		}
		var proof *ports.StorageProof
		key := ports.Hash(id)
		if li, ok := leafIdx[id]; ok {
			if pr, perr := tree.Prove(li); perr == nil {
				col := columnOfLeaf(m, li)
				proof = &ports.StorageProof{Root: root, Index: pr.Index, Total: pr.Total,
					Path: pr.Path, Column: col, LeafBytes: m.LeafBytes}
				key = placementKey(root, id, col)
			}
		}
		if n.hostShardLocally(id, c.Data, proof) {
			hosted++
			if !seen[key] {
				seen[key] = true
				keys = append(keys, ports.ChunkID(key))
			}
		}
	}
	n.logf(ports.LogInfo, "netget retained as provider", "root", root, "chunks", hosted, "keys", len(keys))
	n.announceAll(keys, done)
}

// ColumnHolders is object root's shard placement made observable: for each erasure
// column it resolves the nodes that currently claim to hold that column's shards
// (their DHT provider records under colKey). This is the read an operator uses to
// see WHERE an object lives, and the one a test harness uses to force a controlled
// reconstruction — killing every holder of C > RepairSlack columns drops C shards
// from every stripe, so the caretaker must rebuild (the deterministic trigger the
// cloud economy grade needs). An uncoded object (K==0) maps column -1 to its
// per-chunk holders. Loop-driven (resolveProviders walks the DHT); call via the
// ephemeral run harness. Read-only.
func (n *Node) ColumnHolders(reg ports.Registry, h link.Handle, done func(map[int][]ports.NodeID, error)) {
	n.lookupEntryAsync(reg, h.Root, func(entry ports.Entry, ok bool, err error) {
		if err != nil || !ok {
			done(nil, fmt.Errorf("holders %s: %w", h.Root, ports.ErrNoSuchEntry))
			return
		}
		n.columnHoldersEntry(entry, h, done)
	})
}

// RootAnnouncers is everyone the DHT says announces something about root, computed from
// the root alone — what anyone who reads the chain can ask, with no link and no layout
// key. It resolves the provider records under each of the entry's manifest chunk IDs
// (public: they are in the committed entry) and under careKey(root), and returns them
// keyed "manifest <chunk id>" and "care". Records are reported as announced, not
// byte-confirmed: the question it answers is what an announcement tells an observer.
func (n *Node) RootAnnouncers(reg ports.Registry, root ports.Hash, done func(map[string][]ports.NodeID, error)) {
	n.lookupEntryAsync(reg, root, func(entry ports.Entry, ok bool, err error) {
		if err != nil || !ok {
			done(nil, fmt.Errorf("announcers %s: %w", root, ports.ErrNoSuchEntry))
			return
		}
		mpieces := manifestPieces(entry)
		keys := make([]ports.ChunkID, 0, len(mpieces)+1)
		labels := make([]string, 0, cap(keys))
		for _, id := range mpieces {
			keys = append(keys, id)
			labels = append(labels, "manifest "+id.String())
		}
		keys = append(keys, ports.ChunkID(careKey(root)))
		labels = append(labels, "care")
		result := make(map[string][]ports.NodeID, len(keys))
		var next func(i int)
		next = func(i int) {
			if i == len(keys) {
				done(result, nil)
				return
			}
			n.resolveProviders(keys[i], func(provs []ports.NodeID) {
				result[labels[i]] = provs
				next(i + 1)
			})
		}
		next(0)
	})
}

// columnHoldersEntry is ColumnHolders past the (async) registry resolution.
func (n *Node) columnHoldersEntry(entry ports.Entry, h link.Handle, done func(map[int][]ports.NodeID, error)) {
	n.fetchManifest(entry, func(ferr error) {
		if ferr != nil {
			done(nil, fmt.Errorf("holders: %w", ferr))
			return
		}
		m, err := pipeline.LoadFull(bg(), n.store, entry, h)
		if err != nil {
			done(nil, fmt.Errorf("holders: %w", err))
			return
		}
		result := make(map[int][]ports.NodeID)
		root := m.Root()
		if m.K == 0 {
			// Uncoded: providers live under each chunk's own id; report them under
			// column -1 (there are no erasure columns to reconstruct from).
			ids := append(manifestPieces(entry), m.ChunkIDs()...)
			var next func(i int)
			next = func(i int) {
				if i == len(ids) {
					done(result, nil)
					return
				}
				n.resolveProviders(ids[i], func(provs []ports.NodeID) {
					result[-1] = append(result[-1], provs...)
					next(i + 1)
				})
			}
			next(0)
			return
		}
		// Erasure-coded: one provider walk per column (0.N-1), then
		// BYTE-CONFIRM each record with a MsgHasChunk round-trip. A bare
		// provider record is not trusted: a lost-ack extra copy or a
		// stale/false-repair record can leave a record on a node that no
		// longer backs the bytes, or omit a node that does. The repair
		// judgment (probeShard) already byte-confirms for exactly this reason,
		// so a holders view that reported raw records diverged from the view
		// the caretaker repairs on — the selector killed record-holders while
		// a live byte copy survived elsewhere, and the caretaker (correctly)
		// saw missing ≤ slack and never armed. Confirming here makes this read
		// agree with the repair judgment: a listed holder provably holds one
		// of the column's shards.
		colShards := columnShardIDs(m)
		var next func(col int)
		next = func(col int) {
			if col == m.N {
				done(result, nil)
				return
			}
			n.resolveProviders(colKey(root, col), func(provs []ports.NodeID) {
				n.confirmColumnHolders(provs, colShards[col], func(confirmed []ports.NodeID) {
					result[col] = confirmed
					next(col + 1)
				})
			})
		}
		next(0)
	})
}

// columnShardIDs maps each erasure column (0.N-1) to the shard chunk IDs
// that live at that column across every stripe (data leaf i at column i%k,
// parity leaf p at column k + p%(n-k) — the columnOfLeaf convention). A
// holder is a genuine byte-holder for a column if it holds ANY of these.
func columnShardIDs(m *manifest.Manifest) map[int][]ports.ChunkID {
	byCol := make(map[int][]ports.ChunkID, m.N)
	leaves := append(append([]ports.ChunkID{}, m.ChunkIDs()...), m.ParityIDs()...)
	for leaf, id := range leaves {
		byCol[columnOfLeaf(m, leaf)] = append(byCol[columnOfLeaf(m, leaf)], id)
	}
	return byCol
}

// confirmColumnHolders filters a column's resolved provider records down to the
// nodes that provably hold one of the column's shards. Each candidate is
// asked MsgHasChunk for the column's shards in order; the first found keeps the
// holder, and a candidate that answers found for none is dropped as a stale
// record. Self is kept without a round-trip when this node holds a shard on
// disk. Mirrors probeShard's "a bare provider record isn't trusted."
//
// Corpse-gated exactly like probeShard (repair.go,498): a provider proven
// dead this walk is skipped entirely, so a stale record to a departed holder
// costs one HolderDialTimeout for the whole walk instead of one PER SHARD — the
// dead-holder dial-storm class that PR re-introduced on the
// holders read (a 100-stripe column has one shard per stripe, so an ungated dead
// provider dialed every shard cost ~stripes × HolderDialTimeout serially). The
// anyLive guard preserves the sole-candidate rule: a lone holder that just
// restarted and is re-announcing is still probed, never written off as gone.
func (n *Node) confirmColumnHolders(provs []ports.NodeID, shards []ports.ChunkID, done func([]ports.NodeID)) {
	now := n.clock.Now()
	anyLive := false
	for _, p := range provs {
		if p == n.id || n.corpseGated(p, now) {
			continue
		}
		anyLive = true
		break
	}
	var confirmed []ports.NodeID
	var nextProv func(i int)
	nextProv = func(i int) {
		if i >= len(provs) {
			done(confirmed)
			return
		}
		pr := provs[i]
		if pr == n.id {
			for _, id := range shards {
				if ok, _ := n.store.Has(bg(), id); ok {
					confirmed = append(confirmed, pr)
					break
				}
			}
			nextProv(i + 1)
			return
		}
		// A cooled/proven-dead provider is skipped as absent for this walk — the
		// same verdict probeShard reaches. Guarded by anyLive so the only
		// candidate is never skipped (a re-announcing lone holder is re-probed).
		if anyLive && n.corpseGated(pr, now) {
			n.Stats.HolderDialsSkipped++
			nextProv(i + 1)
			return
		}
		var nextShard func(j int)
		nextShard = func(j int) {
			if j >= len(shards) {
				nextProv(i + 1)
				return
			}
			// Re-check the gate inside the shard walk: the first shard's dial may
			// exhaust a ladder and mark pr dead, and there is no point paying the
			// full HolderDialTimeout for every remaining shard of the column on a
			// provider we just proved is gone.
			if anyLive && n.corpseGated(pr, n.clock.Now()) {
				n.Stats.HolderDialsSkipped++
				nextProv(i + 1)
				return
			}
			n.request(pr, ports.Message{Kind: ports.MsgHasChunk, ChunkID: shards[j]},
				func(resp ports.Message, err error) {
					if err == nil && resp.Found {
						confirmed = append(confirmed, pr)
						nextProv(i + 1)
						return
					}
					nextShard(j + 1)
				})
		}
		nextShard(0)
	}
	nextProv(0)
}

// resolvedEntry is a registry that answers only for the one entry a caller already resolved.
// pipeline.Get still checks the manifest it loads against the link's root, so this narrows
// nothing it verifies; it only keeps a loop-context read from going back to the registry.
type resolvedEntry struct{ e ports.Entry }

func (r resolvedEntry) Lookup(_ context.Context, root ports.Hash) (ports.Entry, bool, error) {
	if root != r.e.Root {
		return ports.Entry{}, false, nil
	}
	return r.e, true, nil
}

func (resolvedEntry) Publish(context.Context, ports.Entry) error {
	return errors.New("resolvedEntry: read-only")
}

func (resolvedEntry) All(context.Context) ([]ports.Entry, error) {
	return nil, errors.New("resolvedEntry: no listing")
}
