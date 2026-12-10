package chain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"sort"
	"strings"
	"testing"
)

// ============================================================================= THE STAGE-COVER
// GATE — the composition covers every node validity stage (teeth)
// =============================================================================
//
// WHY. A hand-copied v5 stage table drifts: ValidateProposal gained validateIssuerKeys
// (v5-ONLY) and a sixth P5 clause, and a composition built from a stale copy had neither — a validity rule the node
// enforces today, silently dropped from the path that replaces it. This gate DERIVES the node's
// stage list from ValidateProposal / ValidateCommit / requireQuorumStack by AST walk and
// asserts the nodeStages table (validate_v5.go) and the composition cover it.
//
// THE HONEST BOUND. Four arms, and they are NOT a completeness proof:
// - arm A DERIVES cover for the stages that are error-returning CALLS (14 of 24);
// - arm B is a CHANGE DETECTOR (a body digest) over the three functions whose INLINE predicates
// And stage ORDER the composition mirrors by hand (P1–P5, Q1–Q2 live there);
// - arm C is the reverse cover (no invented stage in the composition);
// - arm D is the fixture's non-vacuity, and it runs FIRST: a v2 fixture makes A–C vacuous.
//
// Neither arm sees an inline predicate change INSIDE a called stage (a new clause inside
// validateBondRegs). The composition MIRRORS those bodies over StateView rather than calling them
// (they are *Chain methods), so the mirrored bodies are inside the bound too. That is
// BOUNDED, not closed.
//
// SOURCE GATE — all of A, B, C read the project's own.go source (parsed comment-free: a
// `c.<x>` in prose is not a call). They see names, order and text, never behaviour.
// RUNTIME GATE: TestIssuerKeysOnlyBlockParity and TestLegacyRepLegOracle
// (floorbox_structure_gate_test.go) drive the stages the drift actually hit.

// nodeStageFiles are the files the node's stage list is derived over arm A step 1. A stage
// that moves to another file must be added here, or arm A reddens on the missing FuncDecl —
// that is the intended failure.
var nodeStageFiles = []string{"chain.go", "era3validity.go", "issuerkey.go", "carrier.go", "versionfloor.go", "publishkey.go"}

// compositionFiles are the files the composition's calls are derived over. The composition index
// is built over these PLUS nodeStageFiles, so the one DIRECT call into the node's files
// (validateCarrier, receiverless) resolves; a composition function shadowing a node name would
// redden parseIndex's duplicate check.
var compositionFiles = []string{"validate_v5.go", "validate_v5_predicates.go", "validate_v5_quorum.go"}

func compositionIndex(t *testing.T) funcIndex {
	t.Helper()
	return parseIndex(t, append(append([]string(nil), compositionFiles...), nodeStageFiles...))
}

// compositionHelpers are the error-returning functions the composition calls that are NOT stage
// mirrors: the mirrors of node helpers that return a bool/int/map (and so are not stages by the
// arm-A rule), the two box-owned steps 0/0b, the scalar decoders, and stall. Arm C admits a
// composition call iff it is a stage mirror, one of these, or the proposal entry itself. Each
// entry names the node function it mirrors ("" for a utility with no node analogue), and arm C
// asserts the named node function EXISTS in the node files — so a renamed node helper reddens.
var compositionHelpers = []struct{ helper, node, why string }{
	{"ValidateProposalV5", "ValidateProposal", "the proposal entry, called by ValidateCommitV5 "},
	{"v5VersionPartition", "", "step 0: the L1 version partition (box-owned scope; node: no-op)"},
	{"v5CheckBudget", "", "step 0b: the frame budget (box-owned; node: unlimited)"},
	{"stall", "", "the named-read stall constructor"},
	{"v5ScalarBool", "", "committed scalar decoder"},
	{"v5ScalarUint64", "", "committed scalar decoder"},
	{"v5HandedOff", "handedOff", "the young→mature handoff, read from committed latch scalars"},
	{"v5MatureEpochRegime", "epochsEnabled", "the (epochsEnabled && matureEpoch) regime selector"},
	{"v5EffectiveEpochSet", "effectiveEpochSet", "the substitution rule, IN the composition"},
	{"v5AttesterQualifiedAt", "attesterQualifiedAt", "the attester filter, both modes"},
	{"v5ValidateEntry", "ValidateEntry", "the per-entry rule inside the P9 loop"},
	{"v5EraActive", "era3Active", "era3Active / era4Active"},
	{"v5EraFloorAt", "MintVersion", "the ERA FLOOR at a height — MintVersion over a StateView (M2). It is not an invented stage: P8 refuses evidence below the floor on the node too, and both derivations are driven equal by TestTheTwoEraFloorDerivationsAgree"},
	{"v5RecentBondRegNonces", "recentBondRegNonces", "the bounded header-window nonces"},
	{"v5RegGateActive", "regGateActive", "the gate activation"},
	{"v5RestoresHeldStanding", "restoresHeldStanding", "the  R-interval exemption"},
	{"v5ValidatorSetSize", "validatorSetSize", "N for the Byzantine threshold"},
	{"v5RequiredQuorum", "RequiredQuorum", "Q1's count floor by regime (the row Q1 carries Node \"\" because RequiredQuorum returns int, not error, so arm A cannot derive it; this row is what makes pin its body)"},
	{"v5MatureNow", "matureNow", "the objective maturity metric"},
}

// ---------------------------------------------------------------------------
// The shared AST machinery
// ---------------------------------------------------------------------------

type funcIndex struct {
	fset  *token.FileSet
	decls map[string]*ast.FuncDecl // package-level FuncDecls by name (methods and functions)
}

func parseIndex(t *testing.T, files []string) funcIndex {
	t.Helper()
	idx := funcIndex{fset: token.NewFileSet(), decls: map[string]*ast.FuncDecl{}}
	for _, f := range files {
		af, err := parser.ParseFile(idx.fset, f, nil, 0) // no comments: a c.<x> in prose is not a call
		if err != nil {
			t.Fatalf("SOURCE GATE: parse %s: %v", f, err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if prev, dup := idx.decls[fd.Name.Name]; dup {
				// A method and a function may share a name only if one is not a *Chain member;
				// the stage functions are unique by name, so a collision is a real ambiguity.
				t.Fatalf("SOURCE GATE: %s declared twice (%s and %s) — the name-keyed derivation cannot tell them apart",
					fd.Name.Name, idx.fset.Position(prev.Pos()), idx.fset.Position(fd.Pos()))
			}
			idx.decls[fd.Name.Name] = fd
		}
	}
	return idx
}

// lastResultIsError is the arm-A stage rule: a call is a stage iff its callee's LAST result is
// the identifier `error`.
func lastResultIsError(fd *ast.FuncDecl) bool {
	if fd.Type.Results == nil || len(fd.Type.Results.List) == 0 {
		return false
	}
	last := fd.Type.Results.List[len(fd.Type.Results.List)-1]
	id, ok := last.Type.(*ast.Ident)
	return ok && id.Name == "error"
}

// calledStages returns, in source order, the names of the error-returning package-level
// functions called in body as `c.<name>(.)` or bare `<name>(.)`, with duplicates kept.
func (idx funcIndex) calledStages(body *ast.BlockStmt) []string {
	type hit struct {
		name string
		pos  token.Pos
	}
	var hits []hit
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			if x, ok := fn.X.(*ast.Ident); ok && x.Name == "c" {
				name = fn.Sel.Name
			}
		case *ast.Ident:
			name = fn.Name
		}
		if name == "" {
			return true
		}
		fd, ok := idx.decls[name]
		if !ok || !lastResultIsError(fd) {
			return true
		}
		hits = append(hits, hit{name, call.Pos()})
		return true
	})
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].pos < hits[j].pos })
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.name)
	}
	return out
}

// closure walks the transitive call closure from root under the same rule, returning every
// distinct stage reached (root excluded), in first-reached order.
func (idx funcIndex) closure(root string) []string {
	var out []string
	seen := map[string]bool{root: true}
	var walk func(name string)
	walk = func(name string) {
		fd := idx.decls[name]
		if fd == nil || fd.Body == nil {
			return
		}
		for _, callee := range idx.calledStages(fd.Body) {
			if seen[callee] {
				continue
			}
			seen[callee] = true
			out = append(out, callee)
			walk(callee)
		}
	}
	walk(root)
	return out
}

func distinctInOrder(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// requireV5Fixture is arm D as a PRECONDITION of arms A–C: the world every gate in this round
// reasons about must actually commit a v5 block and reach the composition. Forcing
// b.Version = BlockVersionRounds in the fixture must fail this, and with it A, B and C.
func requireV5Fixture(t *testing.T) {
	t.Helper()
	f := buildStructFixture(t)
	committed := f.c.Blocks(1)
	if len(committed) == 0 || committed[len(committed)-1].Version != BlockVersionWitnessable {
		t.Fatalf("SOURCE GATE: arm D — the fixture did not commit a v%d block; arms A–C would be vacuous", BlockVersionWitnessable)
	}
	assertHonestTwinAccepts(t, f.c, f.mkBlock(t, nil)) // arm D is the honest twin
}

// ---------------------------------------------------------------------------
// arm A — CALL COVER, derived, ordered, transitive
// ---------------------------------------------------------------------------

// TestStageCover_ArmA_DerivedCallCover derives the node's stage list and asserts nodeStages equals
// it — element for element, including order — then asserts the composition carries every row.
// Ablation: delete one stage call from the composition ⇒ RED.
// RUNTIME GATE: TestIssuerKeysOnlyBlockParity (the stage the drift dropped, driven).
func TestStageCover_ArmA_DerivedCallCover(t *testing.T) {
	requireV5Fixture(t)
	node := parseIndex(t, nodeStageFiles)
	comp := compositionIndex(t)

	for _, root := range []string{"ValidateProposal", "ValidateCommit", "requireQuorumStack"} {
		fd := node.decls[root]
		if fd == nil || fd.Recv == nil || !chainReceiver(fd.Recv.List[0].Type) {
			t.Fatalf("SOURCE GATE: root %s is not a *Chain method in %v", root, nodeStageFiles)
		}
	}

	// ---- the P section: ValidateProposal's direct stages, distinct, in order ----
	derivedP := distinctInOrder(node.calledStages(node.decls["ValidateProposal"].Body))
	if len(derivedP) < 9 {
		t.Fatalf("SOURCE GATE: arm A VACUOUS — derived only %d error-returning stages from ValidateProposal (floor 9): %v", len(derivedP), derivedP)
	}
	var tableP []string
	for _, row := range nodeStages {
		if strings.HasPrefix(row.ID, "P") && row.Node != "" {
			tableP = append(tableP, row.Node)
		}
	}
	tableP = distinctInOrder(tableP)
	if !equalStrings(derivedP, tableP) {
		t.Fatalf("SOURCE GATE: arm A — the node's ValidateProposal stage list (derived) differs from nodeStages (declared).\n"+
			"  derived:  %v\n  declared: %v\n"+
			"  The node's accept path changed. Re-derive the P-table (research §1), update the composition in\n"+
			"  validate_v5.go, then update nodeStages in the SAME commit.", derivedP, tableP)
	}

	// ---- the C section: ValidateCommit's call SITES, in order, duplicates kept ----
	derivedC := node.calledStages(node.decls["ValidateCommit"].Body)
	if len(derivedC) == 0 || derivedC[0] != "ValidateProposal" {
		t.Fatalf("SOURCE GATE: arm A — ValidateCommit's first stage must be ValidateProposal (C0); derived %v", derivedC)
	}
	var tableC []string
	for _, row := range nodeStages {
		if strings.HasPrefix(row.ID, "C") {
			tableC = append(tableC, row.Node)
		}
	}
	rest := derivedC[1:]
	if len(rest) < len(tableC) || !equalStrings(rest[:len(tableC)], tableC) {
		t.Fatalf("SOURCE GATE: arm A — ValidateCommit's stage sites (after ValidateProposal) do not start with nodeStages C1..C5.\n"+
			"  derived:  %v\n  declared: %v", rest, tableC)
	}
	// The era-1 leg (v1 only, unreachable for v5) may only re-use the C-row stages. Anything else
	// after the v2 branch is a stage the composition does not carry.
	cNames := map[string]bool{}
	for _, n := range tableC {
		cNames[n] = true
	}
	for _, n := range rest[len(tableC):] {
		if !cNames[n] {
			t.Fatalf("SOURCE GATE: arm A — ValidateCommit calls %s outside the C1..C5 rows (the era-1 leg may only re-use them); derived %v", n, rest)
		}
	}
	// Distinct error-returning stages reachable from ValidateCommit besides ValidateProposal.
	var besides []string
	for _, n := range node.closure("ValidateCommit") {
		if n != "ValidateProposal" && !contains(node.closure("ValidateProposal"), n) {
			besides = append(besides, n)
		}
	}
	if len(besides) < 5 {
		t.Fatalf("SOURCE GATE: arm A VACUOUS — only %d distinct stages reachable from ValidateCommit besides ValidateProposal (floor 5): %v", len(besides), besides)
	}

	// ---- the Q section: requireQuorumStack's nested stages ----
	derivedQ := distinctInOrder(node.calledStages(node.decls["requireQuorumStack"].Body))
	var tableQ []string
	for _, row := range nodeStages {
		if strings.HasPrefix(row.ID, "Q") && row.Node != "" {
			tableQ = append(tableQ, row.Node)
		}
	}
	if !equalStrings(derivedQ, tableQ) {
		t.Fatalf("SOURCE GATE: arm A — requireQuorumStack's stage list (derived) differs from nodeStages Q3/Q4.\n  derived: %v\n  declared: %v", derivedQ, tableQ)
	}

	// ---- transitive: each row's Nested equals the node function's derived nested closure ----
	var checkNested func(rows []nodeStage, path string)
	checkNested = func(rows []nodeStage, path string) {
		for _, row := range rows {
			if row.Node == "" {
				continue
			}
			want := make([]string, 0, len(row.Nested))
			for _, n := range row.Nested {
				want = append(want, n.Node)
			}
			got := distinctInOrder(node.calledStages(node.decls[row.Node].Body))
			if !equalStrings(got, want) {
				t.Fatalf("SOURCE GATE: arm A — %s%s (%s) reaches nested stages %v; nodeStages declares %v", path, row.ID, row.Node, got, want)
			}
			checkNested(row.Nested, path+row.ID+"/")
		}
	}
	checkNested(nodeStages, "")

	// ---- cover: every row is carried by the composition ----
	compReach := map[string]bool{}
	for _, n := range comp.closure("ValidateCommitV5") {
		compReach[n] = true
	}
	compReach["ValidateProposalV5"] = true
	var substituted []string
	var checkCover func(rows []nodeStage)
	checkCover = func(rows []nodeStage) {
		for _, row := range rows {
			switch {
			case row.Substituted != "":
				substituted = append(substituted, row.Node)
			case row.Mirror != "":
				if !compReach[row.Mirror] {
					t.Fatalf("SOURCE GATE: arm A COVER — node stage %s (%s) is not carried: the composition never calls its mirror %s "+
						"(transitively from ValidateCommitV5). A validity rule the node enforces is missing from the v5 path.",
						row.ID, row.Node, row.Mirror)
				}
			case row.Node != "":
				// A derived node stage with neither a mirror nor a substitution — only legal as the
				// nested internals of the substituted step.
				if row.Node != "postApplyRoots" {
					t.Fatalf("SOURCE GATE: arm A — nodeStages row %s (%s) has no Mirror and no Substituted", row.ID, row.Node)
				}
			}
			checkCover(row.Nested)
		}
	}
	checkCover(nodeStages)
	if ds := distinctInOrder(substituted); len(ds) != 1 || ds[0] != "validateEra3Roots" {
		t.Fatalf("SOURCE GATE: arm A — exactly ONE node stage may be substituted (validateEra3Roots → StateView.CommittedRoots); found %v. "+
			"A second substitution is a research-gated event, not a table edit.", ds)
	}
	if !callsViewMethod(comp.decls["ValidateProposalV5"].Body, "CommittedRoots") {
		t.Fatal("SOURCE GATE: arm A — ValidateProposalV5 does not call v.CommittedRoots(b): the substituted step is not wired")
	}
	if len(nodeStages) != 26 {
		t.Fatalf("SOURCE GATE: arm A — nodeStages has %d rows; the rule table has 26", len(nodeStages))
	}
}

func containsName(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func callsViewMethod(body *ast.BlockStmt, method string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "v" && sel.Sel.Name == method {
				found = true
			}
		}
		return true
	})
	return found
}

// ---------------------------------------------------------------------------
// arm B — BODY DIGEST, change detection over exactly three functions
// ---------------------------------------------------------------------------

// nodeAcceptPathDigest pins the comment-free bodies of ValidateProposal, ValidateCommit and
// requireQuorumStack — the three functions whose INLINE predicates (P1–P5, Q1–Q2) and stage
// ORDER the composition mirrors by hand. Widening it to the closure would redden on an
// error-message tweak inside validateBondRegs and be turned off within a month; that
// calibration is the, and its cost (an inline change INSIDE a called stage is unseen) is the
// stated bound.
// Re-pinned 2026-12-05 (hybrid signatures): ValidateProposal's proposer check gained the pre-v5
// legacy Ed25519 arm (legacyEd) beside the hybrid verify. For a v5 block legacyEd is false and
// keyWidthOK admits the hybrid width only, so the v5 path is unchanged against ValidateProposalV5
// (P3), which is hybrid only; re-derived line by line, no mirror change.
// Re-pinned 2026-12-06 (publish keys merged onto the launch stack): the union of the beacon's
// accept-path changes and validatePublishKeys with its P5 clause; mirrors re-derived above.
// Re-pinned 2026-12-08 (a trusted network names its validator): ValidateProposal's legacy P4a
// attribution renders a *ForeignProposerError, ahead of the rep message, when the proposer is not
// Config.SoleProposer; the verdict comes from proposerQualifiedAt, which refuses that proposer off
// objective. v5RequireProposerQualified's legacy branch re-derived to match: the same refusal, the
// same error, checked first. ValidateCommit and requireQuorumStack are unchanged.
const nodeAcceptPathDigest = "d09c8f40589a2016b60d52c3584c49ba384d77c92de413bc439ba492e9e66cad"

// TestStageCover_ArmB_NodeBodyDigest is a CHANGE DETECTOR, not a cover proof.
// Ablation: add `&& true` to the P5 clause chain in ValidateProposal ⇒ RED.
// RUNTIME GATE: TestIssuerKeysOnlyBlockParity (the P5 clause, driven).
func TestStageCover_ArmB_NodeBodyDigest(t *testing.T) {
	requireV5Fixture(t)
	node := parseIndex(t, nodeStageFiles)
	got := nodeBodyDigest(t, node, "ValidateProposal", "ValidateCommit", "requireQuorumStack")
	if got != nodeAcceptPathDigest {
		t.Fatalf("SOURCE GATE: arm B — the comment-free bodies of ValidateProposal + ValidateCommit + requireQuorumStack "+
			"hash to %s, pinned %s.\n"+
			"  The node's accept path changed — re-derive the P-table (FLOORBOX-STRUCTURE-P-TABLE-DRIFT-DELTA-CERTIFICATION "+
			"§1), update the composition (core/chain/validate_v5.go and its mirrors), then update this digest in the SAME commit.",
			got, nodeAcceptPathDigest)
	}
}

func nodeBodyDigest(t *testing.T, idx funcIndex, names ...string) string {
	t.Helper()
	h := sha256.New()
	for _, name := range names {
		fd := idx.decls[name]
		if fd == nil {
			t.Fatalf("SOURCE GATE: arm B — %s not found in %v", name, nodeStageFiles)
		}
		var buf strings.Builder
		if err := printer.Fprint(&buf, idx.fset, fd.Body); err != nil {
			t.Fatalf("SOURCE GATE: arm B — print %s: %v", name, err)
		}
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write([]byte(buf.String()))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ---------------------------------------------------------------------------
// arm C — REVERSE COVER
// ---------------------------------------------------------------------------

// TestStageCover_ArmC_ReverseCover: every error-returning call the composition makes, transitively
// from ValidateCommitV5, is a stage mirror in nodeStages, a listed helper mirror of a node function
// that exists, or the proposal entry. Ablation: add an invented stage call ⇒ RED.
// RUNTIME GATE: TestLegacyRepLegOracle (an invented stage that refuses would break parity).
func TestStageCover_ArmC_ReverseCover(t *testing.T) {
	requireV5Fixture(t)
	node := parseIndex(t, nodeStageFiles)
	comp := compositionIndex(t)

	admitted := map[string]string{}
	var collect func(rows []nodeStage)
	collect = func(rows []nodeStage) {
		for _, row := range rows {
			if row.Mirror != "" {
				admitted[row.Mirror] = "stage mirror of " + row.Node
			}
			collect(row.Nested)
		}
	}
	collect(nodeStages)
	for _, h := range compositionHelpers {
		if h.node != "" {
			if _, ok := node.decls[h.node]; !ok {
				t.Fatalf("SOURCE GATE: arm C — helper %s claims to mirror node function %s, which does not exist in %v", h.helper, h.node, nodeStageFiles)
			}
		}
		admitted[h.helper] = h.why
	}
	reached := comp.closure("ValidateCommitV5")
	if len(reached) < 20 {
		t.Fatalf("SOURCE GATE: arm C VACUOUS — only %d error-returning calls reachable from ValidateCommitV5: %v", len(reached), reached)
	}
	for _, name := range reached {
		if _, ok := admitted[name]; !ok {
			t.Fatalf("SOURCE GATE: arm C — the composition calls %s, which is neither a stage mirror in nodeStages nor a listed "+
				"helper (compositionHelpers). An INVENTED stage would make the box refuse where the node accepts — legal by the "+
				"implication, but it is not the node's rule and it is not in the table. Name it or remove it.", name)
		}
	}
}

// ---------------------------------------------------------------------------
// PER-ROW NODE-BODY DIGESTS (§3.1, option (2))
// ---------------------------------------------------------------------------

// nodeBodyDigests pins the sha256 of the comment-free body of EVERY node function that nodeStages
// (validate_v5.go) or compositionHelpers names as mirrored by the composition — the ~34 bodies
// arm B's three-function scope does not see. One digest per node function; the failure names
// every table row that mirrors it, so a red says exactly which mirror to re-derive.
//
// THE SAME-COMMIT RULE. A change inside any of these bodies is an accept-path change for a v5
// block that the composition does NOT carry until its mirror is re-derived. The correct action on
// a red is: re-derive the named mirror against the new body line by line, then update the digest
// in the SAME commit. Updating the digest alone is the era-keyed consensus-rule split this gate
// exists to catch (re-scoped 2026-09-08 to "~34 bodies covered by nothing").
//
// The table lives here, beside arm B's digest, not in the production nodeStages table: a
// production table carries no test pins, and the attribution the research asked for is
// preserved because the gate names the rows.
var nodeBodyDigests = map[string]string{
	"admitAdvisory":              "fcf57befb907d0e6d87c85df06bfddfedd20d2bc325d1db2abb71c00141c8952",
	"validateVersionFloor":       "6676aa0ede6c5f5ec26537cb5344e970f952ba4905a8fa5bce7d8d1438f19219",
	"ValidateEntry":              "7a94f041b9bd91c48b15db814fa7a0b20759768821ab5dbe6e6d9527d99e6841", // 2026-12-06 token binding: the token rule takes this chain's ID (c.ChainID()), as v5ValidateEntry takes the view's (v.Head().ChainID)
	"RequiredQuorum":             "c3a413ba707abae6cfdd40806fe5c195a79a2c4a7e4fa2939d8ee1cb92257454",
	"ValidateProposal":           "283fe160d2704857631d793eded10a7c243199cdbd665f7ebaf5ca4047eea6b5", // 2026-12-08 the named validator: the legacy P4a attribution names a proposer other than Config.SoleProposer (ForeignProposerError), as v5RequireProposerQualified's legacy branch
	"attesterQualifiedAt":        "fd5de208dcecba70d1fcaf32172ef185c20b12020413ba7fff0ddd04fef3723f",
	"collectQuorumSigs":          "b2c47034354382e9e07510c316fb9d3620945044e74272398c111f534e13843e", // 2026-12-05 hybrid: keyWidthOK(v5) = hybrid width, as v5CollectQuorumSigs
	"effectiveEpochSet":          "3146481d4f796a2d11f491112c5e7abe25cb4617020a000ca9c66d568de4b958", // 2026-12-06 the 4 Dec rule: the recovery re-base is counted (countedWeights), as v5EffectiveEpochSet
	"epochsEnabled":              "d60a5734d37abe1722fcc7f4dc6f42a510eaa6bd04d56b0ab4975fa48ed50f18",
	"era3Active":                 "883666c754351a281949e98123de50205e93d7114e02ea4226e56448cc8206d2",
	"handedOff":                  "07e38df939a4eadebcb2decd5d90589fe3b8d409502125fb677a17aea77a53b1",
	"MintVersion":                "3ab4343e9609983702264795731dda4380c085a38767ea43f0ed5f6fd1287ada",
	"matureNow":                  "f82c242948dcc95294e763833413d96926ace7d7f5fcb448a359c3a08e08e75f",
	"postApplyRoots":             "cf7fec5d6d0ec420f664095e1352cf3b1700998284b23b3cae8137874ba2d531",
	"recentBondRegNonces":        "ba7a00623b0f6c0d94b95b73921a0e91f66b983d2f4d42e29cd779a46d42454d",
	"regGateActive":              "4d369be6273149966e31991f923749eef5d1b2162b0d865f78a10ed4a0a5ee72",
	"requireDeMatureSuperQuorum": "2bba32adb174f2b73baf7499273e84ca964ce0e688b5888a9cd0281196e1bd26", // 2026-12-06 the 4 Dec rule: the live bonded weight is counted (countedWeights) on v5, as v5RequireDeMatureSuperQuorum
	"requireEpochWeightQuorum":   "11ea038dd07b4b1a3bf05f9b744b6e4dbddebdf199d2617f552abcb5bb5c7982",
	"requireProposerPrepare":     "bac6ab02cdbaf5dda5b8af8f68d251c9e31e1c870b4210d002dab9d64bb8313b",
	"requireQuorumStack":         "b5553c3f61494bdd91506782f56bd25ddb778a7bf522eee10dd6af7932633138",
	"restoresHeldStanding":       "1dd120f427f6eb4c3f93103afa61770b4bf2f03153c5bfc97596d04e1263d499",
	"validateBondReg":            "71d9f5c78563f9c8f1d40d72e0ffa8ff85eb316967cfade3548d7fce9637c509", // 2026-12-05 hybrid: legacy arm below v5; v5 is hybrid only, as v5ValidateBondReg
	"validateBondRegWindow":      "324bfb60afe18c94c035887c697dc1e0cf07563d7bd6cd028508266527418ce8",
	"validateBondRegs":           "0dbf575cb4fcda21ed6ed45aa7271ee6e8fd5e60608d8b7e02e812951276d6a7",
	"validateCarrier":            "1ff6f525e43cd85e07fb7461cb1128a6788e5eca60268deaa882b9a9d8644c94", // 2026-12-05 (b2): refuses an entry still named by id, since every caller resolves the carrier against its frozen key set first; P12 IS validateCarrier (one function, four callers), so the mirror moves with it
	"validateEra3Roots":          "a7ec421d2ea91224cec48dc7cfe34f935908fdf0bc46d8e3dcbd8addf6823b92",
	"validateEra3Version":        "1ff98cdc43e91fb10dc080c41a0c788beb6b8ddc06a87461a7fceea55fe4dc0b",
	"validateEra4Version":        "9a1a52aa6d4d5182afddeae6b3b3da3fb6b1b93e1a517b6b026c687afd33edac",
	"validateIssuerKeys":         "7dc3c8cf2152278f91089dff4443040520d084ee5d025e208e5cb1a98f4eb19c",
	"validatePublishKeys":        "ba41dd82cdd7346629175eb21f6d20af3ca288f17fe07a3c6c57ec741dd873f1", // shared checkPublishKeys over the node's maps, as v5ValidatePublishKeys over a StateView
	"validateSlashes":            "3a15ba218c1b3e7d2ff7add9b42daabe178972c2598b6723ea4d56a53de6bd3a",
	"validateTakedowns":          "91c8ced391b2d4ee1e340de74e2b578c471510366433d937fe27253d6eb1fd6f", // 2026-12-06 token binding: the fee token is checked against this chain's ID, as v5ValidateTakedowns takes the view's
	"validatorSetSize":           "393c775422214e528015d9833602d1ee7b6a58e4e5da45c2f339d604f4aae919",
}

// TestPerRowNodeBodyDigests: every node function named by a nodeStages row (transitively) or
// by a compositionHelpers entry has a pinned digest, the digest matches, and there are at least 24
// of them (so nobody empties the table). Ablation: add `&& true` to a clause inside
// validateBondRegs ⇒ RED naming P7 / v5ValidateBondRegs.
// SOURCE GATE: a body digest is a CHANGE DETECTOR, not a cover proof. RUNTIME GATE:
// TestV4V5ParityOracle (the v4 bodies against the v5 mirrors across the regimes).
func TestPerRowNodeBodyDigests(t *testing.T) {
	requireV5Fixture(t)
	node := parseIndex(t, nodeStageFiles)

	// node function → the rows / helpers that mirror it.
	mirroredBy := map[string][]string{}
	var collect func(rows []nodeStage, path string)
	collect = func(rows []nodeStage, path string) {
		for _, row := range rows {
			label := path + row.ID
			if row.ID == "" {
				label = path + "nested:" + row.Node
			}
			if row.Node != "" {
				what := row.Mirror
				if row.Substituted != "" {
					what = "substituted → StateView.CommittedRoots"
				}
				mirroredBy[row.Node] = append(mirroredBy[row.Node], label+" ("+what+")")
			}
			collect(row.Nested, label+"/")
		}
	}
	collect(nodeStages, "")
	for _, h := range compositionHelpers {
		if h.node != "" {
			mirroredBy[h.node] = append(mirroredBy[h.node], "helper "+h.helper)
		}
	}

	var names []string
	for n := range mirroredBy {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) < 24 {
		t.Fatalf("SOURCE GATE: VACUOUS — only %d mirrored node functions derived from nodeStages + compositionHelpers (floor 24)", len(names))
	}
	var problems []string
	for _, n := range names {
		got := nodeBodyDigest(t, node, n)
		want, pinned := nodeBodyDigests[n]
		switch {
		case !pinned:
			problems = append(problems, fmt.Sprintf("  %s: NOT PINNED — mirrored by %v; add\n      %q: %q,", n, mirroredBy[n], n, got))
		case got != want:
			problems = append(problems, fmt.Sprintf("  %s: body CHANGED — hashes to %s, pinned %s; mirrored by %v", n, got[:16], want[:16], mirroredBy[n]))
		}
	}
	for n := range nodeBodyDigests {
		if _, ok := mirroredBy[n]; !ok {
			problems = append(problems, fmt.Sprintf("  %s: pinned but no nodeStages row or compositionHelpers entry mirrors it — delete the pin or restore the row", n))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("SOURCE GATE: — a node body the composition MIRRORS changed (or is unpinned):\n%s\n\n"+
			"  Re-derive the named mirror(s) against the new body line by line (P-table delta research §1;\n"+
			"  composed-diff research §3.1), then update nodeBodyDigests in the SAME commit. Updating the\n"+
			"  digest alone splits the v5 accept path from the v2/v4 path — the era-keyed consensus-rule split\n"+
			"  names.", strings.Join(problems, "\n"))
	}
}
