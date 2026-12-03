package node

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestAFloorBoxWiredAsTheDaemonWiresItAcceptsAStackedRegistration: the field divergence (field
// sheet a81a6beb-21145: "floor-box: verdict=REFUSED height=156 ... signature"). The daemon built a
// floor box's chain with the single-layer bond verifier only, so its stacked verifiers stayed nil;
// past stacked activation every registration is checked by possession, which a nil verifier
// refuses, and the box refused blocks every full node committed. (The window check reported the
// current head's error, so a registration signed a few heads back read as "signature".) The box
// here is wired by WireChainVerifiers, the function the daemon now calls.
func TestAFloorBoxWiredAsTheDaemonWiresItAcceptsAStackedRegistration(t *testing.T) {
	ch, cfg, nd := stackedFixtureBody(t)
	blocks := ch.Blocks(0)
	judged := 0
	for k := 2; k < len(blocks); k++ {
		if len(blocks[k].BondRegs) == 0 {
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
		// The box's cold chain exactly as cmd/silt/daemon.go builds it for -floor-box.
		bc := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		WireChainVerifiers(bc, nd.cfg.BondVDFDelay, nd.cfg.BondLabelSamples)
		box, err := chain.NewBox(bc, blocks[k-1], chain.BoxConfig{BudgetBytes: 64 << 20, ChainID: blocks[0].Hash()}, p)
		if err != nil {
			t.Fatalf("block %d: NewBox: %v", k, err)
		}
		out, verr := box.Validate(blocks[k], w)
		judged++
		if out != chain.Accept {
			t.Fatalf("block %d (regs %d): the floor box said %v (%v); the full node committed it", k, len(blocks[k].BondRegs), out, verr)
		}
	}
	if judged == 0 {
		t.Fatal("fixture carried no registration to judge")
	}
}

// TestAFloorBoxRefusesToStartWithoutTheStackedVerifiers: a box whose chain lacks the stacked
// verifiers on a stacked network refuses to start, rather than refusing committed blocks later.
func TestAFloorBoxRefusesToStartWithoutTheStackedVerifiers(t *testing.T) {
	ch, cfg, nd := stackedFixtureBody(t)
	blocks := ch.Blocks(0)
	p, ok := chain.NewWitnessProvider(ch)
	if !ok {
		t.Fatal("no provider")
	}
	bc := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	bc.SetBondVerifier(SpaceTimeBondVerifier(nd.cfg.BondVDFDelay, nd.cfg.BondLabelSamples)) // the old, partial wiring
	if _, err := chain.NewBox(bc, blocks[len(blocks)-1], chain.BoxConfig{BudgetBytes: 64 << 20, ChainID: blocks[0].Hash()}, p); !errors.Is(err, chain.ErrBoxStackedUnwired) {
		t.Fatalf("a box without the stacked verifiers started (err %v); it must refuse", err)
	}
}
