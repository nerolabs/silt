package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// TestJoinRefusesASingleLayerGenesis: single-layer (v5) bonds were removed from the launch era, so
// -join refuses a genesis that founds an objective network on them, with chain.ErrSingleLayerBonds,
// before it adopts a single rule. CONTROL: the same node joins the same network founded on bonds
// stacked from height 1.
func TestJoinRefusesASingleLayerGenesis(t *testing.T) {
	priv := hybridsig.NewKeyFromSeed(make([]byte, 32))
	join := func(stacked uint64) error {
		dir := t.TempDir()
		p := chain.ConsensusParams{Quorum: 1, ByzantineQuorum: true, MinBond: 1 << 20, StackedActivationHeight: stacked, NetworkName: "join-test"}
		g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g"))}}, Params: &p}
		chain.Sign(&g, priv)
		if err := os.WriteFile(filepath.Join(dir, joinedGenesisFile), chain.EncodeBlocks([]chain.Block{g}), 0o600); err != nil {
			t.Fatal(err)
		}
		fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
		for _, gf := range genesisFlags {
			fs.String(gf.flag, "", "")
		}
		_, _, _, err := joinNetwork(fs, dir, "", "")
		return err
	}
	if err := join(0); !errors.Is(err, chain.ErrSingleLayerBonds) {
		t.Fatalf("-join adopted a genesis founded on single-layer bonds: %v", err)
	}
	if err := join(1); err != nil {
		t.Fatalf("CONTROL FAILED: -join refused a genesis stacked from height 1: %v", err)
	}
}
