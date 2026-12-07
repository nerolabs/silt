package chain

import (
	"crypto/ed25519"
	"fmt"
	"testing"

	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/ports"
)

// memPlotBlocks is an in-memory ports.PlotBlocks for sealing in tests.
type memPlotBlocks struct{ b [][]byte }

func (m *memPlotBlocks) ReadBlock(i int, into []byte) error {
	if i < 0 || i >= len(m.b) || m.b[i] == nil {
		return fmt.Errorf("no block %d", i)
	}
	copy(into, m.b[i])
	return nil
}

func (m *memPlotBlocks) WriteBlock(i int, b []byte) error {
	if i < 0 || i >= len(m.b) {
		return fmt.Errorf("block %d out of range", i)
	}
	m.b[i] = append([]byte(nil), b...)
	return nil
}

func (m *memPlotBlocks) BlockRef(i int) []byte {
	if i < 0 || i >= len(m.b) {
		return nil
	}
	return m.b[i]
}

// wireStackedVerifiers injects the REAL core/bond verifiers, as the node does.
func wireStackedVerifiers(c *Chain) {
	c.SetStackedVerifiers(
		func(pk []byte, size int64, layers int, attempt uint64, layer int, root, below, chal ports.Hash, k int, proof []byte) bool {
			p, err := bond.DecodeLayerProof(proof)
			return err == nil && bond.VerifyLayer(pk, size, layers, attempt, layer, root, below, chal, k, p)
		},
		func(root ports.Hash, size int64, nonce uint64, answer []byte) bool {
			a, err := bond.DecodeAnswer(answer)
			return err == nil && bond.VerifyPossession(root, size, nonce, a)
		})
}

// stackedRig is a four-validator objective chain with stacked bonds active: every block is
// proposed by the height's round-0 designee (so the init-challenge beacon moves as on a live
// network) and attested by the other three.
type stackedRig struct {
	t    *testing.T
	c    *Chain
	vals []ed25519.PrivateKey
	bk   *beaconKeys
}

func newStackedRig(t *testing.T) *stackedRig {
	t.Helper()
	vals := []ed25519.PrivateKey{key(1), key(2), key(3), key(4)}
	c := New(Config{Quorum: 3, MinBond: 128 << 10, ByzantineQuorum: true, StackedActivationHeight: 1}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	wireStackedVerifiers(c)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range vals {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, vals[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	return &stackedRig{t: t, c: c, vals: vals, bk: newBeaconKeys(vals...)}
}

// next appends a block built by mod, proposed by the round-0 designee with honest beacon fields.
func (r *stackedRig) next(mod func(b *Block)) error {
	prev, h := r.c.Head()
	b := &Block{Version: 1, Height: h, Prev: prev}
	if mod != nil {
		mod(b)
	}
	prop, ok := r.bk.designee(r.c, h)
	if !ok {
		prop = r.vals[0]
	}
	r.bk.fill(r.c, b, idOfKey(prop))
	if emptyOfWork(b) && !r.c.BeaconAwaiting(h) {
		b.Entries = []ports.Entry{entry(byte(h))}
	}
	Sign(b, prop)
	for _, v := range r.vals {
		if idOfKey(v) != idOfKey(prop) {
			b.Atts = append(b.Atts, Attest(b, v))
		}
	}
	return r.c.Append(*b)
}

func (r *stackedRig) mustNext(mod func(b *Block)) {
	r.t.Helper()
	if err := r.next(mod); err != nil {
		r.t.Fatal(err)
	}
}

// awaitChallenge appends blocks until the draw id's open layer waits for has closed, and
// returns the layer's challenge.
func (r *stackedRig) awaitChallenge(id ports.NodeID, layer uint32) ports.Hash {
	r.t.Helper()
	for i := 0; i < 200; i++ {
		rec := r.c.bondInit[id]
		if ms, ok := r.c.DrawOf(rec.ChalDraw); ok {
			return InitChallenge(ms.R, id, rec.Attempt, layer, rec.Root)
		}
		r.mustNext(nil)
	}
	r.t.Fatal("the challenge draw never closed")
	return ports.Hash{}
}

// TestStackedInitializationEndToEnd drives a real stacked plot through the chain: every layer
// committed, challenged by the beacon draw after it and proved with the real core/bond
// verifier, then a v6 BondReg with a real possession proof seats the identity. It also checks the
// refusals that matter once stacked bonds are active: a v5-format registration, a registration for
// a root no initialization proved, and a proof submitted before its challenge exists.
func TestStackedInitializationEndToEnd(t *testing.T) {
	r := newStackedRig(t)
	c := r.c
	const size = 256 << 10
	staker := key(77)
	id := ports.NodeID(stakerID(staker))
	sp := bond.NewStackedPlot(staker.Public().(ed25519.PublicKey), size, StackLayers, 0)
	chainID := c.ChainID()
	for j := 0; j < StackLayers; j++ {
		if err := sp.SealLayerInto(j, &memPlotBlocks{b: make([][]byte, bond.NumBlocks(size))}, 64<<10); err != nil {
			t.Fatal(err)
		}
		r.mustNext(func(b *Block) {
			b.BondInits = []BondInit{NewBondInitCommit(staker, chainID, size, uint32(j), sp.Roots[j])}
		})
		// Too soon: the challenge draw has not closed.
		early, err := sp.ProveLayer(j, ports.Hash{0xAA}, StackInitK)
		if err != nil {
			t.Fatal(err)
		}
		rawEarly, _ := bond.EncodeLayerProof(early)
		if err := r.next(func(b *Block) {
			b.BondInits = []BondInit{NewBondInitProve(staker, chainID, size, uint32(j), rawEarly)}
		}); err == nil {
			t.Fatal("a proof was accepted before its challenge draw closed")
		}
		chal := r.awaitChallenge(id, uint32(j))
		lp, err := sp.ProveLayer(j, chal, StackInitK)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := bond.EncodeLayerProof(lp)
		if j == 0 { // a proof against another challenge is refused
			bad, _ := sp.ProveLayer(j, ports.Hash{0xEE}, StackInitK)
			rawBad, _ := bond.EncodeLayerProof(bad)
			if err := r.next(func(b *Block) {
				b.BondInits = []BondInit{NewBondInitProve(staker, chainID, size, uint32(j), rawBad)}
			}); err == nil {
				t.Fatal("a layer proof for a challenge of the prover's choosing was accepted")
			}
		}
		r.mustNext(func(b *Block) {
			b.BondInits = []BondInit{NewBondInitProve(staker, chainID, size, uint32(j), raw)}
		})
		if j > 0 {
			sp.DropLayer(j - 1)
		}
	}
	rec := c.bondInit[id]
	if !rec.Done() || rec.Final != sp.Roots[StackLayers-1] {
		t.Fatalf("after proving every layer the record is %+v", rec)
	}

	// A v5-format registration (no completed stacked plot behind it) is refused once active.
	if err := r.next(func(b *Block) { b.BondRegs = []BondReg{bondReg(key(78), twoMiB, b.Prev)} }); err == nil {
		t.Fatal("a v5-format bond registration was accepted after stacked activation")
	}
	// The real v6 registration: final root, possession proof for this position's nonce.
	prev, _ := c.Head()
	ans, ok := sp.Final().AnswerPossession(BondRegNonce(prev))
	if !ok {
		t.Fatal("the staker could not answer for its own final layer")
	}
	enc, _ := bond.EncodeAnswer(ans)
	// A registration naming another root is refused.
	wrong := NewBondReg(staker, sp.Roots[0], size, enc, prev, 0)
	if err := r.next(func(b *Block) { b.BondRegs = []BondReg{wrong} }); err == nil {
		t.Fatal("a v6 registration for a root no initialization bound was accepted")
	}
	reg := NewBondReg(staker, sp.Roots[StackLayers-1], size, enc, prev, 0)
	r.mustNext(func(b *Block) { b.BondRegs = []BondReg{reg} })
	if c.bonded[id] != size {
		t.Fatalf("the staker is not bonded after its v6 registration (bonded=%d)", c.bonded[id])
	}
}

func stakerID(k ed25519.PrivateKey) [32]byte {
	return BondReg{Validator: k.Public().(ed25519.PublicKey)}.ValidatorID()
}

// TestARetriedInitializationNeedsAResealedPlot (MFL Council, 5 Dec 2026, Must 1): the chain counts
// an identity's initializations, and the plot seed folds the count in, so a retry after an expired
// initialization cannot reuse the plot it already sealed: drawing another challenge costs a full
// reseal. CONTROL: the same plot proves its layer on the first attempt, so the refusal on the retry
// is the attempt binding and not a broken proof.
func TestARetriedInitializationNeedsAResealedPlot(t *testing.T) {
	defer func(w, g, cd uint64) { stackProveWindow, stackSealGrace, stackCooldown = w, g, cd }(stackProveWindow, stackSealGrace, stackCooldown)
	stackProveWindow, stackSealGrace, stackCooldown = 40, 3, 2

	r := newStackedRig(t)
	c := r.c
	const size = 256 << 10
	staker := key(79)
	id := ports.NodeID(stakerID(staker))
	chainID := c.ChainID()
	pub := staker.Public().(ed25519.PublicKey)
	seal := func(attempt uint64) *bond.StackedPlot {
		sp := bond.NewStackedPlot(pub, size, StackLayers, attempt)
		if err := sp.SealLayerInto(0, &memPlotBlocks{b: make([][]byte, bond.NumBlocks(size))}, 64<<10); err != nil {
			t.Fatal(err)
		}
		return sp
	}
	prove := func(sp *bond.StackedPlot) BondInit {
		chal := r.awaitChallenge(id, 0)
		lp, err := sp.ProveLayer(0, chal, StackInitK)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := bond.EncodeLayerProof(lp)
		return NewBondInitProve(staker, chainID, size, 0, raw)
	}
	commit := func(sp *bond.StackedPlot) {
		t.Helper()
		r.mustNext(func(b *Block) { b.BondInits = []BondInit{NewBondInitCommit(staker, chainID, size, 0, sp.Roots[0])} })
	}
	// Let the record expire and its cooldown pass.
	expire := func() {
		t.Helper()
		for {
			_, h := c.Head()
			rec := c.bondInit[id]
			if expired, until := rec.expiredAt(h); expired && h >= until {
				return
			}
			if err := r.next(nil); err != nil {
				t.Fatal(err)
			}
		}
	}

	first := seal(0)
	commit(first)
	if got := c.bondInit[id].Attempt; got != 0 {
		t.Fatalf("the first initialization is attempt %d, want 0", got)
	}
	// CONTROL: the first attempt's plot proves its layer. Proving is checked, not applied, so the
	// record stays unproven and expires below.
	step := prove(first)
	headPrev, h := c.Head()
	if _, err := bondInitNext(c.bondInitEnvAt(h), c.bondInit[id], true, step, h, headPrev); err != nil {
		t.Fatalf("CONTROL FAILED: the attempt-0 plot cannot prove attempt 0's layer: %v", err)
	}
	expire()

	// THE ATTACK: re-commit the same plot and draw a fresh challenge without resealing.
	commit(first)
	if got := c.bondInit[id].Attempt; got != 1 {
		t.Fatalf("the retry is attempt %d, want 1", got)
	}
	again := prove(first)
	if err := r.next(func(b *Block) { b.BondInits = []BondInit{again} }); err == nil {
		t.Fatal("a retry proved its layer with the plot sealed for the previous attempt: a fresh challenge cost no reseal")
	}
	expire()

	// The honest retry: reseal for the attempt the chain will record (NextAttempt), commit, prove.
	if want := NextAttempt(c.bondInit[id], true); want != 2 {
		t.Fatalf("NextAttempt is %d, want 2", want)
	}
	resealed := seal(2)
	commit(resealed)
	ok := prove(resealed)
	if err := r.next(func(b *Block) { b.BondInits = []BondInit{ok} }); err != nil {
		t.Fatalf("the resealed plot could not prove its attempt: %v", err)
	}
}
