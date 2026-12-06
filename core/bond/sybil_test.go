package bond

import (
	"slices"
	"testing"
)

// A plot answers only while it holds its labels. A prover that keeps the commitment
// and the block-level tree but frees the plot, intending to recompute on demand,
// holds no label to open and no seed label to draw the samples from.
func TestReleasedPlotCannotAnswer(t *testing.T) {
	pkA := pk(9)
	c := Seal(pkA, 1<<20)
	if _, ok := c.AnswerSpaceTime(5, testK); !ok {
		t.Fatal("setup: the held plot must answer")
	}
	c.ReleaseBlocks()
	if _, ok := c.AnswerSpaceTime(5, testK); ok {
		t.Fatal("a released plot still answered a space-time challenge")
	}
	if _, ok := c.Answer(5, testK); ok {
		t.Fatal("a released plot still answered a space-only challenge")
	}
}

// The samples are drawn from a plot label read FIRST (seedIndex), and that label is
// opened under the same multiproof as the rest of the answer. An answer whose seed
// label is not the committed one fails, so a draw from public data alone, or from
// another plot's label, buys nothing.
func TestSampleDrawBoundToPlotRead(t *testing.T) {
	pkA := pk(4)
	c := Seal(pkA, 1<<20)
	const nonce = 123

	honest, ok := c.AnswerSpaceTime(nonce, testK)
	if !ok || !VerifySpaceTime(pkA, c.Root, c.Size, nonce, honest, testK) {
		t.Fatal("setup: honest space-time answer must verify")
	}
	si := seedIndex(c.Root, c.n, nonce)
	idx := openedIndices(c.seed, c.Root, c.n, sampleNonce(challengeSeedST(c.Root, nonce, honest.SeedLabel)), resolveK(testK), si)
	at := slices.Index(idx, si)
	if at < 0 {
		t.Fatal("the space-time opens do not include the seed label")
	}
	want, _ := c.label(si)
	if string(honest.Labels[at*LabelSize:(at+1)*LabelSize]) != string(want[:]) || string(honest.SeedLabel) != string(want[:]) {
		t.Fatal("the answer's seed label is not the plot's label at seedIndex")
	}

	// (a) Tamper the opened seed label: it no longer folds to the committed root.
	tampered := honest
	tampered.Labels = append([]byte(nil), honest.Labels...)
	tampered.Labels[at*LabelSize] ^= 0xff
	if VerifySpaceTime(pkA, c.Root, c.Size, nonce, tampered, testK) {
		t.Fatal("a tampered seed label passed")
	}

	// (b) Leave the seed label out of the opens, as a prover that never read the plot would.
	missing := honest
	missing.Labels = append(append([]byte(nil), honest.Labels[:at*LabelSize]...), honest.Labels[(at+1)*LabelSize:]...)
	if VerifySpaceTime(pkA, c.Root, c.Size, nonce, missing, testK) {
		t.Fatal("an answer with no opened seed label passed")
	}

	// (c) Draw from ANOTHER plot's label at the same position: the draw is consistent with
	// that label, but the label does not fold to this root.
	other := Seal(pk(5), 1<<20)
	foreign, _ := other.label(si)
	cidx := openedIndices(c.seed, c.Root, c.n, sampleNonce(challengeSeedST(c.Root, nonce, foreign[:])), resolveK(testK), si)
	labels, sib, ok := c.open(cidx)
	if !ok {
		t.Fatal("setup: open the honest labels for the crossed answer")
	}
	cat := slices.Index(cidx, si)
	copy(labels[cat*LabelSize:], foreign[:])
	crossed := Answer{PK: pkA, Labels: labels, Siblings: sib, SeedLabel: foreign[:]}
	if VerifySpaceTime(pkA, c.Root, c.Size, nonce, crossed, testK) {
		t.Fatal("a draw from another plot's label passed")
	}
}

// Distinct identities produce distinct plots, so cost lives in the proof and the
// root-owner dedup is only a same-root tiebreak. This records the coupling so a change
// that re-collapses plots is caught here too.
func TestDistinctIdentitiesDistinctPlots(t *testing.T) {
	a := Seal(pk(1), 1<<20)
	b := Seal(pk(2), 1<<20)
	if a.Root == b.Root {
		t.Fatal("two identities share a plot root — cost would not scale with identities")
	}
}
