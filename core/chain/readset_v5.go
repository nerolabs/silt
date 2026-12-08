package chain

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// era-4 (v5) witness read-set producer.
//
// For a v5 block, WitnessReadSetV5 emits the WITNESS read-set as a
// []statehash.ReadEntry: the set of committed-state keys the v5 WITNESSABLE
// RECOMPUTE reads to trustlessly re-derive the post-state root. A semi-stateless
// floor box holds the two committed roots (StateRoot/LogRoot), not the tree; it
// fetches one SMT witness per read-set key and verifies each against the committed
// StateRoot (the R4 accessor, core/statehash/witness.go). This producer computes
// exactly which keys the box must witness for a given v5 block.
//
// THE IDENTITY (do NOT re-derive it — the amended rule
// era4-witness-floor-box-readset-v5-AMENDED-, the per-leaf read-membership table
// over the 23 committed v5 keyspaces):
//
//	read-set = validity reads
//	 ∪ apply branch reads (slashed / bondRootOwner / bondRootProven / bonded /
//	 bondRegHeight / regVersion / bondDomain + qualified maintenance)
//	 ∪ THE ATTESTATION LOOP (per attester in b.Atts: slashed[id] +
//	 qualification-set membership + the validatorsSeen[id] write-target)
//	 ∪ THE MATURITY LATCH (everMature pre-state + Mature inputs:
//	 validatorsSeen in legacy mode, or bonded/bondDomain/C2Metric +
//	 matureEpoch in objective mode)
//	 ∪ THE COMMITTED SCALAR LEAVES (epochStart / era4LockedIn / era4Height /
//	 matureEpoch / gateLockedIn / gateHeight / era3LockedIn / era3Height —
//	 each gated on its own pre-state in apply/rotateEpoch)
//	 ∪ era-4 accelerator reads (the single dueBucket[h] NON-MEMBERSHIP leaf
//	 on a TTL-firing height + the O(RegCap) boundary frozen-set read).
//
// (The prior the identity — validity ∪ branch reads ∪ accelerator only — was
// INCOMPLETE: it omitted the attestation loop, the maturity latch, and the scalars.
// A floor box witnessing only that subset can be made to accept a forged block on
// validatorsSeen/everMature/any scalar. The amended rule closes the identity; this
// producer implements it and the execution-derived guard proves it against the real
// v5 recompute — readset_v5_drift_test.go.)
//
// THREE block classes:
// - ordinary (no TTL firing, non-boundary): O(payload) (the atts loop adds one
// read-group per attester, bounded by the quorum ⊆ RegCap;
// - TTL-firing: O(payload), INCLUDING the empty-dueBucket[h] non-membership case
// (the whole era-4 win: one QueryAbsent leaf discharges "nothing else expired");
// - epoch-boundary: O(RegCap) — the three activation tallies read regVersion and
// weight over the WHOLE frozen set, so the boundary READ-set scales with the
// frozen-set size (= RegCap), NOT the boundary delta. Box-fits at RegCap=256.
//
// THE SHARP HAZARD (the single sharpest build hazard): this
// producer targets the BOUNDED WITNESSABLE RECOMPUTE, NOT apply's literal reads. apply
// still scans the WHOLE bondRegHeight map every block (the TTL sweep, chain.go)
// and ranges the whole frozen set at the boundary. Instrumenting apply's reads would
// yield the O(registry) set and DEFEAT era-4. So the producer is payload-DRIVEN: it
// walks the block's transitions and emits the O(1)-per-transition keys they read, plus
// the bounded accelerator keys — it NEVER ranges bondRegHeight. The TTL "nothing else
// expired" completeness claim collapses to ONE dueBucket[h] leaf (QueryAbsent when
// empty; the committed member list when non-empty), never a per-id scan.
//
// PRE-APPLY STATE. The producer reads THIS chain's committed state (the state the
// floor box holds before applying b) to decide, per transition, what the recompute
// reads and whether a key is present or absent. This is the same state the box
// witnesses against the committed StateRoot of the PARENT block; the read-set kinds
// (QueryPresent/QueryAbsent) are the claims the recompute needs proven about that
// state. A duplicate key across transitions is deduplicated by the shape gate's
// exactly-once contract, so the producer emits a deduplicated set.
//
// SCOPE (Part A): this is the read-set PRODUCER only. It does NOT wire
// IngestBlockWitnesses into acceptance (Part B), does NOT decide the boundary
// policy (Part B), and changes NO consensus rule or validity predicate. The v5
// witnessable recompute's SOUNDNESS (that re-deriving from these witnesses yields the
// committed root) is Part B; Part A produces the read-set and proves it stays in sync
// with the recompute's defined reads (the R3 drift guard, readset_v5_drift_test.go).

// WitnessReadSetV5 returns the v5 witness read-set for block b against this chain's
// pre-apply committed state: the deduplicated set of committed-state keys the v5
// witnessable recompute reads. It is defined only for v5+ blocks; for a sub-v5 block
// it returns nil (a v4/era-3 block commits no maintenance-spine keyspaces and its
// witness story is the era-3 read-set, out of this producer's scope).
//
// Bounded by construction: ordinary/TTL-firing blocks are O(payload); the boundary is
// O(boundary-delta). No branch here ranges a whole committed map keyed by registry
// size — the TTL completeness is one dueBucket[h] leaf, not a bondRegHeight scan.
//
// IT EXPRESSES NO VERDICT (floor-box structure round 1A, step 9). This is the witness-SERVER's
// producer: it names the keys a box will ask for. It is not a validity predicate, it decides
// nothing about b, and a caller must never read a non-empty read-set as "this block is
// acceptable". It is one of exactly two exported box-adjacent `*Chain` surfaces (with the deleted
// WitnessValidateV5 scaffold; this gate pins the inventory), and the only one that is not a door.
// It carries the S2 mode fence all the same: a read-set produced under legacy rules names keys
// that mean nothing to a box — in legacy mode qualification is rep(id), which has no committed
// leaf.
func (c *Chain) WitnessReadSetV5(b Block) []statehash.ReadEntry {
	if b.Version < BlockVersionWitnessable {
		return nil
	}
	// S2 MODE FENCE — the same condition as the box door (NewBox refuses a legacy chain).
	if !c.objective() {
		return nil
	}
	acc := newReadSetAcc()

	// ---- (1) validity + apply branch reads, per transition, O(1) each ----
	c.readSetEntries(b, acc)      // publish: byRoot absent, spent absent (when a token rides)
	c.readSetTakedowns(b, acc)    // revoke: byRoot present; unrevoke: revoked present
	c.readSetBondRegs(b, acc)     // reg: slashed/bondRootOwner/bondRootProven/bonded/bondRegHeight + qualified/dueBucket delta
	c.readSetSlashes(b, acc)      // slash: slashed write, bonded delete, qualified maintain
	c.readSetIssuerKeys(b, acc)   // issuer-key reg: the epoch index + every named and every pruned bucket
	c.readSetVersionFloor(b, acc) // advisory: the advisory in force, present or absent
	c.readSetBondInits(b, acc)    // stacked init: each stepping identity's record; a v6 reg's record
	c.readSetBeacon(b, acc)       // the init-challenge beacon: its state, the proposer's onion, the governing set
	c.readSetAttKeys(b, acc)      // attester keys by id: each v5 signer's frozen-key leaf, present or absent
	c.readSetPublishKeys(b, acc)  // publish keys: each registrant's and each slash culprit's key leaves and index entries

	// ---- (2) the attestation loop (apply:3293-3298) ----
	// Per attester in b.Atts that is a qualified non-proposer, the recompute reads the
	// attesterQualified inputs (slashed[id]; the qualification-set membership) and the
	// validatorsSeen[id] write-target. This fires on essentially every real block. The
	// prior build OMITTED it — the amended rule's confirmed completeness gap.
	c.readSetAtts(b, acc)

	// ---- (3) the maturity latch (apply:3303-3305) ----
	// everMature pre-state + the Mature inputs the latch gates on: the
	// validatorsSeen set (legacy mode) or the C2Metric inputs bonded/bondDomain +
	// the matureEpoch branch-selector (objective mode). The prior build OMITTED it.
	c.readSetMaturityLatch(b, acc)

	// ---- (4) the committed scalar leaves ----
	// Each of epochStart/era4LockedIn/era4Height/matureEpoch/gateLockedIn/gateHeight/
	// era3LockedIn/era3Height is committed and gated on its own pre-state in apply/
	// rotateEpoch (a monotonic-write guard or an unconditional marker), so the
	// recompute reads each. The prior build OMITTED these entirely.
	c.readSetScalars(acc)

	// ---- (5) era-4 accelerator: the TTL completeness leaf ----
	// The TTL sweep's "nothing else expired at height h" claim is discharged by ONE
	// dueBucket[h] leaf, NOT a bondRegHeight scan (the era-4 win). If the bucket is
	// occupied at h the recompute reads its committed member list (each member's
	// bonded/bondRegHeight/regVersion/qualified leaves are the expiry delta); if the
	// bucket is empty the recompute needs a single NON-MEMBERSHIP proof of dueBucket[h].
	c.readSetTTLCompleteness(b, acc)

	// ---- (6) era-4 accelerator: the epoch-boundary frozen-set read ----
	// At a boundary (epochsEnabled && h % EpochBlocks == 0) the recompute freezes
	// qualified into epochSet and reads regVersion + weight over the WHOLE frozen set
	// for the three activation tallies — O(RegCap), the heavier class (NOT the delta).
	c.readSetBoundaryDelta(b, acc)

	// ---- (7) trustless recompute (requireEpochWeightQuorum): the epochSetRoot completeness leaf ----
	// The root-only recompute of requireEpochWeightQuorum (floorbox_recompute_v5.go) proves
	// SET-COMPLETENESS of the frozen epochSet by reconstructing the committed epochSetRoot
	// digest from the witnessed id-list. So the box must witness the epochSetRoot leaf itself
	// (a presence proof of the committed MTH). One leaf, O(1) — the per-member epochSet weights
	// (the composition) are already emitted by readSetBoundaryDelta and readSetAtts. F1
	// committed this root inert; requireEpochWeightQuorum makes it a genuine read.
	c.readSetEpochSetRoot(acc)

	// ---- (8) trustless recompute (recomputeMatureNow): the validatorsSeenRoot completeness leaf ----
	// The root-only recompute of matureNow (the maturity-latch metric, floorbox_recompute_maturity_v5.go)
	// proves SET-COMPLETENESS of validatorsSeen by reconstructing the committed validatorsSeenRoot
	// digest from the witnessed id-list. So the box must witness the validatorsSeenRoot leaf itself
	// (a presence proof of the committed MTH), plus each member's slashed/bonded/bondDomain leaves
	// (the C2Metric per-member inputs, the composition). F1 committed this root inert;
	// recomputeMatureNow makes it a genuine read.
	c.readSetValidatorsSeenRoot(acc)

	// ---- (9) trustless recompute (recomputeDeMatureSuperQuorum): the bondedRoot completeness leaf ----
	// The root-only recompute of requireDeMatureSuperQuorum (floorbox_recompute_dematureQuorum_v5.go)
	// proves SET-COMPLETENESS of the WHOLE bonded map by reconstructing the committed bondedRoot
	// digest from the witnessed id-list. So the box must witness the bondedRoot leaf itself (a
	// presence proof of the committed MTH), plus each bonded member's weight leaf (the C-1
	// composition the super-quorum fold sums). F1 committed this root inert; recomputeDeMatureSuperQuorum makes it a
	// genuine read.
	c.readSetBondedRoot(acc)

	return acc.entries()
}

// readSetBondedRoot emits the reads the root-only recompute of requireDeMatureSuperQuorum performs
// (floorbox_recompute_dematureQuorum_v5.go), the composition:
//
// - the bondedRoot DIGEST leaf (set-completeness): the recompute reconstructs the whole bonded
// set's committed MTH from the witnessed id-list and compares it to this committed leaf. One
// omitted member ⇒ a different MTH ⇒ stall. An empty bonded map commits the fixed empty-MTH
// constant (always-emit); the fold is then degenerate (total <= 0).
// - EVERY bonded MEMBER's weight leaf: the digest binds MEMBERSHIP only — the super-quorum
// tally is forgeable without a per-member value proof for each id. So the box must witness
// every bonded[id] weight leaf to fold Σ bonded. O(bonded) = R-membership, the whole-set weight
// fold the de-mature super-quorum needs (NOT RegCap-bounded — RegCap is a per-block BondReg
// count cap, chain.go, whereas bonded and bondRegHeight are set and deleted together,
// chain.go/3275-3276, so bonded is registry-scale; box-fits per the disk-backed
// store measurement).
//
// This fires whenever bonded is non-empty (whenever the de-mature super-quorum has a set to fold),
// NOT only when the de-mature gate actually binds — requireDeMatureSuperQuorum runs in
// ValidateCommit whenever everMature && objective && !matureNow (chain.go), a per-block state
// the producer cannot cheaply predict. Emitting the whole-bonded reads whenever bonded is
// non-empty is SOUND (a superset never causes a wrong-accept), and the recompute gates on the
// reproduced matureNow so a mature block folds nothing. The per-member bonded leaves emitted here
// overlap (dedup) with readSetBondRegs/readSetAtts/readSetMaturityLatch's bonded reads.
func (c *Chain) readSetBondedRoot(acc *readSetAcc) {
	// The digest-root completeness leaf (membership commitment). ALWAYS emitted (always-emit:
	// an empty bonded map commits the fixed empty-MTH constant), because the digest root is a
	// committed leaf on every v5 block AND a write-target wherever bonded mutates (a reg seats, a
	// slash evicts) — the box must witness its pre-state either way. When bonded is empty the
	// reconstructed MTH is the empty-MTH and the super-quorum fold is degenerate (total <= 0).
	acc.addScalar(tagBondedRoot, nodeSetMTHFromInt64(c.bonded))
	// The per-member weight leaves: the values the fold sums, one inclusion proof each. Empty
	// when the bonded map is empty (degenerate super-quorum), O(bonded) = R-membership otherwise
	// (registry-scale, NOT RegCap-bounded; see the readSetBondedRoot doc-comment above).
	for id := range c.bonded {
		c.addBondedRead(acc, id)
	}
}

// readSetValidatorsSeenRoot emits the reads the root-only recompute of matureNow performs
// (floorbox_recompute_maturity_v5.go), the C2Metric composition:
//
// - the validatorsSeenRoot DIGEST leaf (set-completeness): the recompute reconstructs the
// validatorsSeen set's committed MTH from the witnessed id-list and compares it to this
// committed leaf. One omitted member ⇒ a different MTH ⇒ stall. An empty validatorsSeen
// commits the fixed empty-MTH constant (always-emit); the fold is then degenerate.
// - EVERY validatorsSeen MEMBER's slashed / bonded / bondDomain leaves: the digest binds
// MEMBERSHIP only — the operator/domain-distinct coefficient is forgeable without a per-member
// value proof for each id. So the box must witness every member's committed state to fold
// C2Metric. O(RegCap), bounded by the seen set (box-fits at RegCap=256).
//
// This fires whenever validatorsSeen is non-empty (whenever the maturity latch has a set to fold),
// NOT only when the latch is not yet set — the de-mature super-quorum gate (chain.go) runs
// matureNow in ValidateCommit on every mature block AFTER the latch is set, so the recompute reads
// the whole seen set every block. The per-member slashed/bonded/bondDomain leaves emitted here
// overlap (dedup) with readSetAtts's and readSetMaturityLatch's reads.
func (c *Chain) readSetValidatorsSeenRoot(acc *readSetAcc) {
	// The digest-root completeness leaf (membership commitment). ALWAYS emitted (always-emit:
	// an empty validatorsSeen commits the fixed empty-MTH constant), because the digest root is a
	// committed leaf on every v5 block AND a write-target where validatorsSeen mutates — the box
	// must witness its pre-state either way.
	acc.addScalar(tagValidatorsSeenRoot, nodeSetMTHFromBool(c.validatorsSeen))
	// Per-member: the validatorsSeen[id] MEMBERSHIP leaf (the set-completeness reconstruction reads
	// each member's presence to rebuild the MTH) + the C2Metric inputs: slashed membership,
	// bonded weight, bondDomain domain. One (non-)inclusion proof each. Empty when the seen set is
	// empty (degenerate metric).
	for id := range c.validatorsSeen {
		acc.addPresent(tagValidatorsSeen, id[:], statehash.Present)
		if c.slashed[id] {
			acc.addPresent(tagSlashed, id[:], statehash.Present)
		} else {
			acc.addAbsent(tagSlashed, id[:])
		}
		c.addBondedRead(acc, id)
		c.addBondDomainRead(acc, id)
	}
}

// readSetEpochSetRoot emits the reads the root-only recompute of requireEpochWeightQuorum
// performs (floorbox_recompute_v5.go), the composition:
//
// - the epochSetRoot DIGEST leaf (set-completeness): the recompute reconstructs the frozen
// epochSet's committed MTH from the witnessed id-list and compares it to this committed
// leaf. One omitted member ⇒ a different MTH ⇒ stall. An empty epochSet commits the fixed
// empty-MTH constant (always-emit); the fold is then degenerate (total <= 0).
// - EVERY epochSet MEMBER's weight leaf: the digest binds MEMBERSHIP only — the weight
// tally is forgeable without a per-member value proof for each id. So the box must witness
// every epochSet[id] weight leaf to fold Σ epochSet. O(RegCap), the whole-set weight fold
// the frozen quorum needs (bounded by the frozen-set size, box-fits at RegCap=256).
//
// This fires whenever epochSet is non-empty (whenever the weight quorum has a set to fold), NOT
// only at a boundary — requireEpochWeightQuorum runs in ValidateCommit on every mature block,
// so the recompute reads the whole frozen set every block, not just when it is re-frozen. The
// per-member epochSet leaves emitted here overlap (dedup) with readSetBoundaryDelta's and
// readSetAtts's epochSet reads.
func (c *Chain) readSetEpochSetRoot(acc *readSetAcc) {
	// The digest-root completeness leaf (membership commitment). ALWAYS emitted (always-emit:
	// an empty epochSet commits the fixed empty-MTH constant), because the digest root is a
	// committed leaf on every v5 block AND a write-target at a boundary where epochSet is (re)frozen
	// — the box must witness its pre-state either way. When epochSet is empty the reconstructed MTH
	// is the empty-MTH and the weight fold is degenerate (total <= 0).
	acc.addScalar(tagEpochSetRoot, nodeSetMTHFromInt64(c.epochSet))
	// The per-member weight leaves: the values the fold sums, one inclusion proof each. Empty
	// when the frozen set is empty (degenerate quorum), O(frozen-set) otherwise.
	for id := range c.epochSet {
		c.addEpochSetRead(acc, id)
	}
}

// readSetAcc accumulates read-set entries, deduplicating by (key, kind). The shape
// gate downstream (IngestBlockWitnesses) requires EXACTLY one proof per read key, so
// the producer must not emit a key twice. A key read as both present and absent by
// two transitions cannot occur for a single committed key in one block's recompute
// (a key is present or absent in the pre-apply state, not both); if two transitions
// name the same key with the same kind, one entry suffices.
type readSetAcc struct {
	seen  map[string]struct{}
	items []statehash.ReadEntry
}

func newReadSetAcc() *readSetAcc {
	return &readSetAcc{seen: make(map[string]struct{})}
}

// addAbsent emits a QueryAbsent read of a field-tagged committed key: the recompute
// needs a NON-MEMBERSHIP proof that this key is absent from the committed keyspace.
func (a *readSetAcc) addAbsent(tag string, rawKey []byte) {
	a.add(statehash.ReadEntry{Key: statehash.Key(tag, rawKey), Kind: statehash.QueryAbsent})
}

// addPresent emits a QueryPresent read of a field-tagged committed key with the
// expected committed value: the recompute needs a MEMBERSHIP proof of (key → value).
// The value MUST be non-empty (the shape gate rejects a QueryPresent with an empty
// value), so a caller that cannot supply the committed value must use addAbsent.
func (a *readSetAcc) addPresent(tag string, rawKey, value []byte) {
	a.add(statehash.ReadEntry{Key: statehash.Key(tag, rawKey), Kind: statehash.QueryPresent, Value: value})
}

// addScalar emits a QueryPresent read of a scalar reserved-key leaf (rawKey = empty):
// a committed scalar is ALWAYS present (one leaf at Key(tag)), and the recompute reads
// its pre-state to reproduce the monotonic-write guard, so the box always witnesses it
// present with its committed value. The value MUST be non-empty; the scalar encoders
// (EncodeBool/EncodeUint64) return a single byte even for the zero value, so this is safe.
func (a *readSetAcc) addScalar(tag string, value []byte) {
	a.add(statehash.ReadEntry{Key: statehash.Key(tag, nil), Kind: statehash.QueryPresent, Value: value})
}

func (a *readSetAcc) add(e statehash.ReadEntry) {
	// Dedup on the key alone: a committed key has one committed state (present with a
	// value, or absent), so two reads of the same key in one block's recompute agree
	// on kind. The FIRST-seen entry wins; a later duplicate is dropped.
	if _, dup := a.seen[string(e.Key)]; dup {
		return
	}
	a.seen[string(e.Key)] = struct{}{}
	a.items = append(a.items, e)
}

func (a *readSetAcc) entries() []statehash.ReadEntry { return a.items }

// readSetEntries emits the publish-validity reads for each block entry: byRoot[root]
// ABSENT (the dup-root check, chain.go) and, when a token rides, spent[serial]
// ABSENT (the double-spend check, chain.go). Both are absence claims (the entry
// is valid only if the root/serial is not already committed). O(len(Entries)).
func (c *Chain) readSetEntries(b Block, acc *readSetAcc) {
	for i := range b.Entries {
		e := b.Entries[i]
		acc.addAbsent(tagByRoot, e.Root[:])
		if e.Token != nil {
			acc.addAbsent(tagSpent, []byte(e.Token.Serial))
		}
	}
}

// readSetTakedowns emits the revocation-validity reads: a revocation requires
// byRoot[root] PRESENT (revoke only committed content, chain.go); an
// un-revocation requires revoked[root] PRESENT (chain.go). Both are presence
// claims. The byRoot value is the committed Entry — but the floor box does not carry
// the Entry bytes to encode the membership value, and the validity predicate reads
// only EXISTENCE, not the value. The recompute proves existence, which the R4
// accessor models as a QueryPresent with the committed value; where the producer
// cannot supply the committed value it emits QueryAbsent-complement. see note.
//
// A byRoot presence read here uses the committed Entry as the value ONLY if this
// chain holds it (it does — the producer runs against the committed state). O(payload).
func (c *Chain) readSetTakedowns(b Block, acc *readSetAcc) {
	for _, r := range b.Revocations {
		if e, ok := c.byRoot.Get(r); ok {
			acc.addPresent(tagByRoot, r[:], encodeEntryPresence(e))
		} else {
			// The root is not committed on this chain: the revocation is invalid and the
			// recompute rejects it. The read is still a presence CLAIM the box must be
			// able to disprove — modelled as the presence read whose witness will fail to
			// verify (the box then stalls/rejects). Emit the presence key with the marker.
			acc.addPresent(tagByRoot, r[:], statehash.Present)
		}
	}
	// The listings a block's takedowns read: an un-revocation's must be present, and a curator's
	// new listing must be absent (the already-listed check). A fee token's serial is read too.
	for _, t := range takedownOps(&b) {
		switch {
		case t.Op == UnrevOp:
			acc.addPresent(tagRevoked, t.Key[:], statehash.Present)
		case t.Auth != nil:
			if c.revoked[t.Key] {
				acc.addPresent(tagRevoked, t.Key[:], statehash.Present)
			} else {
				acc.addAbsent(tagRevoked, t.Key[:])
			}
		}
		if t.Auth != nil {
			if k := t.spentKey(); c.spent.Has(string(k)) {
				acc.addPresent(tagSpent, k, statehash.Present)
			} else {
				acc.addAbsent(tagSpent, k)
			}
		}
		if t.Auth != nil && t.Auth.Token != nil {
			if c.spent.Has(string(t.Auth.Token.Serial)) {
				acc.addPresent(tagSpent, []byte(t.Auth.Token.Serial), statehash.Present)
			} else {
				acc.addAbsent(tagSpent, []byte(t.Auth.Token.Serial))
			}
		}
	}
	// The committed revocation-log SIZE (tagRevLogSize, freeze-manifest item 1). A block that
	// touches the log moves that scalar by k = len(Revocations)+len(Unrevocations), and the
	// recompute derives the post value from the PRE-state m — so m is a genuine committed read,
	// not an output. One scalar leaf, O(1), emitted only when the log is touched (k = 0 blocks
	// leave the scalar alone and read nothing). C-a always-emit is what makes the read total: the
	// leaf is on every v5 root, so a missing witness is a gap, never an empty log.
	if len(b.Revocations)+len(b.Unrevocations) > 0 {
		acc.addPresent(tagRevLogSize, nil, statehash.EncodeUint64(uint64(c.revLog.Size())))
	}
}

// encodeEntryPresence returns the committed leaf value for a byRoot membership read.
// byRoot is a Class-A set-membership field (statehash.go): its committed leaf
// value is the fixed Present marker, never the Entry bytes. The predicate reads
// existence, so the membership proof is of (Key(tagByRoot, root) → Present).
func encodeEntryPresence(_ ports.Entry) []byte { return statehash.Present }

// readSetBondRegs emits the bond-registration reads for each canonical reg in the
// block: the displacement-branch reads (bondRootOwner[root], bondRootProven[root]),
// the slashed[id] gate, the bonded[id] write-target, the bondRegHeight[id] TTL-clock
// read (for the dueBucketMoveOnReg old-bucket derivation), and the qualified[id]
// write-target. It uses canonicalBondRegs so the read-set matches the reg set apply
// actually processes (the same canonicalization the recompute runs). O(len(BondRegs)).
//
// NOTE: this reads bondRootOwner/bondRootProven — the apply BRANCH reads the research
// names (the displacement branch, chain.go) — NOT the whole bondRegHeight
// map. bondRegHeight[id] is read ONLY for the ids named in the block, one key each,
// to derive the old due-bucket on a renew. This is O(payload), never O(registry).
func (c *Chain) readSetBondRegs(b Block, acc *readSetAcc) {
	for _, r := range canonicalBondRegs(b.BondRegs) {
		if len(r.Validator) != hybridsig.PublicKeySize {
			continue
		}
		if r.Size < c.cfg.MinBondBytes {
			continue // below the objective floor: no standing, no state read
		}
		id := r.ValidatorID()

		// slashed[id]: the gate (chain.go) — a slashed id earns nothing.
		if c.slashed[id] {
			acc.addPresent(tagSlashed, id[:], statehash.Present)
			continue
		}
		acc.addAbsent(tagSlashed, id[:])

		// bondRootOwner[root] / bondRootProven[root]: the displacement-branch reads
		// (chain.go/3245). The recompute reads the current owner and proven flag to
		// decide whether this reg displaces a squatter.
		if owner, claimed := c.bondRootOwner[r.Root]; claimed {
			acc.addPresent(tagBondRootOwner, r.Root[:], statehash.EncodeID(owner))
			if pv, ok := c.bondRootProven[r.Root]; ok {
				acc.addPresent(tagBondRootProven, r.Root[:], statehash.EncodeBool(pv))
			} else {
				acc.addAbsent(tagBondRootProven, r.Root[:])
			}
			if owner != id {
				// Displacement: the recompute reads bonded[owner] and qualified[owner] to
				// strip the displaced squatter (chain.go).
				c.addBondedRead(acc, owner)
				c.addQualifiedRead(acc, owner)
			}
		} else {
			acc.addAbsent(tagBondRootOwner, r.Root[:])
			acc.addAbsent(tagBondRootProven, r.Root[:])
		}

		// bondRegHeight[id]: read for the OLD due-bucket derivation on a renew
		// (dueBucketMoveOnReg, chain.go). ONE key per named id, never the whole map.
		// It is BOTH a read (the old bucket) and a write-target (reset to h, chain.go).
		oldReg, hadOldReg := c.bondRegHeight[id]
		if hadOldReg {
			acc.addPresent(tagBondRegHeight, id[:], statehash.EncodeUint64(oldReg))
		} else {
			acc.addAbsent(tagBondRegHeight, id[:])
		}

		// The due-bucket writes the reg performs (dueBucketMoveOnReg, chain.go):
		// on a renew it REMOVES id from the OLD bucket (oldReg+ttl+1), and it always INSERTS
		// id at the NEW bucket (b.Height+ttl+1). Both buckets are committed dueBucket leaves
		// the recompute writes — the box must witness each. Bounded: at most two keys per reg.
		if ttl := c.cfg.BondTTLBlocks; ttl > 0 {
			c.addDueBucketRead(acc, b.Height+ttl+1)
			if hadOldReg {
				c.addDueBucketRead(acc, oldReg+ttl+1)
			}
		}

		// bonded[id] / qualified[id] / regVersion[id] / bondDomain[id]: the write-targets the
		// recompute reads to compute the post-write leaves (chain.go). regVersion and
		// bondDomain are committed v5 leaves the reg overwrites; qualifiedMaintain reads
		// bonded/slashed (chain.go).
		c.addBondedRead(acc, id)
		c.addQualifiedRead(acc, id)
		c.addRegVersionRead(acc, id)
		c.addBondDomainRead(acc, id)

		// validatorKey[id]: the live key the seat writes, and the registry's membership root,
		// which moves when the id is new.
		c.addValidatorKeyRead(acc, id)
		acc.addScalar(tagValidatorKeyRoot, nodeSetMTHFromKeys(c.validatorKey))
	}
}

// readSetSlashes emits the slash reads: slashed[culprit] (write-target, chain.go),
// bonded[culprit] (evicted, chain.go), qualified[culprit] (maintained,
// chain.go). O(len(Slashes)).
func (c *Chain) readSetSlashes(b Block, acc *readSetAcc) {
	for i := range b.Slashes {
		culprit := b.Slashes[i].CulpritID()
		c.addBondedRead(acc, culprit)
		c.addQualifiedRead(acc, culprit)
		// slashed[culprit] is a write; the recompute reads its pre-state to compute the
		// post-write leaf. Model as the pre-apply presence/absence.
		if c.slashed[culprit] {
			acc.addPresent(tagSlashed, culprit[:], statehash.Present)
		} else {
			acc.addAbsent(tagSlashed, culprit[:])
		}
	}
}

// readSetAtts emits the era-4 CARRIER fold reads (applyCarrier, carrier.go). For each signer in
// b.LastCommit that is NOT the PARENT'"'"'s proposer, the recompute evaluates attesterQualified(id)
// and, if qualified, writes validatorsSeen[id]. It therefore reads, per carried signer:
// - slashed[id] (the F2 gate, attesterQualifiedAt:1280);
// - the qualification-set membership: under objective+matureEpoch the effectiveEpochSet
// membership (epochSet — attesterQualifiedAt:1297), else bonded[id]
// (attesterQualifiedAt:1300);
// - validatorsSeen[id], the write-target (apply:3296), read to compute the post-write
// leaf (present iff already seen, else absent → set present).
//
// O(len(b.LastCommit)). THE CARRIER IS NOT BOUNDED. An earlier version of this comment claimed it was
// bounded by the same R-membership set bound the flip already owes; the WITHDREW that claim, and so
// does this comment. R-membership bounds the QUALIFIED / validatorsSeen sets; validateCarrier screens
// for none of that — it requires only PhasePrecommit, a verifying signature over b.Prev, and a
// distinct id, all three of which ANY freshly minted keypair satisfies. An unqualified entry writes
// nothing here, so it never enters the bounded set, but it is still hash-covered, still permanently
// committed, and still hybrid-verified by every replica on every validation and reload. There is no
// size rule. Derived ceiling: maxFrame = 132 MiB (adapters/tcpnet) / ~105 B per canonical-CBOR
// Attestation ≈ 1.3M entries in one block; the verification wall-clock is UNMEASURED. Tracked as
// open — a size rule on hash-covered content is a v5 VALIDITY rule and needs research.
//
// The read matches attesterQualified(id) = attesterQualifiedAt(id, 0): height 0
// is never a recovery boundary, so effectiveEpochSet(0) is the frozen epochSet (R2 is
// the recovery-boundary residual, out of scope here). The legacy rep(id) branch reads no
// committed SMT leaf, so it contributes nothing to the committed read-set.
func (c *Chain) readSetAtts(b Block, acc *readSetAcc) {
	if b.Version < BlockVersionWitnessable {
		return // the frozen prior-era b.Atts rule is not modelled here; the v5 read-set is the carrier's
	}
	// The excluded id is the PARENT's proposer: the read-set is computed on a live chain
	// whose head IS b's parent, the same source apply captures before appending.
	parentProposer, _ := c.headProposerID()
	for i := range b.LastCommit {
		id := b.LastCommit[i].AttesterID()
		if id == parentProposer {
			continue // applyCarrier skips the parent's proposer
		}
		// slashed[id]: the F2 gate, read for every attester.
		if c.slashed[id] {
			acc.addPresent(tagSlashed, id[:], statehash.Present)
		} else {
			acc.addAbsent(tagSlashed, id[:])
		}
		// The qualification-set membership read (objective mode only — the legacy rep
		// branch reads no committed leaf). In a mature objective epoch the membership is
		// the frozen epochSet; otherwise it is bonded[id].
		if c.objective() {
			if c.epochsEnabled() && c.matureEpoch {
				c.addEpochSetRead(acc, id)
			} else {
				c.addBondedRead(acc, id)
			}
		}
		// validatorsSeen[id]: the write-target the recompute reads to compute the
		// post-write leaf (a Class-A set-membership leaf, statehash.go).
		if c.validatorsSeen[id] {
			acc.addPresent(tagValidatorsSeen, id[:], statehash.Present)
		} else {
			acc.addAbsent(tagValidatorsSeen, id[:])
		}
	}
}

// readSetMaturityLatch emits the maturity-latch reads (apply:3303-3305): `if
// !c.everMature && c.Mature { c.everMature = true }`. The recompute reads:
// - everMature scalar pre-state (the latch guard) — always, emitted by readSetScalars;
// - the Mature inputs, only when the latch is not yet set (else Mature is not
// evaluated, short-circuited by !everMature. In legacy mode Mature→matureNow ranges
// the whole validatorsSeen set; in objective mode it reads MatureCoefficient→C2Metric
// over the whole bonded ledger AND bondDomain (the domain-distinct coefficient), plus
// matureEpoch selects the qualification branch (emitted by readSetScalars).
//
// The everMature scalar itself is emitted by readSetScalars (it is a committed scalar leaf
// the recompute reads unconditionally). This method adds the Mature INPUT leaves. When
// MatureValidators<=0, Mature short-circuits true without reading the set (chain.go),
// so no maturity inputs are read.
func (c *Chain) readSetMaturityLatch(b Block, acc *readSetAcc) {
	if c.everMature {
		return // latch already set: !everMature short-circuits, Mature is not evaluated
	}
	if c.cfg.MatureValidators <= 0 {
		return // Mature returns true without reading the committed set (chain.go)
	}
	if !c.objective() {
		// Legacy: matureNow ranges the whole validatorsSeen map (chain.go). The
		// recompute reads each validatorsSeen member (minus anchors). Bounded by RegCap.
		for id := range c.validatorsSeen {
			acc.addPresent(tagValidatorsSeen, id[:], statehash.Present)
		}
		return
	}
	// Objective: MatureCoefficient → C2Metric ranges validatorsSeen (chain.go) — NOT the
	// whole bonded ledger — and for each SEEN id reads slashed[id], bonded[id], bondDomain[id]
	// (chain.go). The recompute reads each validatorsSeen member and its slashed /
	// bonded / bondDomain leaves. Bounded by RegCap. (The amended rule said "over the whole
	// bonded ledger"; the SOURCE ranges validatorsSeen — the execution-derived guard pinned
	// this, which is exactly why the guard is ground-truth, not a mirror of the research prose.)
	for id := range c.validatorsSeen {
		acc.addPresent(tagValidatorsSeen, id[:], statehash.Present)
		if c.slashed[id] {
			acc.addPresent(tagSlashed, id[:], statehash.Present)
		} else {
			acc.addAbsent(tagSlashed, id[:])
		}
		c.addBondedRead(acc, id)
		c.addBondDomainRead(acc, id)
	}
}

// readSetScalars emits the committed scalar-leaf reads. Each scalar is committed under the
// v5 root and gated on its own pre-state in apply/rotateEpoch (a monotonic-write guard, e.g.
// `if !c.era4LockedIn`, or an unconditional marker like epochStart), so the recompute reads
// every one of them to reproduce the post-state. They are ALWAYS present (one leaf per
// scalar at its reserved key), so each is a QueryPresent with the committed encoded value.
//
// The eight era-3 + era-4 committed scalars (statehash.go,206,211-212): everMature,
// matureEpoch, gateLockedIn, gateHeight, era3LockedIn, era3Height, epochStart, era4LockedIn,
// era4Height. The prior build emitted NONE of these — the amended rule's confirmed omission.
func (c *Chain) readSetScalars(acc *readSetAcc) {
	acc.addScalar(tagEverMature, statehash.EncodeBool(c.everMature))
	acc.addScalar(tagMatureEpoch, statehash.EncodeBool(c.matureEpoch))
	acc.addScalar(tagGateLockedIn, statehash.EncodeBool(c.gateLockedIn))
	acc.addScalar(tagGateHeight, statehash.EncodeUint64(c.gateHeight))
	acc.addScalar(tagEra3LockedIn, statehash.EncodeBool(c.era3LockedIn))
	acc.addScalar(tagEra3Height, statehash.EncodeUint64(c.era3Height))
	acc.addScalar(tagEpochStart, statehash.EncodeUint64(c.epochStart))
	acc.addScalar(tagMatureSince, statehash.EncodeUint64(c.matureSince))
	acc.addScalar(tagEra4LockedIn, statehash.EncodeBool(c.era4LockedIn))
	acc.addScalar(tagEra4Height, statehash.EncodeUint64(c.era4Height))
}

// readSetTTLCompleteness emits the era-4 TTL accelerator read: the dueBucket[h] leaf
// for the block's height. This is the read that REPLACES the O(registry) bondRegHeight
// scan in the witnessable recompute (the whole era-4 win). Only when TTL is enabled
// (BondTTLBlocks > 0), matching apply's TTL sweep gate (chain.go).
//
// - dueBucket[h] ABSENT (empty bucket): ONE non-membership proof discharges the
// ENTIRE "nothing expired at h" completeness claim. THIS IS THE EMPTY-BUCKET PATH,
// the core win — the read-set carries one QueryAbsent leaf and reads
// NOTHING from bondRegHeight.
// - dueBucket[h] PRESENT (occupied): the recompute reads the committed bucket MTH,
// And each expiring member's bonded/bondRegHeight/regVersion/qualified leaves (the
// expiry delta). Bounded by the bucket size (RegCap-bounded, the research).
func (c *Chain) readSetTTLCompleteness(b Block, acc *readSetAcc) {
	if c.cfg.BondTTLBlocks == 0 {
		return
	}
	var hk [8]byte
	binary.BigEndian.PutUint64(hk[:], b.Height)

	ids, occupied := c.dueBucket[b.Height]
	if !occupied {
		// The empty-bucket non-membership path: one QueryAbsent leaf for dueBucket[h].
		acc.addAbsent(tagDueBucket, hk[:])
		return
	}
	// Occupied: the recompute reads the committed bucket MTH (a presence proof of
	// dueBucket[h] → MTH) plus each expiring member's delta leaves.
	acc.addPresent(tagDueBucket, hk[:], dueBucketMTH(ids))
	for id := range ids {
		c.addBondedRead(acc, id)
		if h, ok := c.bondRegHeight[id]; ok {
			acc.addPresent(tagBondRegHeight, id[:], statehash.EncodeUint64(h))
		} else {
			acc.addAbsent(tagBondRegHeight, id[:])
		}
		if v, ok := c.regVersion[id]; ok {
			acc.addPresent(tagRegVersion, id[:], statehash.EncodeUint8(v))
		} else {
			acc.addAbsent(tagRegVersion, id[:])
		}
		c.addQualifiedRead(acc, id)
		c.addValidatorKeyRead(acc, id) // the lapse removes the live key
		c.addPublishKeyReads(acc, id)  // and its publish keys
	}
	acc.addScalar(tagValidatorKeyRoot, nodeSetMTHFromKeys(c.validatorKey))
}

// readSetIssuerKeys emits class I's reads (floorbox_recompute_stateroot_issuerkey_v5.go): on a
// registration-carrying block, the epoch index, the bucket of every epoch a registration names
// (present or absent), and the bucket of every epoch the block's prune deletes. A block with no
// registration reads nothing here: apply writes no issuer-key leaf for it.
func (c *Chain) readSetIssuerKeys(b Block, acc *readSetAcc) {
	if len(b.IssuerKeys) == 0 {
		return
	}
	var epochs []uint64
	for e, byIssuer := range c.issuerKeyCommit {
		if len(byIssuer) > 0 {
			epochs = append(epochs, e)
		}
	}
	if len(epochs) > 0 {
		acc.addScalar(tagIssuerKeyEpochs, encodeIssuerKeyEpochs(epochs))
	} else {
		acc.addAbsent(tagIssuerKeyEpochs, nil)
	}
	bucketRead := func(e uint64) {
		var ek [8]byte
		binary.BigEndian.PutUint64(ek[:], e)
		if byIssuer := c.issuerKeyCommit[e]; len(byIssuer) > 0 {
			acc.addPresent(tagIssuerKey, ek[:], encodeIssuerKeyBucket(byIssuer))
		} else {
			acc.addAbsent(tagIssuerKey, ek[:])
		}
	}
	for _, r := range b.IssuerKeys {
		bucketRead(r.Epoch)
	}
	cur := c.blockEpoch(b.Height)
	for _, e := range epochs {
		if issuerKeyEpochOutOfBand(e, cur) {
			bucketRead(e)
		}
	}
}

// readSetBoundaryDelta emits the epoch-boundary reads: at a boundary the recompute freezes
// qualified into epochSet and reads regVersion + weight over the WHOLE frozen set for the
// three activation tallies (rotateEpoch, chain.go/3465/3489). The predicate
// `3*ready > 2*total` is a super-quorum over the FULL frozen weight — it CANNOT be computed
// from a symmetric-difference delta, so the recompute reads every frozen-set member. The
// boundary READ-set is therefore O(frozen-set) = O(RegCap), NOT O(boundary-delta) (the
// the amended rule: O(boundary-delta) is the WRITE-set — the changed leaves — not
// the read-set). Fires only at a boundary height with epochs enabled.
//
// This producer already ranges the whole qualified (the freeze source) and the whole
// epochSet (the prior frozen set), reading regVersion per qualified member — which IS the
// O(RegCap) frozen-set read. Box-fits at RegCap=256 (amended rule; kilobytes of witness).
func (c *Chain) readSetBoundaryDelta(b Block, acc *readSetAcc) {
	if !c.epochsEnabled() || c.cfg.EpochBlocks == 0 || b.Height%c.cfg.EpochBlocks != 0 {
		return
	}
	// The boundary reads the qualified accelerator (the freeze SOURCE, chain.go) and,
	// for the activation tallies, regVersion + weight over the whole frozen set. The freeze
	// OVERWRITES epochSet = clone(qualified), so each qualified member is an epochSet
	// WRITE-TARGET the recompute reads. The producer emits, per qualified member: qualified[id]
	// (source), regVersion[id] (tally, chain.go/3467/3491), and epochSet[id] (freeze
	// write-target). It ALSO emits the PRIOR epochSet members (write-targets the freeze may
	// remove). O(RegCap).
	//
	// The freeze is gated on everMature (rotateEpoch:3395 early-return before it sets
	// matureEpoch and freezes). This producer emits the frozen-set reads at EVERY boundary,
	// even a pre-maturity one where the freeze does not fire — over-witnessing is SOUND (a
	// superset never causes a wrong-accept), and it keeps the producer from having to predict
	// the same-block maturity latch. The execution-derived guard proves the producer covers
	// the actual freeze writes when it does fire.
	for id, w := range c.qualified {
		acc.addPresent(tagQualified, id[:], statehash.EncodeInt64(w))
		if v, ok := c.regVersion[id]; ok {
			acc.addPresent(tagRegVersion, id[:], statehash.EncodeUint8(v))
		} else {
			acc.addAbsent(tagRegVersion, id[:])
		}
		c.addEpochSetRead(acc, id) // the freeze write-target for this member
	}
	for id, w := range c.epochSet {
		acc.addPresent(tagEpochSet, id[:], statehash.EncodeInt64(w))
	}
	// The key freeze (every boundary, before and after maturity): both membership roots, and for
	// every live or frozen member its live key (the value a newly frozen member takes) and its
	// frozen key (the write-target the freeze adds or removes). O(RegCap), like the set freeze.
	acc.addScalar(tagValidatorKeyRoot, nodeSetMTHFromKeys(c.validatorKey))
	acc.addScalar(tagEpochKeyRoot, nodeSetMTHFromKeys(c.epochKey))
	ids := map[ports.NodeID]struct{}{}
	for _, m := range []map[ports.NodeID][]byte{c.validatorKey, c.epochKey} {
		for id := range m {
			ids[id] = struct{}{}
		}
	}
	for _, r := range canonicalBondRegs(b.BondRegs) { // a key this block registers freezes too
		ids[r.ValidatorID()] = struct{}{}
	}
	for id := range ids {
		c.addValidatorKeyRead(acc, id)
		if k, ok := c.epochKey[id]; ok {
			acc.addPresent(tagEpochKey, id[:], k)
		} else {
			acc.addAbsent(tagEpochKey, id[:])
		}
	}
}

// addValidatorKeyRead emits the validatorKey[id] read as the pre-apply presence/absence: the live
// key a registration writes, a lapse or eviction removes, and a boundary freezes.
func (c *Chain) addValidatorKeyRead(acc *readSetAcc, id ports.NodeID) {
	if k, ok := c.validatorKey[id]; ok {
		acc.addPresent(tagValidatorKey, id[:], k)
	} else {
		acc.addAbsent(tagValidatorKey, id[:])
	}
}

// addBondedRead emits the bonded[id] read as the pre-apply presence/absence: a
// value-carrying membership proof when the id is bonded, a non-membership proof
// otherwise. bonded is Class-B (value = EncodeInt64(weight), statehash.go).
func (c *Chain) addBondedRead(acc *readSetAcc, id ports.NodeID) {
	if w, ok := c.bonded[id]; ok {
		acc.addPresent(tagBonded, id[:], statehash.EncodeInt64(w))
	} else {
		acc.addAbsent(tagBonded, id[:])
	}
}

// addQualifiedRead emits the qualified[id] read as the pre-apply presence/absence:
// the maintenance write-target the recompute reads to compute the post-write leaf.
// qualified is v5-only, Class-B (value = EncodeInt64(weight), statehash.go).
func (c *Chain) addQualifiedRead(acc *readSetAcc, id ports.NodeID) {
	if w, ok := c.qualified[id]; ok {
		acc.addPresent(tagQualified, id[:], statehash.EncodeInt64(w))
	} else {
		acc.addAbsent(tagQualified, id[:])
	}
}

// addRegVersionRead emits the regVersion[id] read as the pre-apply presence/absence: a
// write-target the reg overwrites (chain.go) and the TTL sweep / boundary tally read.
// regVersion is Class-B (value = EncodeUint8, statehash.go).
func (c *Chain) addRegVersionRead(acc *readSetAcc, id ports.NodeID) {
	if v, ok := c.regVersion[id]; ok {
		acc.addPresent(tagRegVersion, id[:], statehash.EncodeUint8(v))
	} else {
		acc.addAbsent(tagRegVersion, id[:])
	}
}

// addBondDomainRead emits the bondDomain[id] read as the pre-apply presence/absence: a
// write-target the reg overwrites (chain.go) and a C2Metric maturity input. bondDomain
// is Class-B (value = EncodeUint64, statehash.go).
func (c *Chain) addBondDomainRead(acc *readSetAcc, id ports.NodeID) {
	if d, ok := c.bondDomain[id]; ok {
		acc.addPresent(tagBondDomain, id[:], statehash.EncodeUint64(d))
	} else {
		acc.addAbsent(tagBondDomain, id[:])
	}
}

// addDueBucketRead emits the dueBucket[h] read as the pre-apply presence/absence: the
// committed bucket leaf (value = MTH over the canonical id list) when occupied, else a
// non-membership leaf. Used for the reg's bucket-move write-targets and the TTL sweep.
func (c *Chain) addDueBucketRead(acc *readSetAcc, h uint64) {
	var hk [8]byte
	binary.BigEndian.PutUint64(hk[:], h)
	if ids, occ := c.dueBucket[h]; occ {
		acc.addPresent(tagDueBucket, hk[:], dueBucketMTH(ids))
	} else {
		acc.addAbsent(tagDueBucket, hk[:])
	}
}

// addEpochSetRead emits the epochSet[id] membership read as the pre-apply presence/absence:
// the frozen-epoch qualification membership the atts-loop reads in a mature objective epoch
// (effectiveEpochSet membership, attesterQualifiedAt:1297). epochSet is Class-B (value =
// EncodeInt64(weight), statehash.go).
func (c *Chain) addEpochSetRead(acc *readSetAcc, id ports.NodeID) {
	if w, ok := c.epochSet[id]; ok {
		acc.addPresent(tagEpochSet, id[:], statehash.EncodeInt64(w))
	} else {
		acc.addAbsent(tagEpochSet, id[:])
	}
}

// readSetVersionFloor emits the advisory read for the witness provider: the leaf in force,
// present or proven absent.
func (c *Chain) readSetVersionFloor(b Block, acc *readSetAcc) {
	if b.Advisory == nil {
		return
	}
	if c.versionFloor != nil {
		acc.addScalar(tagVersionFloor, encodeVersionFloor(*c.versionFloor))
	} else {
		acc.addAbsent(tagVersionFloor, nil)
	}
}

// readSetBondInits emits the stacked-plot initialization reads: the bondInit record of every
// identity with a step in the block (validated by bondInitNext and rewritten by apply), and, once
// stacked initialization is active, the record of every identity registering a bond (a v6 BondReg
// is checked against its Final root). Each is the pre-apply presence/absence.
func (c *Chain) readSetBondInits(b Block, acc *readSetAcc) {
	read := func(id ports.NodeID) {
		if rec, ok := c.bondInit[id]; ok {
			acc.addPresent(tagBondInit, id[:], encodeBondInitRec(rec))
		} else {
			acc.addAbsent(tagBondInit, id[:])
		}
	}
	for _, e := range b.BondInits {
		read(e.ValidatorID())
	}
	if c.stackedActive(b.Height) {
		for _, r := range b.BondRegs {
			read(r.ValidatorID())
		}
	}
	if !c.cfg.StrictPayloads {
		return
	}
	// The reap index (strict networks): the bucket this height reaps and each reaped record; and,
	// for every stepping identity, the buckets its record leaves and joins.
	bucket := func(h uint64) {
		var hk [8]byte
		binary.BigEndian.PutUint64(hk[:], h)
		if ids, ok := c.initDue[h]; ok {
			acc.addPresent(tagInitDue, hk[:], dueBucketMTH(ids))
		} else {
			acc.addAbsent(tagInitDue, hk[:])
		}
	}
	bucket(b.Height)
	for id := range c.initDue[b.Height] {
		read(id)
	}
	env := bondInitEnv{minBond: c.cfg.MinBond, minBondBytes: c.cfg.MinBondBytes, shed: true, strict: true}
	for _, e := range b.BondInits {
		rec, ok := c.bondInit[e.ValidatorID()]
		if ok {
			if h, due := rec.reapHeight(); due {
				bucket(h)
			}
		}
		if next, err := bondInitNext(env, rec, ok, e, b.Height, b.Prev); err == nil {
			if h, due := next.reapHeight(); due {
				bucket(h)
			}
		}
	}
}

// readSetBeacon emits the init-challenge beacon's reads (beacon.go, beacon_v5.go): the beacon state,
// the proposer's onion, the draw at the prune floor and every Prove's challenge draw, and
// the governing set the designee and the draw threshold are computed over (its whole-set
// reads: the frozen epoch set, already emitted every block, or the qualified set; and each member's
// slashed leaf). Only on a block the beacon governs.
func (c *Chain) readSetBeacon(b Block, acc *readSetAcc) {
	if !c.beaconActive(b.Height) {
		return
	}
	if c.beacon.isZero() {
		acc.addAbsent(tagBeacon, nil)
	} else {
		acc.addPresent(tagBeacon, nil, encodeCanon(c.beacon))
	}
	pid := b.ProposerID()
	if o, ok := c.onion[pid]; ok {
		acc.addPresent(tagOnion, pid[:], encodeCanon(o))
	} else {
		acc.addAbsent(tagOnion, pid[:])
	}
	draw := func(ms uint64) {
		if m, ok := c.beaconDraw[ms]; ok {
			acc.addPresent(tagBeaconDraw, drawRawKey(ms), encodeCanon(m))
		} else {
			acc.addAbsent(tagBeaconDraw, drawRawKey(ms))
		}
	}
	draw(c.beacon.DrawFloor)
	for _, e := range b.BondInits {
		if rec, ok := c.bondInit[e.ValidatorID()]; ok && e.IsProve() {
			draw(rec.ChalDraw)
		}
	}
	// The governing set: the regime selectors are scalars (readSetScalars); the frozen epoch set
	// is read whole every block (readSetEpochSetRoot); the qualified set is read here when it
	// governs.
	if !(c.epochsEnabled() && c.matureEpoch) && !(len(c.cfg.Anchors) > 0 && !c.handedOff()) {
		acc.addScalar(tagQualifiedRoot, nodeSetMTHFromInt64(c.qualified))
		for id, w := range c.qualified {
			acc.addPresent(tagQualified, id[:], statehash.EncodeInt64(w))
		}
	}
	for id := range c.beaconGoverningBase(b.Height) {
		if c.slashed[id] {
			acc.addPresent(tagSlashed, id[:], statehash.Present)
		} else {
			acc.addAbsent(tagSlashed, id[:])
		}
	}
}

// readSetAttKeys emits the frozen-key read of every v5 attestation the block carries (PrepareQC,
// Atts, LastCommit): the epochKey[id] leaf, present for a signer named by id (its key) and absent
// for an inline signer (the canonical-form check reads that absence).
func (c *Chain) readSetAttKeys(b Block, acc *readSetAcc) {
	for _, set := range [][]Attestation{b.PrepareQC, b.Atts, b.LastCommit} {
		for i := range set {
			if !isV5Phase(set[i].Phase) {
				continue
			}
			id := set[i].AttesterID()
			if k, ok := c.epochKey[id]; ok {
				acc.addPresent(tagEpochKey, id[:], k)
			} else {
				acc.addAbsent(tagEpochKey, id[:])
			}
		}
	}
}

// readSetPublishKeys emits class PK's payload reads (floorbox_recompute_stateroot_publishkey_v5.go):
// for each registrant and each slash culprit, its current and previous key leaves and the index
// entries of those keys, present or absent; for each registrant, the index entry of the key it
// registers. The TTL sweep's lapses are emitted with the sweep (readSetTTLCompleteness). Only a
// network that takes registrations reads any.
func (c *Chain) readSetPublishKeys(b Block, acc *readSetAcc) {
	if !c.cfg.publishKeysOnChain() {
		return
	}
	for _, r := range b.PublishKeys {
		c.addPublishKeyReads(acc, r.RegistrantID())
		c.addPublishKeyOwnerRead(acc, r.Key)
	}
	for i := range b.Slashes {
		c.addPublishKeyReads(acc, b.Slashes[i].CulpritID())
	}
}

// addPublishKeyReads emits id's publishKey and publishKeyPrev leaves and the index entries of the
// keys they hold. A no-op on a network that takes no registrations.
func (c *Chain) addPublishKeyReads(acc *readSetAcc, id ports.NodeID) {
	if !c.cfg.publishKeysOnChain() {
		return
	}
	for _, s := range []struct {
		tag string
		m   map[ports.NodeID]publishKeyEntry
	}{{tagPublishKey, c.publishKey}, {tagPublishKeyPrev, c.publishKeyPrev}} {
		if e, ok := s.m[id]; ok {
			acc.addPresent(s.tag, id[:], encodePublishKeyEntry(e))
			c.addPublishKeyOwnerRead(acc, e.Key)
		} else {
			acc.addAbsent(s.tag, id[:])
		}
	}
}

func (c *Chain) addPublishKeyOwnerRead(acc *readSetAcc, key []byte) {
	h := ports.Hash(sha256.Sum256(key))
	if id, ok := c.publishKeyOwner[h]; ok {
		acc.addPresent(tagPublishKeyOwner, h[:], statehash.EncodeID(id))
	} else {
		acc.addAbsent(tagPublishKeyOwner, h[:])
	}
}
