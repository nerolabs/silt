package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// TestTrustedSoleProposerResolution: a trusted network's genesis names its one validator. A
// trusted validator names itself; a trusted follower or floor box names the validator with
// -sole-proposer (or adopts it with -join) and is refused without it; a trusted validator that is
// not the named one is refused; an objective node takes no -sole-proposer. Controls: each accepted
// shape resolves to the expected ID.
func TestTrustedSoleProposerResolution(t *testing.T) {
	self := ports.HashBytes([]byte("self"))
	other := ports.HashBytes([]byte("other"))
	for _, c := range []struct {
		name      string
		objective bool
		validator bool
		flag      string
		want      ports.NodeID
		err       error
	}{
		{"objective, no flag", true, true, "", ports.NodeID{}, nil},
		{"objective follower, no flag", true, false, "", ports.NodeID{}, nil},
		{"objective with the flag", true, true, self.String(), ports.NodeID{}, errSoleProposerObjective},
		{"trusted validator names itself", false, true, "", self, nil},
		{"trusted validator, its own ID typed", false, true, self.String(), self, nil},
		{"trusted validator, another ID", false, true, other.String(), ports.NodeID{}, errNotTheNamedValidator},
		{"trusted follower, no flag", false, false, "", ports.NodeID{}, errTrustedFollowerNamesNoOne},
		{"trusted follower names the validator", false, false, other.String(), other, nil},
	} {
		got, err := trustedSoleProposer(!c.objective, c.validator, self, c.flag)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Fatalf("%s: got %v, want %v", c.name, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("%s: got %s, %v; want %s", c.name, got, err, c.want)
		}
	}
	if _, err := trustedSoleProposer(true, false, self, "not-hex"); err == nil {
		t.Fatal("a malformed -sole-proposer must be refused")
	}
	for _, want := range []string{"-sole-proposer", "-join"} {
		if !strings.Contains(errTrustedFollowerNamesNoOne.Error(), want) {
			t.Fatalf("the follower refusal must name %q: %s", want, errTrustedFollowerNamesNoOne)
		}
	}
}

// writeJoinGenesis saves g as a store's joined genesis and runs joinNetwork over it.
func joinGenesis(t *testing.T, p chain.ConsensusParams) (*flag.FlagSet, error) {
	t.Helper()
	dir := t.TempDir()
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g"))}}, Params: &p}
	chain.Sign(&g, hybridsig.NewKeyFromSeed(make([]byte, 32)))
	if err := os.WriteFile(filepath.Join(dir, joinedGenesisFile), chain.EncodeBlocks([]chain.Block{g}), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	for _, gf := range genesisFlags {
		fs.String(gf.flag, "", "")
	}
	_, _, _, err := joinNetwork(fs, dir, "", "")
	return fs, err
}

// TestJoinRefusesATrustedGenesisThatNamesNoValidator: -join refuses a trusted genesis from before
// the validator was named, and an objective genesis that names one. CONTROL: a trusted genesis
// naming its validator is joined, and -join sets -sole-proposer to it.
func TestJoinRefusesATrustedGenesisThatNamesNoValidator(t *testing.T) {
	id := ports.HashBytes([]byte("the-validator"))
	if _, err := joinGenesis(t, chain.ConsensusParams{NetworkName: "old-trusted"}); !errors.Is(err, chain.ErrTrustedGenesisUnnamed) {
		t.Fatalf("-join adopted a trusted genesis that names no validator: %v", err)
	}
	if _, err := joinGenesis(t, chain.ConsensusParams{MinBond: 1 << 20, StackedActivationHeight: 1, SoleProposer: &id}); !errors.Is(err, chain.ErrSoleProposerOnObjective) {
		t.Fatalf("-join adopted an objective genesis that names a sole proposer: %v", err)
	}
	fs, err := joinGenesis(t, chain.ConsensusParams{NetworkName: "trusted", SoleProposer: &id})
	if err != nil {
		t.Fatalf("CONTROL: -join refused a trusted genesis naming its validator: %v", err)
	}
	if got := fs.Lookup("sole-proposer").Value.String(); got != id.String() {
		t.Fatalf("-join must set -sole-proposer to the named validator, got %q", got)
	}
}

// TestARestartRefusesAnOldTrustedGenesis: a trusted node restarting on a chain whose genesis names
// no validator refuses to start, for a genesis without params and one whose params predate the
// field. CONTROLS: the same check passes a genesis naming the validator, and an objective node is
// not asked.
func TestARestartRefusesAnOldTrustedGenesis(t *testing.T) {
	id := ports.HashBytes([]byte("the-validator"))
	onDisk := func(p *chain.ConsensusParams) *chain.Chain {
		g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g"))}}, Params: p}
		chain.Sign(&g, hybridsig.NewKeyFromSeed(make([]byte, 32)))
		ch := chain.New(chain.Config{}, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(g); err != nil {
			t.Fatal(err)
		}
		return ch
	}
	for name, p := range map[string]*chain.ConsensusParams{"no params": nil, "params without the field": {NetworkName: "old"}} {
		err := trustedGenesisCheck(onDisk(p), false)
		if !errors.Is(err, chain.ErrTrustedGenesisUnnamed) || !strings.Contains(err.Error(), "REFUSING TO START") {
			t.Fatalf("%s: a trusted restart on an old genesis must refuse to start, got %v", name, err)
		}
	}
	if err := trustedGenesisCheck(onDisk(&chain.ConsensusParams{SoleProposer: &id}), false); err != nil {
		t.Fatalf("CONTROL: a trusted genesis naming its validator: %v", err)
	}
	if err := trustedGenesisCheck(onDisk(nil), true); err != nil {
		t.Fatalf("CONTROL: an objective node is not held to the trusted rule: %v", err)
	}
}
