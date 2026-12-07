package depcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestEveryHashCallSiteIsAudited pins the production call sites of a zero-argument `.Hash()`.
//
// WHY. chain.Block.Hash returns a pruned block's DECLARED hash (its Pruned field), which a peer can
// set to anything. On 3 Dec 2026 that let a forged genesis replace a node's own in Reconcile, and
// pass -join's identity check. A declared hash may authenticate a LINK to a block from a child
// that is already trusted; it never authenticates the block's own fields, and never at or above the
// trust floor. Where a served body must be authenticated, call Block.VerifiedHash (or decode with
// chain.DecodeIngress, which refuses a pruned block).
//
// Every site below was audited by hand for that rule (silt/deploy/lightclient/DECLARED-HASH-AUDIT.md).
// A new call site fails this test until someone decides which hash it needs and updates the count.
// The count is per file and covers every type's Hash method, not only Block's: cheap and
// over-inclusive on purpose.
func TestEveryHashCallSiteIsAudited(t *testing.T) {
	audited := map[string]int{
		"adapters/chainstore/chainstore.go": 4,
		"cmd/silt/chainstatus.go":           2,
		"cmd/silt/daemon.go":                3,
		"cmd/silt/genesis.go":               1,
		// applyFullNodeCheckpoint reads the network's ID from this node's own genesis block.
		"cmd/silt/lightrelease.go": 1,
		"cmd/silt/ui.go":           1,
		// SetWSCheckpoint compares a checkpoint with this node's own block at that height.
		"core/chain/archivereplay.go":   1,
		"core/chain/blockvec.go":        3,
		"core/chain/carrier.go":         1,
		"core/chain/chain.go":           19,
		"core/chain/floorbox_box_v5.go": 2,
		"core/chain/revreceipt.go":      3,
		// strictPayload verifies a block's own attestation lists over that block, as
		// collectQuorumSigs does; a v5 block arrives with no declared hash (ingress refuses it).
		"core/chain/strictpayloads.go":     1,
		"core/chain/validate_v5_quorum.go": 2,
		"core/chain/validate_v5.go":        1,
		"core/node/adversary.go":           2,
		"core/node/chainrole.go":           16,
		"core/node/floorbox.go":            1,
		"core/node/rounds.go":              4,
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, dir := range []string{"core", "adapters", "cmd", "ports"} {
		root := filepath.Join(repoRoot, dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, perr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if perr != nil {
				return perr
			}
			rel, _ := filepath.Rel(repoRoot, path)
			rel = filepath.ToSlash(rel)
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 0 {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Hash" {
					got[rel]++
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var bad []string
	for f, n := range got {
		if audited[f] != n {
			bad = append(bad, f)
		}
	}
	for f := range audited {
		if got[f] == 0 {
			bad = append(bad, f)
		}
	}
	sort.Strings(bad)
	for _, f := range bad {
		t.Errorf("%s: %d production .Hash() call(s), %d audited. A new site must choose: Hash (a link "+
			"from a trusted child, or this node's own blocks) or VerifiedHash (a body a peer served). "+
			"Then update the count here and the audit note.", f, got[f], audited[f])
	}
}
