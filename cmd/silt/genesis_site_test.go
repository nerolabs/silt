package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/genesis"
)

// The home page shows the charter's root and link that `silt genesis` prints. They are the same on
// every network. The block hash is not, since each network's rules go into it, so the page must not
// show one. A visitor who runs the command compares the two, so a stale page reads as a mismatch.
// Changing the manifesto or its geometry changes both; update website/index.html with the
// command's output.
func TestHomePageShowsTheCurrentGenesis(t *testing.T) {
	block, h, entry, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join("..", "..", "website", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	html := string(page)

	if root := entry.Root.String(); !strings.Contains(html, root) {
		t.Errorf("website/index.html does not show the charter's root %s; paste `silt genesis` output", root)
	}
	if bh := block.Hash().String(); strings.Contains(html, bh) {
		t.Errorf("website/index.html shows %s as every network's genesis block, but no real network has that hash", bh)
	}
	// The page shortens the link's two parts to their first 12 characters.
	parts := strings.Split(h.String(), ":")
	if len(parts) != 4 || parts[0] != "silt" {
		t.Fatalf("unexpected link shape %q", h.String())
	}
	want := "silt:v1:" + genesisLinkPrefix(parts[2]) + "…:" + genesisLinkPrefix(parts[3]) + "…"
	if parts[1] != "v1" || !strings.Contains(html, want) {
		t.Errorf("website/index.html does not show the genesis link %s; paste `silt genesis` output", want)
	}
}

func genesisLinkPrefix(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
