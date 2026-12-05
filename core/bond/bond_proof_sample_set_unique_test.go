package bond

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// THE SAMPLE SET HAS ONE VALUE (red team R3-5, R3-6, ported from the VDF era).
//
// The labels a space-time answer opens are drawn from one hash of the seed label (sampleNonce
// over challengeSeedST). The only input a prover controls is the seed label it carries, so the
// only way to re-roll the draw is to carry a different one. VerifySpaceTime requires the carried
// seed label to be the committed label at the seed index, which the multiproof folds to the root.
// So there is exactly one opened set per (root, nonce) and nothing to grind.
//
// Each grinding test runs the same attack twice: against the shipped verifier, where it must
// fail, and against a CONTROL verifier with only the seed-label binding removed, where it must
// succeed. The control is what shows the binding, not luck, is what stops it.

// verifySpaceTimeTrustingSeed is the control: VerifySpaceTime without the check that the carried
// seed label is the committed one.
func verifySpaceTimeTrustingSeed(pk []byte, root ports.Hash, size int64, nonce uint64, a Answer, k int) bool {
	n := NumLabels(size)
	seed := plotSeedN(pk, n)
	kk := resolveK(k)
	si := seedIndex(root, n, nonce)
	if len(a.SeedLabel) != LabelSize {
		return false
	}
	eff := sampleNonce(challengeSeedST(root, nonce, a.SeedLabel))
	idx := openedIndices(seed, root, n, eff, kk, si)
	labels, ok := checkOpened(root, n, idx, a)
	return ok && checkLabels(seed, root, n, eff, kk, idx, labels)
}

// fakeSeed is the i-th seed label a grinding prover tries.
func fakeSeed(i int) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(i))
	h := sha256.Sum256(append([]byte("grind"), b[:]...))
	return h[:]
}

// reopen builds a space-time answer for nonce around a chosen seed label, opening the labels that
// seed label draws.
func reopen(c *Commitment, nonce uint64, seedLabel []byte, k int) (Answer, bool) {
	si := seedIndex(c.Root, c.n, nonce)
	labels, sib, ok := c.open(openedIndices(c.seed, c.Root, c.n, sampleNonce(challengeSeedST(c.Root, nonce, seedLabel)), resolveK(k), si))
	if !ok {
		return Answer{}, false
	}
	return Answer{PK: c.pk, Labels: labels, Siblings: sib, SeedLabel: append([]byte(nil), seedLabel...)}, true
}

func TestSpaceTimeRefusesAnyOtherSeedLabel(t *testing.T) {
	pkA := pk(41)
	const size = 1 << 20
	c := Seal(pkA, size)
	const nonce = 7
	honest, ok := c.AnswerSpaceTime(nonce, testK)
	if !ok || !VerifySpaceTime(pkA, c.Root, size, nonce, honest, testK) {
		t.Fatal("setup: the honest answer must verify")
	}
	for i := 0; i < 64; i++ {
		a, ok := reopen(c, nonce, fakeSeed(i), testK)
		if !ok {
			continue
		}
		if VerifySpaceTime(pkA, c.Root, size, nonce, a, testK) {
			t.Fatalf("an answer carrying a seed label other than the committed one verified (try %d): the opened set can be re-rolled", i)
		}
	}
	// The answer must also not verify with the seed label missing or truncated.
	for _, bad := range [][]byte{nil, honest.SeedLabel[:LabelSize-1]} {
		a := honest
		a.SeedLabel = bad
		if VerifySpaceTime(pkA, c.Root, size, nonce, a, testK) {
			t.Fatalf("an answer with a %d-byte seed label verified", len(bad))
		}
	}
}

// What re-rolling would buy: a prover that dropped part of its plot fails most draws, but if it
// could carry any seed label it would keep the first draw that misses everything it dropped.
func TestPartialPlotCannotGrindTheSampleSet(t *testing.T) {
	pkA := pk(42)
	const size = 4 << 20
	c := Seal(pkA, size)
	k := DefaultLabelSamples

	nb := NumBlocks(size)
	dropped := 0
	for b := 0; b < nb; b += 50 {
		c.blocks[b] = nil
		dropped++
	}
	// A nonce whose seed label is held and whose committed draw misses: the partial prover,
	// playing straight, cannot answer it.
	var nonce uint64
	for nonce = 1; ; nonce++ {
		si := seedIndex(c.Root, c.n, nonce)
		if c.blocks[si/LabelsPerBlock] == nil {
			continue
		}
		if _, ok := c.AnswerSpaceTime(nonce, k); !ok {
			break
		}
	}
	const maxTries = 8192
	ground := -1
	for i := 0; i < maxTries; i++ {
		a, ok := reopen(c, nonce, fakeSeed(i), k)
		if !ok {
			continue // the fake draw also hits a dropped block
		}
		if VerifySpaceTime(pkA, c.Root, size, nonce, a, k) {
			t.Fatalf("a prover missing %d of %d blocks passed nonce %d by carrying a chosen seed label (try %d)", dropped, nb, nonce, i)
		}
		if ground < 0 && verifySpaceTimeTrustingSeed(pkA, c.Root, size, nonce, a, k) {
			ground = i
		}
	}
	if ground < 0 {
		t.Fatalf("CONTROL FAILED: no chosen seed label within %d tries passed even the verifier that trusts it, "+
			"so this test is not measuring the binding", maxTries)
	}
	t.Logf("against a verifier trusting the carried seed label, try %d passes; the shipped verifier refused all %d", ground, maxTries)
}

// The labeling opens bound an ε-inconsistent plot at (1-ε)^k for ONE draw. If the draw were
// re-rollable, a prover could seal a plot with a tenth of its labels left zero and re-roll until
// every labeling open lands on a consistent node: 0.9^64 ≈ 1/850 per draw.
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
	// A nonce whose committed draw hits a zeroed label, so playing straight fails.
	nonce := uint64(1)
	for ; ; nonce++ {
		a, ok := c.AnswerSpaceTime(nonce, k)
		if !ok || !VerifySpaceTime(pkA, c.Root, size, nonce, a, k) {
			break
		}
	}
	const maxTries = 20000
	ground := -1
	for i := 0; i < maxTries; i++ {
		y := fakeSeed(i)
		clean := !slices.ContainsFunc(labelIndices(c.Root, n, sampleNonce(challengeSeedST(c.Root, nonce, y)), k), junk)
		if !clean {
			continue
		}
		a, ok := reopen(c, nonce, y, k)
		if !ok {
			continue
		}
		if VerifySpaceTime(pkA, c.Root, size, nonce, a, k) {
			t.Fatalf("a plot with 10%% of its labels left zero passed the k=%d labeling check with a chosen seed label (try %d)", k, i)
		}
		if ground < 0 && verifySpaceTimeTrustingSeed(pkA, c.Root, size, nonce, a, k) {
			ground = i
		}
	}
	if ground < 0 {
		t.Fatalf("CONTROL FAILED: no chosen seed label within %d tries passed the verifier that trusts it", maxTries)
	}
}

// TestAnAnswerHasOneEncoding: DecodeAnswer accepts exactly EncodeAnswer's bytes. A retired key, an
// unknown key, or a non-minimal re-encoding of the same answer is refused.
func TestAnAnswerHasOneEncoding(t *testing.T) {
	c := Seal(pk(45), 1<<20)
	a, ok := c.AnswerSpaceTime(3, testK)
	if !ok {
		t.Fatal("setup: answer")
	}
	enc, err := EncodeAnswer(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAnswer(enc); err != nil {
		t.Fatalf("the canonical encoding was refused: %v", err)
	}
	// Key 4 (a retired VDF output) appended to the map.
	withKey4 := append([]byte{enc[0] + 1}, enc[1:]...)
	withKey4 = append(withKey4, 0x04, 0x41, 0x00)
	if _, err := DecodeAnswer(withKey4); err == nil {
		t.Fatal("an answer carrying retired key 4 was accepted")
	}
	// A non-minimal length: re-encode the first byte-string header with a one-byte length prefix
	// where the canonical form uses the short form or vice versa is hard to place generically, so
	// use an indefinite-length map instead (major type 5, additional info 31).
	indef := append([]byte{0xbf}, enc[1:]...)
	indef = append(indef, 0xff)
	if _, err := DecodeAnswer(indef); err == nil {
		t.Fatal("an indefinite-length re-encoding of the same answer was accepted")
	}
}
