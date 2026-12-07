package chain

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryCommitChallengeDrawReadsNextDrawable is a source gate. A Commit is challenged by the
// next draw that opens after it, never the one already collecting reveals: BeaconState.NextDrawable
// (Draw while no draw is open, Draw+1 while one is). Every place that seeds a step's challenge draw
// (bondInitEnv.beaconDraw, which bondInitNext records as a Commit's ChalDraw) must read it, in the
// node's validation and apply and in the floor box's validation and recompute alike. A site that
// read Draw instead made the box challenge a Commit landing during an open draw by that draw, and
// refuse a block the network committed. A Prove reads its record's ChalDraw, which a Commit seeded,
// so it has no site of its own.
//
// Ablation: change any of the sites to read .Draw; this test names it.
func TestEveryCommitChallengeDrawReadsNextDrawable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	sites := 0
	check := func(pos token.Pos, rhs ast.Expr) {
		sites++
		call, ok := rhs.(*ast.CallExpr)
		sel, ok2 := func() (*ast.SelectorExpr, bool) {
			if !ok {
				return nil, false
			}
			s, ok := call.Fun.(*ast.SelectorExpr)
			return s, ok
		}()
		if !ok || !ok2 || sel.Sel.Name != "NextDrawable" {
			t.Errorf("%s: a step's challenge draw is seeded from something other than NextDrawable()", fset.Position(pos))
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				if id, ok := x.Type.(*ast.Ident); ok && id.Name == "bondInitEnv" {
					for _, el := range x.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "beaconDraw" {
								check(kv.Pos(), kv.Value)
							}
						}
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					sel, ok := lhs.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "beaconDraw" || i >= len(x.Rhs) {
						continue
					}
					// Chain.beaconDraw is the map of closed draws (a different field, same name).
					if recv, ok := sel.X.(*ast.Ident); ok && strings.HasPrefix(recv.Name, "env") {
						check(x.Pos(), x.Rhs[i])
					}
				}
			}
			return true
		})
	}
	if sites < 4 {
		t.Fatalf("SOURCE GATE VACUOUS: found %d challenge-draw seeding sites, want at least 4 (node validation and apply, box validation and recompute)", sites)
	}
}
