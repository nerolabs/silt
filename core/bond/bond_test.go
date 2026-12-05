package bond

import (
	"math/bits"
	"slices"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// testK is a small labeling-opens count for fast unit tests; production defaults
// to bond.DefaultLabelSamples (64). The construction is identical at any k>0.
const testK = 8

// A plot reloaded from persisted bytes rebuilds the same commitment (root
// re-derived, not trusted — B7) and answers challenges — the restart path.
func TestReconstructRoundTrip(t *testing.T) {
	pkA := pk(5)
	orig := Seal(pkA, 1<<20)
	got, err := Reconstruct(pkA, orig.Size, orig.Blocks())
	if err != nil {
		t.Fatalf("reconstruct: %v", err)
	}
	if got.Root != orig.Root {
		t.Fatal("reconstructed root differs — reload would advertise the wrong bond")
	}
	ans, ok := got.Answer(42, testK)
	if !ok || !Verify(pkA, got.Root, got.Size, 42, ans, testK) {
		t.Fatal("reconstructed bond cannot answer its own challenge")
	}
	// A wrong size (block count mismatch) or a corrupt block length is rejected
	// so the caller re-plots rather than trusting a bad plot.
	if _, err := Reconstruct(pkA, (1<<20)+BlockSize, orig.Blocks()); err == nil {
		t.Fatal("reconstruct accepted a block count that disagrees with size")
	}
	short := append([][]byte(nil), orig.Blocks()...)
	short[0] = short[0][:BlockSize-1]
	if _, err := Reconstruct(pkA, orig.Size, short); err == nil {
		t.Fatal("reconstruct accepted a wrong-length block")
	}
}

// A held bond answers its own space-time challenge: the seed label is read, the
// derived blocks are held, and the cheap verify passes.
func TestSpaceTimeHeldBondAnswers(t *testing.T) {
	pkA := pk(1)
	c := Seal(pkA, 1<<20)
	for _, nonce := range []uint64{1, 42, 9999} {
		ans, ok := c.AnswerSpaceTime(nonce, testK)
		if !ok {
			t.Fatalf("holder could not answer space-time nonce %d", nonce)
		}
		if len(ans.SeedLabel) != LabelSize {
			t.Fatalf("answer carries no seed label for nonce %d", nonce)
		}
		if !VerifySpaceTime(pkA, c.Root, c.Size, nonce, ans, testK) {
			t.Fatalf("valid space-time answer for nonce %d rejected", nonce)
		}
	}
}

// The seed binding has teeth: an answer that skips the seed read, or carries a
// seed label other than the committed one, fails — even if the block (space)
// proofs are perfectly valid.
func TestSpaceTimeRejectsMissingOrForgedSeed(t *testing.T) {
	pkA := pk(1)
	c := Seal(pkA, 1<<20)
	const nonce = 42

	// A space-ONLY answer (no seed label) must not satisfy a space-time challenge.
	spaceOnly, ok := c.Answer(nonce, testK)
	if !ok {
		t.Fatal("setup: space-only answer")
	}
	if VerifySpaceTime(pkA, c.Root, c.Size, nonce, spaceOnly, testK) {
		t.Fatal("an answer with no seed label passed a space-time challenge")
	}

	honest, ok := c.AnswerSpaceTime(nonce, testK)
	if !ok {
		t.Fatal("setup: space-time answer")
	}

	// Flipping one bit of the carried seed label fails (it is no longer the committed
	// label, and the derived block indices shift under it anyway).
	forged := honest
	y := append([]byte(nil), honest.SeedLabel...)
	y[len(y)-1] ^= 0x01
	forged.SeedLabel = y
	if VerifySpaceTime(pkA, c.Root, c.Size, nonce, forged, testK) {
		t.Fatal("a forged seed label passed")
	}
}

// The opened labels are chosen by the SEED LABEL, not the raw nonce — so a prover
// does not learn which labels to keep ready until it has read the plot.
func TestSpaceTimeLabelsDerivedFromWork(t *testing.T) {
	c := Seal(pk(1), 1<<20)
	const nonce = 7
	k := resolveK(testK)
	spaceOnly := openedIndices(c.seed, c.Root, c.n, nonce, k)
	ans, _ := c.AnswerSpaceTime(nonce, testK)
	spaceTime := openedIndices(c.seed, c.Root, c.n, sampleNonce(challengeSeedST(c.Root, nonce, ans.SeedLabel)), k, seedIndex(c.Root, c.n, nonce))
	if slices.Equal(spaceOnly, spaceTime) {
		t.Fatal("space-time opens equal the raw-nonce opens — the seed label does not steer label selection")
	}
}

// pk fakes a validator ed25519 public key for tests: the bond seed is H(pk, n),
// and bond treats pk as opaque bytes, so any distinct 32 bytes stand in for a key.
func pk(b byte) []byte { h := ports.HashBytes([]byte{b}); return h[:] }

// BenchmarkSeal reports the plot (and therefore re-plot) cost per bond size — the
// constant behind the tuning claim "re-plot ≫ one epoch." Run with `go test
// ./core/bond -run x -bench Seal -benchmem`. Every 32 bytes of the plot is one
// sequential label over its predecessor and DRSample parents; that expense is the
// Sybil cost and the anti-release floor.
func BenchmarkSeal(b *testing.B) {
	for _, size := range []int64{1 << 20, 4 << 20, 16 << 20} {
		b.Run(sizeLabel(size), func(b *testing.B) {
			b.SetBytes(size)
			for i := 0; i < b.N; i++ {
				_ = Seal(pk(byte(i)), size)
			}
		})
	}
}

func sizeLabel(size int64) string {
	switch {
	case size >= 1<<20:
		return itoa(size>>20) + "MiB"
	default:
		return itoa(size>>10) + "KiB"
	}
}

func itoa(x int64) string {
	if x == 0 {
		return "0"
	}
	var b []byte
	for x > 0 {
		b = append([]byte{byte('0' + x%10)}, b...)
		x /= 10
	}
	return string(b)
}

// The plot must be a deterministic function of identity: the same node
// regenerates the same bond (so it can re-plot on setup), and two identities
// get genuinely distinct plots (so N Sybils are N distinct blobs on disk).
func TestPlotDeterministicAndIdentityBound(t *testing.T) {
	a := Seal(pk(1), 1<<20)
	b := Seal(pk(1), 1<<20)
	if a.Root != b.Root {
		t.Fatal("same identity produced a different plot — cannot regenerate")
	}
	other := Seal(pk(2), 1<<20)
	if a.Root == other.Root {
		t.Fatal("two identities produced the same plot — bonds not identity-bound")
	}
}

// A label depends on its predecessor's and its parents' labels, so it cannot be
// recomputed in isolation: perturbing any of them changes it. This is the edge set
// that makes recomputing a discarded label a walk back through the graph.
func TestLabelDependsOnItsPredecessorAndParents(t *testing.T) {
	const n = 1024
	seed := plotSeedN(pk(7), n)
	plot := make([]ports.Hash, n)
	honest := func(j int) ports.Hash { return plot[j] }
	for i := range plot {
		plot[i] = labelOf(seed, i, honest)
	}
	const target = n - 1
	if labelOf(seed, target, honest) != plot[target] {
		t.Fatal("recomputing a label from the true labels must reproduce it")
	}
	perturbed := func(bad int) func(int) ports.Hash {
		return func(j int) ports.Hash {
			l := plot[j]
			if j == bad {
				l[0] ^= 0xff
			}
			return l
		}
	}
	if labelOf(seed, target, perturbed(target-1)) == plot[target] {
		t.Fatal("a label does not depend on its predecessor — the plot is not chained")
	}
	for m, p := range parentIndices(seed, target) {
		if labelOf(seed, target, perturbed(p)) == plot[target] {
			t.Fatalf("a label does not depend on its parent %d (node %d) — the graph has no depth", m, p)
		}
	}
}

// Parents are always earlier nodes (a DAG, never a cycle) and deterministic from the
// public (seed, i).
func TestParentIndicesAreEarlierAndDeterministic(t *testing.T) {
	const n = 1 << 14
	seed := plotSeedN(pk(3), n)
	for i := 1; i < n; i++ {
		p1 := parentIndices(seed, i)
		p2 := parentIndices(seed, i)
		for k, p := range p1 {
			if p < 0 || p >= i {
				t.Fatalf("node %d parent %d = %d is not an earlier node", i, k, p)
			}
			if p != p2[k] {
				t.Fatalf("node %d parent %d not deterministic", i, k)
			}
		}
	}
}

// DRSample draws a parent's distance log-uniformly, so parents spread across every
// distance band rather than clustering near the node. A draw that collapsed to short
// edges would leave the graph shallow and a discarded label cheap to recompute.
func TestParentDistancesSpanEveryBand(t *testing.T) {
	const n = 1 << 16
	seed := plotSeedN(pk(4), n)
	bands := make([]int, 17)
	for i := n / 2; i < n; i++ {
		for _, p := range parentIndices(seed, i) {
			bands[bits.Len(uint(i-p))]++
		}
	}
	for b := 2; b <= 15; b++ {
		if bands[b] == 0 {
			t.Fatalf("no parent at distance 2^%d — the draw is not log-uniform: %v", b-1, bands)
		}
	}
	if long := bands[15] + bands[16]; long < (n/2)*plotParents/32 {
		t.Fatalf("only %d of %d parents reach past distance 2^14: %v", long, (n/2)*plotParents, bands)
	}
}

// A node that HOLDS its bond can answer any challenge, and the verifier
// confirms it against only the committed root.
func TestHeldBondAnswersItsOwnChallenge(t *testing.T) {
	pkA := pk(1)
	c := Seal(pkA, 1<<20) // 1 MiB
	for _, nonce := range []uint64{1, 42, 9999} {
		ans, ok := c.Answer(nonce, testK)
		if !ok {
			t.Fatalf("holder could not answer nonce %d", nonce)
		}
		if !Verify(pkA, c.Root, c.Size, nonce, ans, testK) {
			t.Fatalf("valid held answer for nonce %d rejected", nonce)
		}
	}
}

// Test-the-adversary: a prover that does NOT hold the bytes cannot
// satisfy the root. Corrupting a probed block, or answering with another
// identity's bond, both fail — so passing genuinely proves held storage.
func TestForgedOrUnheldBondFails(t *testing.T) {
	pkA := pk(1)
	c := Seal(pkA, 1<<20)
	ans, ok := c.Answer(42, testK)
	if !ok {
		t.Fatal("setup: holder should answer")
	}

	// Corrupt any one opened label: the multiproof no longer folds to the committed
	// root, i.e. the prover no longer has the real bytes.
	for j := 0; j < len(ans.Labels)/LabelSize; j++ {
		bad := ans
		bad.Labels = append([]byte(nil), ans.Labels...)
		bad.Labels[j*LabelSize] ^= 0xff
		if Verify(pkA, c.Root, c.Size, 42, bad, testK) {
			t.Fatalf("forged label %d accepted — storage not actually proven", j)
		}
	}
	// So does corrupting any sibling, dropping one, or appending one.
	for j := 0; j < len(ans.Siblings)/LabelSize; j++ {
		bad := ans
		bad.Siblings = append([]byte(nil), ans.Siblings...)
		bad.Siblings[j*LabelSize] ^= 0xff
		if Verify(pkA, c.Root, c.Size, 42, bad, testK) {
			t.Fatalf("forged sibling %d accepted", j)
		}
	}
	short := ans
	short.Siblings = ans.Siblings[:len(ans.Siblings)-LabelSize]
	long := ans
	long.Siblings = append(append([]byte(nil), ans.Siblings...), make([]byte, LabelSize)...)
	if Verify(pkA, c.Root, c.Size, 42, short, testK) || Verify(pkA, c.Root, c.Size, 42, long, testK) {
		t.Fatal("a multiproof with a missing or surplus sibling accepted")
	}

	// Another identity's bond does not answer for this root (identity-bound).
	other, ok := Seal(pk(2), 1<<20).Answer(42, testK)
	if !ok {
		t.Fatal("setup: other holder should answer its own bond")
	}
	if Verify(pkA, c.Root, c.Size, 42, other, testK) {
		t.Fatal("another identity's bond satisfied this root — bonds are not identity-bound")
	}
}
