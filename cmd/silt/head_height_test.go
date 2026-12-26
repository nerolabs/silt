package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// The status document counts blocks, genesis included; the pages show the newest block's height,
// as silt chain-status prints it. A chain that holds only its genesis is at height 0.
func TestPagesShowTheHeadHeightNotTheBlockCount(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is required to run the page render gate (cmd/silt/ui/render.js): %v", err)
	}
	s, _ := statusServer(t)
	ch := chain.New(chain.Config{Quorum: 1}, func(ports.NodeID) int64 { return 0 })
	key := hybridsig.NewKeyFromSeed(make([]byte, 32))
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g"))}}}
	chain.Sign(&g, key)
	if err := ch.AppendGenesis(g); err != nil {
		t.Fatal(err)
	}
	s.nd.EnableChain(ch, key)
	body := statusAt(t, s, time.Unix(1_700_000_000, 0), false)
	if !strings.Contains(string(statusKey(t, body, "chain")), `"height":1,`) {
		t.Fatalf("CONTROL FAILED: the fixture must hold a genesis-only chain: %s", body)
	}
	script := `
const r = require(require("path").resolve(process.argv[1]));
const s = JSON.parse(process.argv[2]);
console.log([r.headHeight(s), r.headHeight({ chain: { height: 8 } }), r.headHeight({})].join(" "));`
	raw, err := exec.Command(nodeBin, "-e", script, filepath.Join("ui", "render.js"), body).CombinedOutput()
	if err != nil {
		t.Fatalf("render.js threw: %v\n%s", err, raw)
	}
	if got := strings.TrimSpace(string(raw)); got != "0 7 0" {
		t.Fatalf("head heights = %q, want \"0 7 0\"", got)
	}
}
