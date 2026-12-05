package chain

import (
	"bytes"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// THE BONDED-SET CAP (MaxBonded). Anchors keys[0] and keys[1] always seat and never count. Three
// non-anchor members sit at genesis with 2, 3 and 4 MiB, so a cap of 3 is full from the start.

const capMiB = int64(1) << 20

func buildCapFixture(t *testing.T, ttl uint64) structFixture {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 9)
	for i := range keys {
		keys[i] = key(int64(78000 + i))
	}
	anchors := map[ports.NodeID]bool{idOf(keys[0]): true, idOf(keys[1]): true}
	c := New(withMaintainers(Config{
		Quorum: 1, MinBond: 1 << 20, MinBondBytes: 1 << 20, ByzantineQuorum: true,
		Anchors: anchors, AnchorQuorum: 1, MatureValidators: 0,
		MaxBonded: 3, BondTTLBlocks: ttl,
	}), func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for i, sz := range []int64{8, 8, 2, 3, 4} {
		g.BondRegs = append(g.BondRegs, bondReg(keys[i], sz*capMiB, ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	f := structFixture{c: c, keys: keys}
	b1 := f.mkBlock(t, func(b *Block) { b.Entries = []ports.Entry{entry(1)} })
	if err := c.Append(b1); err != nil {
		t.Fatalf("fixture h1 must commit: %v", err)
	}
	if n := nonAnchorBonded(c.bonded, c.cfg.Anchors, func(ports.NodeID) bool { return false }); n != 3 {
		t.Fatalf("fixture: %d non-anchor members, want a full set of 3", n)
	}
	return f
}

// regBlock builds a block on the fixture's head carrying registrations from keys at sizes (MiB).
func (f structFixture) regBlock(t *testing.T, regs map[int]int64, order []int) Block {
	t.Helper()
	prev, _ := f.c.Head()
	return f.mkBlock(t, func(b *Block) {
		for _, i := range order {
			b.BondRegs = append(b.BondRegs, bondReg(f.keys[i], regs[i]*capMiB, prev))
		}
	})
}

func bondedIDs(c *Chain) map[ports.NodeID]int64 {
	out := map[ports.NodeID]int64{}
	for id, sz := range c.bonded {
		out[id] = sz
	}
	return out
}

// commitAndBox commits b on the fixture's chain and requires a floor box, fed the production
// bundle, to reproduce the transition.
func commitAndBox(t *testing.T, f structFixture, b Block) {
	t.Helper()
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("provider")
	}
	w, err := prov.Bundle(b)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	_, next := f.c.Head()
	parent := f.c.Blocks(next - 1)[0]
	box, err := NewBox(f.c, parent, BoxConfig{BudgetBytes: 1 << 22, ChainID: f.c.ChainID()}, prov)
	if err != nil {
		t.Fatalf("NewBox: %v", err)
	}
	assertBoxAccepts(t, box, b, w)
	if err := f.c.Append(b); err != nil {
		t.Fatalf("the node must commit the block: %v", err)
	}
}

func TestCapRefusesANewcomerThatDoesNotOutbid(t *testing.T) {
	f := buildCapFixture(t, 0)
	before := bondedIDs(f.c)
	commitAndBox(t, f, f.regBlock(t, map[int]int64{5: 2}, []int{5})) // equal to the smallest: no seat
	after := bondedIDs(f.c)
	if len(after) != len(before) {
		t.Fatalf("an equal bond must not seat on a full set: %d -> %d members", len(before), len(after))
	}
	if _, seated := after[idOf(f.keys[5])]; seated {
		t.Fatal("the newcomer seated without outbidding")
	}
}

func TestCapLargerBondEvictsTheSmallest(t *testing.T) {
	f := buildCapFixture(t, 0)
	commitAndBox(t, f, f.regBlock(t, map[int]int64{5: 5}, []int{5}))
	after := bondedIDs(f.c)
	if _, ok := after[idOf(f.keys[5])]; !ok {
		t.Fatal("a larger bond must seat on a full set")
	}
	if _, ok := after[idOf(f.keys[2])]; ok {
		t.Fatal("the smallest member (2 MiB) must lose its seat")
	}
	if n := nonAnchorBonded(f.c.bonded, f.c.cfg.Anchors, func(ports.NodeID) bool { return false }); n != 3 {
		t.Fatalf("the non-anchor set must stay at the cap, got %d", n)
	}
	for _, a := range f.keys[:2] {
		if _, ok := after[idOf(a)]; !ok {
			t.Fatal("anchors never lose their seats")
		}
	}
}

// Two newcomers in one block seat the same way whatever order the proposer lists them in: the
// 6 MiB bond evicts the 2 MiB member, and the 3 MiB one, equal to the next smallest, does not seat.
func TestCapTwoNewcomersAreOrderFree(t *testing.T) {
	roots := []ports.Hash{}
	for _, order := range [][]int{{5, 6}, {6, 5}} {
		f := buildCapFixture(t, 0)
		b := f.regBlock(t, map[int]int64{5: 6, 6: 3}, order)
		commitAndBox(t, f, b)
		after := bondedIDs(f.c)
		if _, ok := after[idOf(f.keys[5])]; !ok {
			t.Fatalf("order %v: the 6 MiB newcomer must seat", order)
		}
		if _, ok := after[idOf(f.keys[6])]; ok {
			t.Fatalf("order %v: the 3 MiB newcomer must not seat against a 3 MiB smallest", order)
		}
		if b.StateRoot == nil {
			t.Fatal("a v5 block commits its state root")
		}
		roots = append(roots, *b.StateRoot)
	}
	if roots[0] != roots[1] {
		t.Fatal("the committed state must not depend on the order the proposer listed the newcomers in")
	}
}

// On a tie for smallest, the larger id goes.
func TestCapTieEvictsTheLargerID(t *testing.T) {
	f := buildCapFixture(t, 0)
	// Resize the 3 MiB member down to 2 MiB so two members tie at 2 MiB.
	commitAndBox(t, f, f.regBlock(t, map[int]int64{3: 2}, []int{3}))
	a, b := idOf(f.keys[2]), idOf(f.keys[3])
	larger := a
	if bytes.Compare(b[:], a[:]) > 0 {
		larger = b
	}
	commitAndBox(t, f, f.regBlock(t, map[int]int64{5: 5}, []int{5}))
	if _, ok := f.c.bonded[larger]; ok {
		t.Fatal("on a tie for smallest the larger id must lose its seat")
	}
}

// With a TTL, the evicted member leaves its due-bucket, and the box reproduces that.
func TestCapEvictionLeavesTheDueBucket(t *testing.T) {
	f := buildCapFixture(t, 50)
	victim := idOf(f.keys[2])
	due := f.c.bondRegHeight[victim] + 50 + 1
	if _, in := f.c.dueBucket[due][victim]; !in {
		t.Fatal("fixture: the victim must sit in its due-bucket")
	}
	commitAndBox(t, f, f.regBlock(t, map[int]int64{5: 5}, []int{5}))
	if _, in := f.c.dueBucket[due][victim]; in {
		t.Fatal("an evicted member must leave its due-bucket")
	}
	if _, ok := f.c.bondRegHeight[victim]; ok {
		t.Fatal("an evicted member's reg height must go, as on a lapse")
	}
}

// The box trusts no size it cannot prove, and no member list it cannot complete.
func TestCapBoxStallsOnAForgedOrIncompleteSizeList(t *testing.T) {
	f := buildCapFixture(t, 0)
	b := f.regBlock(t, map[int]int64{5: 5}, []int{5})
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("provider")
	}
	honest, err := prov.Bundle(b)
	if err != nil {
		t.Fatal(err)
	}
	assertBoxAccepts(t, boxOver(t, f, prov), b, honest)
	if len(honest.BondedSizes) != 3 {
		t.Fatalf("the bundle must carry the three non-anchor sizes, got %d", len(honest.BondedSizes))
	}
	lies := map[string]func(StateRootWitness) StateRootWitness{
		"forged size": func(w StateRootWitness) StateRootWitness {
			w.BondedSizes = append([]StateRootBondedSize(nil), w.BondedSizes...)
			w.BondedSizes[0].Size += capMiB * 10 // hide the true smallest
			return w
		},
		"omitted member": func(w StateRootWitness) StateRootWitness {
			w.BondedSizes = append([]StateRootBondedSize(nil), w.BondedSizes[1:]...)
			return w
		},
		"repeated member": func(w StateRootWitness) StateRootWitness {
			w.BondedSizes = append(append([]StateRootBondedSize(nil), w.BondedSizes...), w.BondedSizes[0])
			return w
		},
	}
	for name, lie := range lies {
		out, err := boxOver(t, f, prov).Validate(b, lie(honest))
		if out == Accept {
			t.Fatalf("%s: the box accepted a lie about the bonded sizes (err %v)", name, err)
		}
	}
}

// BondRegSeatable is the policy twin of the cap pass: it must agree with what apply does.
func TestBondRegSeatableMirrorsTheCapPass(t *testing.T) {
	f := buildCapFixture(t, 0)
	newcomer, member, anchor := idOf(f.keys[5]), idOf(f.keys[3]), idOf(f.keys[0])
	cases := []struct {
		name string
		id   ports.NodeID
		size int64
		want bool
	}{
		{"newcomer equal to the smallest", newcomer, 2 * capMiB, false},
		{"newcomer larger than the smallest", newcomer, 2*capMiB + 1, true},
		{"sitting member shrinking", member, capMiB, true},
		{"anchor", anchor, capMiB, true},
	}
	for _, c := range cases {
		if got := f.c.BondRegSeatable(c.id, c.size); got != c.want {
			t.Fatalf("%s: BondRegSeatable = %v, want %v", c.name, got, c.want)
		}
	}
	uncapped := buildStructFixture(t)
	if !uncapped.c.BondRegSeatable(newcomer, capMiB) {
		t.Fatal("without a cap every registration may seat")
	}
}

// A member whose bond lapses in this same block holds no seat: the newcomer takes the seat the
// lapse frees and evicts no live member. Here the 4 MiB member lapses (TTL 1, not renewed) while
// the 2 and 3 MiB members renew; a 3 MiB newcomer seats without evicting the live 2 MiB member.
func TestCapCountsSameBlockLapses(t *testing.T) {
	f := buildCapFixture(t, 1)
	b := f.regBlock(t, map[int]int64{0: 8, 1: 8, 2: 2, 3: 3, 5: 3}, []int{0, 1, 2, 3, 5})
	commitAndBox(t, f, b)
	for _, i := range []int{2, 3, 5} {
		if _, ok := f.c.bonded[idOf(f.keys[i])]; !ok {
			t.Fatalf("key %d must hold a seat after the block", i)
		}
	}
	if _, ok := f.c.bonded[idOf(f.keys[4])]; ok {
		t.Fatal("the unrenewed member must have lapsed")
	}
}
