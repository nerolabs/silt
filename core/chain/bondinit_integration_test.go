package chain

import (
	"crypto/ed25519"
	"fmt"
	"testing"

	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/vdf"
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
		func(pk []byte, size int64, layers int, attempt uint64, layer int, root, below ports.Hash, chalInput, vdfY, vdfPi []byte, delay uint64, k int, proof []byte) bool {
			p, err := bond.DecodeLayerProof(proof)
			return err == nil && bond.VerifyLayerWithVDF(pk, size, layers, attempt, layer, root, below, chalInput, vdfY, vdfPi, k, p, vdf.Default(), delay)
		},
		func(root ports.Hash, size int64, nonce uint64, answer []byte) bool {
			a, err := bond.DecodeAnswer(answer)
			return err == nil && bond.VerifyPossession(root, size, nonce, a)
		})
}

// TestStackedInitializationEndToEnd drives a real stacked plot through the chain: every layer
// committed, challenged by the fixed blocks after it and proved with the real core/bond verifier,
// then a v6 BondReg with a real possession proof seats the identity. It also checks the refusals
// that matter once stacked bonds are active: a v5-format registration, a registration for a root
// no initialization proved, and a proof submitted before its challenge exists.
func TestStackedInitializationEndToEnd(t *testing.T) {
	prop := key(1)
	vals := []ed25519.PrivateKey{key(2), key(3), key(4)}
	const size = 256 << 10
	c := New(Config{Quorum: 3, MinBond: 128 << 10, StackedActivationHeight: 1}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	wireStackedVerifiers(c)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range append([]ed25519.PrivateKey{prop}, vals...) {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, prop)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	next := func(mod func(b *Block)) error {
		prev, h := c.Head()
		b := &Block{Version: 1, Height: h, Prev: prev, Entries: []ports.Entry{entry(byte(h))}}
		if mod != nil {
			mod(b)
		}
		Sign(b, prop)
		for _, v := range vals {
			b.Atts = append(b.Atts, Attest(b, v))
		}
		return c.Append(*b)
	}
	mustNext := func(mod func(b *Block)) {
		t.Helper()
		if err := next(mod); err != nil {
			t.Fatal(err)
		}
	}

	staker := key(77)
	id := ports.NodeID(stakerID(staker))
	sp := bond.NewStackedPlot(staker.Public().(ed25519.PublicKey), size, StackLayers, 0)
	chainID := c.ChainID()
	for j := 0; j < StackLayers; j++ {
		if err := sp.SealLayerInto(j, &memPlotBlocks{b: make([][]byte, bond.NumBlocks(size))}, 64<<10); err != nil {
			t.Fatal(err)
		}
		mustNext(func(b *Block) {
			b.BondInits = []BondInit{NewBondInitCommit(staker, chainID, size, uint32(j), sp.Roots[j])}
		})
		rec := c.bondInit[id]
		vo, err := vdf.Eval(vdf.Default(), StackChallengeInput(rec.ChalSeed, id, uint32(j), rec.Root), c.StackInitVDFDelay())
		if err != nil {
			t.Fatal(err)
		}
		lp, err := sp.ProveLayer(j, bond.LayerChallenge(vdf.Default(), vo.Y), StackInitK)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := bond.EncodeLayerProof(lp)
		if j == 0 { // a proof against another challenge is refused
			bad, _ := sp.ProveLayer(j, ports.Hash{0xEE}, StackInitK)
			rawBad, _ := bond.EncodeLayerProof(bad)
			if err := next(func(b *Block) {
				b.BondInits = []BondInit{NewBondInitProve(staker, chainID, size, uint32(j), rawBad, vo.Y, vo.Pi)}
			}); err == nil {
				t.Fatal("a layer proof for a challenge of the prover's choosing was accepted")
			}
		}
		mustNext(func(b *Block) {
			b.BondInits = []BondInit{NewBondInitProve(staker, chainID, size, uint32(j), raw, vo.Y, vo.Pi)}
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
	if err := next(func(b *Block) { b.BondRegs = []BondReg{bondReg(key(78), twoMiB, b.Prev)} }); err == nil {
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
	if err := next(func(b *Block) { b.BondRegs = []BondReg{wrong} }); err == nil {
		t.Fatal("a v6 registration for a root no initialization bound was accepted")
	}
	reg := NewBondReg(staker, sp.Roots[StackLayers-1], size, enc, prev, 0)
	mustNext(func(b *Block) { b.BondRegs = []BondReg{reg} })
	if c.bonded[id] != size {
		t.Fatalf("the staker is not bonded after its v6 registration (bonded=%d)", c.bonded[id])
	}
}

func stakerID(k ed25519.PrivateKey) [32]byte {
	return BondReg{Validator: k.Public().(ed25519.PublicKey)}.ValidatorID()
}

// TestStackedLayerProofSheds: pruning sheds a layer proof to its digest, the shed block keeps its
// hash and is detected as shed, and a proof carried beside a disagreeing digest is refused.
func TestStackedLayerProofSheds(t *testing.T) {
	staker := key(77)
	b := Block{Version: BlockVersionWitnessable, Height: 9, Entries: []ports.Entry{entry(9)},
		BondInits: []BondInit{NewBondInitProve(staker, ports.Hash{1}, 1<<20, 0, []byte("a heavy layer proof"), nil, nil)}}
	setBlockDigests(&b)
	if b.HeavyProofsShed() || !b.CarriesHeavyProofs() {
		t.Fatal("a full block reads as shed")
	}
	h := b.Hash()
	p := b.Prune()
	if !p.HeavyProofsShed() || p.CarriesHeavyProofs() || len(p.BondInits[0].Proof) != 0 {
		t.Fatal("Prune did not shed the layer proof")
	}
	p.hashMemoSet = false
	if p.Hash() != h {
		t.Fatal("shedding a layer proof changed the block hash")
	}
	bad := b
	bad.BondInits = []BondInit{b.BondInits[0]}
	bad.BondInits[0].ProofHash = ports.Hash{0xBA, 0xD}
	if err := validateBlockDigests(&bad); err == nil {
		t.Fatal("a proof carried beside a disagreeing digest was accepted")
	}
}

// TestARetriedInitializationNeedsAResealedPlot (MFL Council, 5 Dec 2026, Must 1): the chain counts
// an identity's initializations, and the plot seed folds the count in, so a retry after an expired
// initialization cannot reuse the plot it already sealed: drawing another challenge costs a full
// reseal. CONTROL: the same plot proves its layer on the first attempt, so the refusal on the retry
// is the attempt binding and not a broken proof.
func TestARetriedInitializationNeedsAResealedPlot(t *testing.T) {
	defer func(w, g, cd uint64) { stackProveWindow, stackSealGrace, stackCooldown = w, g, cd }(stackProveWindow, stackSealGrace, stackCooldown)
	stackProveWindow, stackSealGrace, stackCooldown = 3, 3, 2

	prop := key(1)
	vals := []ed25519.PrivateKey{key(2), key(3), key(4)}
	const size = 256 << 10
	c := New(Config{Quorum: 3, MinBond: 128 << 10, StackedActivationHeight: 1}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	wireStackedVerifiers(c)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range append([]ed25519.PrivateKey{prop}, vals...) {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, prop)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	next := func(mod func(b *Block)) error {
		prev, h := c.Head()
		b := &Block{Version: 1, Height: h, Prev: prev, Entries: []ports.Entry{entry(byte(h))}}
		if mod != nil {
			mod(b)
		}
		Sign(b, prop)
		for _, v := range vals {
			b.Atts = append(b.Atts, Attest(b, v))
		}
		return c.Append(*b)
	}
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
		rec := c.bondInit[id]
		vo, err := vdf.Eval(vdf.Default(), StackChallengeInput(rec.ChalSeed, id, 0, rec.Root), c.StackInitVDFDelay())
		if err != nil {
			t.Fatal(err)
		}
		lp, err := sp.ProveLayer(0, bond.LayerChallenge(vdf.Default(), vo.Y), StackInitK)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := bond.EncodeLayerProof(lp)
		return NewBondInitProve(staker, chainID, size, 0, raw, vo.Y, vo.Pi)
	}
	commit := func(sp *bond.StackedPlot) {
		t.Helper()
		if err := next(func(b *Block) { b.BondInits = []BondInit{NewBondInitCommit(staker, chainID, size, 0, sp.Roots[0])} }); err != nil {
			t.Fatal(err)
		}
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
			if err := next(nil); err != nil {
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
	headPrev, h := c.Head()
	if _, err := bondInitNext(c.bondInitEnvAt(h), c.bondInit[id], true, prove(first), h, headPrev); err != nil {
		t.Fatalf("CONTROL FAILED: the attempt-0 plot cannot prove attempt 0's layer: %v", err)
	}
	expire()

	// THE ATTACK: re-commit the same plot and draw a fresh challenge without resealing.
	commit(first)
	if got := c.bondInit[id].Attempt; got != 1 {
		t.Fatalf("the retry is attempt %d, want 1", got)
	}
	if err := next(func(b *Block) { b.BondInits = []BondInit{prove(first)} }); err == nil {
		t.Fatal("a retry proved its layer with the plot sealed for the previous attempt: a fresh challenge cost no reseal")
	}
	expire()

	// The honest retry: reseal for the attempt the chain will record (NextAttempt), commit, prove.
	if want := NextAttempt(c.bondInit[id], true); want != 2 {
		t.Fatalf("NextAttempt is %d, want 2", want)
	}
	resealed := seal(2)
	commit(resealed)
	if err := next(func(b *Block) { b.BondInits = []BondInit{prove(resealed)} }); err != nil {
		t.Fatalf("the resealed plot could not prove its attempt: %v", err)
	}
}
