package chain

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// =============================================================================
// THE VERIFIER-INVENTORY GATE
// =============================================================================
//
// The retired weight term hid at a THIRD
// verify site: `blockWeight` verified attestations against the BARE block hash while every
// production attestation has signed consensusSigBytes(phase, round, hash) since; the term was
// identically 0 for 18 days and nobody saw it, because the only fixtures that exercised it were
// era-1.
//
// THE RULE the pin encodes (the own words): a domain-separation change is a property of the
// SCHEME — every verifier moves together, or the missed one silently rejects every valid signature
// and the path it guards goes dead. So: no attestation is verified in non-test core/chain outside
// `verifyAtt` (the one era-aware verifier) and the era-1-gated `signedBlock`.
//
// FORM CHOSEN (the task offered two): the allowlist NAMES `blockWeight` with a
// MUST-BE-DELETE tombstone and the walk asserts the tombstoned site is GONE. Reason: with the
// alternative form (site simply absent from the allowlist), the RED on main reads as "unclassified
// site" — the same message a NEW bare-hash site would produce, so it could be greened by
// adding an allowlist row: the widening reflex. With the
// tombstone the RED on main names the deletion owed, and after T the tombstone row stays as the
// permanent record that this site may never return. RED now; GREEN after `blockWeight` is deleted
// with no allowlist edit.
//
// SOURCE GATE: this file walks the non-test.go source of core/chain AND core/node with go/ast,
// resolving core/hybridsig by import path. It sees call sites and enclosing function names, not
// behaviour. RUNTIME GATE: TestEra2CertificateAcceptedByEveryEra2Verifier (below) drives one
// genuine era-2 certificate through every attestation verifier this allowlist marks
// era-2-reachable.

// o3tVerifyClass classifies one hybridsig.Verify site.
type o3tVerifyClass string

const (
	o3tClassAttestation        o3tVerifyClass = "attestation"           // MUST be verifyAtt or signedBlock
	o3tClassProposerSig        o3tVerifyClass = "proposer-sig"          // bare hash IS the proposer scheme
	o3tClassBondRegSig         o3tVerifyClass = "bondreg-sig"           // r.signingBytes(nonce)
	o3tClassBondInitSig        o3tVerifyClass = "bondinit-sig"          // e.signingBytes(chainID)
	o3tClassIssuerKeySig       o3tVerifyClass = "issuerkey-sig"         // issuerKeyRegMsg(...)
	o3tClassCuratorSig         o3tVerifyClass = "curator-sig"           // TakedownSigBytes(chainID, op, root)
	o3tClassEndorsementSig     o3tVerifyClass = "endorsement-sig"       // endorsementMsg(chainID, EntryHash(e))
	o3tClassPublishKeySig      o3tVerifyClass = "publishkey-sig"        // publishKeyRegMsg(chainID, key)
	o3tClassRoundChangeSig     o3tVerifyClass = "roundchange-sig"       // core/node: the view-change envelope, rc.sigBytes
	o3tClassRelayOpenSig       o3tVerifyClass = "relay-open-sig"        // core/node: the relay-open commitment
	o3tClassDeliverySessionSig o3tVerifyClass = "delivery-session-sig"  // the durable fetcher's signature over the delivery session open/fund commitment
	o3tClassAttestationBare    o3tVerifyClass = "attestation-bare-hash" // the defect class
	o3tMustBeDeletedByTMarker                 = "MUST-BE-DELETE"
)

// o3tVerifyPackages is the set of packages the walk covers, keyed by the package clause the walk
// reads from each file, with the directory relative to THIS test's cwd (core/chain). The pin
// covered core/chain only; core/node is the other package that verifies consensus-adjacent
// signatures, and a bare-hash attestation pre-check added there would be the fourth site with no
// pin.
var o3tVerifyPackages = map[string]string{"chain": ".", "node": "../node"}

// o3tVerifySite keys one allowlist row: (package clause, file, enclosing function).
type o3tVerifySite struct {
	Pkg  string // package clause of the file ("chain" or "node")
	File string // base name of the non-test file
	Func string // enclosing FuncDecl name (receiver-less form)
}

func (s o3tVerifySite) String() string { return s.Pkg + "/" + s.File }

// o3tVerifyRow is one classified allowlist row. Count is the number of hybridsig.Verify calls the
// walk must find inside that function; Classes lists each call's class in source order.
type o3tVerifyRow struct {
	Count   int
	Classes []o3tVerifyClass
	Why     string
	Marker  string // "" or o3tMustBeDeletedByTMarker
}

// o3tVerifyAllowlist is the CLASSIFIED inventory table, re-enumerated from the code — the research
// was read; PR added carrier.go since, plus the two core/node sites classified 2026-09-04.
var o3tVerifyAllowlist = map[o3tVerifySite]o3tVerifyRow{
	{"chain", "chain.go", "verifyAtt"}: {Count: 5, Classes: []o3tVerifyClass{o3tClassAttestation, o3tClassAttestation, o3tClassAttestation, o3tClassAttestation, o3tClassAttestation},
		Why: "THE era-aware attestation verifier, now THREE arms: era-1 (a.Round == 0 guard, bare hash), era-2 (consensusSigBytes(phase, round, h)) and era-4 (consensusSigBytesV5(chainID, phase, height, round, h)). The third arm is the dispatcher EXTENDED, which is the shape the pin demands: a fourth bare-hash verifier elsewhere would still be a new site. Every attestation verify in the package routes here except signedBlock's era-1-only arm. Five calls since the hybrid signatures: the era-1 and era-2 arms each verify their era's bare Ed25519 form (legacyEd) or the hybrid form; the era-4 arm is hybrid only."},
	{"chain", "equivocation.go", "signedBlock"}: {Count: 4, Classes: []o3tVerifyClass{o3tClassProposerSig, o3tClassProposerSig, o3tClassAttestation, o3tClassAttestation},
		Why: "era-1 evidence ONLY: reachable from CheckEquivocation only when both evidence blocks are < BlockVersionRounds; era-2 evidence goes through consensusSigScopes -> verifyAtt. Folding the attestation arm into verifyAtt touches the evidence path and is out of scope here. Each arm verifies its pre-v5 bare Ed25519 form (legacyEd) or the hybrid form, so each arm is two calls of the same class."},
	{"chain", "chain.go", "ValidateProposal"}: {Count: 2, Classes: []o3tVerifyClass{o3tClassProposerSig, o3tClassProposerSig},
		Why: "bare hash is the proposer scheme Two calls: the pre-v5 bare Ed25519 form (legacyEd) or the hybrid form."},
	{"chain", "chain.go", "validateStructural"}: {Count: 2, Classes: []o3tVerifyClass{o3tClassProposerSig, o3tClassProposerSig},
		Why: "bare hash is the proposer scheme (the Reload path; its attester loop uses verifyAtt — the first-site fix) Two calls: the pre-v5 bare Ed25519 form (legacyEd) or the hybrid form."},
	{"chain", "chain.go", "AppendGenesis"}: {Count: 2, Classes: []o3tVerifyClass{o3tClassProposerSig, o3tClassProposerSig},
		Why: "bare hash is the proposer scheme (genesis proposer) Two calls: the pre-v5 bare Ed25519 form (legacyEd) or the hybrid form."},
	{"chain", "chain.go", "validateBondReg"}: {Count: 2, Classes: []o3tVerifyClass{o3tClassBondRegSig, o3tClassBondRegSig},
		Why: "BondReg signature over r.signingBytes(nonce). Two calls: a registration in a pre-v5 block may carry its era's bare Ed25519 form (legacyEd); otherwise hybrid."},
	{"chain", "bondinit.go", "bondInitNext"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassBondInitSig},
		Why: "BondInit (stacked-plot initialization step) signature over e.signingBytes(chainID): a payload signature, like BondReg's, not an attestation"},
	{"chain", "issuerkey.go", "VerifyIssuerKeyReg"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassIssuerKeySig},
		Why: "IssuerKey registration signature over issuerKeyRegMsg(id, epoch, fp)"},
	{"chain", "publishkey.go", "checkPublishKeys"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassPublishKeySig},
		Why: "a publish-key registration's hybrid signature over publishKeyRegMsg(chainID, SHA-256(key)), domain silt/publish-key/v1; a payload signature, not an attestation. Shared by the node's validatePublishKeys and the floor box's v5ValidatePublishKeys"},
	{"chain", "endorse.go", "VerifyEndorsement"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassEndorsementSig},
		Why: "a token issuer's endorsement of a publish entry over endorsementMsg(chainID, EntryHash(e)), domain silt/endorse/v1; a payload signature, not an attestation. Shared by the node's ValidateEntry and the floor box's v5ValidateEntry (checkEndorsements), and by a publisher checking what it gathered"},
	{"chain", "curator.go", "verify"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassCuratorSig},
		Why: "a takedown curator's signature over TakedownSigBytes(chainID, op, root), domain-separated; shared by the node's validateTakedowns and the floor box's v5ValidateTakedowns"},
	// The era-4 (v5) accept composition MIRRORS the node's proposer-signature and bond-reg-signature
	// checks over StateView (floor-box structure round 1A, validate_v5.go). Same schemes, same
	// classes as the node sites they mirror; every ATTESTATION verify in the composition routes
	// through verifyAtt (v5CollectQuorumSigs, v5RequireProposerPrepare, validateCarrier).
	{"chain", "validate_v5.go", "ValidateProposalV5"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassProposerSig},
		Why: "bare hash is the proposer scheme (P3 of the v5 composition — the mirror of ValidateProposal's proposer check)"},
	{"chain", "validate_v5_quorum.go", "v5ValidateBondReg"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassBondRegSig},
		Why: "BondReg signature over r.signingBytes(nonce) (the v5 composition's mirror of validateBondReg)"},
	// The light client (13b) counts a head's AUTHOR toward its commit, as the chain's own anchor and
	// weight rules do (v5CountAnchorSupport, v5RequireEpochWeightQuorum): the author's bare-hash
	// signature over the head's computed hash. Every attestation it counts goes through verifyAtt.
	{"chain", "lightclient.go", "VerifyLaunchCommittedHead"}: {Count: 2, Classes: []o3tVerifyClass{o3tClassProposerSig, o3tClassProposerSig},
		Why: "bare hash is the proposer scheme (a light client counting the head's author, launch rule); attestations use verifyAtt Two calls: the pre-v5 bare Ed25519 form (legacyEd) or the hybrid form."},
	{"chain", "lightmature.go", "VerifyMatureCommittedHead"}: {Count: 2, Classes: []o3tVerifyClass{o3tClassProposerSig, o3tClassProposerSig},
		Why: "bare hash is the proposer scheme (a light client counting the head's author, epoch-weight rule); attestations use verifyAtt Two calls: the pre-v5 bare Ed25519 form (legacyEd) or the hybrid form."},
	{"chain", "floorbox_box_v5.go", "NewBox"}: {Count: 2, Classes: []o3tVerifyClass{o3tClassProposerSig, o3tClassProposerSig},
		Why: "the box's PARENT block's bare-hash ProposerSig over its own hash, checked once at construction (floor-box structure round 1A step 6: the head record is DERIVED from that parent; same proposer arithmetic as ValidateProposal, over the parent's hash). Not an attestation verify. Two calls: the pre-v5 bare Ed25519 form (legacyEd) or the hybrid form."},
	// core/node — neither site verifies an attestation.
	{"node", "rounds.go", "verifyRoundChange"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassRoundChangeSig},
		Why: "the round-change ENVELOPE signature over rc.sigBytes() = roundChangeSigDomain || height || newRound || lockRound || H(lockBlock) — a domain-separated view-change message, not a block certificate. The lock QC the envelope carries is verified by chain.VerifyPrepareQC -> collectQuorumSigs -> verifyAtt (chain.go:2967), i.e. through the one era-aware verifier."},
	{"node", "deliverysession.go", "OpenDeliverySession"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassDeliverySessionSig},
		Why: "the DURABLE fetcher's signature over demand.SessionOpenCommitment(serverID, anchors) — the delivery session's open binding ; a payment-lane message with its own domain (silt/delivery/open/v1), not consensus."},
	{"node", "deliverysession.go", "FundDeliverySession"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassDeliverySessionSig},
		Why: "the same fetcher's signature over demand.SessionFundCommitment(serverID, handle, anchors) — a top-up bound to its session (C8); same lane, own domain (silt/delivery/fund/v1), not consensus."},
	{"node", "relayrole.go", "OpenRelaySession"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassRelayOpenSig},
		Why: "the fetcher ephemeral's commitment over relayOpenCommitment(relayID, root, S, anchors) — the relay prepayment anchor's session-open binding (cert step 5); a payment-lane message with its own domain, not consensus."},
	// THE TOMBSTONE. Present on main (chain.go). The walk FAILS while it exists.
	{"chain", "chain.go", "blockWeight"}: {Count: 1, Classes: []o3tVerifyClass{o3tClassAttestationBare},
		Why:    "THIRD SITE: verifies attestations against the bare block hash; 0 on every AttestAt certificate since. Retired, not repaired: a repair would make fork-choice a function of the evaluating replica's live state (the oscillation mechanism).",
		Marker: o3tMustBeDeletedByTMarker},
}

// o3tVerifyHit is one hybridsig.Verify call the walk found.
type o3tVerifyHit struct {
	Site o3tVerifySite
	Line int
}

// o3tEd25519Verifiers is the set of functions, in either signature package, that verify a
// signature. (The name is kept from the Ed25519 era so the record's references resolve.)
var o3tEd25519Verifiers = map[string]bool{"Verify": true, "VerifyWithOptions": true}

// o3tSigPackages are the signature packages the walk resolves by import path: core/hybridsig, the
// one scheme, and crypto/ed25519, which only the pre-v5 legacy arms still call (legacyEd). A verify
// in either is a site. o3tSigPackages_default is each one's identifier when imported unnamed.
var (
	o3tSigPackages         = map[string]bool{`"github.com/nerolabs/silt/core/hybridsig"`: true, `"crypto/ed25519"`: true}
	o3tSigPackages_default = map[string]string{`"github.com/nerolabs/silt/core/hybridsig"`: "hybridsig", `"crypto/ed25519"`: "ed25519"}
)

// o3tWalkVerifySites collects every core/hybridsig Verify call in the given
// parsed files with its enclosing function. Shared by the pin and the teeth test so the two
// cannot drift.
//
// The package is resolved through the IMPORT PATH, not the local identifier: `import e
// "github.com/nerolabs/silt/core/hybridsig"; e.Verify(.)` is a hit and `import hybridsig "elsewhere";
// hybridsig.Verify(.)` is
// not. A dot import makes the bare `Verify(.)` a hit. Known limit, by design: a verify wrapped
// in ANOTHER package (a ports helper) is out of reach of any single-package AST walk; that
// wrapper is a new verifier and belongs in the allowlist of the package that owns it.
func o3tWalkVerifySites(fset *token.FileSet, files map[string]*ast.File) []o3tVerifyHit {
	var hits []o3tVerifyHit
	for name, af := range files {
		local := map[string]bool{} // identifiers bound to a signature package in this file
		dot := false
		for _, im := range af.Imports {
			if im.Path == nil || !o3tSigPackages[im.Path.Value] {
				continue
			}
			switch {
			case im.Name == nil:
				local[o3tSigPackages_default[im.Path.Value]] = true
			case im.Name.Name == ".":
				dot = true
			case im.Name.Name == "_":
			default:
				local[im.Name.Name] = true
			}
		}
		if len(local) == 0 && !dot {
			continue
		}
		for _, decl := range af.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fd, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				hit := false
				switch fn := call.Fun.(type) {
				case *ast.SelectorExpr:
					if pkg, ok := fn.X.(*ast.Ident); ok && local[pkg.Name] && o3tEd25519Verifiers[fn.Sel.Name] {
						hit = true
					}
				case *ast.Ident:
					if dot && o3tEd25519Verifiers[fn.Name] {
						hit = true
					}
				}
				if !hit {
					return true
				}
				hits = append(hits, o3tVerifyHit{
					Site: o3tVerifySite{Pkg: af.Name.Name, File: filepath.Base(name), Func: fd.Name.Name},
					Line: fset.Position(call.Pos()).Line,
				})
				return true
			})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Site.Pkg != hits[j].Site.Pkg {
			return hits[i].Site.Pkg < hits[j].Site.Pkg
		}
		if hits[i].Site.File != hits[j].Site.File {
			return hits[i].Site.File < hits[j].Site.File
		}
		return hits[i].Line < hits[j].Line
	})
	return hits
}

// o3tClassifyVerifySites compares the walked hits against the allowlist and returns the
// violations (empty = GREEN). Pure so the teeth test can run it on a synthetic file.
func o3tClassifyVerifySites(hits []o3tVerifyHit) []string {
	var violations []string
	counts := map[o3tVerifySite]int{}
	firstLine := map[o3tVerifySite]int{}
	for _, h := range hits {
		counts[h.Site]++
		if _, ok := firstLine[h.Site]; !ok {
			firstLine[h.Site] = h.Line
		}
	}
	for site, n := range counts {
		row, ok := o3tVerifyAllowlist[site]
		switch {
		case !ok:
			violations = append(violations, "UNCLASSIFIED signature verify site: "+site.String()+":"+itoa(firstLine[site])+
				" in "+site.Func+" ("+itoa(n)+" call(s)). Classify it: if it verifies an ATTESTATION it must be "+
				"verifyAtt or the era-1-gated signedBlock — a third bare-hash attestation verifier is again.")
		case row.Marker == o3tMustBeDeletedByTMarker:
			violations = append(violations, o3tMustBeDeletedByTMarker+": "+site.String()+":"+itoa(firstLine[site])+
				" in "+site.Func+" still verifies ("+string(row.Classes[0])+"). "+row.Why)
		case n != row.Count:
			violations = append(violations, "COUNT DRIFT: "+site.String()+" "+site.Func+" has "+itoa(n)+
				" signature verify call(s), allowlist says "+itoa(row.Count)+". Re-classify every call in that function.")
		}
	}
	for site, row := range o3tVerifyAllowlist {
		if row.Marker != "" {
			continue // a tombstone's ABSENCE is the pass condition
		}
		if counts[site] == 0 {
			violations = append(violations, "STALE ALLOWLIST ROW: "+site.String()+" "+site.Func+
				" has no signature verify call any more. If the verify moved, move the row; if it was deleted, delete the row — a stale row is a hole.")
		}
	}
	sort.Strings(violations)
	return violations
}

// TestVerifierInventoryAllowlistIsWellFormed asserts the allowlist's own invariants before the
// walk trusts it: every row classed "attestation" is chain's verifyAtt or signedBlock pass
// condition; no non-tombstone row carries the defect class; the tombstone is exactly
// chain/blockWeight; every row's package is one the walk covers.
func TestVerifierInventoryAllowlistIsWellFormed(t *testing.T) {
	tombstones := 0
	for site, row := range o3tVerifyAllowlist {
		if _, ok := o3tVerifyPackages[site.Pkg]; !ok {
			t.Fatalf("SOURCE GATE: allowlist row %v names package %q, which the walk does not cover — add it to o3tVerifyPackages or the row is dark", site, site.Pkg)
		}
		if len(row.Classes) != row.Count {
			t.Fatalf("SOURCE GATE: allowlist row %v lists %d classes for %d calls", site, len(row.Classes), row.Count)
		}
		for _, cl := range row.Classes {
			if cl == o3tClassAttestation && !(site.Pkg == "chain" && (site.Func == "verifyAtt" || site.Func == "signedBlock")) {
				t.Fatalf("SOURCE GATE: allowlist row %v is classed attestation but is neither chain's verifyAtt nor signedBlock — "+
					"no attestation is verified outside those two", site)
			}
			if cl == o3tClassAttestationBare && row.Marker != o3tMustBeDeletedByTMarker {
				t.Fatalf("SOURCE GATE: allowlist row %v carries the defect class WITHOUT a tombstone marker — "+
					"a bare-hash attestation verifier is never allowlisted live", site)
			}
		}
		if row.Marker == o3tMustBeDeletedByTMarker {
			tombstones++
			if site != (o3tVerifySite{"chain", "chain.go", "blockWeight"}) {
				t.Fatalf("SOURCE GATE: unexpected tombstone %v — the only site T deletes is chain.go blockWeight", site)
			}
		}
	}
	if tombstones != 1 {
		t.Fatalf("SOURCE GATE: %d tombstone rows, want exactly 1 (chain.go blockWeight)", tombstones)
	}
}

// o3tParseVerifyPackages parses every non-test.go file of every package in o3tVerifyPackages,
// relative to this test's cwd (core/chain), and asserts each directory is present, non-vacuous,
// and declares the package clause the map expects.
func o3tParseVerifyPackages(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for pkg, dir := range o3tVerifyPackages {
		all, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range all {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			af, pErr := parser.ParseFile(fset, f, nil, 0)
			if pErr != nil {
				t.Fatalf("parse %s: %v", f, pErr)
			}
			if af.Name.Name != pkg {
				t.Fatalf("SOURCE GATE: %s declares package %q, the walk expected %q — if the package moved, move o3tVerifyPackages with it", f, af.Name.Name, pkg)
			}
			files[f] = af
			n++
		}
		if n < 20 {
			t.Fatalf("SOURCE GATE: PIN VACUOUS — only %d non-test files parsed in %s (package %s)", n, dir, pkg)
		}
	}
	return fset, files
}

// TestVerifierInventoryPin is gate (a1): the walked set of core/hybridsig Verify sites in every
// non-test core/chain AND core/node file equals the classified allowlist, and the tombstoned
// blockWeight site is GONE. RED on main (chain.go blockWeight); GREEN after T.
//
// Scope: EVERY non-test *.go in each covered package (not a name glob —
// Resolved by import path, not the identifier.
func TestVerifierInventoryPin(t *testing.T) {
	fset, files := o3tParseVerifyPackages(t)
	hits := o3tWalkVerifySites(fset, files)
	if len(hits) < 10 {
		t.Fatalf("SOURCE GATE: PIN VACUOUS — walk found only %d signature verify call(s); the allowlist expects at least the 10 non-tombstone rows' calls", len(hits))
	}
	var inv []string
	for _, h := range hits {
		inv = append(inv, "  "+h.Site.String()+":"+itoa(h.Line)+"  "+h.Site.Func)
	}
	t.Logf("signature verify inventory (%d calls):\n%s", len(hits), strings.Join(inv, "\n"))
	if v := o3tClassifyVerifySites(hits); len(v) > 0 {
		t.Fatalf("SOURCE GATE: R-558-VERIFIER-INVENTORY — %d violation(s):\n  %s\n\n"+
			"  Do NOT widen the allowlist to green this. An attestation verify belongs in verifyAtt; the\n"+
			"  tombstoned blockWeight site is retired (delete Weight/blockWeight/anchorWeight/\n"+
			"  Config.AnchorWeight; heavier becomes height -> head-hash).", len(v), strings.Join(v, "\n  "))
	}
}

// TestVerifierInventoryPinHasTeeth proves the walk bites, in both directions, over synthetic
// files the SAME walk + classification see:
//
//	chain.go a bare-hash attestation verify in a new function -> UNCLASSIFIED; a
//	 re-appearing blockWeight -> the tombstone
//	aliased.go G: `import e "github.com/nerolabs/silt/core/hybridsig"; e.Verify`, twice
//	 -> UNCLASSIFIED (2 calls). Passed the lexical pin.
//	dotimport.go `import . "github.com/nerolabs/silt/core/hybridsig"; Verify(...)` -> UNCLASSIFIED
//	decoy.go `import hybridsig "example.com/other/sig"; hybridsig.Verify` -> NOT a hit
//	fastpath.go package node: a bare-hash attestation pre-check -> UNCLASSIFIED under node/
func TestVerifierInventoryPinHasTeeth(t *testing.T) {
	srcs := map[string]string{
		"chain.go": `package chain

import "github.com/nerolabs/silt/core/hybridsig"

func (c *Chain) reInjectedWeight(b *Block) int64 {
	h := b.Hash
	var n int64
	for _, a := range b.Atts {
		if !hybridsig.Verify(a.PubKey, VoteSigDomain, h[:], a.Sig) { // the shape, re-injected
			continue
		}
		n++
	}
	return n
}

func (c *Chain) blockWeight(b *Block) int64 {
	h := b.Hash
	for _, a := range b.Atts {
		if hybridsig.Verify(a.PubKey, VoteSigDomain, h[:], a.Sig) {
			return 1
		}
	}
	return 0
}
`,
		"aliased.go": `package chain

import e "github.com/nerolabs/silt/core/hybridsig"

func aliasedVerify(b *Block) int {
	h := b.Hash()
	n := 0
	for _, a := range b.Atts {
		if e.Verify(a.PubKey, VoteSigDomain, h[:], a.Sig) {
			n++
		}
		if e.Verify(a.PubKey, BlockSigDomain, h[:], a.Sig) {
			n++
		}
	}
	return n
}
`,
		"dotimport.go": `package chain

import . "github.com/nerolabs/silt/core/hybridsig"

func dotVerify(b *Block) bool {
	h := b.Hash()
	return Verify(b.Proposer, BlockSigDomain, h[:], b.ProposerSig)
}
`,
		"decoy.go": `package chain

import hybridsig "example.com/other/sig"

func decoyVerify(b *Block) bool {
	h := b.Hash()
	return hybridsig.Verify(b.Proposer, BlockSigDomain, h[:], b.ProposerSig)
}
`,
		"fastpath.go": `package node

import "github.com/nerolabs/silt/core/hybridsig"

func (n *Node) fastPathPrecheck(b *chain.Block) bool {
	h := b.Hash()
	for _, a := range b.Atts {
		if !hybridsig.Verify(a.PubKey, chain.VoteSigDomain, h[:], a.Sig) {
			return false
		}
	}
	return true
}
`,
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for name, src := range srcs {
		af, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse synthetic %s: %v", name, err)
		}
		files[name] = af
	}
	hits := o3tWalkVerifySites(fset, files)
	if len(hits) != 6 {
		var got []string
		for _, h := range hits {
			got = append(got, h.Site.String()+":"+itoa(h.Line)+" "+h.Site.Func)
		}
		t.Fatalf("SOURCE GATE: PIN HAS NO TEETH — walk found %d call(s) in the synthetic files, want 6 (chain.go x2, aliased.go x2, dotimport.go, fastpath.go; decoy.go x0):\n  %s", len(hits), strings.Join(got, "\n  "))
	}
	for _, h := range hits {
		if h.Site.File == "decoy.go" {
			t.Fatalf("SOURCE GATE: PIN IS LEXICAL — decoy.go binds the identifier hybridsig to a DIFFERENT import path and was still counted at line %d", h.Line)
		}
	}
	v := o3tClassifyVerifySites(hits)
	joined := strings.Join(v, "\n")
	for _, want := range []string{
		"UNCLASSIFIED signature verify site: chain/chain.go:", "reInjectedWeight",
		o3tMustBeDeletedByTMarker + ": chain/chain.go:", "blockWeight",
		"UNCLASSIFIED signature verify site: chain/aliased.go:", "in aliasedVerify (2 call(s))",
		"UNCLASSIFIED signature verify site: chain/dotimport.go:", "dotVerify",
		"UNCLASSIFIED signature verify site: node/fastpath.go:", "fastPathPrecheck",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SOURCE GATE: PIN HAS NO TEETH — expected %q in the violations:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "decoy") {
		t.Fatalf("SOURCE GATE: PIN IS LEXICAL — the decoy import was classified:\n%s", joined)
	}
}

// -----------------------------------------------------------------------------
// (a2) ONE REAL ERA-2 CERTIFICATE THROUGH EVERY ERA-2-REACHABLE ATTESTATION VERIFIER
// -----------------------------------------------------------------------------

// TestEra2CertificateAcceptedByEveryEra2Verifier is gate (a2) and the RUNTIME cover for the
// inventory pin. One genuine era-2 certificate (roundsWorld: proposer self-prepare + prepare-QC +
// precommits, all AttestAt) is driven through every attestation verifier the allowlist marks
// era-2-reachable, and each must accept:
//
//	verifyAtt via collectQuorumSigs — ValidateCommit (the live commit path)
//	verifyAtt via requireProposerPrepare — ValidateCommit
//	verifyAtt via validateStructural — Reload (the first site)
//	verifyAtt via consensusSigScopes — CheckEquivocation's era-2 branch
//	verifyAtt via HeadCarrier — the carrier the NEXT proposer attaches
//	verifyAtt via validateCarrier — the carrier a v5 child carries over b.Prev
//
// signedBlock is NOT in this set (era-1 only): asserting it accepts an era-2 certificate would be
// asserting a falsehood scope note. This single fixture would have caught all three sites. GREEN now;
// must stay green. RED-first artifact: point any one verifier at the bare hash and the fixture fails
// there.
func TestEra2CertificateAcceptedByEveryEra2Verifier(t *testing.T) {
	c, keys, g := roundsWorld(t)
	b := v2Block(g, keys, 0)
	h := b.Hash()

	// Precondition: this is an era-2 certificate — NOT ONE attestation verifies over the bare hash.
	for _, set := range [][]Attestation{b.PrepareQC, b.Atts} {
		for _, a := range set {
			if a.Phase == PhaseLegacy {
				t.Fatal("fixture: an era-2 certificate must carry no PhaseLegacy attestation")
			}
			if signedBlock(a.PubKey, b, h) && !bytes.Equal(a.PubKey, b.Proposer) {
				t.Fatalf("fixture: attester %x verifies over the BARE hash — this is not an era-2 certificate", a.PubKey[:4])
			}
		}
	}

	// 1+2. The live commit path: collectQuorumSigs (both phases) + requireProposerPrepare.
	if err := c.ValidateCommit(b); err != nil {
		t.Fatalf("ValidateCommit (verifyAtt via collectQuorumSigs/requireProposerPrepare) refused the era-2 certificate: %v", err)
	}
	if err := c.Append(*b); err != nil {
		t.Fatalf("Append: %v", err)
	}

	// 3. The Reload path: validateStructural over the persisted representation.
	persisted, err := DecodeBlocks(EncodeBlocks(c.Blocks(0)))
	if err != nil {
		t.Fatal(err)
	}
	anchors := map[ports.NodeID]bool{}
	for _, k := range keys {
		anchors[idOf(k)] = true
	}
	fresh := New(Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99},
		func(ports.NodeID) int64 { return 0 })
	fresh.SetBondVerifier(objectiveVerify)
	if n, rErr := fresh.Reload(persisted); rErr != nil || n != len(persisted) {
		t.Fatalf("Reload (verifyAtt via validateStructural) refused the era-2 certificate: restored %d of %d, err=%v", n, len(persisted), rErr)
	}

	// 4. The slash path's era-2 branch: consensusSigScopes must see every signer's two slots.
	for i, k := range keys {
		pub := k.Public()
		scopes := consensusSigScopes(pub, b, c.ChainID(), h)
		want := 2 // one prepare + one precommit, both at round 0
		if len(scopes) != want {
			t.Fatalf("consensusSigScopes (verifyAtt) saw %d slot(s) for signer %d, want %d: %v", len(scopes), i, want, scopes)
		}
	}

	// 5. HeadCarrier: the precommit set the next proposer carries, re-verified with verifyAtt.
	carrier := c.HeadCarrier()
	if len(carrier) != len(b.Atts) {
		t.Fatalf("HeadCarrier (verifyAtt) returned %d of %d precommits", len(carrier), len(b.Atts))
	}

	// 6. validateCarrier: a v5 child carrying that precommit set over b.Prev == b.Hash.
	child := &Block{Version: BlockVersionWitnessable, Height: b.Height + 1, Prev: h, LastCommit: carrier}
	if err := validateCarrier(child, c.ChainID(), 0); err != nil {
		t.Fatalf("validateCarrier (verifyAtt over b.Prev) refused the carried era-2 precommits: %v", err)
	}
}
