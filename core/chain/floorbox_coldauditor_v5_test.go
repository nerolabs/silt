package chain

import (
	"errors"
	"github.com/nerolabs/silt/core/advisory"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// =============================================================================
// D0 — THE COLD AUDITOR. The driven never-Accept suite.
// =============================================================================
//
// this lane row D0 of on direction (a') of Part 2 (conditions H-1…H-5), which cut this row's dependency on the recompute
// spine and made it the freeze's whole floor-box gate. Deliberation:
//
// WHY THIS FILE EXISTS. D0 is five subtractions and a claim: "the floor box is a cold auditor —
// it stalls, and it never Accepts." A green gate with no demonstrated red is
// decoration, and a row whose deliverable is a deletion is exactly where that rule bites: nothing
// is easier to ship than a safety property nobody drove a block at. So every v5 block class is
// driven THROUGH THE DOOR here, twice — once with the honest committed root and once with a
// DIVERGENT one — and the door's verdict is asserted to be never Accept, by name.
//
// THE ATTACK EACH ARM RUNS. Build a block of the class that the NODE ITSELF accepts (the oracle
// runs first, so no arm can pass on a block that was never valid), then commit a StateRoot that is
// NOT the one that payload produces, and re-sign and re-check it so the forgery is invisible on
// the block's face — a fully valid-looking v5 block that lies only about the post-state. The
// attacker owns the payload, the root, the proposer signature and the whole quorum. The box owns
// its parent block and its own config, and that is what it stalls on.
//
// HOW FAR EACH ARM ACTUALLY GETS, measured, because the headline over-reads on four of seven arms.
// structWitnessFor builds a witness for the entries/revocations write-set plus the maturity latch
// and nothing else, so the ENTRIES, REVOCATIONS and UNREVOCATIONS arms reach the point where a root
// is compared: honest root ⇒ the composition Accepts and the downgrade catches it, divergent root ⇒
// Reject on the recompute mismatch. The other four stall EARLIER, on witness starvation, and their
// divergent-root leg is therefore byte-identical to their honest leg. Those four are not testing
// root forgery; they are testing that a block of that class reaches the door, is refused, and is
// refused BY ITS OWN NAME rather than falling through to somebody else's. Both legs are kept: the
// divergent leg costs one call and becomes live the moment a class gains a complete witness —
// which is exactly what happened to the two takedown classes when tagRevLogSize landed.
//
// WHAT THIS SUITE THEREFORE DOES NOT COVER, recorded so nobody reads it as covering it: because four
// classes never receive a complete witness, the composition is never exercised PAST the class-S
// digest reconstruction for bond regs, slashes or the carrier. Whether the recompute would
// mis-accept a forged root for those classes is not tested here. scopes that to the frozen
// adversarial-root ladder (floorbox_recompute_adversarialroot_v5_test.go), which drives it per field
// across classes P/A/B/M and is green.
//
// WHAT THIS FILE IS NOT. It does not forge WITNESSES. That is the recompute's adversarial-root
// ladder (floorbox_recompute_adversarialroot_v5_test.go — driven per field across classes P/A/B/M
// with its own completeness meta-test), which froze. Re-deriving it at the door would buy no
// property and would grow the keystone the freeze exists to stop growing.
//
// NON-VACUITY. This file is in twinGateFiles, so every Test* here calls
// assertBoxAccepts directly: the fixture's honest block must run the WHOLE composition
// through the box to Accept. A box that stalled on everything would satisfy "never Accept"
// trivially, and that is the failure mode the twin catches.

// coldAuditorClass is one v5 block class: the payload that makes a block a member of it, the
// Block field it drives (which the coverage meta-test reflects over), and the refusal the door is
// expected to name for an honest-rooted block of the class.
//
// wantReason is a SENTINEL where the class has one and a substring where the class's refusal is
// formatted rather than wrapped. Both are asserted; neither is optional. Asserting the NAME, not
// merely "not Accept", is what keeps the arms distinct — the measurement this suite was designed
// against showed every class stalling for a DIFFERENT reason, and an arm that stopped exercising
// its own class would land on somebody else's name.
type coldAuditorClass struct {
	name       string
	blockField string // the Block field this class drives; "" = a block SHAPE, not a payload field
	mutate     func(t *testing.T, f structFixture, b *Block)
	nodeAccept bool   // the node's own oracle verdict for the honest twin of this class
	wantAccept bool   // the box ACCEPTS the honest twin: the fixture's witness covers the class
	wantSentry error  // errors.Is target, or nil
	wantSubstr string // substring of the refusal text, or ""
}

// coldAuditorClasses is the driven class table. Every Hash-committed payload field of a v5 Block
// that a proposer can populate appears here or in coldAuditorUndriven, with a reason.
func coldAuditorClasses() []coldAuditorClass {
	return []coldAuditorClass{
		{
			name: "entries", blockField: "Entries", nodeAccept: true,
			mutate:     func(t *testing.T, f structFixture, b *Block) { b.Entries = []ports.Entry{entry(0x51), entry(0x52)} },
			wantAccept: true,
		},
		{
			// Since tagRevLogSize landed these two classes no longer stall at P13b: the parent log
			// size Resolves from the parent's committed StateRoot, the extension verifies, and the
			// block is ACCEPTED like the entries class. With it they are the arms whose divergent
			// root is refused by the recompute itself rather than by witness starvation.
			// The fixture's h2 already lists this root under testCurator, so a SECOND curator lists
			// it here: listings are per (curator, root), and this block carries its own authority.
			name: "revocations", blockField: "Revocations", nodeAccept: true,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				b.Revocations = []ports.Hash{entry(1).Root} // the root the fixture committed at h1
				b.TakedownAuths = []TakedownAuth{SignTakedown(secondCurator, f.c.ChainID(), RevOp, entry(1).Root, nextNonce())}
			},
			wantAccept: true,
		},
		{
			name: "unrevocations", blockField: "Unrevocations", nodeAccept: true,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				b.Unrevocations = []ports.Hash{entry(1).Root} // revoked by the fixture's own h2 block
			},
			wantAccept: true,
		},
		{
			name: "bondregs", blockField: "BondRegs", nodeAccept: true,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				b.BondRegs = []BondReg{bondReg(f.keys[0], 4<<20, b.Prev)}
			},
			wantSubstr: "bondedRoot",
		},
		{
			name: "slashes", blockField: "Slashes", nodeAccept: true,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				b.Slashes = []Equivocation{slashProof(f.keys[3], b.Prev, 0x41, 0x42)}
			},
			wantSubstr: "slashedRoot",
		},
		{
			name: "issuerkeys", blockField: "IssuerKeys", nodeAccept: true,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				b.IssuerKeys = []IssuerKeyReg{SignIssuerKeyReg(f.keys[0], 0, ports.Hash{0x77})}
			},
			// Class I is reproduced now; a box with no witness cannot read the epoch index it
			// needs, and stalls naming the read.
			wantSentry: ErrRecomputeIssuerKey,
			wantSubstr: "no witness",
		},
		{
			name: "advisory", blockField: "Advisory", nodeAccept: true,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				b.Advisory = signedAdvisory(t, f.c.ChainID(), advisory.Advisory{Seq: 1, Floor: 2, Tier: advisory.TierNotice}, 0, 2)
			},
			// The box reads the advisory in force for the sequence check and derives the leaf the
			// block writes from the payload, so it reproduces the class and ACCEPTS the honest twin.
			wantAccept: true,
		},
		{
			// The fixture's genesis does not activate stacked bonds (StackedActivationHeight 0), so
			// the honest twin is REFUSED by both the node and the box, before any state read, with
			// the same sentinel. The active regime is driven by the leaf-diff scenario
			// bond-init-commit and TestStackedInitializationEndToEnd.
			name: "bondinits", blockField: "BondInits", nodeAccept: false,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				b.BondInits = []BondInit{NewBondInitCommit(f.keys[0], f.c.ChainID(), 4<<20, 0, ports.Hash{0x7B})}
			},
			wantSentry: ErrBondInit,
		},
		{
			name: "carrier", blockField: "LastCommit", nodeAccept: true,
			mutate: func(t *testing.T, f structFixture, b *Block) {
				// The carrier republishes the PARENT's precommits, and the parent is the block the
				// box holds — not the fixture's h1. The oracle caught the h1 version of this arm.
				b.LastCommit = f.c.Blocks(b.Height - 1)[0].Atts
			},
			wantSubstr: "validatorsSeenRoot",
		},
	}
}

// coldAuditorUndriven is every remaining exported Block field with the written reason the class
// table does not drive it. The coverage meta-test requires the union to be EXACTLY Block's
// exported fields, so a new payload field reddens rather than silently escaping the suite.
var coldAuditorUndriven = map[string]string{
	"Reveal":               "the init-challenge beacon's designee reveal: never populated alone (it rides a block whose proposer is the height's round-0 designee on a stacked network); its validity is v5ValidateBeacon over the view and its writes are class BC, both driven through a floor box over a live beacon network by core/node TestAFloorBoxAcceptsAStackedInitialization",
	"OnionTip":             "the init-challenge beacon's onion tip: carried by a proposer's first block on a stacked network, never alone; validity v5ValidateBeacon, writes class BC, driven by core/node TestAFloorBoxAcceptsAStackedInitialization",
	"Timestamp":            "the proposer's clock on a beacon network: carried by every beacon block, never alone; read only to open draws and keep it non-decreasing (v5ValidateBeacon over the view, writes class BC), driven by core/node TestAFloorBoxAcceptsAStackedInitialization",
	"LastCommitSigsDigest": "the carrier's storage (shed) form only: validateCarrier refuses any block carrying it on every live path — the two node disk-write paths, the accept composition and the box's recompute entry — before any state read, so no class can drive it into acceptance (TestTheShedCarrierIsNeverLive); TestAShedBlockHashesExactlyAsItDidWhole and TestAShedBlocksAlteredBodyFailsItsHash drive its hash behaviour",
	"TakedownAuths":        "rides the revocations and unrevocations classes, which populate it (one authority per takedown); it is never populated alone, and a block carrying it with no takedown is refused structurally (checkTakedownAuthority) before any state read",
	// The Height row is written the way it is because its FIRST version was the coverage hole this
	// list exists to prevent. It said "P1 binds it to the box's OWN head before any other read",
	// which is measurably false — the budget check, the recovery decision and the pruned refusal all
	// run BEFORE P1 — and the door read b.Height for the recovery decision under cover of that
	// sentence. A meta-test whose excuses are prose is only as good as the prose: an excuse
	// must name the gate that actually covers the field, not the gate a reader would assume.
	"Height": "position, not a payload class, and it is read in TWO places with two different rules. " +
		"Inside the composition P1 binds it to the box's own head (TestParentBindingPrecedesTheCarrierLeg). " +
		"BEFORE the composition the door reads three things — budget, recovery boundary, pruned — and none " +
		"of them may key on it: the recovery decision keys on head.NextHeight, driven both directions by " +
		"TestColdAuditor_TheBoundaryPostureIsThePositionOfTheBoxNotTheClaimOfTheBlock",
	"Prev": "position, not a payload class; bound to the box's own head at P1 (same gate)",
	// PublishKeys IS a payload class (class PK). It is driven through the real door by its own
	// suite rather than this table's arms, which run on networks that take no registrations:
	"PublishKeys": "class PK runs only on a strict network that pins no issuer keys, which none of this table's worlds is " +
		"(a registration elsewhere is refused at P8d before any state read). Driven through NewBox and the door to Accept " +
		"by commitAndBox in TestATokenCountsOnlyUnderACommittedKey, TestARotatedKeyCountsThroughItsOverlapOnly and " +
		"TestEachPossessionCheckRefusesOnItsOwn, and to refusal on both paths by TestARegistrationHasOneAdmissibleForm; " +
		"its writes by the leaf-diff scenario publish-key-rotation",
	"Proposer":    "identity, not a payload class; NewBox refuses a parent whose proposer signature does not verify, and the proposer screens run in the composition",
	"ProposerSig": "the signature over the class payloads above; every arm here re-signs after forging, so it is exercised by all of them",
	"Version":     "the class SELECTOR, not a class: TestFloorBox_SubV5BlockRejectedAtTheDoor drives every sub-v5 version, and an above-era version, to Reject through the door",
	// SlashesDigest is a COMMITMENT, not a state-transition payload: the box recomputes a
	// state root, and no leaf changes because a digest is present. Its soundness is a VALIDITY
	// question — does the digest equal its content — and that is a different gate from this
	// door. The excuse names the gate that actually covers it, per this list's own rule:
	"SlashesDigest": "not a payload class — it commits Slashes rather than transitioning state, so no committed leaf moves for it. " +
		"Its real risk is digest/content divergence, DRIVEN by (TestSlashesDigestConsistency): " +
		"slashes with no digest, a forged digest, and a digest of nothing are each refused by validateBlockDigests, " +
		"which runs on every disk-write path beside validateEra3Version/validateEra4Version. The Slashes class ABOVE " +
		"still drives the payload itself through the door to slashedRoot",
	// The genesis-config bind. Params is GENESIS-ONLY by rule, and this suite drives block classes
	// at heights above zero, so it is unreachable here by construction rather than by omission —
	// and the rule that makes it unreachable is itself driven, which is what this list demands of
	// an excuse:
	"Params": "genesis-only by validity rule — validateParamsPlacement refuses Params on any block above height 0, " +
		"DRIVEN by (TestParamsOnlyOnGenesis) on the node path and mirrored into the composition " +
		"at ValidateProposalV5. This suite drives classes at h>0, where a Params-carrying block is refused before any " +
		"class question arises. Its coverage as a COMMITMENT is, which asserts every carried field moves " +
		"the genesis hash",
	"CommitRound": "excluded from Hash — a certificate slot a replica may hold differently, not committed state",
	"PrepareQC":   "excluded from Hash; the quorum stacks C1..C5 read it, and every arm here carries a real one",
	"Atts":        "excluded from Hash; same as PrepareQC, and the carrier arm drives the parent's copy as committed state",
	"Pruned":      "a block SHAPE, driven by TestColdAuditor_RefusesPrunedBlocks at BOTH box entries and at NewBox",
	"StateRoot":   "the quantity every arm FORGES; it is the divergent root, not a class of its own",
	"LogRoot":     "forged alongside StateRoot by the same helper on every arm",
}

// stateViewClass3 is the written allow-list H-4's clause (2) partitions against: the StateView
// methods that may answer with a bare value because the value is the view's OWN — its config, its
// capability, its position — and is never witnessed. Everything else must end in Availability so a
// view that cannot vouch for a value can say NoWitness instead of inventing one.
//
// This list is the REVIEWED half of the gate. Adding a method here is the deliberate act; the
// reason column is required and asserted non-empty, because an allow-list of names with no reasons
// is exactly the prose-excuse failure the Height row was rewritten to close.
var stateViewClass3 = map[string]string{
	"Params":           "the view's own consensus configuration; class 3 by definition",
	"Objective":        "the view's own mode; a node-local fact, not a committed leaf",
	"VerifyBond":       "the view's own injected capability, not a read at all",
	"VerifyLayer":      "the view's own injected v6 capability (core/bond.VerifyLayer), not a read at all; threaded like VerifyBond",
	"VerifyPossession": "the view's own injected v6 capability (core/bond.VerifyPossession), not a read at all; threaded like VerifyBond",
	"StackedActive":    "the build's own stacked-plot activation height compared with h (bondinit.go stackedActivation); never witnessed, like Params",
	"WitnessBudget":    "the box's own ceiling; NewBox refuses an unset one and ∞ is not expressible",
	"Head":             "the view's own position, derived from the parent block the box holds",
	"CommittedRoots":   "a VERDICT (FloorBoxOutcome, error), not a read — three-valued in its own vocabulary",
	"sealedStateView":  "the unexported seal; no results, no reads",
}

// coldAuditorFixture is the struct fixture with one extra committed block, so the pre-state holds a
// revoked root (the un-revocation class needs one) and the box's parent is a real post-apply state.
// The box holds the fixture head as its parent; the block under test sits one above it.
func coldAuditorFixture(t *testing.T) (structFixture, *proverSource, *Box) {
	t.Helper()
	f := buildStructFixture(t)
	rev := f.mkBlock(t, func(b *Block) { b.Revocations = []ports.Hash{entry(1).Root} })
	if err := f.c.Append(rev); err != nil {
		t.Fatalf("fixture: the revocation block must COMMIT (the un-revocation class needs a revoked root): %v", err)
	}
	src := newProverSource(t, f.c)
	parent := f.c.Blocks(rev.Height)[0]
	box, err := NewBox(f.c, parent, BoxConfig{BudgetBytes: 1 << 22, ChainID: f.c.ChainID()}, src)
	if err != nil {
		t.Fatalf("NewBox: %v", err)
	}
	return f, src, box
}

// forgeDivergentRoot is the attack: replace the block's committed StateRoot with one it does NOT
// produce, then re-sign and re-check so the lie is invisible on the block's face. The forged
// block carries a genuine proposer signature over the forged root and a genuine quorum's prepare
// and precommit certificates over it — the attacker controls every one of those, and the point of
// the state-root commitment is that controlling them is not enough.
func forgeDivergentRoot(t *testing.T, f structFixture, honest Block) Block {
	t.Helper()
	if honest.StateRoot == nil {
		t.Fatal("fixture: an honest v5 block must commit a StateRoot")
	}
	b := honest
	forged := *honest.StateRoot
	forged[0] ^= 0xFF
	if forged == *honest.StateRoot {
		t.Fatal("the forged root must differ from the honest one")
	}
	b.StateRoot = &forged
	b.Atts, b.PrepareQC, b.ProposerSig = nil, nil, nil
	b.hashMemoSet = false
	Sign(&b, f.keys[0])
	for _, k := range f.keys {
		b.PrepareQC = append(b.PrepareQC, AttestAt(&b, k, 0, PhasePrepare, f.c.ChainID()))
		b.Atts = append(b.Atts, AttestAt(&b, k, 0, PhasePrecommit, f.c.ChainID()))
	}
	if h, hh := b.Hash(), honest.Hash(); h == hh {
		t.Fatal("the forged block must not hash identically to the honest one")
	}
	return b
}

// TestColdAuditor_NeverAcceptsAnyV5BlockClass is D0's suite. For every v5 block class: the node's
// own oracle first, then the honest-rooted block through the door — ACCEPTED where the fixture's
// witness covers the class, otherwise refused BY NAME — then the same block with a DIVERGENT
// committed root, re-signed and re-check, which is never accepted.
//
// ABLATION: make the door accept without the state-root recompute and every divergent-root arm
// returns ACCEPT ⇒ RED. Per-class ablations, each of which reddens exactly one arm by changing the
// name it lands on:
// make issuerKeyWrites treat a missing read as an absent leaf (issuerkeys); remove the digest
// pre-set requirement from the class-S/B/A digest reconstruction (bondregs, slashes, carrier); drop
// the countDelta derivation in assembleStateRootRecomputeOps so the committed log size folds as 0
// (revocations, unrevocations).
func TestColdAuditor_NeverAcceptsAnyV5BlockClass(t *testing.T) {
	// The door can reach the far end. Everything below is a refusal, and a door that stalls on
	// everything would pass every one of them for the wrong reason.
	tf := buildStructFixture(t)
	tsrc := newProverSource(t, tf.c)
	honestTwin := tf.mkBlock(t, nil)
	assertBoxAccepts(t, boxOver(t, tf, tsrc), honestTwin, structWitnessFor(t, tf, tsrc, honestTwin))

	for _, cls := range coldAuditorClasses() {
		t.Run(cls.name, func(t *testing.T) {
			f, src, box := coldAuditorFixture(t)
			honest := f.mkBlock(t, func(b *Block) { cls.mutate(t, f, b) })

			// The ORACLE runs first: this is a real v5 block of this class, not junk that would be
			// refused for a reason having nothing to do with the class.
			if err := f.c.ValidateCommit(&honest); (err == nil) != cls.nodeAccept {
				t.Fatalf("ORACLE: the node's verdict on the honest %s block is %v, want accept=%v — "+
					"the arm is not driving the class it claims to", cls.name, err, cls.nodeAccept)
			}

			w := structWitnessFor(t, f, src, honest)
			out, err := box.Validate(honest, w)
			if cls.wantAccept {
				if out != Accept || err != nil {
					t.Fatalf("%s/honest-root: the witness covers this class and the node accepts it; the box must too, got %s / %v", cls.name, out, err)
				}
			} else {
				assertNeverAccept(t, cls.name+"/honest-root", out, err)
				assertRefusalNamed(t, cls, out, err)
			}

			// The attack: a divergent committed root, re-signed and
			// re-check.
			forged := forgeDivergentRoot(t, f, honest)
			fout, ferr := box.Validate(forged, structWitnessFor(t, f, src, forged))
			assertNeverAccept(t, cls.name+"/divergent-root", fout, ferr)
		})
	}
}

// assertNeverAccept is D0's property, stated once.
func assertNeverAccept(t *testing.T, label string, out FloorBoxOutcome, err error) {
	t.Helper()
	if out == Accept {
		t.Fatalf("SAFETY VIOLATION (%s): the cold auditor returned ACCEPT (reason %v). The box never "+
			"Accepts until flips it, which is a consensus-rule change (I1), settled and "+
			"research-gated — and this row is not it.", label, err)
	}
	if err == nil {
		t.Fatalf("%s: a non-Accept verdict (%s) must carry a LOUD reason; got nil. A silent stall is "+
			"the failure mode the cold auditor exists to rule out.", label, out)
	}
}

// assertRefusalNamed keeps the arms distinct: each class must land on its OWN refusal.
func assertRefusalNamed(t *testing.T, cls coldAuditorClass, out FloorBoxOutcome, err error) {
	t.Helper()
	if cls.wantSentry != nil && !errors.Is(err, cls.wantSentry) {
		t.Fatalf("%s: refusal should wrap %v; got %s / %v. If this arm has landed on another class's "+
			"name it is no longer driving its own.", cls.name, cls.wantSentry, out, err)
	}
	if cls.wantSubstr != "" && !strings.Contains(err.Error(), cls.wantSubstr) {
		t.Fatalf("%s: refusal should name %q; got %s / %v", cls.name, cls.wantSubstr, out, err)
	}
}

// TestColdAuditor_ClassCoverageIsComplete is the completeness meta-test. It reflects over Block's
// exported fields and requires each to be either driven by a class in coldAuditorClasses or listed
// in coldAuditorUndriven with a reason. An un-driven "safe" row is what a green gate with no demonstrated red forbids,
// and a hand-written list of classes is how a suite quietly stops covering the type it is about.
//
// ABLATION: add an exported field to Block and drive nothing ⇒ RED naming the field; delete a class
// from coldAuditorClasses without listing its field ⇒ RED the same way.
// SOURCE GATE: none — this reads the Block TYPE by reflection, so it sees field names and nothing
// else (not their semantics, not whether an arm's mutate actually populates them). RUNTIME GATE:
// TestColdAuditor_NeverAcceptsAnyV5BlockClass, whose per-arm ORACLE call proves each mutate
// produces a real block of its class, and whose named-refusal assertion proves the arms are
// distinct.
func TestColdAuditor_ClassCoverageIsComplete(t *testing.T) {
	f := buildStructFixture(t)
	src := newProverSource(t, f.c)
	b := f.mkBlock(t, nil)
	assertBoxAccepts(t, boxOver(t, f, src), b, structWitnessFor(t, f, src, b))

	driven := map[string]string{}
	for _, cls := range coldAuditorClasses() {
		if cls.blockField == "" {
			continue
		}
		if prev, dup := driven[cls.blockField]; dup {
			t.Fatalf("class table: %s and %s both claim Block.%s; one field, one class",
				prev, cls.name, cls.blockField)
		}
		driven[cls.blockField] = cls.name
	}

	var missing, stale []string
	fields := map[string]bool{}
	bt := reflect.TypeOf(Block{})
	for i := 0; i < bt.NumField(); i++ {
		fd := bt.Field(i)
		if fd.PkgPath != "" {
			continue // unexported: not a proposer-populated field
		}
		fields[fd.Name] = true
		if driven[fd.Name] == "" && coldAuditorUndriven[fd.Name] == "" {
			missing = append(missing, fd.Name)
		}
	}
	for name := range coldAuditorUndriven {
		if !fields[name] {
			stale = append(stale, name)
		}
	}
	for name := range driven {
		if !fields[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Fatalf("COVERAGE: Block field(s) %v are neither driven by a class in coldAuditorClasses nor "+
			"listed in coldAuditorUndriven with a reason. A new v5 block field is a new block class: "+
			"drive it through the door, or write down why it is not one.", missing)
	}
	if len(stale) > 0 {
		t.Fatalf("COVERAGE: %v are named by the class table or the undriven list but are not Block "+
			"fields any more — the suite is asserting against a type that has moved", stale)
	}
}

// TestColdAuditor_StallsUnconditionallyAtARecoveryBoundary is D0's first deliverable at THE DOOR.
// At an ambiguous recovery boundary the box stalls loudly, and there is nothing a caller can
// supply to change that: BoxConfig carries no directive, the box holds no flag, and Validate takes
// no per-block authorization. The three paths (a') removed are gone from the type system, so what
// is left to drive is that the stall fires at the boundary and does not fire away from it.
//
// The stall is TERMINAL, not per-block: the box needs a verified parent state
// root for H+1 and its only source is H's committed StateRoot, the quantity it just declined to
// reproduce. Recovery is the operator's -ws-checkpoint re-anchor at H+1, and an unreachable pin is
// a critical and irrecoverable failure.
//
// ABLATION: restore any escape past recoveryBoundaryDecision — e.g. `return true, nil` — ⇒ the
// boundary block reaches the recompute and this arm reports another reason ⇒ RED.
func TestColdAuditor_StallsUnconditionallyAtARecoveryBoundary(t *testing.T) {
	f := buildStructFixture(t)
	src := newProverSource(t, f.c)
	b := f.mkBlock(t, nil)
	assertBoxAccepts(t, boxOver(t, f, src), b, structWitnessFor(t, f, src, b))

	// Point the chain's own recovery config at the height under test. LivenessRecoveryHeight and
	// EpochBlocks are PUBLIC consensus config the box reads as class 3 — the ambiguity is never
	// whether recovery is configured, it is whether the box may trust the re-base.
	f.c.cfg.EpochBlocks = b.Height
	f.c.cfg.LivenessRecoveryHeight = b.Height
	if !f.c.isAmbiguousRecoveryBoundary(b.Height) {
		t.Fatalf("fixture: height %d must be an ambiguous recovery boundary for this arm to mean anything", b.Height)
	}
	box := boxOver(t, f, src)
	w := structWitnessFor(t, f, src, b)

	out, err := box.Validate(b, w)
	if out != IndeterminateTrustlessly || !errors.Is(err, ErrRecoveryBoundaryStall) {
		t.Fatalf("at an ambiguous recovery boundary the door must stall (ErrRecoveryBoundaryStall); got %s / %v", out, err)
	}
	// A divergent root does not change it either: the box never got far enough to look.
	if out, err := box.Validate(forgeDivergentRoot(t, f, b), w); out != IndeterminateTrustlessly ||
		!errors.Is(err, ErrRecoveryBoundaryStall) {
		t.Fatalf("the boundary stall precedes any root check; got %s / %v", out, err)
	}
	// ABLATION CONTROL: move the boundary and the same block proceeds.
	f.c.cfg.LivenessRecoveryHeight = b.Height + f.c.cfg.EpochBlocks
	if out, err := boxOver(t, f, src).Validate(b, w); errors.Is(err, ErrRecoveryBoundaryStall) {
		t.Fatalf("away from the configured boundary the door must NOT stall on it; got %s / %v", out, err)
	}
}

// TestColdAuditor_TheBoundaryPostureIsThePositionOfTheBoxNotTheClaimOfTheBlock is the gate's gate,
// driven in BOTH directions. The cold auditor's boundary posture is a fact about WHERE THE BOX IS.
// It must not be a fact about what a block says it is, because the two failures are not symmetric
// and neither is benign:
//
// - FALSE POSITIVE. The stall's own text tells the operator the condition is terminal until they
// re-anchor, and owned-residuals.md E2a clause 3 makes an unreachable pin a CRITICAL AND
// IRRECOVERABLE FAILURE. If a declared height could invoke it, any unauthenticated peer could
// invoke that contract on a box ninety-eight blocks early with one integer.
// - FALSE NEGATIVE. A box AT the boundary handed a block declaring some other height used to
// answer Reject/ErrWrongParent — the reason it gives ordinary stale traffic — so the terminal
// name the operator needs was emitted for one block and never again, and a proposer that never
// sent a boundary-height block suppressed it entirely.
//
// The fixture that shipped first could not see either, because it set LivenessRecoveryHeight to the
// block's height where the block already sat at head.NextHeight: the two quantities coincided, so no
// assertion over them could tell them apart. This arm SEPARATES them and drives each alone.
//
// ABLATION: key the door's recoveryBoundaryDecision on b.Height instead of s.head.NextHeight ⇒ both
// halves go RED — the away-from-the-boundary half sees the terminal stall it must never see, and the
// at-the-boundary half loses it for a block declaring another height.
func TestColdAuditor_TheBoundaryPostureIsThePositionOfTheBoxNotTheClaimOfTheBlock(t *testing.T) {
	f := buildStructFixture(t)
	src := newProverSource(t, f.c)
	b := f.mkBlock(t, nil)
	w := structWitnessFor(t, f, src, b)
	assertBoxAccepts(t, boxOver(t, f, src), b, w)

	const far = 100 // an epoch boundary far above the box's head
	f.c.cfg.EpochBlocks = 2
	if b.Height >= far || far%f.c.cfg.EpochBlocks != 0 {
		t.Fatalf("fixture: the far boundary (%d) must be an epoch boundary above the box's head (%d)", far, b.Height)
	}

	// DIRECTION 1 — the box is NOT at the boundary. No claim the block makes may put it there.
	f.c.cfg.LivenessRecoveryHeight = far
	away := boxOver(t, f, src)
	if away.Head().NextHeight == far {
		t.Fatalf("arm vacuous: the box's head (%d) must differ from the configured boundary (%d)", away.Head().NextHeight, far)
	}
	claimant := b
	claimant.Height = far // the author's self-declared field, and nothing else
	for _, tc := range []struct {
		name string
		blk  Block
	}{{"honest height", b}, {"declares the boundary height", claimant}} {
		out, err := away.Validate(tc.blk, w)
		assertNeverAccept(t, "away-from-boundary/"+tc.name, out, err)
		if errors.Is(err, ErrRecoveryBoundaryStall) {
			t.Fatalf("B-1 (%s): a box at head %d emitted the TERMINAL boundary stall for a configured "+
				"boundary of %d. That error tells the operator to re-anchor and treat an unreachable "+
				"pin as a critical and irrecoverable failure — it must never be reachable by a field "+
				"the block's author fills in. Got %s / %v", tc.name, away.Head().NextHeight, far, out, err)
		}
	}

	// DIRECTION 2 — the box IS at the boundary. Every block it is handed gets the terminal name,
	// whatever height that block declares, because the posture is the box's position.
	f.c.cfg.LivenessRecoveryHeight = b.Height
	at := boxOver(t, f, src)
	if !f.c.isAmbiguousRecoveryBoundary(at.Head().NextHeight) {
		t.Fatalf("arm vacuous: the box's head (%d) must BE the ambiguous boundary", at.Head().NextHeight)
	}
	elsewhere := b
	elsewhere.Height = b.Height + 1 // stale/ahead traffic, the shape that used to answer ErrWrongParent
	for _, tc := range []struct {
		name string
		blk  Block
	}{{"honest height", b}, {"declares another height", elsewhere}} {
		out, err := at.Validate(tc.blk, w)
		assertNeverAccept(t, "at-boundary/"+tc.name, out, err)
		if !errors.Is(err, ErrRecoveryBoundaryStall) {
			t.Fatalf("B-1 (%s): a box AT the ambiguous boundary (head %d) must give the TERMINAL "+
				"boundary name for every block it is handed — E2a says the stall propagates to every "+
				"descendant, and a name emitted only for a boundary-height block is one a proposer "+
				"suppresses by never sending one. Got %s / %v", tc.name, at.Head().NextHeight, out, err)
		}
	}
}

// TestColdAuditor_RefusesPrunedBlocks is H-3, at every box surface. On PRE-v5 a pruned block's
// Hash short-circuits to a stored token bound to NO struct field — StateRoot included — so a pin
// on it binds nothing. retires that token for v5: a shed v5 block recomputes its own hash, so
// the refusal here is no longer about IDENTITY at all. It survives on BOND POSSESSION — the
// proofs are gone and cannot be re-verified — which is why both sites key on HeavyProofsShed.
// Dropping either is a widening refused by name (sites 9 and 10, "KEEP,
// re-keyed").
//
// The pre-v5 statement still holds where it applies: a pin on a pre-v5 pruned token binds nothing and a floor over it would make the reader skip proof verification entirely
// (§2.5, chain.go's pruned leg). The box refuses rather than taking a trust floor from its caller.
//
// ABLATION: delete the b.HeavyProofsShed stall from (*Box).Validate ⇒ the door arm lands on
// another reason ⇒ RED; delete the parent.HeavyProofsShed refusal from NewBox ⇒ the construction
// arm ⇒ RED.
//
// THOSE TARGETS ARE NAMED AS THEY NOW STAND, 2026-09-10. They used to say IsPruned, and after
// re-keyed both sites to bond possession an IsPruned ablation would have edited nothing — a no-op
// patch that reports GREEN and reads exactly like a passing ablation. That failure was hit for
// real, and is recorded at blockdigests_test.go's ablation block. An ablation
// instruction that names a line no longer in the source is worse than none.
func TestColdAuditor_RefusesPrunedBlocks(t *testing.T) {
	f := buildStructFixture(t)
	src := newProverSource(t, f.c)
	b := f.mkBlock(t, nil)
	w := structWitnessFor(t, f, src, b)
	box := boxOver(t, f, src)
	assertBoxAccepts(t, box, b, w)

	// The block must actually HAVE something to shed. retires `Pruned` for v5, so a v5 block
	// with no bond registrations has nothing to prune and Prune is a legitimate no-op on it
	// — pruning an entry-only block would leave this arm asserting against an unpruned block
	// and the ablation would be vacuous, which the delta review named as the risk on this
	// exact site (site 10, the demonstrated-red rule). Shed a real proof instead.
	shed := f.mkBlock(t, func(nb *Block) {
		nb.BondRegs = []BondReg{bondReg(f.keys[0], twoMiB, nb.Prev)}
	})
	shedPruned := shed.Prune()
	if !shedPruned.HeavyProofsShed() {
		t.Fatal("fixture: the block under test must actually have shed a proof, or this arm is vacuous")
	}
	out, err := box.Validate(shedPruned, w)
	if out != IndeterminateTrustlessly || !errors.Is(err, ErrPrunedBlockUnreproducible) {
		t.Fatalf("the door must refuse a block whose proofs are shed (ErrPrunedBlockUnreproducible); got %s / %v", out, err)
	}
	// The pruned re-anchor case: a pruned PARENT cannot anchor a head record either.
	// shedPruned, not a committed entry-only block: on v5 only a block that actually SHED a
	// proof is distinguishable from a complete one, so an entry-only Prune would anchor this
	// arm on an unpruned block and prove nothing.
	if _, err := NewBox(f.c, shedPruned, BoxConfig{BudgetBytes: 1 << 22, ChainID: f.c.ChainID()}, src); !errors.Is(err, ErrBoxParentPruned) {
		t.Fatalf("NewBox must refuse a pruned parent (ErrBoxParentPruned); got %v", err)
	}
	// The composition's own pruned leg, reached directly over the box's view, stalls rather than
	// answering from a floor the box does not have (H-4's belt).
	// Same reason as above: prune a block that actually sheds a proof, or the leg is vacuous.
	pruned := shed.Prune()
	// ASSERT THE VERDICT, not merely "not Accept". `out != Accept` passes on ANY error, including
	// one that has nothing to do with pruning — the shape that lets an arm drift onto somebody
	// else's refusal and still look green (the same failure the class table's wantSentry exists to
	// stop). The real verdict over a proven view is the no-witness stall.
	cout, cerr := ValidateCommitV5(box.view(), &pruned)
	if cout == Accept {
		t.Fatalf("the composition must not Accept a block whose proofs are shed over a proven view; got %s / %v", cout, cerr)
	}
	if !errors.Is(cerr, ErrViewNoWitness) {
		t.Fatalf("the composition must stall with ErrViewNoWitness over a proven view rather than "+
			"answering from a floor it does not have (H-4's belt); got %s / %v", cout, cerr)
	}
}

// TestColdAuditor_NoTrustFloorOnTheContractSurface is H-4 as the research restates it after
// REFUTING its own first draft: trustFloor does not appear in the box's composition signature at
// all, and a test asserts the composition takes no *Chain receiver and no floor argument.
//
// The decisive artifact is chain.go's pruned leg: a pruned block strictly BELOW the floor skips the
// space-time re-verify, so a caller who supplies a RAISED floor makes the reader skip proof
// verification for everything under it — accept forged bonded standing. A floor is not a benign
// contract parameter; it is a wrong-accept vector, which is why it is not parameterized but
// REMOVED, and why StateView answers the pruned-tolerance QUESTION instead of exposing the scalar.
//
// WHAT EACH CLAUSE ACTUALLY CHECKS, stated exactly, because the first version of this comment
// promised more than the code delivered. It claimed "any method or parameter whose NAME carries
// 'floor' ⇒ RED", and it was disproved in one arm: adding `Anchor uint64` AND
// `TrustFloor (uint64, Availability)` to StateView, implemented on both views, left the whole
// suite GREEN. A gate that matches on spelling is not a gate — an adversary of this property is a
// future contributor picking a different word, which is the easiest possible evasion.
//
// - Clause (1) is a SHA on the composition's signature: no *Chain parameter, no bare
// uint64 parameter. This is H-4's literal text.
//
// - Clause (2) is a SHA on the view, and it is a PARTITION of the surface rather than a
// pattern match: every StateView method either appears on the written class-3 allow-list below,
// or its result list ENDS IN Availability. Nothing else is expressible. That is what makes it
// exact — not the observation that no method returns a lone scalar today, which was the earlier
// claim here and was a fact about the surface mistaken for a property of the rule.
//
// Its first two forms were both escapable and both were escaped in one arm
// each. Form one matched on the NAME containing "floor": `Anchor uint64` walked past it. Form
// two matched the SHAPE `NumOut==1 && Kind==Uint64`: `AnchorInt int64` and `AnchorErr
// (uint64, error)` walked past THAT, with the sole consumer rewired to read the scalar, and
// the suite stayed green. A rule with an open complement has unbounded re-spellings; a rule
// with a closed one has none.
//
// A three-valued `TrustFloor (uint64, Availability)` is PERMITTED, deliberately and not by
// oversight. A view that must answer Availability can say NoWitness, and a floor the box can
// decline to answer is not the wrong-accept vector §2.5 refutes — the vector is a floor the box
// is handed or invents. What that costs is stated in clause (3).
//
// - Clause (3) is the REAL GATE, and it is a VALUE check: provenView must answer
// (false, NoWitness). Forcing it to (true, Present) is RED. That is the one that proves the box
// cannot be handed, or invent, a floor — and it pins ONE NAMED METHOD, PrunedTolerated. So a
// future three-valued scalar added under clause (2) would carry no value pin of its own until
// someone adds one. That is the residual, and it is why clause (2) is a partition: the allow-list
// forces a new class-3 method to be a reviewed line rather than a quiet addition.
//
// ABLATION: force provenView.PrunedTolerated to (true, Present) ⇒ RED on clause (3); add `Anchor
// uint64`, `AnchorInt int64` or `AnchorErr (uint64, error)` to StateView ⇒ RED on clause (2); give
// ValidateCommitV5 a uint64 parameter ⇒ RED on clause (1). SOURCE GATE: clauses (1) and (2) only —
// they read the StateView TYPE and the ValidateCommitV5 FUNC VALUE by reflection, so they see result
// and parameter TYPES and arity, and nothing about behaviour or intent. Clause (3) is a runtime
// call, not a source read. RUNTIME GATE: clause (3) above; TestColdAuditor_RefusesPrunedBlocks,
// which drives an actual pruned block through the composition over the box's view and watches it not
// Accept; and the node-side pruned tests (prune_test.go), which keep liveView's answer equal to the
// node's own rule.
func TestColdAuditor_NoTrustFloorOnTheContractSurface(t *testing.T) {
	f := buildStructFixture(t)
	src := newProverSource(t, f.c)
	b := f.mkBlock(t, nil)
	assertBoxAccepts(t, boxOver(t, f, src), b, structWitnessFor(t, f, src, b))

	// (1) The composition takes no *Chain receiver and no floor argument. ValidateCommitV5 is a
	// package function, so "no receiver" is structural; the arguments are checked by type.
	ft := reflect.TypeOf(ValidateCommitV5)
	if ft.NumIn() != 2 {
		t.Fatalf("H-4: ValidateCommitV5 must take exactly (StateView, *Block); got %d parameters", ft.NumIn())
	}
	chainPtr := reflect.TypeOf((*Chain)(nil))
	for i := 0; i < ft.NumIn(); i++ {
		in := ft.In(i)
		if in == chainPtr {
			t.Fatalf("H-4: ValidateCommitV5 parameter %d is *Chain — the composition must not take the "+
				"node it is supposed to be independent of", i)
		}
		if in.Kind() == reflect.Uint64 {
			t.Fatalf("H-4: ValidateCommitV5 parameter %d is a bare uint64 — a caller-supplied height or "+
				"floor is exactly the wrong-accept vector §2.5 refutes. TWO DIFFERENT QUANTITIES ARE "+
				"CALLED FLOOR HERE AND BOTH ARE BARRED: the pruned-TRUST floor (PrunedTolerated), which a "+
				"caller RAISES to make the reader skip proof verification; and the ERA floor (M2, "+
				"v5EraFloorAt inside P8), which a caller LOWERS to re-admit cross-network slash evidence. "+
				"Both are wrong-accept in the caller-supplied direction, so both are derived from the "+
				"StateView and neither is ever a parameter", i)
		}
		if in.Kind() == reflect.Func {
			t.Fatalf("H-4: ValidateCommitV5 parameter %d is a func — a caller-supplied SUPPLIER of a "+
				"verifier fact (an era floor, a trust floor, a clock) is the same wrong-accept vector as "+
				"the bare uint64 above, one indirection further out", i)
		}
	}

	// (2) EVERY StateView method is either a listed class-3 read or answers three-valued. A method
	// outside both is, by shape, a value the composition must take on faith with no way for the view
	// to say it has no witness for it — which is the floor's shape whatever it is named.
	avType := reflect.TypeOf(Availability(0))
	svt := reflect.TypeOf((*StateView)(nil)).Elem()
	for i := 0; i < svt.NumMethod(); i++ {
		m := svt.Method(i)
		if why, listed := stateViewClass3[m.Name]; listed {
			if why == "" {
				t.Fatalf("H-4: stateViewClass3[%q] has no reason. The allow-list is the reviewed half of "+
					"this gate; an entry without a written reason is the excuse row all over again.", m.Name)
			}
			continue
		}
		n := m.Type.NumOut()
		if n == 0 || m.Type.Out(n-1) != avType {
			t.Fatalf("H-4: StateView.%s is neither on the class-3 allow-list nor three-valued (its result "+
				"list does not end in Availability). A raised floor makes the reader SKIP space-time "+
				"re-verification for every block under it (chain.go's pruned leg), so a view must always be "+
				"able to answer NoWitness rather than hand back a value it cannot vouch for. Either answer "+
				"the question three-valued, or add %s to stateViewClass3 with the reason it is the box's "+
				"OWN and never witnessed.", m.Name, m.Name)
		}
	}

	// (3) The box's view answers the pruned-tolerance question with NoWitness — it has no floor and
	// cannot be given one — while the node's view answers its own rule.
	if ok, av := (boxOver(t, f, src)).view().PrunedTolerated(1); ok || av != NoWitness {
		t.Fatalf("H-4: provenView must answer (false, NoWitness); got (%v, %s)", ok, av)
	}
	floor := f.c.trustFloor()
	if ok, av := (liveView{f.c}).PrunedTolerated(floor); ok || av != Present {
		t.Fatalf("liveView must NOT tolerate a pruned block AT its own floor; got (%v, %s)", ok, av)
	}
	if floor > 0 {
		if ok, av := (liveView{f.c}).PrunedTolerated(floor - 1); !ok || av != Present {
			t.Fatalf("liveView must tolerate a pruned block strictly BELOW its own floor; got (%v, %s)", ok, av)
		}
	}
}

// TestColdAuditor_TheKnobIsGoneFromTheTypeSystem pins the two deletions names, so a
// re-introduction is a reviewed event rather than a quiet one. RecoveryDirective.Heights and
// LiveFollower were knobs the recompute cannot honour: a box that can be TOLD to proceed past an
// ambiguous boundary is not a cold auditor, and a box that carries the flag is one flip from not
// being one.
//
// ABLATION: re-add a Recovery field to BoxConfig, or a bool field to Box, or a third parameter to
// (*Box).Validate ⇒ RED.
// SOURCE GATE: none — reflection over the BoxConfig and Box TYPES and the (*Box).Validate METHOD
// VALUE, so it sees field names, types and arity only. RUNTIME GATE:
// TestColdAuditor_StallsUnconditionallyAtARecoveryBoundary and
// TestColdAuditor_TheBoundaryPostureIsThePositionOfTheBoxNotTheClaimOfTheBlock, which drive the
// boundary at the door and watch the stall fire with no input able to lift it, and
// TestRecoveryBoundaryDecision_StallsUnconditionally on the policy unit itself.
func TestColdAuditor_TheKnobIsGoneFromTheTypeSystem(t *testing.T) {
	f := buildStructFixture(t)
	src := newProverSource(t, f.c)
	b := f.mkBlock(t, nil)
	assertBoxAccepts(t, boxOver(t, f, src), b, structWitnessFor(t, f, src, b))

	// BoxConfig carries ONLY box-owned TRUST ANCHORS, each of which can make the box refuse MORE
	// and can never make it accept where the node rejects. Any other field is a knob.
	//
	// The list is named rather than counted so a new field cannot ride in on an arithmetic edit;
	// every entry states the direction argument that makes it an anchor and not a knob.
	//
	//	BudgetBytes a CEILING. Lowering it stalls more blocks; raising it stalls fewer, but the
	//	 composition still has to accept every one. Never widening.
	//	ChainID the NETWORK the box audits. A wrong value makes every era-4 signature fail to
	//	 verify, so the box stalls; a right value makes it agree with the node. There is
	//	 no value that makes an invalid block valid. It must be config because the box
	//	 cannot derive it: the parent block does not carry the genesis hash and the
	//	 config-bearing chain holds no blocks on the deployment target (the fold-file
	//	 pin denies `blocks` by name for exactly that reason).
	//
	//	KeyCache a CACHE of proven frozen-key reads (FrozenKeyCache), opaque to the driver: its only
	//	 constructor is empty and only the box fills it, from reads it Resolved. Membership is
	//	 keyed by the parent's PROVEN epochKeyRoot, which fixes the id set, and every key is
	//	 re-checked against its id on use. nil is no cache. No value of it changes a verdict;
	//	 the worst it can be is empty.
	//
	// What this pin exists to keep out is the RECOVERY DIRECTIVE: a field that could tell the
	// box to PROCEED past an ambiguous boundary. That is the widening direction and no entry
	// above is in it.
	anchors := map[string]bool{"BudgetBytes": true, "ChainID": true, "KeyCache": true}
	ct := reflect.TypeOf(BoxConfig{})
	for i := 0; i < ct.NumField(); i++ {
		if !anchors[ct.Field(i).Name] {
			t.Fatalf("BoxConfig carries %q, which is not one of the box-owned trust anchors %v. "+
				"A project decision deleted the recovery directive: the stall is unconditional. A new "+
				"field is admissible ONLY if a wrong value makes the box refuse MORE, never accept "+
				"more — state that argument here or delete the field.", ct.Field(i).Name, anchors)
		}
	}
	if ct.NumField() != len(anchors) {
		t.Fatalf("BoxConfig has %d field(s), the anchor list names %d — the list is stale", ct.NumField(), len(anchors))
	}
	// The box holds no boolean it could be flipped on. LiveFollower was one.
	bt := reflect.TypeOf(Box{})
	for i := 0; i < bt.NumField(); i++ {
		if bt.Field(i).Type.Kind() == reflect.Bool {
			t.Fatalf("Box carries a bool field %q. LiveFollower was a bool, and a cold auditor with a "+
				"mode flag is one flip from not being one.", bt.Field(i).Name)
		}
	}
	// (*Box).Validate takes (Block, StateRootWitness) — no directive, no floor, no authorization.
	// It is now the ONLY entry that yields a verdict: Chain.WitnessValidateV5, which used to take
	// the directive as a third parameter, is deleted, so the knob has nowhere left to be passed.
	mt := reflect.TypeOf((*Box).Validate)
	if mt.NumIn() != 3 { // receiver + 2
		t.Fatalf("(*Box).Validate must take (b Block, w StateRootWitness); got %d parameters including "+
			"the receiver — a third parameter is where a recovery authorization would come back", mt.NumIn())
	}
	if mt.In(1) != reflect.TypeOf(Block{}) || mt.In(2) != reflect.TypeOf(StateRootWitness{}) {
		t.Fatalf("(*Box).Validate's parameter types drifted: (%s, %s)", mt.In(1), mt.In(2))
	}
}
