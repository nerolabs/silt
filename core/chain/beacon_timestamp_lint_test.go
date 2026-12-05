package chain

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// timestampReaders is every function in core allowed to touch Block.Timestamp or
// BeaconState.LastTimestamp, with why (MFL Council, 5 Dec 2026, Q1 condition (i)): validity reads
// the timestamp only to open draws and to keep it from decreasing. TTLs, the bond-answer latency
// trigger, finality and everything else must not read it, because it is a proposer's clock that
// honest attesters bound only to within a skew.
var timestampReaders = map[string]string{
	"chain/beacon.go:beaconClock":           "the rule itself: never decreasing, and opening or refilling a draw at a window boundary",
	"chain/beacon.go:isZero":                "the beacon leaf's zero test (encoding)",
	"chain/beacon.go:validateBeacon":        "no timestamp before the beacon is active (one encoding)",
	"chain/beacon_v5.go:v5ValidateBeacon":   "the floor-box mirror of validateBeacon",
	"chain/beacon.go:BeaconTimestamp":       "the proposer's stamp: its clock, or the parent's when it lags",
	"chain/chain.go:bodyHash":               "the block hash covers the field",
	"node/onion.go:foldBeacon":              "the proposer stamps its block",
	"node/beaconclock.go:timestampAhead":    "the attester's skew check against its own clock",
}

// TestOnlyDrawOpeningReadsTheTimestamp is a SOURCE GATE: it walks every non-test Go file under
// core and fails on any selector .Timestamp or .LastTimestamp outside timestampReaders. Its
// runtime cover is TestADrawOpensAtMostOncePerWindow and TestTheTimestampNeverDecreases. CONTROL:
// the walk must find every allowed reader, so a renamed function or a moved read fails it too.
func TestOnlyDrawOpeningReadsTheTimestamp(t *testing.T) {
	root := ".."
	found := map[string]bool{}
	var bad []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Timestamp" && sel.Sel.Name != "LastTimestamp") {
					return true
				}
				key := rel + ":" + fn.Name.Name
				if _, allowed := timestampReaders[key]; allowed {
					found[key] = true
				} else {
					bad = append(bad, key+" at "+fset.Position(sel.Pos()).String())
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		t.Fatalf("SOURCE GATE: the block timestamp is read outside draw opening:\n  %s\nValidity may read it only to open draws "+
			"and keep it non-decreasing; add a reader to timestampReaders only with the council's say-so", strings.Join(bad, "\n  "))
	}
	for key := range timestampReaders {
		if !found[key] {
			t.Errorf("CONTROL FAILED: allowed reader %s no longer reads the timestamp; the gate is not seeing the code it lists", key)
		}
	}
}
