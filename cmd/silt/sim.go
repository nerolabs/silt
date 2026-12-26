package main

import (
	"errors"
	"flag"
	"fmt"

	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/ports"
	"github.com/nerolabs/silt/sim"
)

func cmdSim(args []string) error {
	const use = "usage: silt sim run <scenario> [flags]  (scenarios: scatter, churn, economy, audit, capacity, consensus, bondstanding, takedown)"
	if len(args) > 0 && isHelp(args[0]) || len(args) > 1 && args[0] == "run" && isHelp(args[1]) {
		fmt.Println(use)
		return nil
	}
	if len(args) < 1 || args[0] != "run" {
		return errors.New(use)
	}
	args = args[1:]
	if len(args) < 1 {
		return errors.New(use)
	}
	scenario := args[0]
	fs := flag.NewFlagSet("sim run "+scenario, flag.ExitOnError)
	seed := fs.Int64("seed", 1, "sim seed — same seed, same run, byte for byte")
	nodes := fs.Int("nodes", 0, "number of nodes (0 = scenario default)")
	size := fs.Int("size", 0, "file size in bytes (0 = scenario default)")
	chunkSize := fs.Int("chunk-size", 0, "chunk size in bytes (0 = scenario default)")
	loss := fs.Float64("loss", 0.0, "per-message drop probability (0..1)")
	kill := fs.Int("kill", 0, "scatter: nodes to kill between add and get")
	killFrac := fs.Float64("kill-frac", 0.15, "churn: fraction of nodes killed per wave")
	waves := fs.Int("waves", 2, "churn: number of kill waves")
	caretakers := fs.Int("caretakers", 3, "churn: nodes running the repair loop")
	freeloaders := fs.Int("freeloaders", 6, "economy: nodes that fetch but never store or serve")
	fee := fs.Int64("fee", 0, "economy: publish fee in credits (0 = the scenario's sim-scale default of 8; credits mint at one per 393,216 bytes served, so the production fee of 50,000 is ~18 GiB of serving per token and no sim earns it)")
	liars := fs.Int("liars", 6, "audit: nodes that keep proofs but throw away chunk data")
	latMin := fs.Int("lat-min", 5, "min link latency, ms")
	latMax := fs.Int("lat-max", 50, "max link latency, ms")
	fs.Parse(args[1:])
	if err := noStrayArgs(fs); err != nil {
		return err
	}

	netCfg := simnet.Config{
		LatencyMin: ports.Duration(*latMin) * ports.Millisecond,
		LatencyMax: ports.Duration(*latMax) * ports.Millisecond,
		Loss:       *loss,
	}

	switch scenario {
	case "scatter":
		o := sim.DefaultScatterOpts()
		o.Net = netCfg
		o.Kill = *kill
		if *nodes > 0 {
			o.Nodes = *nodes
		}
		if *size > 0 {
			o.FileSize = *size
		}
		if *chunkSize > 0 {
			o.ChunkSize = *chunkSize
		}
		fmt.Printf("scatter: %d nodes, %d-byte file, loss %.1f%%, kill %d, seed %d\n",
			o.Nodes, o.FileSize, *loss*100, o.Kill, *seed)
		res, err := sim.Scatter(*seed, o)
		if err != nil {
			fmt.Println(res) // partial stats still worth seeing
			return err
		}
		fmt.Println(res)
		if !res.Match {
			return fmt.Errorf("retrieved bytes differ (seed %d reproduces this)", *seed)
		}
		return nil

	case "churn":
		o := sim.DefaultChurnOpts()
		o.Net = netCfg
		o.KillFrac = *killFrac
		o.Waves = *waves
		o.Caretakers = *caretakers
		if *nodes > 0 {
			o.Nodes = *nodes
		}
		if *size > 0 {
			o.FileSize = *size
		}
		if *chunkSize > 0 {
			o.ChunkSize = *chunkSize
		}
		o.Report = func(line string) { fmt.Println(line) }
		fmt.Printf("churn: %d nodes, %d caretakers, %d wave(s) × %.0f%% killed, loss %.1f%%, seed %d\n\n",
			o.Nodes, o.Caretakers, o.Waves, o.KillFrac*100, *loss*100, *seed)
		res, err := sim.Churn(*seed, o)
		fmt.Println()
		fmt.Println(res)
		if err != nil {
			return err
		}
		if !res.Match {
			return fmt.Errorf("file did not survive (seed %d reproduces this)", *seed)
		}
		return nil

	case "economy":
		o := sim.DefaultEconomyOpts()
		o.Net = netCfg
		o.Freeloaders = *freeloaders
		if *fee > 0 {
			o.Fee = *fee
		}
		if *nodes > 0 {
			o.Nodes = *nodes
		}
		if *chunkSize > 0 {
			o.ChunkSize = *chunkSize
		}
		o.Report = func(line string) { fmt.Println(line) }
		fmt.Printf("economy: %d nodes, %d freeloaders, fee %d credits, seed %d\n\n",
			o.Nodes, o.Freeloaders, o.Fee, *seed)
		res, err := sim.Economy(*seed, o)
		fmt.Println()
		fmt.Println(res)
		return err

	case "capacity":
		o := sim.DefaultCapacityOpts()
		o.Net = netCfg
		if *nodes > 0 {
			o.Nodes = *nodes
		}
		if *chunkSize > 0 {
			o.ChunkSize = *chunkSize
		}
		o.Report = func(line string) { fmt.Println(line) }
		fmt.Printf("capacity: %d nodes, %d bytes pledged each, seed %d\n\n", o.Nodes, o.NodePledge, *seed)
		res, err := sim.Capacity(*seed, o)
		fmt.Println()
		fmt.Println(res)
		return err

	case "consensus":
		o := sim.DefaultConsensusOpts()
		o.Net = netCfg
		if *nodes > 0 {
			o.Nodes = *nodes
		}
		o.Report = func(line string) { fmt.Println(line) }
		fmt.Printf("consensus: %d nodes, %d established validators, quorum %d, seed %d\n\n",
			o.Nodes, o.Established, o.Chain.Quorum, *seed)
		res, err := sim.Consensus(*seed, o)
		fmt.Println()
		fmt.Println(res)
		return err

	case "bondstanding":
		o := sim.DefaultBondStandingOpts()
		o.Net = netCfg
		if *nodes > 0 {
			o.Nodes = *nodes
		}
		o.Report = func(line string) { fmt.Println(line) }
		fmt.Printf("bondstanding: %d nodes, %d bonded validators, %d sybils, quorum %d, seed %d\n\n",
			o.Nodes, o.Bonded, o.Sybils, o.Chain.Quorum, *seed)
		res, err := sim.BondStanding(*seed, o)
		fmt.Println()
		fmt.Println(res)
		if err != nil {
			return err
		}
		if res.Committed != 1 || !res.SybilProposalRejected || !res.SybilQuorumDenied || !res.DecayedOut {
			return fmt.Errorf("bondstanding did not behave as expected (seed %d reproduces this)", *seed)
		}
		return nil

	case "takedown":
		fmt.Printf("takedown: 40-node swarm, quorum-style denylist, seed %d\n\n", *seed)
		res, err := sim.Takedown(*seed)
		fmt.Println(res)
		if err != nil {
			return err
		}
		if !res.DeniedBlocked || !res.ControlSurvives {
			return fmt.Errorf("takedown did not behave as expected (seed %d)", *seed)
		}
		return nil

	case "audit":
		o := sim.DefaultAuditOpts()
		o.Net = netCfg
		o.Liars = *liars
		if *nodes > 0 {
			o.Nodes = *nodes
		}
		if *size > 0 {
			o.FileSize = *size
		}
		if *chunkSize > 0 {
			o.ChunkSize = *chunkSize
		}
		o.Report = func(line string) { fmt.Println(line) }
		fmt.Printf("audit: %d nodes, %d liars, seed %d\n\n", o.Nodes, o.Liars, *seed)
		res, err := sim.Audit(*seed, o)
		fmt.Println()
		fmt.Println(res)
		if err != nil {
			return err
		}
		// A liar that held no piece of this file is never asked, so the test is that every liar the
		// sweep challenged was caught, and none passed.
		if res.LiarsPassed > 0 || res.LiarsCaught+res.LiarsMissed < o.Liars || (o.Liars > 0 && res.LiarsCaught == 0) {
			return fmt.Errorf("%d of %d liars caught, %d passed an audit, %d never challenged (seed %d reproduces this)", res.LiarsCaught, o.Liars, res.LiarsPassed, res.LiarsMissed, *seed)
		}
		return nil

	default:
		return fmt.Errorf("unknown scenario %q (scenarios: scatter, churn, economy, audit, capacity, consensus, bondstanding, takedown)", scenario)
	}
}
