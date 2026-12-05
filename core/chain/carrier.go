package chain

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/ports"
)

// era-4 (v5) LastCommit ATTESTATION CARRIER.
//
// THE DEFECT THIS CLOSES (converged verdict §2.3, RED-captured as gate G1). apply wrote
// validatorsSeen from b.Atts (the attestation loop below's sub-v5 twin, chain.go), but Hash
// EXCLUDES Atts and the era-3/era-4 root predicate re-runs the real apply over the ATTACHED
// certificate (era3validity.go validateEra3Roots → postApplyRoots). A proposer populates its
// committed roots BEFORE it gathers precommits (core/node/chainrole.go proposeBlock), so a
// certificate that would seat a NEW attester makes the recomputed root differ from the root the
// proposer signed, and EVERY replica rejects that block. Two consequences, both HIGH:
//
//	(a) THE MEASUREMENT FREEZES. Only blocks that seat NOBODY commit, so validatorsSeen is
//	 constant from the first root-checked block onward. C2Metric ranges only validatorsSeen,
//	 so MatureCoefficient — the quantity the maturity shed gates on — is permanently CEILINGED
//	 by the set that attested before activation. No operator who joins after activation is
//	 ever counted, and a de-maturation window can be closed only by re-bonding identities that
//	 had already attested (never by new arrivals). Corner 3's "shed on MEASURED
//	 decentralization" clause is broken.
//	(b) THE CHAIN STALLS INTERMITTENTLY. Every round whose first-to-quorum prefix carries a
//	 qualified never-seen attester kills that height for that round ("commit rejected by own
//	 replica", chainrole.go finishPC). Connected, all-honest, unbounded in expectation. It
//	 clears only by the certificate DROPPING the new attester — i.e. it clears into (a).
//
// THE FIX — a HASH-COVERED carrier. Block h+1 republishes block h's precommits in LastCommit,
// which IS folded into Hash. The proposer of h+1 holds those bytes before it signs, so the root
// it signs is the root the block commits. The seat lands ONE BLOCK LATE — monotone, benign, and
// disclosed in O1. CometBFT's LastCommit is the settled analogue; silt deliberately omits the
// quorum re-check, because the carrier is a SEATING WITNESS, not a commit proof (that keeps I1 /
// the one-function-two-callers quorum stack untouched — the carrier counts NOTHING).
//
// ERA GATING. The carrier transition fires ONLY for v5 (BlockVersionWitnessable). The frozen
// era-3 (v4) and era-2 (v2) transition rule — the b.Atts seating loop in apply — is left
// BYTE-FOR-BYTE and now runs only for sub-v5 blocks. The era-3 format freeze is not touched:
// statehash.go's leaf tags and encodings are unchanged. The carrier changes WHEN and FROM
// WHAT the transition writes validatorsSeen, not the leaf.
//
// FORK-CHOICE: the carrier is a VALIDITY input only. Fork-choice is height → head-hash (the
// weight term is retired) and reads no certificate, LastCommit included — see
// `heavier` and its AST purity pin.

var (
	// ErrCarrierNotWitnessable is a block BELOW the current open era (v5) carrying the
	// LastCommit field. O1: "a pre-v5 block carrying the field is invalid." Without this rule
	// a v4 block could carry carrier bytes that the frozen era-3 transition ignores but Hash
	// covers — silently version-dependent semantics for the same bytes.
	ErrCarrierNotWitnessable = errors.New("chain: block below era-4 (v5) carries a LastCommit attestation carrier")
	// ErrCarrierAtHeightOne is a height-1 block with a non-empty carrier. O1: "height 1's carrier
	// is empty BY RULE." Height 1's parent is the genesis, which is DECLARED, not agreed — it has
	// no precommits, and a declared genesis certificate must never pre-seat validatorsSeen.
	ErrCarrierAtHeightOne = errors.New("chain: height-1 block carries a non-empty LastCommit (the carrier is empty by rule at height 1)")
	// ErrCarrierBadSignature is a carrier entry that is not a genuine PhasePrecommit
	// signature over b.Prev. Verified at the entry's OWN declared round: O1 binds the rule to
	// (PhasePrecommit, b.Prev) and deliberately NOT to CommitRound, which Hash does not
	// cover.
	ErrCarrierBadSignature = errors.New("chain: LastCommit entry is not a genuine PhasePrecommit signature over the parent block hash")
	// ErrCarrierDuplicateID is two carrier entries for the same attester id. O1: "distinct
	// ids". The seating write is idempotent, so a duplicate cannot change the transition —
	// but it can pad the block. NOTE: distinctness does NOT bound the carrier. Distinct ids
	// are free — every fresh keypair is a distinct id that passes all three clauses of
	// validateCarrier — so there is no size rule here.
	// ErrCarrierTooLarge marks a carrier holding more precommits than the chain's own rules allow a
	// qualified set to contain. It is a COST rule before it is a correctness one: validateCarrier
	// verifies every entry, so without a count checked FIRST the work a block can demand is bounded
	// only by the transport frame — about 1.3M entries, ~68 s of single-core Ed25519 at the measured (more with the hybrid's ML-DSA half)
	// 52.6 us/op, from one block any peer may send. The ceiling below is not a new number; it is the
	// most entries a carrier could ever legitimately hold, which is one per qualified validator.
	ErrCarrierTooLarge = errors.New("chain: LastCommit carries more precommits than the chain's qualified set can contain")

	ErrCarrierDuplicateID = errors.New("chain: LastCommit carries two entries for the same attester id")
	// ErrGenesisLastCommit is a genesis block carrying a LastCommit carrier. Height 0 has no
	// parent to attest, and the carrier is the hash-covered v5 seating input, so a declared
	// genesis carrying one is an authored pre-seating of validatorsSeen. O1 refuses it by rule.
	// The UNSIGNED slot (Atts) is deliberately NOT covered by this error: AppendGenesis
	// FILTERS it instead — only attestations that verify over the genesis hash are seated,
	// the rest are stripped — because refusing an
	// unsigned stub would let a relayer wedge fork-adopt and Reload for free.
	ErrGenesisLastCommit = errors.New("chain: genesis block carries a LastCommit carrier — refused by rule; height 0 has no parent to attest and a declared genesis must not pre-seat validatorsSeen")
)

// validateCarrier is the O1 VALIDITY rule for the LastCommit carrier. It is a pure function of
// the block alone (header + signatures) — no committed state, no clone, no apply — so it runs
// BEFORE the block is applied on every disk-write path, exactly like validateEra3Version.
//
// The rule, verbatim from O1:
//
//	every entry verifies over b.Prev's hash at PhasePrecommit at any single round (CommitRound is
//	uncovered, so the rule must not bind to it); distinct ids; a pre-v5 block carrying the field
//	is invalid; height 1's carrier is empty by rule.
//
// "at any single round" is read PER ENTRY: each entry verifies at its OWN declared Round, and the
// rule constrains neither the round nor agreement between entries. Reason: the alternative (all
// entries at one common round) makes O1's own honest-maximal producer rule ("carry everything you
// hold") produce an INVALID block whenever a proposer holds parent precommits from two rounds.
// The two readings agree on every certificate collectQuorumSigs accepts — that function is fatal
// on a mixed-round set — and differ only on the supra-certificate set an honest-maximal proposer
// may hold. Recorded
//
// It does NOT check quorum, weight, or qualification. The carrier is a SEATING WITNESS: an
// unqualified signer's entry is valid and simply writes nothing (applyCarrier screens it). Adding
// a quorum check here would fork the one-function-two-callers quorum stack.
//
// ONE FUNCTION, FOUR CALLERS — and NO *Chain RECEIVER, deliberately, §6(a), §7 merge-condition 1;
// this is the FIRST INSTANCE of that structure. The callers are the two full-node disk-write paths
// (ValidateProposal, appendStructural), the ONE accept composition (ValidateProposalV5) and the
// trustless floor box's recompute entry (assembleStateRootRecomputeOps). The box applies the SAME
// validity function the node applies, so the box's class-A write-set can never be derived from a
// carrier the node refuses — the wrong-accept, closed at the root rather than by a box-side
// counterpart. Dropping the receiver is what makes that call legal in a fold file: a package-level
// function CANNOT reach c.slashed / c.matureEpoch, so this gate is enforced by the compiler here
// instead of by the AST allowlist pin (which covers fold files only, and whose glob the
// samedecision measured as holed). Do NOT re-add a receiver, and do NOT write a box-side
// counterpart: a second implementation is the defect shape this closes.
//
// chainID is the CALLER'S OWN network identity, not a field of b. It is still not a
// receiver: a ports.Hash cannot reach c.slashed / c.matureEpoch, so the compiler-enforced
// fold-file property.
//
// THE SIGNING HEIGHT IS DERIVED, NOT READ — the ONE site of the nine where it is. The entries
// are the PARENT's precommits and the parent is not in scope, so the height they were signed at
// is b.Height-1. Sound under P1 PARENT BINDING, which runs FIRST on every path that reaches
// here (validate_v5.go's step 1, chain.go's validateStructural), so b.Height-1 == parent.Height
// by rule rather than by convention; the b.Height <= 1 refusal below means it cannot underflow.
// And it is a strict NARROWING: a mis-declared b.Height makes GENUINE entries fail to verify
// and can never make a forged one pass, so the worst case is the fail-safe direction P1 already
// rejects for. This is explicitly NOT the class — silently changed which slot was
// considered signed; here every deviation is a loud refusal. Driven by
// TestTheCarrierSigningHeightIsTheParents.
// maxEntries is the carrier ceiling the CALLER derives from the chain's own committed
// configuration (carrierCap). It is checked BEFORE any signature is verified, because the cost this
// bounds IS the verification: a count checked after the loop bounds nothing. Zero means uncapped,
// which is the honest reading when the chain runs no re-challenge cadence and therefore has no
// bounded qualified set to derive a ceiling from — see carrierCap.
func validateCarrier(b *Block, chainID ports.Hash, maxEntries int) error {
	// The shed (storage) form is never live: a block arriving to be validated carries every
	// signature and no stored digest. This also refuses a stray digest on an empty carrier and on
	// any pre-v5 block, so the field has exactly one meaning.
	if b.LastCommitSigsDigest != nil {
		return ErrCarrierShedForm
	}
	if len(b.LastCommit) == 0 {
		return nil // the empty carrier is always valid — including at height 1 and on every prior era
	}
	// THE COUNT, FIRST. Every check below this line costs a hybrid verify per entry; this one
	// costs a comparison. A carrier can hold at most one precommit per qualified validator (the
	// duplicate-id refusal below enforces the "at most one"), and the qualified set is bounded by
	// the per-block registration cap and the re-challenge cadence together, so a carrier larger
	// than that ceiling was never a carrier any honest proposer could build.
	if maxEntries > 0 && len(b.LastCommit) > maxEntries {
		return fmt.Errorf("%w: %d entries, ceiling %d", ErrCarrierTooLarge, len(b.LastCommit), maxEntries)
	}
	if b.Version < BlockVersionWitnessable {
		return fmt.Errorf("%w: height %d version %d carries %d entries",
			ErrCarrierNotWitnessable, b.Height, b.Version, len(b.LastCommit))
	}
	if b.Height <= 1 {
		return fmt.Errorf("%w: height %d carries %d entries", ErrCarrierAtHeightOne, b.Height, len(b.LastCommit))
	}
	s := attScope{ChainID: chainID, Height: b.Height - 1}
	seen := make(map[ports.NodeID]bool, len(b.LastCommit))
	for i := range b.LastCommit {
		a := b.LastCommit[i]
		if !isCarrierPrecommit(a.Phase) {
			return fmt.Errorf("%w: entry %d has phase %d, want PhasePrecommit (%d) or PhasePrecommitV5 (%d)",
				ErrCarrierBadSignature, i, a.Phase, PhasePrecommit, PhasePrecommitV5)
		}
		// Every caller resolves the carrier against its frozen key set first (resolveBlockAtts),
		// so an entry still named by id here was never checked against one: refused, never
		// verified against an empty key.
		if a.Signer != nil {
			return fmt.Errorf("%w: entry %d names its signer by id and was not resolved", ErrAttForm, i)
		}
		// verifyAtt is the SAME era-aware arithmetic the live commit path uses
		// (collectQuorumSigs, validateStructural) — the fix's shared function, never a
		// second bare-hash copy. It dispatches the preimage form on the ENTRY'S OWN Phase, which
		// is what makes this rule correct at the era-4 boundary: at H_era4 the child is v5 and
		// the parent is v4, so the entries are v2-form while the container is v5. A dispatch
		// keyed on b.Version would reject every one of them and wedge the chain permanently.
		if !verifyAtt(a, s, b.Prev) {
			return fmt.Errorf("%w: entry %d (round %d) does not verify over parent %s at height %d",
				ErrCarrierBadSignature, i, a.Round, b.Prev, b.Height-1)
		}
		id := a.AttesterID()
		if seen[id] {
			return fmt.Errorf("%w: %s", ErrCarrierDuplicateID, id)
		}
		seen[id] = true
	}
	return nil
}

// applyCarrier is the O1 TRANSITION rule: for each carried signer with id != parent.ProposerID
// and attesterQualified(id) evaluated against the CHILD'S PRE-STATE, set validatorsSeen[id].
//
// ORDER (load-bearing, pinned by TestCarrierFoldPrecedesBondRegsInApply): this runs BEFORE this
// block's bond registrations, TTL expiries and slashes. The screen therefore reads the PARENT's
// committed post-state — which is exactly the box's prevStateRoot — so the chain and the trustless
// floor box screen against the SAME state by construction (the S3 divergence the box-entry round
// A screen was already anchored for). Putting it after the bond loop would screen a mid-apply
// state that no committed root names, the sibling of the rotate-LAST hazard.
//
// The child's OWN Atts write NOTHING for a v5 block. That is the whole point: Atts are not
// hash-covered, so they must not be a transition input.
//
// The parent's proposer is excluded, preserving the anti-self-declaration property the seating
// metric exists for (C2Metric's doc: validatorsSeen counts "attested a committed block", so a
// proposer must not seat itself off its own block). Under the carrier the block being attested is
// the PARENT, so the excluded id is the parent's proposer.
func (c *Chain) applyCarrier(b Block, parentProposer ports.NodeID) {
	if b.Version < BlockVersionWitnessable {
		return // prior-era blocks transition under the FROZEN b.Atts rule, byte-for-byte
	}
	for i := range b.LastCommit {
		id := b.LastCommit[i].AttesterID()
		if id == parentProposer {
			continue // the parent's proposer does not seat itself off its own block
		}
		if c.attesterQualified(id) {
			c.validatorsSeen[id] = true
		}
	}
}

// headProposerID returns the ProposerID of this chain's head block — the parent of the block
// about to be applied. Reported absent for an empty chain (before the genesis is applied).
func (c *Chain) headProposerID() (ports.NodeID, bool) {
	if c.blocks.Len() == 0 {
		return ports.NodeID{}, false
	}
	return c.blocks.Last().ProposerID(), true
}

// HeadCarrier returns the LastCommit carrier a proposer building on this chain's head must
// attach: every genuine PhasePrecommit attestation over the head block that this replica holds.
//
// HONEST-MAXIMAL, AND UNENFORCEABLE AS A RULE. O1's producer rule is "carry everything you hold".
// No replica can know what a proposer held, so this can never be a VALIDITY rule — the discretion
// stays with the proposer. It is DOWNWARD-ONLY: signatures are genuine and unforgeable, so a
// proposer can DELAY a seating by omitting a signer, but can never FORGE one. That is the same
// power a proposer already had by trimming its own certificate (refutation K), so the carrier adds
// no new degree of freedom. An honest proposer that under-carries harms only its own fork.
//
// THE SOURCE IS THE HEAD BLOCK'S STORED CERTIFICATE (head.Atts), WHICH IS THE FIRST-TO-QUORUM PREFIX
// — not "everything this replica holds". The gatherer snapshots its precommit set at the moment the
// quorum predicate holds and DISCARDS every reply that lands after (core/node/chainrole.go finishPC
// / the gather callback), so those signatures are not retained anywhere. Consequences, stated rather
// than glossed:
//
// - For a proposer that did NOT itself gather the parent, the parent's stored certificate IS
// everything it holds, so this is honest-maximal.
// - For a node proposing h and h+1 back to back it is NOT: precommits received after the prefix
// closed cannot be carried, so an HONEST proposer can also delay a seating — previously stated
// as a property of a malicious proposer only.
// - A persistently slow attester is seated once it makes a first-to-quorum prefix at SOME height.
// That is a latency condition, not the permanent seating freeze this fix closed.
//
// Making this literally maximal is NOT a producer-side one-liner: it would need a new post-commit
// attestation store, with its own lifecycle and memory bound, inside the round machinery.
//
// Entries are filtered (genuine precommit over the head hash) and deduped so the result satisfies
// validateCarrier by construction; a replica that somehow stored a malformed certificate cannot
// mint an invalid block off it.
//
// Returns nil at height 0 — height 1's carrier is empty BY RULE (the genesis is declared, not
// agreed), so a proposer at height 1 attaches nothing.
func (c *Chain) HeadCarrier() []Attestation {
	head, ok := c.headBlock()
	if !ok || head.Height == 0 {
		return nil
	}
	h := head.Hash()
	// The scope is the HEAD's own — its height, this chain's id. The entries are verified
	// exactly as validateCarrier will verify them in the child (isCarrierPrecommit + verifyAtt
	// keyed on the entry's own Phase, at the head's height), so the filter and the validity rule
	// cannot disagree. They MUST NOT: if they did, an honest proposer would mint a carrier its
	// own replica refuses, and at the era-4 boundary — where the head is v4 and the child is v5
	// — that is a permanent liveness wedge.
	s := attScope{ChainID: c.ChainID(), Height: head.Height}
	seen := make(map[ports.NodeID]bool, len(head.Atts))
	out := make([]Attestation, 0, len(head.Atts))
	for i := range head.Atts {
		a := head.Atts[i]
		// The head's certificate names its frozen signers by id, against the set the HEAD was
		// validated under. Read them back inline from any key this node holds (KnownKey covers
		// the generation a boundary head just retired), then verify as always.
		if a.Signer != nil && len(a.PubKey) == 0 {
			k, ok := c.KnownKey(*a.Signer)
			if !ok || !keyHashesTo(k, *a.Signer) {
				continue
			}
			a.PubKey, a.Signer = k, nil
		}
		if !isCarrierPrecommit(a.Phase) || !verifyAtt(a, s, h) {
			continue
		}
		id := a.AttesterID()
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil
	}
	// The carrier is judged against THIS head's frozen set (the carrying block's parent state):
	// a signer still frozen is named by id, a signer this head's boundary dropped rides inline.
	return canonicalAtts(out, c.epochKey, c.KnownKey)
}

// headBlock returns this chain's head block by value.
func (c *Chain) headBlock() (Block, bool) {
	if c.blocks.Len() == 0 {
		return Block{}, false
	}
	return *c.blocks.Last(), true
}

// carrierSigsDomain separates the carrier-signature digest from every other digest the chain takes.
const carrierSigsDomain = "silt/carrier-sigs/v1"

// carrierSigsDigest commits a carrier's signatures, in entry order, each length-prefixed so no two
// different lists share a preimage.
func carrierSigsDigest(lc []Attestation) ports.Hash {
	h := sha256.New()
	h.Write([]byte(carrierSigsDomain))
	var n [4]byte
	for i := range lc {
		binary.BigEndian.PutUint32(n[:], uint32(len(lc[i].Sig)))
		h.Write(n[:])
		h.Write(lc[i].Sig)
	}
	var out ports.Hash
	copy(out[:], h.Sum(nil))
	return out
}

// carrierPreimage is how a v5 block's hash commits its LastCommit carrier: every entry with its
// signature removed (signer id, round, phase), plus ONE digest over the signatures. That is the
// council's Must 1 (2026-12-05 consult): the block's hash commits its full content and still
// recomputes once the signatures are shed, because a shed block keeps the entries and the digest.
//
// A whole carrier derives the digest from its signatures; a shed one (every Sig removed) supplies
// the stored digest. The two produce the same preimage for the same content, so a block hashes the
// same whole or shed, and any change to a shed block's entries or digest moves its hash. A carrier
// that is neither (some signatures present, some removed, or signatures present alongside a stored
// digest) has no canonical preimage; validateCarrier refuses it, and the zero digest here makes its
// hash differ from any whole block's.
func carrierPreimage(lc []Attestation, stored *ports.Hash) ([]Attestation, *ports.Hash) {
	if len(lc) == 0 {
		return nil, stored
	}
	out := make([]Attestation, len(lc))
	shed, whole := 0, 0
	for i, a := range lc {
		if len(a.Sig) == 0 {
			shed++
		} else {
			whole++
		}
		// The signer is committed by its id, whichever form names it: an inline key and the
		// Signer it hashes to are the same signer, so the two forms hash alike and a block can be
		// re-encoded either way (resolved for a reader that holds no key set) without moving its
		// hash. Which form is VALID is a validity rule (attKeyCanonical), not a hash property.
		id := a.AttesterID()
		out[i] = Attestation{Signer: &id, Round: a.Round, Phase: a.Phase}
	}
	var d ports.Hash
	switch {
	case whole == len(lc) && stored == nil:
		d = carrierSigsDigest(lc)
	case shed == len(lc) && stored != nil:
		d = *stored
	}
	return out, &d
}

// ErrCarrierShedForm is a live block whose carrier is in the shed form (signatures removed, digest
// stored) or a mix. The shed form exists for storage; a block arriving to be validated must carry
// every signature, because validateCarrier verifies each one.
var ErrCarrierShedForm = errors.New("chain: LastCommit carrier is in its shed (storage) form; a live block carries every signature")

// ShedCarrierSignatures returns b with its carrier's signatures removed and their digest stored: the
// storage form a retention policy could keep. It hashes exactly as b does. It is the format's
// capability, not a policy: no node path sheds a carrier today (2026-12-05 council consult: shedding
// is accepted in principle, not built).
func (b Block) ShedCarrierSignatures() Block {
	if b.Version < BlockVersionWitnessable || len(b.LastCommit) == 0 || b.LastCommitSigsDigest != nil {
		return b
	}
	d := carrierSigsDigest(b.LastCommit)
	out := b
	out.LastCommit = make([]Attestation, len(b.LastCommit))
	for i, a := range b.LastCommit {
		a.Sig = nil
		out.LastCommit[i] = a
	}
	out.LastCommitSigsDigest = &d
	out.hashMemoSet = false
	return out
}

// attKey names an attestation by who signed what: the signer, the round and the phase. A carrier
// entry and the parent's certificate entry it republishes share it.
func attKey(a Attestation) string {
	var b [9]byte
	binary.BigEndian.PutUint64(b[:8], a.Round)
	b[8] = a.Phase
	id := a.AttesterID()
	return string(id[:]) + string(b[:])
}

// CarrierRestorableFrom reports whether every entry of b's carrier appears, signature and all, in
// parentAtts — the parent's own commit certificate, which an honest proposer's carrier republishes
// (HeadCarrier). When it does, a store may keep b in its shed form and restore the signatures from
// the parent it already holds: carrier deduplication at rest, with no information lost.
func CarrierRestorableFrom(b Block, parentAtts []Attestation) bool {
	if b.Version < BlockVersionWitnessable || len(b.LastCommit) == 0 || b.LastCommitSigsDigest != nil {
		return false
	}
	have := make(map[string][]byte, len(parentAtts))
	for _, a := range parentAtts {
		have[attKey(a)] = a.Sig
	}
	for _, a := range b.LastCommit {
		if s, ok := have[attKey(a)]; !ok || !bytes.Equal(s, a.Sig) {
			return false
		}
	}
	return true
}

// ErrCarrierNotRestorable is a shed carrier whose signatures cannot be restored exactly from the
// parent it is paired with: an entry with no match, or a restored set whose digest differs from the
// one the shed block committed.
var ErrCarrierNotRestorable = errors.New("chain: shed carrier cannot be restored exactly from its parent's certificate")

// RestoreCarrierSignatures returns b whole again: each shed carrier entry takes its signature from
// the parent certificate entry with the same signer, round and phase, and the result must reproduce
// the committed signature digest exactly, or it is refused. The block then hashes as before (the
// preimage is the same either way) and validates like any whole block.
func RestoreCarrierSignatures(b Block, parentAtts []Attestation) (Block, error) {
	if b.LastCommitSigsDigest == nil {
		return b, nil
	}
	have := make(map[string][]byte, len(parentAtts))
	for _, a := range parentAtts {
		have[attKey(a)] = a.Sig
	}
	out := b
	out.LastCommit = make([]Attestation, len(b.LastCommit))
	for i, a := range b.LastCommit {
		if len(a.Sig) != 0 {
			return b, fmt.Errorf("%w: entry %d is not shed", ErrCarrierNotRestorable, i)
		}
		s, ok := have[attKey(a)]
		if !ok {
			return b, fmt.Errorf("%w: entry %d has no match in the parent's certificate", ErrCarrierNotRestorable, i)
		}
		a.Sig = append([]byte(nil), s...)
		out.LastCommit[i] = a
	}
	if carrierSigsDigest(out.LastCommit) != *b.LastCommitSigsDigest {
		return b, fmt.Errorf("%w: the restored signatures do not reproduce the committed digest", ErrCarrierNotRestorable)
	}
	out.LastCommitSigsDigest = nil
	out.hashMemoSet = false
	return out, nil
}
