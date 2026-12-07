package chain

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// THE BEACON × BOND-STEP PARITY GUARD. A floor box recomputes each block's state root from
// witnesses; a node applies the block. Every bond step (an initialization's first Commit, a later
// Commit, a Prove, the stacked registration that seats a finished plot) reads the beacon: a Commit
// is challenged by the next draw, a Prove by its recorded draw once closed. The beacon's state at
// the step decides those reads, and a live network meets every state: no draw open, a draw open
// and collecting reveals, a window boundary in this block, a draw closing in this very block. A
// box that read one of them differently from the node refused an honest block (a Commit during an
// open draw: the box challenged it by the open draw, the node by the next).
//
// This drives a real beacon on the state-root fixture (six governing validators of equal weight,
// so a draw needs three reveals to close and stays open between them) and eight stepping
// identities walking their initializations, and at every block compares the node's apply with the
// box's recompute, leaf by leaf. Every block it runs carries only steps the chain's own order
// check admits. It fails on any disagreement and on any (state, step) cell it never exercised.

type parityKey struct{ state, kind string }

func TestEveryBondStepAgreesWithTheBoxInEveryBeaconState(t *testing.T) {
	f := buildStateRootFixtureWith(t, func(cfg Config) Config {
		cfg.StackedActivationHeight, cfg.DrawWindowSeconds = 1, 5
		return cfg
	})
	c := f.c
	prop := key(51001) // the fixture's bonded validator
	gov := []*hybridsig.PrivateKey{prop, key(61002), key(61003), key(61004), key(61005), key(61006)}
	w := c.qualified[idOfKey(prop)]
	if w == 0 || !c.matureEpoch || c.epochSet[idOfKey(prop)] == 0 {
		t.Fatal("FIXTURE: the fixture's validator must govern through a mature epoch set")
	}
	for _, k := range gov[1:] {
		// Equal weight: a draw needs three of the six to close, so it stays open between reveals.
		// The fixture is mature from genesis, so the frozen epoch set governs (it does not rotate in
		// this run's heights); bonded and qualified carry them too, as a freeze would have.
		id := idOfKey(k)
		c.qualified[id], c.bonded[id], c.epochSet[id] = w, c.bonded[idOfKey(prop)], c.epochSet[idOfKey(prop)]
	}
	if n := len(c.beaconGoverning(1)); n != len(gov) {
		t.Fatalf("FIXTURE: %d validators govern the beacon, want %d", n, len(gov))
	}
	bk := sharedBeaconKeys(gov...)
	keyOf := map[ports.NodeID]*hybridsig.PrivateKey{}
	for _, k := range gov {
		keyOf[idOfKey(k)] = k
	}
	// Two cohorts: eight start at once and drive the beacon (a draw opens only when a Commit asks
	// for one); four more start at block 300, so a first Commit also lands once draws are cycling.
	steppers := []*hybridsig.PrivateKey{key(62001), key(62002), key(62003), key(62004), key(62005), key(62006), key(62007), key(62008),
		key(62009), key(62010), key(62011), key(62012)}
	startAt := func(n int) int {
		if n < 8 {
			return 0
		}
		return 300
	}
	const size = int64(4) << 20
	rootOf := func(k *hybridsig.PrivateKey, layer uint32) ports.Hash {
		return ports.HashBytes([]byte(fmt.Sprintf("layer-%x-%d", pubOf(k), layer)))
	}

	// nextStep is stepper k's next step the chain's order check admits at height h, and its kind.
	nextStep := func(k *hybridsig.PrivateKey, h uint64, prev ports.Hash) (BondInit, *BondReg, string) {
		id := idOfKey(k)
		rec, ok := c.bondInit[id]
		switch {
		case ok && rec.Done():
			if c.bonded[id] != 0 {
				return BondInit{}, nil, ""
			}
			reg := NewBondReg(k, rec.Final, rec.FinalSize, []byte("valid"), prev, 0)
			return BondInit{}, &reg, "Reg"
		case !ok:
			e := NewBondInitCommit(k, c.ChainID(), size, 0, rootOf(k, 0))
			if c.BondInitStepInOrder(e, h, prev) {
				return e, nil, "Init"
			}
		case rec.Proved:
			e := NewBondInitCommit(k, c.ChainID(), size, rec.Layer+1, rootOf(k, rec.Layer+1))
			if c.BondInitStepInOrder(e, h, prev) {
				return e, nil, "Commit"
			}
		default:
			e := NewBondInitProve(k, c.ChainID(), size, rec.Layer, []byte("layer proof"))
			if c.BondInitStepInOrder(e, h, prev) {
				return e, nil, "Prove"
			}
		}
		return BondInit{}, nil, ""
	}

	covered := map[parityKey]int{}
	var failures []string
	deltas := []uint64{1, 0, 3, 6, 2, 0, 5, 1, 9, 4}
	ts := uint64(1)
	for i := 0; i < 800; i++ {
		prev, h := c.Head()
		ts += deltas[i%len(deltas)]
		des, ok := c.DesignatedProposer(h, 0)
		if !ok {
			t.Fatal("no designee")
		}
		pk := keyOf[des]
		b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Proposer: append([]byte(nil), pk.Public()...)}
		bk.fill(c, &b, des)
		b.Timestamp = c.BeaconTimestamp(h, ts)
		kind := "none"
		for j := range steppers {
			n := (i + j) % len(steppers)
			if i < startAt(n) {
				continue
			}
			s := steppers[n]
			e, reg, k := nextStep(s, h, prev)
			if k == "" {
				continue
			}
			if reg != nil {
				b.BondRegs = []BondReg{*reg}
			} else {
				b.BondInits = []BondInit{e}
			}
			kind = k
			break
		}
		Sign(&b, pk)

		pre := c
		post := pre.cloneForDryRun()
		post.apply(b)
		var states []string
		window := drawWindow(c.cfg)
		switch {
		case post.beacon.Draw > pre.beacon.Draw:
			states = append(states, "draw closes in this block")
		case pre.beacon.Open:
			states = append(states, "draw open")
		default:
			states = append(states, "no draw open")
		}
		if window > 0 && b.Timestamp/window+1 != pre.beacon.Window {
			states = append(states, "window boundary")
		}
		for _, s := range states {
			covered[parityKey{s, kind}]++
		}

		committed, err := post.StateRootForVersion(BlockVersionWitnessable)
		if err != nil {
			t.Fatal(err)
		}
		b.StateRoot = &committed
		prevRoot, err := pre.StateRootForVersion(BlockVersionWitnessable)
		if err != nil {
			t.Fatal(err)
		}
		prov, ok := NewWitnessProvider(pre)
		if !ok {
			t.Fatal("no witness provider")
		}
		wit, err := prov.Bundle(b)
		if err != nil {
			failures = append(failures, fmt.Sprintf("h%d %v %s: bundle: %v", h, states, kind, err))
		} else if rerr := recomputeViaHead(pre, prevRoot, committed, b, wit); rerr != nil {
			failures = append(failures, fmt.Sprintf("h%d %v %s: %v\n%s", h, states, kind, rerr, parityLeafDiff(pre, post, prevRoot, committed, b, wit)))
		}
		c.apply(b)
	}

	var cells []string
	for _, s := range []string{"no draw open", "draw open", "window boundary", "draw closes in this block"} {
		for _, k := range []string{"Init", "Commit", "Prove", "Reg"} {
			n := covered[parityKey{s, k}]
			cells = append(cells, fmt.Sprintf("%s × %s: %d", s, k, n))
			if n == 0 {
				failures = append(failures, fmt.Sprintf("NOT EXERCISED: %s × %s", s, k))
			}
		}
	}
	t.Logf("coverage:\n  %s", strings.Join(cells, "\n  "))
	if len(failures) > 0 {
		sort.Strings(failures)
		t.Fatalf("%d disagreement(s) or gaps:\n%s", len(failures), strings.Join(failures, "\n"))
	}
}

// parityLeafDiff names the committed leaves on which the node's apply and the box's fold differ:
// keys only one of them changes, and keys both change to different values (a bond-init record is
// decoded field by field).
func parityLeafDiff(pre, post *Chain, prevRoot, committed ports.Hash, b Block, w StateRootWitness) string {
	ops, err := assembleOpsViaHead(pre, prevRoot, committed, b, w)
	if err != nil {
		return "  assemble: " + err.Error()
	}
	diff := committedLeafDiff(pre, post)
	folded := foldedChangeKeys(ops)
	var out []string
	for k := range diff {
		if _, ok := folded[k]; !ok {
			out = append(out, fmt.Sprintf("  node changes, box does not: %q", leafLabel(k)))
		}
	}
	for k := range folded {
		if _, ok := diff[k]; !ok {
			out = append(out, fmt.Sprintf("  box folds, node does not change: %q", leafLabel(k)))
		}
	}
	postLeaves := leafValueMap(post.stateRootLeavesV5())
	for _, op := range ops {
		want, ok := postLeaves[string(op.Key)]
		if !ok || bytes.Equal(op.NewValue, []byte(want)) {
			continue
		}
		var rb, rn BondInitRec
		if cbor.Unmarshal(op.NewValue, &rb) == nil && cbor.Unmarshal([]byte(want), &rn) == nil && strings.HasPrefix(string(op.Key), "bondInit") {
			out = append(out, fmt.Sprintf("  %s differs: %s", leafLabel(string(op.Key)), fieldDiff(rb, rn)))
		} else {
			out = append(out, fmt.Sprintf("  %s differs in value", leafLabel(string(op.Key))))
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func leafLabel(k string) string {
	if i := strings.IndexByte(k, 0); i >= 0 {
		return k[:i]
	}
	return k
}

func fieldDiff(box, node BondInitRec) string {
	bm, nm := map[string]string{}, map[string]string{}
	for _, p := range []struct {
		m map[string]string
		r BondInitRec
	}{{bm, box}, {nm, node}} {
		p.m["Layer"], p.m["Proved"], p.m["CommitHeight"] = fmt.Sprint(p.r.Layer), fmt.Sprint(p.r.Proved), fmt.Sprint(p.r.CommitHeight)
		p.m["ChalDraw"], p.m["Final"], p.m["Attempt"] = fmt.Sprint(p.r.ChalDraw), fmt.Sprint(p.r.Final), fmt.Sprint(p.r.Attempt)
		p.m["ProvedHeight"], p.m["Root"] = fmt.Sprint(p.r.ProvedHeight), fmt.Sprint(p.r.Root)
	}
	var d []string
	for _, k := range slices.Sorted(maps.Keys(bm)) {
		if bm[k] != nm[k] {
			d = append(d, fmt.Sprintf("%s box %s node %s", k, bm[k], nm[k]))
		}
	}
	return strings.Join(d, ", ")
}
