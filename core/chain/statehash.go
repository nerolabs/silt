package chain

import (
	"bytes"
	"encoding/binary"
	"sort"

	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/core/translog"
	"github.com/nerolabs/silt/ports"
)

// era-3 committed state root — build step 1.
//
// This file marshals the 18 committedSet fields of Chain into field-tagged,
// canonically-encoded SMT leaves and computes the StateRoot. It lives in package
// chain because it reads the unexported committed fields directly (the same reason
// the keystone oracles do). The SMT mechanics and the value encoders live in
// core/statehash, which carries no dependency on chain.
//
// STOP boundary (step 1): this computes a root. It does NOT add a Block field,
// change Hash, add a validity predicate, or touch BlockVersion/versionSupported.
// Those re-trigger research and are later steps.
//
// The per-field-class value encoding is pinned and by
// era3-committed-state-root-format- (Q2/Q3/Q6). The field tags are exactly the 18
// committedSet field names classified in
// modelcheck_state_completeness_test.go. revLog (committedLog -> its own
// LogRoot) and epochStart (observable -> no root) are deliberately excluded.

// State-root field tags. Each is a committedSet field name followed by a single
// NUL, making the tag || rawKey concatenation injective across all fields and the
// scalar reserved keys. The set is EXACTLY the 18 committedSet
// fields — a field added to Chain fails the completeness guard until classified,
// and a committedSet field added here without a tag fails stateRootLeaves' coverage
// assertion (both are enforced, not asserted by inspection).
const (
	tagByRoot         = "byRoot\x00"
	tagSpent          = "spent\x00"
	tagRevoked        = "revoked\x00"
	tagSlashed        = "slashed\x00"
	tagValidatorsSeen = "validatorsSeen\x00"
	tagBonded         = "bonded\x00"
	tagEpochSet       = "epochSet\x00"
	tagBondRootOwner  = "bondRootOwner\x00"
	tagBondRootProven = "bondRootProven\x00"
	tagBondRegHeight  = "bondRegHeight\x00"
	tagRegVersion     = "regVersion\x00"
	tagBondDomain     = "bondDomain\x00"
	// Scalar reserved-key tags (leaf key = tag || ""). Cannot collide with any map
	// keyspace: map raw keys are non-empty 32-byte NodeIDs/Hashes or non-empty
	// serials, so the empty raw key is unique per scalar tag.
	tagEverMature   = "everMature\x00"
	tagMatureEpoch  = "matureEpoch\x00"
	tagGateLockedIn = "gateLockedIn\x00"
	tagGateHeight   = "gateHeight\x00"
	tagEra3LockedIn = "era3LockedIn\x00"
	tagEra3Height   = "era3Height\x00"

	// era-4 (v5) field tags — reserved in 4a, COMMITTED in 4b as V5-ONLY leaves.
	// The maintenance maps they tag (qualified, the due-bucket index) and the
	// frozen epochStart scalar are emitted by stateRootLeavesV5, which appends
	// them to the era-3 leaf set. They are gated on the era: StateRoot (the era-3
	// entry) still emits exactly the 18 era-3 leaves, so a v4 block's committed
	// root stays byte-identical to era-3 (hazard-1). Only the v5 root computation
	// (postApplyRoots on a v5 block) includes these leaves. The on-wire byte
	// layout (tag || rawKey) was fixed in 4a so 4b cannot silently pick a
	// colliding prefix.
	tagDueBucket = "dueBucket\x00"
	tagQualified = "qualified\x00"
	// tagBondInit: one leaf per identity with a stacked-plot initialization record, value the
	// record's canonical CBOR (bondinit.go). No leaf exists before stacked initialization is
	// active, so no earlier root changes.
	tagBondInit = "bondInit\x00"
	// tagInitDue (strict-payloads networks only): one leaf per occupied reap height, value the MTH
	// over the canonical id list, exactly as tagDueBucket.
	tagInitDue = "initDue\x00"
	// The init-challenge beacon (beacon.go): one scalar leaf for its state (absent while zero), one
	// leaf per proposer with an onion, and one per closed draw still inside the prove window,
	// keyed by its index as uint64BE. All empty until stacked initialization is active.
	tagBeacon     = "beacon\x00"
	tagOnion      = "onion\x00"
	tagBeaconDraw = "beaconDraw\x00"
	tagEpochStart = "epochStart\x00"
	// matureSince (v5 only): ONE scalar leaf, one plus the height that began the current
	// unbroken run of maturity, 0 while not mature (Chain.matureSince). Always emitted, so the
	// box reads a present value on every block it must decide the latch for.
	tagMatureSince = "matureSince\x00"

	// era-4 (v5) activation-scalar tags — the era-4 witnessable-transitions activation
	// state (era4LockedIn/era4Height), committed as V5-ONLY scalar leaves in 4d. era-3
	// committed its activation scalars in the era-3 leaf set (every v4 block); era-4
	// cannot — that would edit the frozen era-3 leaf set (immutable). Emitted only by
	// stateRootLeavesV5, so a v4 block's root stays byte-identical to era-3. Before
	// activation these scalars are zero on the v4 blocks that don't commit them; era4Active
	// first fires at a v5 height, which DOES commit them. Same pattern as epochStart.
	tagEra4LockedIn = "era4LockedIn\x00"
	tagEra4Height   = "era4Height\x00"

	// era-4 (v5) whole-set DIGEST-root tags — F1 of the five-root format addition.
	// Each is a SINGLE scalar leaf whose VALUE is the RFC-6962 MTH over the CANONICAL
	// sorted id-list of that keyspace's member set (membership-only; weights stay in
	// the per-member leaves). They exist so a root-only floor box can prove SET
	// COMPLETENESS of a whole-set fold: an SMT lets a root-only holder prove inclusion
	// of members it was given but nothing about members withheld, so a withholding
	// prover hands a short read-set whose every inclusion proof still verifies. The
	// MTH over the full id-list closes that gap — one missing id yields a different
	// tree, hence a different root, hence a stall. Certified 2026-08-31
	// same closure dueBucketMTH already ships.
	//
	// INERT in F1: nothing READS these roots — no validity predicate, no recompute. F3
	// wires the root-only recompute that consumes them (with the per-member value
	// proofs and C-6 genesis config). F1 only COMMITS the bytes, exactly as era-4 4a
	// committed its schema before 4b consumed it.
	//
	// C-4 (always-emit): emitted on EVERY v5 block; an empty keyspace commits
	// translog.MTH(nil), the fixed empty-MTH constant — NO absent-vs-empty shortcut.
	// C-7 (prefix-safe): each tag is \x00-terminated and does not collide under
	// Key = tag||rawKey. `bondedRoot\x00` cannot collide with a per-member `bonded\x00||id`
	// leaf — after the shared `bonded` prefix the existing tag has \x00 (0x00) and this
	// one has `R` (0x52), so they diverge before either tag ends. Each root is a scalar
	// leaf at tag||"" (empty raw key), and per-member raw keys are non-empty 32-byte
	// NodeIDs, so no scalar-vs-member collision either. v5-ONLY: emitted by
	// stateRootLeavesV5 only, so a v4 block's root stays byte-identical to era-3.
	tagBondedRoot         = "bondedRoot\x00"
	tagEpochSetRoot       = "epochSetRoot\x00"
	tagQualifiedRoot      = "qualifiedRoot\x00"
	tagSlashedRoot        = "slashedRoot\x00"
	tagValidatorsSeenRoot = "validatorsSeenRoot\x00"

	// per-epoch demand-issuer key binding (era-4 / v5 only). ONE leaf per epoch bucket:
	// rawKey = uint64BE(epoch), value = the bucket's canonical member list — each member
	// is issuerNodeID (32 bytes) || the 32-byte sha256 fingerprint of that epoch's RSA
	// blind-signing public key, sorted ascending by issuer, no duplicates, never empty
	// (encodeIssuerKeyBucket). Beside it, ONE index scalar (tagIssuerKeyEpochs, empty raw
	// key) lists the epochs present, ascending; it is absent when no epoch is.
	//
	// WHY A BUCKET AND AN INDEX, NOT A LEAF PER MEMBER. A registration-carrying block prunes
	// every epoch that has left the retention band (pruneIssuerKeyCommit), deleting whole
	// buckets. With per-member leaves a root-only verifier (the floor box) could not prove
	// which leaves such a delete removed: the state tree proves points, not ranges, and an
	// omitted member would read as never present. The index commits WHICH epochs exist and
	// each bucket leaf commits ALL of its members, so every write a registration makes —
	// the touched buckets, the index, and every pruned bucket — is a point the box derives
	// from the payload and proves against the pre-state root. A redeemer that wants one
	// (epoch, issuer) binding proves that epoch's bucket and reads the member from it.
	//
	// The tags are \x00-terminated so tag||rawKey stays injective against every other
	// field, and no other tag shares the `issuerKey` prefix.
	//
	// v5-ONLY: emitted by stateRootLeavesV5 only, so a v4 block's root stays
	// byte-identical to the frozen era-3 leaf set, and a v4 block carrying a
	// registration is REJECTED (validateIssuerKeys) so no committed state can escape
	// its own committed root.
	tagIssuerKey       = "issuerKeyCommit\x00"
	tagIssuerKeyEpochs = "issuerKeyEpochs\x00"

	// The committed publish-token issuer keys (publishkey.go), v5 only: each identity's current
	// and previous key by NodeID, and the owner of each committed key by SHA-256 of its bytes.
	// \x00-terminated, so `publishKey\x00` and `publishKeyPrev\x00` stay injective.
	tagPublishKey      = "publishKey\x00"
	tagPublishKeyPrev  = "publishKeyPrev\x00"
	tagPublishKeyOwner = "publishKeyOwner\x00"

	// versionFloor (v5 only): ONE scalar leaf, the version-floor advisory in force and the
	// height that committed it (encodeVersionFloor; versionfloor.go). Emitted only once an
	// advisory has been committed, so every root of a chain that never carried one is unchanged.
	// PREFIX-SAFE: `versionFloor\x00` diverges from `validatorsSeen\x00` and
	// `validatorsSeenRoot\x00` at byte 1 (`e` vs `a`), and no other tag starts with `v`.
	tagVersionFloor = "versionFloor\x00"

	// revLogSize (era-4 / v5 only) — freeze-manifest item 1, the SAFETY leaf. ONE
	// scalar leaf whose value is EncodeUint64 of the revocation log's size AFTER this
	// block's own appends. Certified 2026-09-07 (freeze manifest §4.1), settled the
	// same day.
	//
	// WHY IT IS COMMITTED AT ALL. The floor box verifies a revocation-bearing block's
	// LogRoot verify-not-recompute: an RFC-6962 consistency proof from the parent's log
	// root at size m to the block's LogRoot at size m+k. Every OTHER fact the box needs
	// rides the box-owned head record, because each is self-checking against a block whose
	// Hash the box verifies against its pin. m is not: it is a field of no block and a
	// value of no committed root, and it is NOT recoverable from committed state — apply
	// DELETES from `revoked` on an un-revocation (chain.go apply), so |revoked| ≠
	// len(revLog), and revLog is deliberately outside the SMT (it is history-dependent, so
	// it stays an ordered CT root).
	//
	// AND A WRONG m IS A WRONG-ACCEPT, NOT A STALL. translog.VerifyConsistency returns true at
	// m == 0 without reading either root, and at m == 1 the isPow2 seeding leaves the
	// accumulator equal to oldRoot for the whole loop, so an adversary who chooses m claims
	// m = 1 and presents ANY right-spine extension of the parent's log root as valid. That
	// asymmetry — a wrong parentStateRoot STALLS, a wrong m ACCEPTS — is why m cannot be seeded
	// from the checkpoint like parentStateRoot. TestWitnessSuppliedLogSizeIsUnsound_Control
	// drives the forgery and asserts it passes; this leaf is what refuses it.
	//
	// C-a ALWAYS-EMIT: emitted on EVERY v5 root, including an empty log (EncodeUint64(0)). No
	// absent-vs-empty shortcut, for the same reason the five digest roots pay — a box
	// reading absence could not tell "empty log" from "no witness".
	// C-b POST-APPLY: the value is len(revLog) AFTER this block's appends, which is what
	// postApplyRoots computes (clone → apply → StateRootForVersion). The box validating H
	// resolves it against H−1's committed StateRoot and gets exactly the m its proof needs.
	// PREFIX-SAFE: `revLogSize\x00` diverges from `revoked\x00` at byte 3 (`L` 0x4C vs `o`
	// 0x6F), before either tag's NUL, and no other tag shares the `rev` prefix. It is a scalar
	// leaf at tag||"" and every per-member raw key is non-empty, so no scalar-vs-member
	// collision either.
	// v5-ONLY: emitted by stateRootLeavesV5 alone, so a v4 block's root stays byte-identical to
	// the frozen era-3 leaf set and no live-history block hash moves.
	tagRevLogSize = "revLogSize\x00"

	// Attester keys by NodeID (v5 only). Two keyspaces, each a per-member leaf plus a membership
	// root, the same shape as qualified/qualifiedRoot and epochSet/epochSetRoot:
	//
	// - validatorKey: one leaf per bonded identity, rawKey = NodeID, value = the 1,344-byte hybrid
	//   public key its registration carried (Chain.validatorKey, the live registry).
	// - epochKey: one leaf per identity in the frozen key set, the copy of validatorKey taken at
	//   the last epoch boundary (Chain.epochKey).
	//
	// THE ROOTS EXIST FOR THE BOUNDARY. A boundary rewrites the whole frozen keyspace, and a root-only
	// box can prove inclusion of the members it is shown but nothing about members withheld. The
	// MTH over each keyspace's canonical id list is what lets it prove the freeze copied every live
	// key and dropped every stale one, exactly as epochSetRoot does for the set freeze. C-4
	// always-emit: an empty keyspace commits translog.MTH(nil).
	//
	// PREFIX-SAFE: `validatorKey\x00` and `validatorKeyRoot\x00` diverge from `validatorsSeen\x00`
	// and `validatorsSeenRoot\x00` at byte 9 (`K` vs `s`), and from each other at byte 12 (NUL vs
	// `R`). `epochKey\x00` and `epochKeyRoot\x00` diverge from `epochSet\x00`, `epochSetRoot\x00`
	// and `epochStart\x00` at byte 5 (`K` vs `S`), and from each other at byte 8. The roots are
	// scalar leaves at tag||"", and every member raw key is a non-empty 32-byte NodeID.
	//
	// v5-ONLY: emitted by stateRootLeavesV5 alone, so a v4 block's root stays byte-identical to
	// the frozen era-3 leaf set.
	tagValidatorKey     = "validatorKey\x00"
	tagEpochKey         = "epochKey\x00"
	tagValidatorKeyRoot = "validatorKeyRoot\x00"
	tagEpochKeyRoot     = "epochKeyRoot\x00"
)

// stateRootDerivedTagsV5 is the v5-only leaves DERIVED from a committedLog field rather than
// from a committedSet field. It is its own list for the same reason stateRootDigestTagsV5 is:
// revLogSize is NOT a committedSet field name, so putting it in stateRootTagsV5 (which is pinned
// by reflection to the live field classification) would report it as an unclassified extra; and
// it is not a whole-set membership MTH, so stateRootDigestTagsV5 would be a semantic lie — the
// readset drift guard partitions that list into inert/read digest ROOTS and provenView.members
// resolves its entries as id-list digests. revLog is classified committedLog and is committed by
// its own LogRoot; this leaf commits its SIZE, which the LogRoot does not.
var stateRootDerivedTagsV5 = []string{"revLogSize", "issuerKeyEpochs"}

// stateRootDigestTagsV5 is the v5-only WHOLE-SET digest-root tags: the five added in F1, and the
// two key-keyspace roots (validatorKeyRoot, epochKeyRoot) added with attester keys by id. They
// are NOT committedSet field names — they are DERIVED digests over existing keyspaces —
// so they are deliberately NOT in stateRootTagsV5 (which binds to the reflected field
// classification and would report these as unclassified extras). Their own EMIT guard
// (TestStateRootV5EmitsEveryDigestRoot) binds this list to stateRootLeavesV5 so a dropped
// digest-root leaf reddens, and a colliding/renamed tag is caught by the prefix match.
var stateRootDigestTagsV5 = []string{
	"bondedRoot", "epochSetRoot", "qualifiedRoot", "slashedRoot", "validatorsSeenRoot",
	"validatorKeyRoot", "epochKeyRoot",
}

// stateRootTagsV5 is the era-4 (v5) committedSet field names committed ONLY under the
// v5 state root — the maintenance-spine fields the v5 marshaller adds on top of the 18
// era-3 fields, plus the per-epoch issuer-key commitment. It is pinned from BOTH sides
// so it cannot drift:
//
// - to the live field CLASSIFICATION, by TestStateRootCoversExactlyTheCommittedSetFields
// (a committedSet field missing from stateRootTags AND this list is reported);
// - to the live MARSHALLER, by TestStateRootV5CoversExactlyTheV5Fields (the tags
// stateRootLeavesV5 actually emits are exactly this list plus stateRootTags plus
// stateRootDigestTagsV5 — no missing leaf, and no unlisted tag in the v5 root.
//
// Both pins bind to a FULLY-POPULATED chain, so a field listed here must be populated by
// the test fixture's populateCommitted or the marshaller emits no leaf for it and the
// second pin reddens. That is the coupling the rebase onto surfaced.
//
// These are NOT in stateRootTags (the era-3 set), which keeps the v4 root byte-identical
// to era-3.
var stateRootTagsV5 = []string{
	"qualified", "dueBucket", "epochStart", "matureSince", "era4LockedIn", "era4Height", "issuerKeyCommit", "versionFloor", "bondInit", "initDue",
	"beacon", "onion", "beaconDraw", "validatorKey", "epochKey", "publishKey", "publishKeyPrev", "publishKeyOwner",
}

// stateRootTags is the set of committedSet field names this file commits, used by
// the oracle to assert coverage against the live classification: exactly the 18
// committedSet fields, no more, no fewer. If a committedSet field is added without
// a leaf here, the coverage guard fails.
var stateRootTags = []string{
	"byRoot", "spent", "revoked", "slashed", "validatorsSeen",
	"bonded", "epochSet", "bondRootOwner", "bondRootProven",
	"bondRegHeight", "regVersion", "bondDomain",
	"everMature", "matureEpoch", "gateLockedIn", "gateHeight",
	"era3LockedIn", "era3Height",
}

// stateRootLeaves marshals the 18 committedSet fields into canonically-encoded,
// field-tagged leaves. The result is a pure function of the committed set: two
// nodes with the same logical state produce byte-identical leaves regardless of map
// iteration order (Go map order is random; the SMT root is order-invariant, so the
// leaf SET is what matters, not the slice order).
func (c *Chain) stateRootLeaves() []statehash.Leaf {
	return append(c.growingLeaves(), c.boundedLeaves()...)
}

// growingLeaves are the keyspaces that gain a leaf per published file, spent
// token or takedown, and so grow without bound: the ones the kept state tree
// tracks by journal rather than by comparing whole leaf sets.
func (c *Chain) growingLeaves() []statehash.Leaf {
	leaves := make([]statehash.Leaf, 0, c.byRoot.Len()+c.spent.Len()+len(c.revoked))
	add := func(tag string, rawKey, value []byte) {
		leaves = append(leaves, statehash.Leaf{Key: statehash.Key(tag, rawKey), Value: value})
	}

	// ---- Class A: set-membership (value = Present marker) ----
	c.byRoot.Range(func(root ports.Hash, _ ports.Entry) bool {
		add(tagByRoot, root[:], statehash.Present)
		return true
	})
	c.spent.Range(func(serial string, _ struct{}) bool {
		add(tagSpent, []byte(serial), statehash.Present)
		return true
	})
	for root := range c.revoked {
		add(tagRevoked, root[:], statehash.Present)
	}
	return leaves
}

// boundedLeaves are the remaining era-3 leaves, whose count is bounded by the
// validator set rather than by history.
func (c *Chain) boundedLeaves() []statehash.Leaf {
	var leaves []statehash.Leaf
	add := func(tag string, rawKey, value []byte) {
		leaves = append(leaves, statehash.Leaf{Key: statehash.Key(tag, rawKey), Value: value})
	}

	// ---- Class A, bounded: set-membership (value = Present marker) ----
	for id := range c.slashed {
		add(tagSlashed, id[:], statehash.Present)
	}
	for id := range c.validatorsSeen {
		add(tagValidatorsSeen, id[:], statehash.Present)
	}

	// ---- Class B: value-carrying (value = canonical encoding of the value) ----
	for id, w := range c.bonded {
		add(tagBonded, id[:], statehash.EncodeInt64(w))
	}
	for id, w := range c.epochSet {
		add(tagEpochSet, id[:], statehash.EncodeInt64(w))
	}
	for root, owner := range c.bondRootOwner {
		add(tagBondRootOwner, root[:], statehash.EncodeID(owner))
	}
	for root, proven := range c.bondRootProven {
		add(tagBondRootProven, root[:], statehash.EncodeBool(proven))
	}
	for id, h := range c.bondRegHeight {
		add(tagBondRegHeight, id[:], statehash.EncodeUint64(h))
	}
	for id, v := range c.regVersion {
		add(tagRegVersion, id[:], statehash.EncodeUint8(v))
	}
	for id, d := range c.bondDomain {
		add(tagBondDomain, id[:], statehash.EncodeUint64(d))
	}

	// ---- Class C: scalars (one leaf each at a reserved key) ----
	add(tagEverMature, nil, statehash.EncodeBool(c.everMature))
	add(tagMatureEpoch, nil, statehash.EncodeBool(c.matureEpoch))
	add(tagGateLockedIn, nil, statehash.EncodeBool(c.gateLockedIn))
	add(tagGateHeight, nil, statehash.EncodeUint64(c.gateHeight))
	add(tagEra3LockedIn, nil, statehash.EncodeBool(c.era3LockedIn))
	add(tagEra3Height, nil, statehash.EncodeUint64(c.era3Height))

	return leaves
}

// StateRoot computes the era-3 committed state SMT root over the 18 committedSet
// fields. It is a pure function of the committed set, identical whether the state
// was reached by replay or by snapshot boot (the property the keystone rests on).
// Step 1: computed and proven deterministic behind the oracles; not yet a Block
// field, not yet validated against.
func (c *Chain) StateRoot() (ports.Hash, error) {
	return statehash.Root(c.stateRootLeaves())
}

// stateRootLeavesV5 is the era-4 (v5) committed leaf set: the 18 era-3 leaves PLUS the
// three maintenance-spine keyspaces (qualified, the due-bucket index, the epochStart
// scalar). It is emitted ONLY for a v5 root computation (StateRootForVersion on a v5
// block); the era-3 marshaller (stateRootLeaves) is untouched, so a v4 block's root is
// byte-identical to era-3 (hazard-1). Like the era-3 leaves it is a pure function of
// the committed set: the qualified leaves are order-free (one leaf per member); the
// due-bucket leaf value is the MTH over the CANONICAL sorted id list, so it is
// independent of Go map iteration order.
func (c *Chain) stateRootLeavesV5() []statehash.Leaf {
	return append(c.growingLeaves(), c.boundedLeavesV5()...)
}

// boundedLeavesV5 is the v5 leaf set without the growing keyspaces: the era-3
// bounded leaves plus the era-4 additions below.
func (c *Chain) boundedLeavesV5() []statehash.Leaf {
	leaves := c.boundedLeaves()
	add := func(tag string, rawKey, value []byte) {
		leaves = append(leaves, statehash.Leaf{Key: statehash.Key(tag, rawKey), Value: value})
	}

	// qualified: one value-carrying leaf per member (weight = bonded size), the same
	// shape as bonded/epochSet.
	for id, w := range c.qualified {
		add(tagQualified, id[:], statehash.EncodeInt64(w))
	}

	// validatorKey / epochKey: one leaf per identity, value = the hybrid public key (see
	// tagValidatorKey). The value is the key bytes themselves, a fixed 1,344-byte encoding.
	for id, k := range c.validatorKey {
		add(tagValidatorKey, id[:], k)
	}
	for id, k := range c.epochKey {
		add(tagEpochKey, id[:], k)
	}

	// bondInit: one leaf per identity, value = the record's canonical CBOR.
	for id, rec := range c.bondInit {
		add(tagBondInit, id[:], encodeBondInitRec(rec))
	}
	// The init-challenge beacon: its state (absent while zero), each onion, each closed draw.
	if !c.beacon.isZero() {
		add(tagBeacon, nil, encodeCanon(c.beacon))
	}
	for id, o := range c.onion {
		add(tagOnion, id[:], encodeCanon(o))
	}
	for ms, m := range c.beaconDraw {
		add(tagBeaconDraw, drawRawKey(ms), encodeCanon(m))
	}
	// initDue: one leaf per occupied reap height (strict networks only; empty elsewhere).
	for h, ids := range c.initDue {
		var key [8]byte
		binary.BigEndian.PutUint64(key[:], h)
		add(tagInitDue, key[:], dueBucketMTH(ids))
	}

	// dueBucket: one leaf per occupied due-height, key = uint64BE(height), value =
	// RFC-6962 MTH over the CANONICAL (sorted-ascending / dedup / unpadded) id
	// list. The canonical order makes the committed value independent of map
	// iteration order and forecloses MTH malleability (design §4b). Empty buckets
	// never occur — dueBucketRemove deletes a bucket once its last id leaves.
	for h, ids := range c.dueBucket {
		var key [8]byte
		binary.BigEndian.PutUint64(key[:], h)
		add(tagDueBucket, key[:], dueBucketMTH(ids))
	}

	// epochStart: one scalar leaf (O-1).
	add(tagEpochStart, nil, statehash.EncodeUint64(c.epochStart))
	add(tagMatureSince, nil, statehash.EncodeUint64(c.matureSince))

	// revLogSize: one scalar leaf, the revocation log's size AFTER this block's appends
	// (freeze-manifest item 1). UNCONDITIONAL — C-a always-emit: an empty log commits
	// EncodeUint64(0), never an absent leaf. This is the value that makes the parent tree size
	// m non-forgeable for the box's LogRoot consistency proof; see tagRevLogSize.
	//
	// The nil check is the same tolerance every keyspace above already has: a zero-value
	// Chain has a nil revLog exactly as it has nil maps, and both mean EMPTY. New always
	// installs a log and adopt/cloneForDryRun copy a non-nil one, so a nil revLog is
	// unreachable for a chain with any history — this cannot silently commit 0 for a
	// populated log.
	revLogSize := 0
	if c.revLog != nil {
		revLogSize = c.revLog.Size()
	}
	add(tagRevLogSize, nil, statehash.EncodeUint64(uint64(revLogSize)))

	// issuerKeyCommit: one leaf per non-empty epoch bucket (its canonical member list)
	// and the index of epochs present (see tagIssuerKey). Both encodings are canonical, so
	// the committed root is independent of Go map iteration order.
	var issuerEpochs []uint64
	for epoch, byIssuer := range c.issuerKeyCommit {
		if len(byIssuer) == 0 {
			continue
		}
		issuerEpochs = append(issuerEpochs, epoch)
		var ek [8]byte
		binary.BigEndian.PutUint64(ek[:], epoch)
		add(tagIssuerKey, ek[:], encodeIssuerKeyBucket(byIssuer))
	}
	if len(issuerEpochs) > 0 {
		add(tagIssuerKeyEpochs, nil, encodeIssuerKeyEpochs(issuerEpochs))
	}
	for id, e := range c.publishKey {
		add(tagPublishKey, id[:], encodePublishKeyEntry(e))
	}
	for id, e := range c.publishKeyPrev {
		add(tagPublishKeyPrev, id[:], encodePublishKeyEntry(e))
	}
	for h, id := range c.publishKeyOwner {
		add(tagPublishKeyOwner, h[:], statehash.EncodeID(id))
	}

	// versionFloor: the advisory in force, once there is one (see tagVersionFloor).
	if c.versionFloor != nil {
		add(tagVersionFloor, nil, encodeVersionFloor(*c.versionFloor))
	}

	// era-4 activation scalars: one scalar leaf each (4d). Committed here as v5-only so a
	// forged activation boundary produces a mismatching v5 root and is rejected — the
	// activation state is itself committed-root-protected, exactly as era-3's scalars are.
	add(tagEra4LockedIn, nil, statehash.EncodeBool(c.era4LockedIn))
	add(tagEra4Height, nil, statehash.EncodeUint64(c.era4Height))

	// era-4 (v5) whole-set DIGEST roots (F1). One scalar leaf per keyspace whose value is
	// the MTH over the CANONICAL sorted id-list of that keyspace's member set. These
	// commit SET COMPLETENESS for the five whole-set folds; they are INERT until F3's
	// root-only recompute reads them. C-4 always-emit: an empty keyspace commits
	// nodeSetMTH over an empty id-list == translog.MTH(nil), the fixed empty-MTH constant,
	// with NO absent-vs-empty shortcut. Membership-only: weights stay in the per-member
	// bonded/epochSet/qualified leaves above; these bind the id-SET, not the values.
	add(tagBondedRoot, nil, nodeSetMTHFromInt64(c.bonded))
	add(tagEpochSetRoot, nil, nodeSetMTHFromInt64(c.epochSet))
	add(tagQualifiedRoot, nil, nodeSetMTHFromInt64(c.qualified))
	add(tagSlashedRoot, nil, nodeSetMTHFromBool(c.slashed))
	add(tagValidatorsSeenRoot, nil, nodeSetMTHFromBool(c.validatorsSeen))
	add(tagValidatorKeyRoot, nil, nodeSetMTHFromKeys(c.validatorKey))
	add(tagEpochKeyRoot, nil, nodeSetMTHFromKeys(c.epochKey))

	return leaves
}

// nodeSetMTHFromInt64 commits the id-SET (keys only) of a value-carrying keyspace as the
// canonical-list MTH. The int64 weights are DROPPED here on purpose — the digest binds
// membership; the weights are committed by the per-member leaves (bonded/epochSet/
// qualified). See nodeSetMTH.
func nodeSetMTHFromInt64(m map[ports.NodeID]int64) []byte {
	ids := make([]ports.NodeID, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	return nodeSetMTH(ids)
}

// nodeSetMTHFromKeys commits the id-SET of a key keyspace (validatorKey, epochKey) as the
// canonical-list MTH. The keys themselves are committed by the per-member leaves.
func nodeSetMTHFromKeys(m map[ports.NodeID][]byte) []byte {
	ids := make([]ports.NodeID, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	return nodeSetMTH(ids)
}

// nodeSetMTHFromBool commits the id-SET of a set-membership keyspace (slashed,
// validatorsSeen) as the canonical-list MTH. See nodeSetMTH.
func nodeSetMTHFromBool(m map[ports.NodeID]bool) []byte {
	ids := make([]ports.NodeID, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	return nodeSetMTH(ids)
}

// nodeSetMTH commits a NodeID set as the RFC-6962 MTH over the CANONICAL id list: sorted
// ascending by raw NodeID bytes, unpadded (a set is already unique). The canonical order
// is what makes "recompute to this root" uniquely identify the set — two encodings of the
// same set cannot hash to different roots (the malleability seam closes). An empty set
// yields translog.MTH(nil), the fixed empty-MTH constant (always-emit: an empty
// keyspace is committed, not skipped). translog.MTH is the one audited RFC-6962
// implementation, reused rather than re-derived. This is the same closure dueBucketMTH
// ships, factored so the five F1 digest roots and the due-bucket index share one canonical
// encoding.
func nodeSetMTH(ids []ports.NodeID) []byte {
	entries := make([]ports.Hash, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, ports.Hash(id))
	}
	sort.Slice(entries, func(i, j int) bool {
		return bytes.Compare(entries[i][:], entries[j][:]) < 0
	})
	root := translog.MTH(entries)
	return root[:]
}

// dueBucketMTH commits a due-height bucket's id set as the RFC-6962 MTH over the
// CANONICAL id list: sorted ascending by raw NodeID bytes, deduplicated (a set is
// already unique), unpadded. The canonical order is what makes "recompute to this
// bucket root" uniquely identify the set — two encodings of the same set cannot hash
// to different roots (the malleability seam closes). The leaf entries are the raw
// 32-byte NodeIDs; translog.MTH is the one audited RFC-6962 implementation, reused
// here rather than re-derived.
func dueBucketMTH(ids map[ports.NodeID]struct{}) []byte {
	set := make([]ports.NodeID, 0, len(ids))
	for id := range ids {
		set = append(set, id)
	}
	return nodeSetMTH(set)
}

// StateRootForVersion computes the committed state root for a block of the given
// version: the era-4 (v5) leaf set for v5+, the era-3 leaf set otherwise. This is the
// era-gate that keeps a v4 block's root byte-identical to era-3 while a v5 block
// commits the maintenance-spine keyspaces. postApplyRoots selects by the block's
// version, so the recompute a validator runs matches the era of the block it checks.
func (c *Chain) StateRootForVersion(version uint64) (ports.Hash, error) {
	if version >= BlockVersionWitnessable {
		if r, ok := c.keptRootV5(); ok {
			return r, nil
		}
		return statehash.Root(c.stateRootLeavesV5())
	}
	return statehash.Root(c.stateRootLeaves())
}

// LogRoot is the era-3 transparency-log root: the existing RFC-6962 MTH over
// revLog. It is REUSED, not reimplemented — revLog is history-dependent, so it
// stays an ordered CT root and never becomes an SMT leaf. Exposed here
// alongside StateRoot so the two-root shape reads from one place; RevocationLogRoot
// remains the canonical accessor.
func (c *Chain) LogRoot() ports.Hash { return c.RevocationLogRoot() }

// newV4BlockWithRoots constructs an era-3 (v4) block that carries this chain's
// committed StateRoot and LogRoot. It is the step-2a population WIRING: it proves a
// well-formed v4 block CAN be built with the correct roots, without minting v4 by
// default (production minting stays BlockVersionRounds until step 2c height-gates the
// flip). It is unexported and used by the schema oracle; the propose path does not call
// it in 2a. The roots are non-zero constants for any era-3 chain (empty-state SMT /
// sha256("") log), so omitempty never drops them from Hash.
func (c *Chain) newV4BlockWithRoots(height uint64, prev ports.Hash, entries []ports.Entry) Block {
	sr, err := c.StateRoot()
	if err != nil {
		// StateRoot marshals our own committed fields under a fixed encoding; it cannot
		// fail for a well-formed chain. A duplicate-key error here is a marshalling bug,
		// surfaced loudly rather than committing a wrong root.
		panic(err)
	}
	lr := c.LogRoot()
	return Block{
		Version:   BlockVersionStateRoot,
		Height:    height,
		Prev:      prev,
		Entries:   entries,
		StateRoot: &sr,
		LogRoot:   &lr,
	}
}
