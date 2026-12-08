package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// TestAGenesisMayNotCarryPublishKeys: a genesis carrying a publish-key registration is refused by
// every door a genesis enters through: AppendGenesis (minting), Reload (a restart from disk), the
// light client's anchor, and a floor box anchored on it. Control: the same genesis without the
// registration is accepted by each.
func TestAGenesisMayNotCarryPublishKeys(t *testing.T) {
	f := pkNet(t)
	founder := f.keys[0]
	reg := pkReg(t, f, founder, testRSAKey(t, 31))
	mk := func(withKeys bool) Block {
		g := Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
		p := ParamsFromConfig(Config{StrictPayloads: true, TokenQuorum: 1}, 0, 0)
		g.Params = &p
		if withKeys {
			g.PublishKeys = []PublishKeyReg{reg}
		}
		Sign(&g, founder)
		return g
	}
	for _, withKeys := range []bool{true, false} {
		g := mk(withKeys)
		refused := func(name string, err error) {
			t.Helper()
			if withKeys && !errors.Is(err, ErrGenesisPublishKeys) {
				t.Fatalf("%s: a genesis carrying publish keys must be refused (ErrGenesisPublishKeys), got %v", name, err)
			}
			if !withKeys && errors.Is(err, ErrGenesisPublishKeys) {
				t.Fatalf("%s: CONTROL: a genesis without them must not be refused for them: %v", name, err)
			}
		}
		c := New(Config{StrictPayloads: true, TokenQuorum: 1}, func(ports.NodeID) int64 { return 0 })
		refused("AppendGenesis", c.AppendGenesis(g))
		r := New(Config{StrictPayloads: true, TokenQuorum: 1}, func(ports.NodeID) int64 { return 0 })
		_, err := r.Reload([]Block{g})
		refused("Reload", err)
		_, err = LightGenesisParams(g.Hash(), g)
		refused("LightGenesisParams", err)
		_, err = NewBox(f.c, g, BoxConfig{BudgetBytes: 1 << 22, ChainID: g.Hash()}, nil)
		refused("NewBox", err)
		if !withKeys && c.Len() != 1 {
			t.Fatal("CONTROL: the genesis without publish keys must be appended")
		}
	}
}
