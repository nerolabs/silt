package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestAJoinerRefusesAGenesisThatCanHandOffWithoutEpochs: -join refuses a network whose genesis
// commits launch anchors on an objective network with epochs off, before it adopts any flag, as
// AppendGenesis does (chain.TestAHandOffNeedsEpochs) and as minting does.
func TestAJoinerRefusesAGenesisThatCanHandOffWithoutEpochs(t *testing.T) {
	a := identity.FromSeed(59101)
	// Stacked from height 1, as this launch era requires (-join refuses single-layer bonds first).
	p := chain.ConsensusParams{Anchors: []ports.NodeID{a.NodeID()}, MinBond: 1 << 20, MatureValidators: 3, StackedActivationHeight: 1, ByzantineQuorum: true}
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g-591"))}}, Params: &p}
	chain.Sign(&g, a.Signer())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, joinedGenesisFile), chain.EncodeBlocks([]chain.Block{g}), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := joinNetwork(flag.NewFlagSet("t", flag.ContinueOnError), dir, "", "")
	if !errors.Is(err, chain.ErrHandOffWithoutEpochs) {
		t.Fatalf("-join must refuse a genesis that can hand off with epochs off, got %v", err)
	}
}
