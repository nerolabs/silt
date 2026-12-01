package bond

import (
	"testing"

	"github.com/nerolabs/silt/core/vdf"
	"github.com/nerolabs/silt/ports"
)

// The labels a space-time answer opens are drawn from a hash of the VDF output bytes
// as the answer carries them. The VDF check reads those bytes as an integer, so the
// same group element written with leading zero bytes is the same valid output, yet it
// hashes to a different draw. A verifier that accepts any encoding of y hands the
// prover as many independent draws of the opened set as it cares to try, after the
// sequential work is done. Exactly one encoding of the output may verify.
func TestSpaceTimeRejectsNonCanonicalVDFOutput(t *testing.T) {
	pkA := pk(41)
	const size = 1 << 20
	c := Seal(pkA, size)
	p := vdf.Default()
	const nonce = 7
	honest, ok := c.AnswerSpaceTime(nonce, p, stDelay, testK)
	if !ok || !VerifySpaceTime(pkA, c.Root, size, nonce, honest, p, stDelay, testK) {
		t.Fatal("setup: the honest answer must verify")
	}

	padded := append([]byte{0}, honest.VDFY...)
	if vdfDerivedNonce(padded) == vdfDerivedNonce(honest.VDFY) {
		t.Fatal("setup: padding did not move the label draw")
	}
	if a, ok := reopen(c, nonce, padded, honest.VDFPi, testK); ok &&
		VerifySpaceTime(pkA, c.Root, size, nonce, a, p, stDelay, testK) {
		t.Errorf("a zero-padded VDF output verified: the same work yields a second, independent draw of the opened labels")
	}

}

// What the malleability buys: a prover that has dropped part of its plot fails most
// draws of the opened set, but it may re-encode one VDF output as many times as it
// likes and keep the first draw that misses everything it dropped. With the opened
// set touching a few hundred blocks, a prover missing 2% of the plot passes one draw
// with probability about 0.98^277 ≈ 0.4%, so a few hundred re-encodings, each costing
// a few hundred hashes and no sequential work, make the dropped space free.
func TestPartialPlotCannotGrindTheVDFOutputEncoding(t *testing.T) {
	pkA := pk(42)
	const size = 4 << 20
	c := Seal(pkA, size)
	p := vdf.Default()
	k := DefaultLabelSamples

	nb := NumBlocks(size)
	dropped := 0
	for b := 0; b < nb; b += 50 {
		c.blocks[b] = nil
		dropped++
	}
	frac := float64(dropped) / float64(nb)

	held := func(idx []int) bool {
		for _, x := range idx {
			if c.blocks[x/LabelsPerBlock] == nil {
				return false
			}
		}
		return true
	}

	// Find a nonce whose seed label is held, and whose canonical draw misses: the
	// partial prover, playing straight, cannot answer it.
	var nonce uint64
	var proof vdf.Proof
	for nonce = 1; ; nonce++ {
		si := seedIndex(c.Root, c.n, nonce)
		if c.blocks[si/LabelsPerBlock] == nil {
			continue
		}
		if _, ok := c.AnswerSpaceTime(nonce, p, stDelay, k); ok {
			continue
		}
		seedLabel, _ := c.label(si)
		var err error
		proof, err = vdf.Eval(p, challengeSeedST(c.Root, nonce, seedLabel[:]), stDelay)
		if err != nil {
			t.Fatal(err)
		}
		break
	}

	const maxPad = 8192
	si := seedIndex(c.Root, c.n, nonce)
	for pad := 1; pad <= maxPad; pad++ {
		y := append(make([]byte, pad), proof.Y...)
		idx := openedIndices(c.seed, c.Root, c.n, vdfDerivedNonce(y), k, si)
		if !held(idx) {
			continue
		}
		a, ok := reopen(c, nonce, y, proof.Pi, k)
		if !ok {
			continue
		}
		if VerifySpaceTime(pkA, c.Root, size, nonce, a, p, stDelay, k) {
			t.Fatalf("a prover missing %d of %d blocks (%.1f%% of the plot) failed the canonical draw for nonce %d "+
				"but passed after re-encoding the VDF output with %d leading zero bytes (one VDF evaluation, k=%d)",
				dropped, nb, 100*frac, nonce, pad, k)
		}
	}
	t.Logf("no re-encoding within %d tries passed for a prover missing %.1f%% of the plot", maxPad, 100*frac)
}

// reopen builds a space-time answer for nonce around a chosen VDF output encoding,
// opening the labels that encoding draws.
func reopen(c *Commitment, nonce uint64, y, pi []byte, k int) (Answer, bool) {
	si := seedIndex(c.Root, c.n, nonce)
	labels, sib, ok := c.open(openedIndices(c.seed, c.Root, c.n, vdfDerivedNonce(y), resolveK(k), si))
	if !ok {
		return Answer{}, false
	}
	return Answer{PK: c.pk, Labels: labels, Siblings: sib, VDFY: y, VDFPi: pi, VDFT: stDelay}, true
}

// The labeling opens bound an ε-inconsistent plot at (1-ε)^k for ONE draw of the
// opened nodes. With the draw re-rollable by re-encoding the VDF output, a prover
// can seal a plot in which a tenth of the labels are zero, never computed and free to
// store, and simply re-encode until all k labeling opens land on consistent nodes:
// 0.9^64 ≈ 1/850 per draw.
func TestInconsistentPlotCannotGrindPastTheLabelingOpens(t *testing.T) {
	pkA := pk(44)
	const size = 1 << 20
	n := NumLabels(size)
	seed := plotSeedN(pkA, n)
	k := DefaultLabelSamples
	junk := func(i int) bool { return i > 0 && i%10 == 0 }

	plot := make([]byte, n*LabelSize)
	get := func(j int) (l ports.Hash) { copy(l[:], plot[j*LabelSize:]); return l }
	for i := 0; i < n; i++ {
		if junk(i) {
			continue // left zero: never hashed, compresses to nothing
		}
		l := labelOf(seed, i, get)
		copy(plot[i*LabelSize:], l[:])
	}
	blocks := make([][]byte, NumBlocks(size))
	for b := range blocks {
		blocks[b] = plot[b*BlockSize : (b+1)*BlockSize]
	}
	c, err := Reconstruct(pkA, size, blocks)
	if err != nil {
		t.Fatal(err)
	}

	p := vdf.Default()
	// A nonce whose canonical draw hits a zeroed label, so playing straight fails.
	nonce := uint64(1)
	for ; ; nonce++ {
		a, ok := c.AnswerSpaceTime(nonce, p, stDelay, k)
		if !ok || !VerifySpaceTime(pkA, c.Root, size, nonce, a, p, stDelay, k) {
			break
		}
	}
	si := seedIndex(c.Root, n, nonce)
	seedLabel, _ := c.label(si)
	proof, err := vdf.Eval(p, challengeSeedST(c.Root, nonce, seedLabel[:]), stDelay)
	if err != nil {
		t.Fatal(err)
	}
	const maxPad = 20000
	for pad := 1; pad <= maxPad; pad++ {
		y := append(make([]byte, pad), proof.Y...)
		clean := true
		for _, v := range labelIndices(c.Root, n, vdfDerivedNonce(y), k) {
			if junk(v) {
				clean = false
				break
			}
		}
		if !clean {
			continue
		}
		a, ok := reopen(c, nonce, y, proof.Pi, k)
		if ok && VerifySpaceTime(pkA, c.Root, size, nonce, a, p, stDelay, k) {
			t.Fatalf("a plot with 10%% of its labels left zero passed the k=%d labeling check after %d re-encodings "+
				"of one VDF output", k, pad)
		}
	}
}
