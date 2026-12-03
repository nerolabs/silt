package node

import (
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestAFloorBoxAcceptsAStackedInitialization: a floor box judges each block of a stacked bond's
// initialization (its commit and prove steps) and the registration that follows, from a provider's
// witness bundle at the parent, and reaches the full node's verdict: accept. Block 1, next to
// genesis, may stall (no witness for a read the genesis never wrote); it must never be refused.
func TestAFloorBoxAcceptsAStackedInitialization(t *testing.T) {
	ch, cfg, nd := stackedFixtureBody(t)
	blocks := ch.Blocks(0)
	for k := 1; k < len(blocks); k++ {
		if len(blocks[k].BondInits) == 0 && len(blocks[k].BondRegs) == 0 {
			continue
		}
		c2 := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		c2.SetBondVerifier(SpaceTimeBondVerifier(nd.cfg.BondVDFDelay, nd.cfg.BondLabelSamples))
		c2.SetStackedVerifiers(StackedVerifiers(nd.cfg.BondVDFDelay))
		if err := c2.AppendGenesis(blocks[0]); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < k; i++ {
			if err := c2.Append(blocks[i]); err != nil {
				t.Fatalf("replay block %d: %v", i, err)
			}
		}
		p, ok := chain.NewWitnessProvider(c2)
		if !ok {
			t.Fatalf("no provider at head %d", k-1)
		}
		w, err := p.Bundle(blocks[k])
		if err != nil {
			t.Fatalf("block %d: bundle: %v", k, err)
		}
		bc := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		bc.SetBondVerifier(SpaceTimeBondVerifier(nd.cfg.BondVDFDelay, nd.cfg.BondLabelSamples))
		bc.SetStackedVerifiers(StackedVerifiers(nd.cfg.BondVDFDelay))
		box, err := chain.NewBox(bc, blocks[k-1], chain.BoxConfig{BudgetBytes: 64 << 20, ChainID: blocks[0].Hash()}, p)
		if err != nil {
			t.Fatalf("block %d: NewBox: %v", k, err)
		}
		out, verr := box.Validate(blocks[k], w)
		switch {
		case out == chain.Accept:
		case k == 1 && out == chain.IndeterminateTrustlessly:
		default:
			t.Fatalf("block %d (inits %d, regs %d): the floor box said %v (%v); the full node committed it", k, len(blocks[k].BondInits), len(blocks[k].BondRegs), out, verr)
		}
	}
}
