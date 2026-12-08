package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/genesis"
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

// TestARestartOnAParamlessGenesisIsHeldToTheEpochsRule: a chain loaded from disk whose genesis
// predates committed params is the one daemon path that could run an anchored objective network
// with epochs off (minting and -join refuse it). Its config is held to the same rule. A genesis
// with params is left to AppendGenesis (control), and so is an empty chain.
func TestARestartOnAParamlessGenesisIsHeldToTheEpochsRule(t *testing.T) {
	anchored := chain.ConsensusParams{Anchors: []ports.NodeID{{0xa1}}, MinBond: 1 << 20}
	withEpochs := anchored
	withEpochs.EpochBlocks = 8

	empty := chain.New(chain.Config{}, func(ports.NodeID) int64 { return 0 })
	if err := paramlessGenesisNeedsEpochs(empty, anchored); err != nil {
		t.Fatalf("an empty chain has no genesis to judge: %v", err)
	}
	legacy := chain.New(chain.Config{}, func(ports.NodeID) int64 { return 0 })
	g, _, _, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.AppendGenesis(g); err != nil {
		t.Fatal(err)
	}
	if err := paramlessGenesisNeedsEpochs(legacy, anchored); !errors.Is(err, chain.ErrHandOffWithoutEpochs) {
		t.Fatalf("a paramless genesis under an anchored epochs-off config must be refused, got %v", err)
	}
	if err := paramlessGenesisNeedsEpochs(legacy, withEpochs); err != nil {
		t.Fatalf("control: with epochs the same restart starts: %v", err)
	}
	bound := chain.New(chain.Config{}, func(ports.NodeID) int64 { return 0 })
	gp := chain.ConsensusParams{}
	gb, _, _, err := genesis.Build(memstore.New(), &gp)
	if err != nil {
		t.Fatal(err)
	}
	if err := bound.AppendGenesis(gb); err != nil {
		t.Fatal(err)
	}
	if err := paramlessGenesisNeedsEpochs(bound, anchored); err != nil {
		t.Fatalf("a genesis with params is judged at AppendGenesis, not here: %v", err)
	}
}
