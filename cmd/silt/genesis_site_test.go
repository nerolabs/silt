package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/genesis"
)

// The home page shows the genesis block hash and link that `silt genesis` prints. A visitor who
// runs the command compares the two, so a stale page reads as a mismatch. Changing the manifesto,
// its geometry or the block format changes both; update website/index.html with the command's
// output.
func TestHomePageShowsTheCurrentGenesis(t *testing.T) {
	block, h, _, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join("..", "..", "website", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	html := string(page)

	if bh := block.Hash().String(); !strings.Contains(html, bh) {
		t.Errorf("website/index.html does not show the genesis block hash %s; paste `silt genesis` output", bh)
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
