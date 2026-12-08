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

// TestJoinRefusesAGenesisCarryingPublishKeys: -join refuses a genesis that carries publish-key
// registrations, naming the rule; the same genesis without them is joined (control).
func TestJoinRefusesAGenesisCarryingPublishKeys(t *testing.T) {
	founder := identity.FromSeed(9301)
	join := func(withKeys bool) error {
		g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("join-pk"))}}}
		p := chain.ParamsFromConfig(chain.Config{StrictPayloads: true, TokenQuorum: 1, SoleProposer: founder.NodeID()}, 0) // a trusted genesis names its validator
		g.Params = &p
		if withKeys {
			g.PublishKeys = []chain.PublishKeyReg{{Validator: founder.Signer().Public(), Key: []byte{1}, PoP: []byte{2}, Sig: []byte{3}}}
		}
		chain.Sign(&g, founder.Signer())
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, joinedGenesisFile), chain.EncodeBlocks([]chain.Block{g}), 0o600); err != nil {
			t.Fatal(err)
		}
		fs := flag.NewFlagSet("join", flag.ContinueOnError)
		for _, gf := range genesisFlags {
			fs.String(gf.flag, "", "")
		}
		_, _, _, err := joinNetwork(fs, dir, "", "")
		return err
	}
	if err := join(true); !errors.Is(err, chain.ErrGenesisPublishKeys) {
		t.Fatalf("-join must refuse a genesis carrying publish keys, got %v", err)
	}
	if err := join(false); err != nil {
		t.Fatalf("CONTROL: -join must take the same genesis without them: %v", err)
	}
}
