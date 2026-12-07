package chain

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// era-4 (v5) trustless floor-box RECOMPUTE — the O(payload) state-root recompute.
//
// This file reproduces validateEra3Roots' StateRoot equality check (era3validity.go) — the
// committed StateRoot MUST equal the SMT recomputed over the POST-APPLY committed leaf set —
// TRUSTLESSLY, from two committed roots + CHANGED-PATH witnesses ALONE, at O(payload) cost (NOT
// O(whole-state)). validateEra3Roots' recompute spans eight apply transition classes; this file
// holds the ROOT-EQUALITY SPINE every class reuses, and the two classes that are pure
// payload-driven set writes with NO membership screen: entries (byRoot / spent) and revocations /
// un-revocations (revoked).
//
// THE HYBRID (replaces the whole-pre-state transfer). The box:
// 1. DERIVES the E/R write-set from the block payload itself — it runs the write-set generator
// (applyEntriesRevocationsWriteSet), NOT the prover. For E/R the changed KEYS are a pure
// function of b.Entries / b.Revocations / b.Unrevocations, so the derived set is complete by
// construction: there is no un-named leaf the prover can hide.
// 2. WITNESSES each changed leaf with a pre-state proof against prevStateRoot (O(|write-set| ·
// log N, NOT the whole pre-state.
// 3. FOLDS only the changed paths to COMPUTE the post-state root (statehash.FoldChangedPaths —
// The R-fold primitive, pinned byte-exact against statehash.Root over the structural
// cross-product, fold_test.go.
// 4. Requires the computed root == b.StateRoot. Deriving the write-set closes completeness
// (nothing else changed); the fold catches any extra / omitted / mis-valued change (an
// un-named change diverges the honest root from the forged committed root).
//
// THE SCOPE GATE, RE-ANCHORED ON dueBucket (or O(payload) is false). The superseded whole-state
// form scanned the WHOLE bondRegHeight map to detect a firing TTL expiry — O(whole-state), which
// would force a whole-state witness even under the fold. This box re-anchors that decision on the
// dueBucket[h] accelerator: a TTL expiry fires at height h IFF dueBucket[uint64BE(h)] is OCCUPIED
// (chain.go, readset_v5.go). The box tests it with ONE non-membership witness of
// dueBucket[uint64BE(b.Height)] against prevStateRoot — O(1), no whole-map scan.
//
// It is ADDITIVE: it calls no full-node accept path, mutates nothing, and changes NO
// consensus/validity rule. A full node still recomputes the root by cloneForDryRun + apply +
// StateRootForVersion (era3validity.go, chain.go untouched). This is a SEPARATE root-only path a
// semi-stateless box calls INSTEAD of cloning the whole state and replaying apply.
//
// It does NOT flip the box to Accept — the box STILL never-Accepts (research
// the scope rule: do not flip Accept for E/R until R-fold is fully pinned AND owner- settled; this
// increment keeps never-Accept). It changes NO apply rule.

var (
	// ErrRecomputeStateRootScopeStall marks a stall where the block carries a transition class this
	// recompute does not reproduce. The box never-Accepts an out-of-scope block; it stalls loud, so
	// an unreproduced class can never become a silent wrong-Accept.
	ErrRecomputeStateRootScopeStall = errors.New("chain: floor-box O(payload) state-root recompute — block carries a committed-state transition this recompute does not reproduce; the box stalls, never Accepts")

	// ErrRecomputeStateRootTTLWitness marks a stall where the dueBucket[h] scope-gate witness is
	// not a verified NON-MEMBERSHIP proof against prevStateRoot: the box cannot prove NO TTL expiry
	// fires at b.Height, so it cannot rule the block E/R-only. It stalls (never guesses absence).
	ErrRecomputeStateRootTTLWitness = errors.New("chain: floor-box O(payload) state-root recompute — dueBucket TTL scope-gate witness did not prove non-membership against prevStateRoot; cannot rule the block E/R-only, stalling")

	// ErrRecomputeStateRootRevLogSize marks a stall on the class-R COUNTER leaf (tagRevLogSize,
	// freeze-manifest item 1): the committed pre-state log size is not an 8-byte uint64, so the box
	// cannot derive the post value m+k. It stalls rather than defaulting m — a defaulted m is the
	// wrong-accept this leaf exists to close (translog.VerifyConsistency degenerates at m = 0 and
	// m = 1). A MISSING witness for the key lands on ErrRecomputeStateRootFold's no-witness arm,
	// which is the same never-Accept verdict by the shared route.
	ErrRecomputeStateRootRevLogSize = errors.New("chain: floor-box O(payload) state-root recompute — the committed revocation-log size (tagRevLogSize) pre-state value is not an 8-byte uint64; the box cannot derive the post-apply size and stalls rather than defaulting m")

	// ErrRecomputeStateRootFold marks a stall from the R-fold primitive: a changed-leaf proof failed
	// to verify against prevStateRoot, or the library replay of a payload write failed. The box
	// stalls rather than recompute over an unverified change.
	ErrRecomputeStateRootFold = errors.New("chain: floor-box O(payload) state-root recompute — the changed-path fold could not compute a post-state root (a changed-leaf proof failed to verify, or a payload write replay failed)")

	// ErrRecomputeStateRootMismatch marks the terminal stall: the fold's recomputed post-state root
	// does not equal the block's committed StateRoot. This is validateEra3Roots'
	// ErrEra3StateRootMismatch reproduced root-only — a forged committed leaf, an omitted / injected
	// payload write, or a tampered committed StateRoot all land here.
	ErrRecomputeStateRootMismatch = errors.New("chain: floor-box O(payload) state-root recompute — recomputed post-state root does not equal the block's committed StateRoot")

	// ErrRecomputeStateRootMaturity marks a stall in the class-M everMature latch reconstruction: the
	// class-M maturity witness is missing (so the box cannot rule out an everMature crossing), or the
	// maturity recompute (recomputeMatureNow) could not verify the SeenSet witness against the committed
	// root. The box will not fold — or omit — the tagEverMature write on an unverified maturity verdict;
	// it stalls (never-Accept preserved).
	ErrRecomputeStateRootMaturity = errors.New("chain: floor-box state-root recompute — the class-M everMature latch could not be reconstructed (no maturity witness, or the maturity recompute could not verify the SeenSet against the committed root)")

	// ErrRecomputeStateRootDigest marks a stall in the class-S changed-whole-set-digest reconstruction
	// a touched digest (slashedRoot / bondedRoot / qualifiedRoot) with no supplied pre-set
	// witness, or a pre-set id-list that does not reconstruct the committed pre-digest. The box will
	// not fold an unwitnessed / uncompleteness-anchored digest change; it stalls.
	ErrRecomputeStateRootDigest = errors.New("chain: floor-box state-root recompute — a class-S touched whole-set digest (slashed/bonded/qualified root) is missing its pre-set witness or its pre-set id-list does not reconstruct the committed pre-digest")

	// ErrRecomputeBoxWiring marks a stall at the BOX ENTRY: the injected bond verifier is not
	// wired, so objective / epochsEnabled are false for a WIRING reason rather than a config one.
	//
	// This is the replay shape, recorded and fixed once already: a chain replayed its history BEFORE
	// the verifier was wired, so objective was false during replay, qualification fell to the legacy
	// rep path over an empty ledger, and the everMature latch never tripped. In the box the same
	// mis-wiring silently flips the class-A screen branch and the isBoundary scope gate. It is
	// stall-only either way, but a fold mismatch three classes later is the WRONG place to learn it
	// — the entry asserts it so the failure is LOUD and names the cause.
	ErrRecomputeBoxWiring = errors.New("chain: floor-box state-root recompute — the box is not in OBJECTIVE mode (objective = cfg.MinBond > 0 && verifyBond != nil; either arm being unset is enough), so objective/epochsEnabled would silently take the legacy branch and the box would return a legacy verdict where a full node at the same config returns an objective one; the box stalls at the entry rather than screening under the wrong rule (replay shape; both arms asserted since)")

	// ErrRecomputeCarrierInvalid marks a stall at the BOX ENTRY because the block's LastCommit
	// carrier fails the SHARED O1 validity rule (validateCarrier, carrier.go) — the same function,
	// on the same block bytes, that ValidateProposal and appendStructural run on the full node.
	//
	// WHY THE BOX RUNS IT and §7
	// merge-condition
	// 1). The box reproduced applyCarrier's TRANSITION (class A derives its write-set straight off
	// b.LastCommit[i].AttesterID but not the carrier's VALIDITY rule, which lived only on the
	// node's write paths. So an attacker could mint a v5 block whose carrier names the PUBLIC
	// keys of real qualified validators with zero-byte signatures, compute StateRoot with the
	// real apply (applyCarrier does not verify either — by design, because validateCarrier
	// already did), and publish: every full node REJECTS, and the box AGREED with the
	// attacker's root. Cost to the attacker: no key material, bounded only by the frame. The
	// escalation is the gate — the same forged carrier flips the one-way everMature latch
	// and the box's own recomputeMatureNow, i.e. it forges the MEASURED decentralisation
	// quantity the maturity shed gates on.
	//
	// The fix is the shared call, not a box-side counterpart: one function, three callers.
	// ErrRecomputeFrozenKey marks a boundary whose key freeze adds a member the box holds no key
	// for: neither this block's registration nor the witness supplies a hybrid-width key that hashes
	// to the member's id.
	ErrRecomputeFrozenKey = errors.New("chain: floor-box state-root recompute — the boundary key freeze adds a member with no key that hashes to its id")

	ErrRecomputeCarrierInvalid = errors.New("chain: floor-box state-root recompute — the block's LastCommit carrier fails the shared O1 validity rule (validateCarrier); the box refuses to derive a class-A write-set from a carrier every full node rejects")
)

// StateRootChangedLeafWitness is the pre-state proof for ONE payload-changed leaf, supplied to the
// O(payload) box by an any-of-N provider. It is UNTRUSTED: recomputeStateRootEntriesRevocations
// verifies each proof against prevStateRoot (via the R-fold) before folding it, so a forged /
// omitted / mis-valued proof stalls.
type StateRootChangedLeafWitness struct {
	// Key is the field-tagged leaf key of the changed leaf (statehash.Key(tag, rawKey)). The box
	// DERIVES the expected key set from the payload and matches each witness to a derived key; a
	// witness for a key not in the derived set is ignored (the derived set is authoritative).
	Key []byte
	// OldValue is the CLAIMED committed pre-state value of Key: nil/empty for a key absent pre-apply
	// (an add — a non-membership proof), non-nil (Present) for a present key (a delete or an
	// idempotent overwrite of a set-marker — a membership proof). The fold VERIFIES this claim
	// against prevStateRoot, so a false pre-state claim stalls. The box additionally enforces the
	// claim is CONSISTENT with the derived write: an un-revocation delete MUST claim a present
	// pre-state (you cannot delete what is absent).
	OldValue []byte
	// Proof is the pre-state witness of Key against prevStateRoot: membership when OldValue is
	// non-empty, non-membership when empty.
	Proof statehash.Witness
	// DeleteSiblings are the off-path sibling nodes a delete's replay resolves (empty for a
	// non-delete). Supplied by the provider; verified faithful by the fold's final root equality.
	DeleteSiblings []statehash.FoldSibling
}

// StateRootWitness is the complete O(payload) witness bundle: the per-changed-leaf proofs plus the
// dueBucket TTL scope-gate non-membership proof. It carries NO whole-pre-state (that was the
// superseded O(whole-state) anchor). Its size is O(|payload write-set| · log N) + O(log N), flat in
// the total state size.
type StateRootWitness struct {
	// ChangedLeaves is one witness per payload-derived changed leaf. The box derives the changed-key
	// SET from the payload and requires a matching verified witness for each; a missing witness
	// stalls the fold (an unverified change is never folded).
	ChangedLeaves []StateRootChangedLeafWitness
	// DueBucketProof proves dueBucket[uint64BE(b.Height)] is ABSENT under prevStateRoot — i.e. NO
	// TTL expiry fires at b.Height, so the block can be E/R-only. A membership proof (an occupied
	// bucket) or a missing/failed proof stalls the scope gate. Supplied only when BondTTLBlocks > 0.
	DueBucketProof statehash.Witness
	// DigestPreSets carries, for each touched whole-set digest scalar (slashedRoot / bondedRoot /
	// qualifiedRoot), the claimed pre-state member id-list + the digest leaf inclusion proof against
	// prevStateRoot. Empty for an E/R-only block (no digest scalar changes). The box reconstructs
	// each pre-set MTH and requires it equals the committed pre-digest (completeness anchor), then
	// folds the payload/accelerator-derived post-digest (class S slashes, class B bond regs, class T
	// TTL sweep).
	DigestPreSets []StateRootDigestWitness
	// TTLSweep carries the class-T accelerator delta: the members of dueBucket[b.Height] (the expired
	// set) + the bucket MTH inclusion proof + the bucket-delete off-path siblings. Present only for a
	// firing TTL sweep block. The box reconstructs dueBucketMTH(Members) and requires it equals
	// the committed bucket value (the CRUX completeness anchor).
	TTLSweep *StateRootTTLWitness
	// BondRegScreens carries, per bond-reg Root, the committed pre-state ownership the class-B
	// displacement branch reads (bondRootOwner / bondRootProven). Present only for a bond-reg block
	// The box derives the B delta from these + its own cfg screens.
	BondRegScreens []StateRootBondRegScreen
	// BondRegBuckets carries, per affected TTL due-height, the pre-state bucket member id-list + the
	// bucket leaf proof against prevStateRoot. Present only for a bond-reg block with TTL enabled
	// (the dueBucketMoveOnReg leaf effect). The box reconstructs each affected bucket's MTH.
	BondRegBuckets []StateRootBucketWitness
	// BondedSizes carries, on a network whose genesis caps the bonded set, the committed pre-state
	// size of every non-anchor bonded member, each with its bonded||id proof against
	// prevStateRoot. The cap pass reads them to find the member a newcomer must outbid. Present
	// only for a bond-reg block on a capped network.
	BondedSizes []StateRootBondedSize
	// InitBuckets carries, on a strict-payloads network, the pre-state members of every initDue
	// bucket this block reads or changes, each with its proof against prevStateRoot: always the
	// bucket at b.Height (proven absent when empty), and every reap height a step moves a record
	// from or to.
	InitBuckets []StateRootBucketWitness
	// BeaconWeights carries, on a beacon block that counts a reveal after the hand-off, the
	// governing set's committed weights (epochSet in a mature epoch, else qualified), each with
	// its proof against prevStateRoot; complete per the set's digest root (beacon.go, class BC).
	BeaconWeights []StateRootBondedSize
	// AttScreens carries, per non-proposer attester, the committed pre-state qualification inputs the
	// class-A screen reads (slashed / frozen epochSet membership / bonded). Present only for a block
	// with non-proposer atts. The box computes qualification itself from own-cfg over these,
	// then reconstructs the validatorsSeenRoot digest. See floorbox_recompute_stateroot_atts_v5.go.
	AttScreens []StateRootAttScreen
	// Rotate carries the class-P epoch-boundary witness: the pre-qualified id-set (the freeze source),
	// the per-frozen-member regVersion (the activation tallies), the prior epochSet, and the rotate
	// scalar pre-values (epochStart / matureEpoch / the three lock-in scalars). Present only for an
	// epoch-boundary block. The box applies the same block's S/B/T qualified deltas FIRST, then
	// freezes (rotate-LAST). See floorbox_recompute_stateroot_rotate_v5.go. The everMature latch is NOT
	// homed here — it is class M (Maturity below), the boundary-independent single owner.
	Rotate *StateRootRotateWitness
	// Maturity carries the class-M everMature latch witness AND the committed young→mature HANDOFF
	// pre-state: the everMature + matureEpoch scalar proofs against prevStateRoot, plus the SeenSet
	// maturity witness. REQUIRED on every block. Class M is the SINGLE owner of the tagEverMature
	// write; it fires on ANY block whose maturity latch flips (boundary-independent), and threads the
	// post-latch everMature into class P for its freeze gate. The matureEpoch pre-value is the CLASS-A
	// screen's branch selector, anchored by handoffPreState before any class dispatches — the box never
	// reads its own latch fields. See
	// floorbox_recompute_stateroot_maturitylatch_v5.go.
	Maturity *StateRootMaturityWitness
	// FrozenKeys carries, at an epoch boundary, the key of each member the key freeze adds to the
	// frozen set that this block did not itself register. UNTRUSTED: the box takes a key only if it
	// is hybrid-width and hashes to the member's id, so a wrong key stalls rather than freezes.
	// Over-supply is ignored.
	FrozenKeys []StateRootFrozenKey
}

// StateRootFrozenKey is one member's hybrid public key, supplied for the boundary key freeze.
type StateRootFrozenKey struct {
	ID  ports.NodeID
	Key []byte
}

// recomputeStateRootEntriesRevocations reproduces validateEra3Roots' StateRoot equality check
// TRUSTLESSLY for a v5 block whose committed-state effect is its entries and revocations/
// un-revocations (classes E + R) and/or its on-chain equivocation slashes (class S). It
// returns nil iff the block's committed StateRoot equals the SMT over the post-apply committed leaf
// set a full node would compute — the same verdict validateEra3Roots reaches — and a stall reason
// otherwise. It NEVER returns "valid" for an out-of-scope block: it stalls loud, never-Accepts.
//
// COST is O(payload) for a pure E/R block; a class-S block is O(payload) + O(|keyspace|) per touched
// whole-set digest (slashed/bonded/qualified) ≈ O(registry) per digest — the digest reconstruction
// is a whole-list MTH fold, NOT O(payload) (R-cost-wholeset). See floorbox_recompute_stateroot_slash_v5.go.
//
// prevStateRoot is the previous block's committed StateRoot (the pre-state the changed-leaf proofs
// verify against). committedStateRoot is b.StateRoot. parentProposer is the PARENT's proposer id —
// BOX-OWNED (HeadRef.ProposerID), threaded from the door, never a witness field — the one id the
// class-A carrier fold excludes. The box holds both roots (attester-signed) and the O(payload)
// witness bundle; it holds NO registry and replays NO apply.
//
// Unexported (round 1A, step 9): the box's door is (*Box).Validate, which reaches this through the
// composition's P13a. A direct caller would be a second door with no P1 in front of it.
//
// It reads EpochBlocks / epochsEnabled / BondTTLBlocks from the box's OWN cfg for the scope gate — never from the witness.
// Its result is one conjunct of the composition, whose verdict the door returns ((*Box).Validate).
func (c *Chain) recomputeStateRootEntriesRevocations(
	prevStateRoot ports.Hash,
	committedStateRoot ports.Hash,
	b Block,
	w StateRootWitness,
	parentProposer ports.NodeID,
	chainID ports.Hash,
) (reason error) {
	// (1-3) Assemble the fold ops for every reproduced transition class (the write-set → FoldOp
	// pipeline, including the scope gate). A stall here is a never-Accept.
	ops, err := c.assembleStateRootRecomputeOps(prevStateRoot, committedStateRoot, b, w, parentProposer, chainID)
	if err != nil {
		return err
	}

	// (4) FOLD the changed paths to compute the post-state root. FoldChangedPaths verifies each
	// changed-leaf proof against prevStateRoot before folding it; a forged / omitted / mis-valued
	// proof stalls here.
	postRoot, err := statehash.FoldChangedPaths(prevStateRoot, ops)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRecomputeStateRootFold, err)
	}

	// (5) POST-STATE EQUALITY. Require the recomputed post-root equals the block's committed
	// StateRoot. This IS validateEra3Roots' equality check, reproduced root-only. A forged committed
	// leaf, an omitted/injected payload write, or a tampered b.StateRoot all diverge the recomputed
	// root ⇒ stall. It does NOT Accept — the caller consumes this verdict under the never-Accept
	// scaffold.
	if postRoot != committedStateRoot {
		return fmt.Errorf("%w: recomputed %x != committed %x",
			ErrRecomputeStateRootMismatch, postRoot, committedStateRoot)
	}
	return nil
}

// assembleStateRootRecomputeOps runs the scope gate, derives the per-class write-set, and matches
// each derived write to its pre-state witness — returning the complete FoldOp set the recompute folds
// for block b (or a stall reason). It is the op-assembly half of
// recomputeStateRootEntriesRevocations, split out so the emission-keyed completeness guard
// (floorbox_recompute_leafdiff_v5_test.go) can compare the FOLDED key-set against the ground-truth
// committed-leaf diff a real apply produces — the property that ends the one-at-a-time discovery of
// unreproduced writes. The returned ops carry the folded keys; the caller folds them and checks the
// root.
func (c *Chain) assembleStateRootRecomputeOps(
	prevStateRoot ports.Hash,
	committedStateRoot ports.Hash,
	b Block,
	w StateRootWitness,
	parentProposer ports.NodeID,
	chainID ports.Hash,
) ([]statehash.FoldOp, error) {
	// (0) WIRING ASSERTION — LOUD, at the box entry (widened to BOTH arms). objective and
	// epochsEnabled are read as branch predicates by the class-A screen and the isBoundary
	// scope gate; both depend on the INJECTED verifyBond, not on committed state or
	// genesis cfg. An unwired box takes the legacy branch everywhere and fails later as an
	// opaque fold mismatch. Assert once, here, so the replay shape fails at the entry
	// naming its cause.
	//
	// IT ASSERTS objective, NOT verifyBond != nil. objective = MinBond > 0 && verifyBond !=
	// nil, so the narrower check covered ONE arm: a box with a WIRED verifier and cfg.MinBond
	// == 0 passed the entry, and the maturity recompute then reproduced the OBJECTIVE branch
	// unconditionally (floorbox_recompute_maturity_v5.go documents that assumption in its
	// header) while a full node at the SAME config took matureNow's LEGACY branch — counting
	// non-anchor validatorsSeen against MatureValidators instead of MatureCoefficient. One
	// config, two verdicts, silently: exactly what this assertion exists to prevent. Driven
	// by.
	if !c.objective() {
		return nil, ErrRecomputeBoxWiring
	}

	// (0a) THE SHARED CARRIER VALIDITY RULE — the same validateCarrier the full node runs on both
	// disk-write paths (chain.go ValidateProposal / appendStructural), called here BEFORE any class
	// dispatches, so no carrier id can enter the class-A write-set from a block the node refuses.
	//
	// ORDER RELATIVE TO THE PARENT BINDING (floor-box structure round 1A, step 6). This call no
	// longer precedes P1–P4: the box door ((*Box).Validate) reaches this recompute only through the
	// composition's P13a, after P1 has bound (b.Prev, b.Height) to the box's OWN head and P12 has
	// already run validateCarrier once. This second call is kept because the recompute is also
	// driven directly (the cold-box tier, the leaf-diff guard) and the 2026-09-03decision's
	// merge-condition 1 binds it to the recompute; its cost is a second O(|LastCommit|) verify pass
	// on the door path, bounded by the door's byte budget. ONE FUNCTION, THREE CALLERS: "the box
	// must reproduce it — by CALLING validateCarrier, not by writing a counterpart"; §7
	// merge-condition 1. It is the first instance of that structure, not an exception to it.
	//
	// UNCONDITIONAL, like the handoff anchor below: validateCarrier returns nil for an empty carrier
	// and for every prior era, so running it on every block costs nothing on the honest path and
	// leaves no branch that can suppress the check. It is pure block-local — header + signatures, no
	// committed state, no witness, no clone — and it takes NO *Chain receiver, so it cannot read live
	// box state (the compiler enforces that here; the AST allowlist pin is not widened).
	//
	// COST, and the coupling that comes with it: |b.LastCommit| x a hybrid verify (Ed25519 at 52.6 us/op
	// measured at ~68 s single-core at the ~1.3M-entry frame ceiling). Calling it from the
	// box promotes that cost from a stamp-raise item to a FLIP precondition — the box's
	// per-block verification cost is now frame-bounded, not witness-bounded. Both candidate bounds
	// are validity rules, not format, so both survive the era-4 freeze. Recorded in
	//
	// The verdict is a STALL (never-Accept is unchanged): the box refuses the block, it does not
	// judge it. box.Accept => node.Accept, never the biconditional.
	if err := validateCarrier(&b, chainID, carrierCap(c.cfg)); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRecomputeCarrierInvalid, err)
	}

	// (0b) HANDOFF PRE-STATE — the DIRECTION-A anchor of the committed everMature / matureEpoch
	// pair against prevStateRoot, run UNCONDITIONALLY before ANY class dispatches. Hoisted ahead of
	// class A because the class-A screen's BRANCH SELECTOR is the pre-state matureEpoch and its
	// anchor-eligibility input is the pre-state handoff; class M below consumes the
	// already-anchored pre-everMature (one Resolve per scalar, not two). Unconditional means a
	// block with no atts and no boundary still anchors, so no branch can suppress the anchor.
	pre, preErr := c.handoffPreState(prevStateRoot, w)
	if preErr != nil {
		return nil, preErr
	}

	// (1) SCOPE GATE. Stall (never-Accept) on any transition class this recompute does not
	// reproduce. The
	// payload-visible classes (BondReg / Slash / non-proposer Att) and the epoch boundary are
	// checked from the block + own cfg; the TTL-expiry class is checked from the O(1) dueBucket
	// non-membership witness (NOT a whole-state scan).
	if reason := c.stateRootScopeGate(prevStateRoot, b, w); reason != nil {
		return nil, reason
	}

	// (2) DERIVE the write-set from the block payload. The box runs the generator, not the prover —
	// so the changed-key set is complete by construction (no un-named leaf escapes). E/R gives the
	// byRoot/spent/revoked leaves; the id-keyed classes give the slashed/bonded/qualified per-member
	// leaves, the due-bucket leaves, and the changed whole-set digest scalars, each reconstructed
	// via the changed-digest primitive over the anchored pre-state — so the per-member delta and
	// the digest delta agree on the pre-state, and neither trusts a witness scalar.
	writeSet := applyEntriesRevocationsWriteSet(b)
	var digestOps []statehash.FoldOp
	isBoundary := c.epochsEnabled() && c.cfg.EpochBlocks > 0 && b.Height%c.cfg.EpochBlocks == 0

	// Classes B, T and S (bond registrations, TTL expiry, slashes) are COMPOSED, not appended.
	// All three write the bonded and qualified keyspaces and the TTL due-buckets, so each one's
	// post-state is a function of the others' deltas: they run once, in apply's order, over one
	// running state, and every digest, per-member leaf and bucket leaf is emitted from the state
	// the last class leaves behind. See floorbox_recompute_stateroot_compose_v5.go for why
	// deriving each class's post-set from the pre-state alone computes a state no block commits.
	//
	// The composition also owns the POST-apply qualified id-SET a boundary (class P) freezes
	// (rotate-LAST) — one reconstruction, not a second one beside the digest ops.
	idSets, idErr := c.composeIDSetTransition(prevStateRoot, b, w, isBoundary)
	if idErr != nil {
		return nil, idErr
	}
	digestOps = append(digestOps, idSets.digestOps()...)
	bucketOps, bucketErr := idSets.bucketOps(w)
	if bucketErr != nil {
		return nil, bucketErr
	}
	digestOps = append(digestOps, bucketOps...)
	writeSet = append(writeSet, idSets.netWrites()...)
	// Class A (the LastCommit carrier → validatorsSeen): screen each carried signer from
	// own-cfg over the per-attester witnesses, derive the validatorsSeen ADDs, reconstruct
	// validatorsSeenRoot. The source is the HASH-COVERED carrier (the carrier re-point), not b.Atts.
	if hasCarrierSigners(b) {
		aOps, aWrites, aErr := c.attOps(prevStateRoot, b, w, pre, parentProposer)
		if aErr != nil {
			return nil, aErr
		}
		digestOps = append(digestOps, aOps...)
		writeSet = append(writeSet, aWrites...)
	}
	// Class M (everMature maturity latch): the BOUNDARY-INDEPENDENT single owner of the
	// tagEverMature write. apply latches everMature false→true on ANY block where !everMature &&
	// Mature (chain.go-3305), BEFORE the boundary gate — so M dispatches every block, not
	// only at a boundary. It reuses recomputeMatureNow over committedStateRoot, emits the
	// tagEverMature op on the crossing, and reports the POST-latch everMature the block commits.
	// The post value is threaded into class P (below) so P can gate its freeze on it WITHOUT
	// re-emitting (single owner — no double-emit at a boundary-coincident crossing). See
	// floorbox_recompute_stateroot_maturitylatch_v5.go.
	//
	// The latch, and the hand-off freeze below, also need a strict majority of the genesis anchors
	// in the post-apply qualified set (anchorMajorityOf, the node's rule). The qualified set is
	// anchored here when no class read it, so the check reads the committed set, never a witness.
	anchorsOK := true
	if len(c.cfg.Anchors) > 0 && (!pre.everMature || (isBoundary && !pre.matureEpoch)) {
		if err := idSets.anchor(tagQualifiedRoot); err != nil {
			return nil, err
		}
		anchorsOK = anchorMajorityOf(c.cfg.Anchors, idSets.Qualified())
	}
	mOps, postEverMature, mErr := c.maturityLatchOps(committedStateRoot, w, pre, b.Height, anchorsOK)
	if mErr != nil {
		return nil, mErr
	}
	digestOps = append(digestOps, mOps...)

	// Class P (epoch rotation): rotate runs LAST. Reconstruct the POST-apply qualified
	// set in apply order (B → T → S), freeze it into epochSet, reconstruct epochSetRoot +
	// per-member epochSet leaves, run the three activation tallies over per-member regVersion
	// witnesses (own-cfg thresholds + activation guards), and reconstruct the rotate scalars.
	// The post-latch everMature (from class M) gates the freeze; P does NOT emit the
	// tagEverMature leaf.
	if isBoundary {
		pOps, pErr := c.rotateOps(prevStateRoot, b, w,
			idSets.Qualified(), idSets.qualWrites, idSets.regVerWrites, postEverMature, pre.matureEpoch || anchorsOK)
		if pErr != nil {
			return nil, pErr
		}
		digestOps = append(digestOps, pOps...)
	}

	// (3) MATCH each derived write to its supplied pre-state witness and build the fold ops. A
	// derived write with no matching witness stalls the fold (an unverified change is never folded).
	witByKey := make(map[string]*StateRootChangedLeafWitness, len(w.ChangedLeaves))
	for i := range w.ChangedLeaves {
		witByKey[string(w.ChangedLeaves[i].Key)] = &w.ChangedLeaves[i]
	}
	// Class I (issuer-key registrations): its writes depend on the witnessed bucket and index
	// values, which it verifies against prevStateRoot itself before deriving them.
	iWrites, iErr := c.issuerKeyWrites(prevStateRoot, b, witByKey)
	if iErr != nil {
		return nil, iErr
	}
	writeSet = append(writeSet, iWrites...)
	// Class PK (publish-key registrations, and the keys an eviction or expiry drops).
	pkWrites, pkErr := c.publishKeyWrites(prevStateRoot, b, witByKey, idSets.evicted, idSets.expired)
	if pkErr != nil {
		return nil, pkErr
	}
	writeSet = append(writeSet, pkWrites...)
	// Class BI (stacked-plot initialization): one bondInit write per identity with a step, each
	// derived from its witnessed pre-state record (floorbox_recompute_stateroot_bondinit_v5.go).
	biWrites, biTrans, biErr := c.bondInitTransitions(prevStateRoot, b, witByKey)
	if biErr != nil {
		return nil, biErr
	}
	writeSet = append(writeSet, biWrites...)
	// Class BC (the init-challenge beacon), after BI as apply orders it: the beacon, the proposer's
	// onion and any draw closed or pruned (floorbox_recompute_stateroot_beacon_v5.go).
	bcWrites, bcErr := c.beaconWrites(prevStateRoot, b, w, witByKey, pre)
	if bcErr != nil {
		return nil, bcErr
	}
	writeSet = append(writeSet, bcWrites...)
	// Strict networks: the reap index's moves and this height's reap (floorbox_recompute_stateroot_initdue_v5.go).
	if c.cfg.StrictPayloads {
		idWrites, idErr := c.initDueWrites(prevStateRoot, b, w, witByKey, biTrans)
		if idErr != nil {
			return nil, idErr
		}
		writeSet = append(writeSet, idWrites...)
	}
	// The advisory leaf: the block's advisory and its height, derived from the payload alone.
	writeSet = append(writeSet, versionFloorWrites(b)...)
	ops := make([]statehash.FoldOp, 0, len(writeSet)+len(digestOps))
	ops = append(ops, digestOps...)
	for _, wr := range writeSet {
		wit, ok := witByKey[string(wr.key)]
		if !ok || wit.Proof.IsNil() {
			return nil, fmt.Errorf("%w: no witness for derived changed key %x", ErrRecomputeStateRootFold, wr.key)
		}
		// Consistency of the CLAIMED pre-state with the derived write: a delete (un-revocation) must
		// claim a PRESENT pre-state — you cannot delete an absent leaf. A false claim here would let a
		// witness turn a delete into a no-op; the check forecloses it (and the fold verifies the claim
		// against prevStateRoot regardless).
		if wr.newValue == nil && len(wit.OldValue) == 0 {
			return nil, fmt.Errorf("%w: un-revocation delete of key %x claims an absent pre-state", ErrRecomputeStateRootFold, wr.key)
		}
		newValue := wr.newValue
		if wr.countDelta != 0 {
			// A COUNTER leaf (tagRevLogSize): the post value is the pre-state count plus the
			// payload-derived delta. The pre-state count is read from the CLAIMED OldValue, which
			// the fold verifies against prevStateRoot before folding — so a witness that lies about
			// m produces a failed proof (a stall), never a shifted count. C-a always-emit is what
			// makes the read total: every v5 root commits this leaf, so a missing one is a witness
			// gap, never an empty log.
			m, ok := decodeUint64Leaf(wit.OldValue)
			if !ok {
				return nil, fmt.Errorf("%w: counter leaf %x has a %d-byte pre-state value, want an 8-byte uint64",
					ErrRecomputeStateRootRevLogSize, wr.key, len(wit.OldValue))
			}
			newValue = statehash.EncodeUint64(m + wr.countDelta)
		}
		ops = append(ops, statehash.FoldOp{
			Key:            wr.key,
			OldValue:       wit.OldValue, // the claimed pre-state; the fold verifies it against prevStateRoot
			NewValue:       newValue,
			Proof:          wit.Proof,
			DeleteSiblings: wit.DeleteSiblings,
		})
	}
	return ops, nil
}

// stateRootScopeGate stalls (returns ErrRecomputeStateRootScopeStall /.TTLWitness) if block b
// carries any committed-state transition this recompute does not reproduce. It reads its OWN cfg
// for the epoch/TTL parameters and, for the TTL-expiry class, the O(1) dueBucket
// non-membership witness — NEVER a whole-state scan (the O(payload) re-anchor). Every clause maps
// to a class the box does not reproduce; removing a clause is the visible signal that its class's
// recompute has landed.
func (c *Chain) stateRootScopeGate(prevStateRoot ports.Hash, b Block, w StateRootWitness) error {
	// Classes B (bond regs), S (slashes) and T (TTL expiry) are IN scope — composed by
	// composeIDSetTransition. Class A (attestations → validatorsSeen) and Class P (epoch rotation)
	// are IN scope too — handled by attOps / rotateOps. None is stalled here.
	//
	// A legacy-mode block (a v5 block never is, by construction) cannot reproduce the rep(id)
	// screen from committed state — attOps asserts objective and stalls otherwise. the recovery
	// boundary re-bases from liveQualifiedSet, which the box cannot reconstruct from the
	// qualified digest — rotateOps stalls at that one boundary. Both are stalls in the class
	// dispatch, not here (they need the witness/block, not just the scope predicate).
	//
	// Class I (issuer-key registrations) is IN scope: issuerKeyWrites derives its bucket and
	// index writes over witnessed, root-verified pre-state (floorbox_recompute_stateroot_issuerkey_v5.go).
	// The payload predicate "len(b.IssuerKeys) == 0 ⇒ no issuerKeyCommit write" stays a property
	// of apply: the prune runs only inside the registration-carrying branch (issuerkey.go).

	// Class T (TTL sweep): an expiry fires at b.Height iff dueBucket[uint64BE(h)] is occupied
	// (chain.go). The box distinguishes the two cases from the dueBucket witness against
	// prevStateRoot:
	// - PROVEN ABSENT ⇒ no expiry fires ⇒ the block is E/R(+B/S)-only; w.TTLSweep must be nil.
	// - PROVEN PRESENT ⇒ a sweep fires ⇒ class T is in scope; w.TTLSweep must carry the expired set.
	// A missing/failed proof, or a witness/scope disagreement (present but no TTLSweep, or absent but
	// a TTLSweep supplied), stalls. dueBucket keys are v5-only, so this clause is inert when
	// BondTTLBlocks == 0.
	if c.cfg.BondTTLBlocks > 0 {
		var hk [8]byte
		binary.BigEndian.PutUint64(hk[:], b.Height)
		key := statehash.Key(tagDueBucket, hk[:])
		absent := statehash.Resolve(prevStateRoot, key, nil, w.DueBucketProof)
		if absent.IsProvenAbsent() {
			// No sweep fires. A TTLSweep witness for a non-firing height is a scope error.
			if w.TTLSweep != nil {
				return fmt.Errorf("%w: dueBucket[%d] proven absent but a TTL sweep witness was supplied",
					ErrRecomputeStateRootTTLWitness, b.Height)
			}
		} else {
			// Not proven absent ⇒ a sweep may fire ⇒ class T is in scope. Require the expired-set
			// witness keyed at b.Height, and PROVE the bucket PRESENT with the value the witness's
			// member list reconstructs (dueBucketMTH(Members)). A forged/short member list yields a
			// value that does not verify against prevStateRoot ⇒ NoWitness ⇒ stall — so the scope gate
			// also enforces the CRUX completeness anchor, not just the recompute.
			if w.TTLSweep == nil || w.TTLSweep.Height != b.Height || len(w.TTLSweep.Members) == 0 {
				return fmt.Errorf("%w: dueBucket[%d] not proven absent but no matching TTL sweep witness",
					ErrRecomputeStateRootTTLWitness, b.Height)
			}
			bucketMTH := dueBucketMTHFromSlice(w.TTLSweep.Members)
			if !statehash.Resolve(prevStateRoot, key, bucketMTH, w.DueBucketProof).IsProvenPresent() {
				return fmt.Errorf("%w: dueBucket[%d] present-proof did not verify the reconstructed expired-set MTH",
					ErrRecomputeStateRootTTLWitness, b.Height)
			}
		}
	}
	return nil
}

// stateRootWrite is one payload-derived committed-leaf change: the leaf key and its post-state
// value (nil = delete). The pre-state value is NOT derived here — it comes from the matched
// witness's claim, which the fold verifies against prevStateRoot.
type stateRootWrite struct {
	key      []byte
	newValue []byte
	// countDelta, when non-zero, marks a COUNTER leaf whose post value is not a pure function of
	// the payload: the new value is the pre-state uint64 PLUS this delta. Only tagRevLogSize uses
	// it — the committed revocation-log size moves m -> m+k, and m lives in the pre-state. newValue
	// is ignored for such a write; the op builder derives it from the MATCHED witness's OldValue,
	// which the fold verifies against prevStateRoot, so a lying witness stalls rather than shifts
	// the count. The KEY is still a pure function of the payload (present iff k > 0), so the
	// completeness bound the derived write-set rests on is unchanged.
	countDelta uint64
}

// applyEntriesRevocationsWriteSet derives the class-E and class-R committed-leaf write-set for a
// block, applying exactly the writes of apply (chain.go):
// - each entry adds a byRoot leaf (value Present); an entry carrying a token adds a spent leaf.
// - each revocation adds a revoked leaf (value Present); each un-revocation deletes one.
//
// The KEY set is a pure function of the payload (the completeness bound). The oldValue is left nil
// here — the box does not know the pre-state a priori; the supplied per-key proof (membership vs
// non-membership) carries the pre-state claim, and the fold verifies it against prevStateRoot. For
// an ADD (byRoot/spent/revoked not present) the proof is non-membership (oldValue nil); for a
// re-set of an already-present set-marker (an idempotent overwrite) or an un-revocation delete of a
// present leaf, the proof is membership (oldValue Present). The box reads the oldValue from the
// witness claim, so it derives newValue and key here and takes oldValue from the matched witness.
//
// It reproduces the leaf EFFECT of apply's two classes, not apply itself: the byRoot/spent/
// revoked leaves are the committed image of those maps (statehash.go), so folding these writes is
// byte-identical to apply+stateRootLeavesV5 for these classes.
//
// THE revLog APPEND IS IN SCOPE FOR ITS SIZE (freeze-manifest item 1). The log's ROOT is a separate
// committed root and stays out of the state root, but tagRevLogSize commits the log's SIZE as a v5
// state leaf, and apply appends exactly one log entry per revocation and per un-revocation
// (chain.go apply, both loops unconditional — the LOG does not dedup the way the STATE write-set
// does). So a block with k = len(Revocations)+len(Unrevocations) > 0 moves that scalar by exactly
// k. It is emitted as a countDelta write because its post value depends on the pre-state m.
func applyEntriesRevocationsWriteSet(b Block) []stateRootWrite {
	// Dedup by key: a block may repeat a root/serial; the committed leaf is set-valued, so the
	// last write wins and the leaf is present-once. A revocation followed by an un-revocation of
	// the same root in ONE block nets to the un-revocation (delete) — apply processes revocations
	// then un-revocations in order (chain.go), so the un-revocation's delete is the
	// final state.
	type wr struct {
		newValue []byte // nil = delete
		isDelete bool
	}
	byKey := map[string]wr{}
	order := []string{}
	remember := func(key []byte, newValue []byte, isDelete bool) {
		k := string(key)
		if _, seen := byKey[k]; !seen {
			order = append(order, k)
		}
		byKey[k] = wr{newValue: newValue, isDelete: isDelete}
	}
	for _, e := range b.Entries {
		remember(statehash.Key(tagByRoot, e.Root[:]), statehash.Present, false)
		if e.Token != nil {
			remember(statehash.Key(tagSpent, []byte(e.Token.Serial)), statehash.Present, false)
		}
	}
	for _, t := range takedownOps(&b) {
		if t.Op == RevOp {
			remember(statehash.Key(tagRevoked, t.Key[:]), statehash.Present, false)
		} else {
			remember(statehash.Key(tagRevoked, t.Key[:]), nil, true)
		}
		if t.Auth != nil {
			remember(statehash.Key(tagSpent, t.spentKey()), statehash.Present, false)
		}
		if t.Auth != nil && t.Auth.Token != nil {
			remember(statehash.Key(tagSpent, []byte(t.Auth.Token.Serial)), statehash.Present, false)
		}
	}
	out := make([]stateRootWrite, 0, len(order)+1)
	for _, k := range order {
		v := byKey[k]
		nv := v.newValue
		if v.isDelete {
			nv = nil
		}
		out = append(out, stateRootWrite{key: []byte(k), newValue: nv})
	}
	// Class R, the committed log SIZE. k counts DUPLICATES — apply's two revLog.Append loops are
	// unconditional, so a repeated root or a revoke/un-revoke pair of the same root in one block
	// still appends one log entry each, even though the STATE write-set above nets them to one
	// leaf. Deriving k from the payload rather than from len(out) is what keeps the two counts
	// apart.
	if k := len(b.Revocations) + len(b.Unrevocations); k > 0 {
		// newValue is a PLACEHOLDER, not the committed value: the op builder replaces it with
		// EncodeUint64(m+k) from the matched witness's verified pre-state. It is deliberately
		// non-nil, because nil newValue is this write-set's vocabulary for a DELETE and every
		// witness builder branches on it. If the countDelta derivation is ever dropped, the fold
		// commits size 0, the post-root diverges and the box stalls on the root mismatch — the
		// placeholder cannot become a silent wrong-accept.
		out = append(out, stateRootWrite{
			key:        statehash.Key(tagRevLogSize, nil),
			newValue:   statehash.EncodeUint64(0),
			countDelta: uint64(k),
		})
	}
	return out
}
