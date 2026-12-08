package bond

import (
	"crypto/sha256"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nerolabs/silt/ports"
)

// memLayers is a LayerStores over sliceBlocks, keeping every layer unless dropped.
type memLayers struct {
	nb      int
	layers  map[int]*sliceBlocks
	keepAll bool
}

func newMemLayers(size int64, keepAll bool) *memLayers {
	return &memLayers{nb: NumBlocks(size), layers: map[int]*sliceBlocks{}, keepAll: keepAll}
}

func (m *memLayers) Layer(j int) (ports.PlotBlocks, error) {
	s := newSliceBlocks(m.nb)
	m.layers[j] = s
	return s, nil
}

func (m *memLayers) Drop(j int) error {
	if !m.keepAll {
		delete(m.layers, j)
	}
	return nil
}

// sealAllLayers seals a stacked plot keeping every layer, as an initializing prover does until
// each layer is proved.
func sealAllLayers(t *testing.T, pk []byte, size int64, layers int) *StackedPlot {
	t.Helper()
	n := NumLabels(size)
	sp := &StackedPlot{Size: size, L: layers, Roots: make([]ports.Hash, layers),
		Layers: make([]*Commitment, layers), pk: pk, seed: stackSeed(pk, n, layers, 0), n: n}
	st := newMemLayers(size, true)
	for j := 0; j < layers; j++ {
		dst, _ := st.Layer(j)
		var below *Commitment
		if j > 0 {
			below = sp.Layers[j-1]
		}
		c, err := SealLayer(pk, size, layers, 0, j, below, dst, 64<<10)
		if err != nil {
			t.Fatal(err)
		}
		sp.Layers[j], sp.Roots[j] = c, c.Root
	}
	return sp
}

func chalOf(s string) ports.Hash { return sha256.Sum256([]byte(s)) }

// TestStackedSealIsDeterministicAndDropsLowerLayers: the same (pk, size, L) seals the same
// plot; SealStacked keeps only the last layer on disk; a different key, size or depth gives a
// different final root.
func TestStackedSealIsDeterministicAndDropsLowerLayers(t *testing.T) {
	pk := []byte("validator-key-A")
	const size = 256 << 10
	st := newMemLayers(size, false)
	a, err := SealStacked(pk, size, 4, 0, st, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.layers) != 1 || st.layers[3] == nil {
		t.Fatalf("SealStacked left %d layers on disk, want only the last", len(st.layers))
	}
	b := sealAllLayers(t, pk, size, 4)
	if a.Roots != nil && b.Roots[3] != a.Roots[3] {
		t.Fatal("two seals of the same (pk, size, L) differ")
	}
	for name, other := range map[string]*StackedPlot{
		"another key":   sealAllLayers(t, []byte("validator-key-B"), size, 4),
		"another depth": sealAllLayers(t, pk, size, 3),
		"another size":  sealAllLayers(t, pk, size*2, 4),
	} {
		if other.Roots[other.L-1] == a.Roots[3] {
			t.Fatalf("%s produced the same final root", name)
		}
	}
}

// TestStackedLayerProofsVerify: an honest prover's initialization proof for every layer
// verifies against the committed roots, and fails against the wrong challenge, the wrong root,
// another layer's number or another key.
func TestStackedLayerProofsVerify(t *testing.T) {
	pk := []byte("validator-key-A")
	const size, L, k = 256 << 10, 4, 40
	sp := sealAllLayers(t, pk, size, L)
	for j := 0; j < L; j++ {
		chal := chalOf("head-" + string(rune('a'+j)))
		p, err := sp.ProveLayer(j, chal, k)
		if err != nil {
			t.Fatal(err)
		}
		var below ports.Hash
		if j > 0 {
			below = sp.Roots[j-1]
		}
		if !VerifyLayer(pk, size, L, 0, j, sp.Roots[j], below, chal, k, p) {
			t.Fatalf("honest proof for layer %d rejected", j)
		}
		if VerifyLayer(pk, size, L, 0, j, sp.Roots[j], below, chalOf("another head"), k, p) {
			t.Fatalf("layer %d proof verified under another challenge", j)
		}
		if VerifyLayer([]byte("validator-key-B"), size, L, 0, j, sp.Roots[j], below, chal, k, p) {
			t.Fatalf("layer %d proof verified under another key", j)
		}
		if j > 0 && VerifyLayer(pk, size, L, 0, j, sp.Roots[j], chalOf("not the lower root"), chal, k, p) {
			t.Fatalf("layer %d proof verified against the wrong lower root", j)
		}
	}
}

// TestStackedLayerProofCatchesAnInconsistentLayer: a prover whose layer j has a fraction of
// labels that were not computed (zeroed, i.e. free to store) commits that layer and is caught by
// the initialization opens with probability about 1−(1−ε)^k. With ε = 10% and k = 100 the
// pass probability is 2.7e-5; the test runs several challenges and requires every one to fail.
//
// ADVERSARY-HOLDS: InconsistentLayer -- the prover commits a layer 10% of whose blocks were never
// computed (zeroed: free to store) under its real root, and answers every challenge from it.
// CAPABILITY-CONTROL: InconsistentLayer -- TestStackedLayerProofsVerify: the same prover over an
// honestly sealed layer passes every challenge, so the inconsistency is what fails it.
func TestStackedLayerProofCatchesAnInconsistentLayer(t *testing.T) {
	pk := []byte("validator-key-A")
	const size, L, k = 256 << 10, 3, 100
	n := NumLabels(size)
	sp := sealAllLayers(t, pk, size, L)
	// Corrupt 10% of layer 1's blocks (zero them) and recommit: the prover now holds a layer
	// whose committed bytes are not the labeling.
	src := sp.Layers[1].src.(*sliceBlocks)
	bad := 0
	for b := range src.b {
		if b%10 == 3 {
			src.b[b] = make([]byte, BlockSize)
			bad++
		}
	}
	re, err := ReconstructFrom(pk, size, src)
	if err != nil {
		t.Fatal(err)
	}
	re.seed = stackSeed(pk, n, L, 0)
	sp.Layers[1], sp.Roots[1] = re, re.Root
	for c := 0; c < 5; c++ {
		chal := chalOf("challenge-" + string(rune('a'+c)))
		p, err := sp.ProveLayer(1, chal, k)
		if err != nil {
			t.Fatal(err)
		}
		if VerifyLayer(pk, size, L, 0, 1, sp.Roots[1], sp.Roots[0], chal, k, p) {
			t.Fatalf("a layer with %d of %d blocks never computed passed initialization (challenge %d)", bad, len(src.b), c)
		}
	}
}

// TestStackedRebuildCostOfOneDroppedLabel measures the space gap's other side: a prover that
// keeps the last layer but drops some labels, and keeps NOTHING of the lower layers, must rebuild
// a dropped label from scratch. This counts the distinct labels it must hash to rebuild one
// last-layer label, for L = 1..6, on a small plot (structure only: no hashing). On v5 (L = 1)
// with the label's parents kept, the red team's attack cost 1 hash. Here every lower layer is
// absent, so the count is the label's whole ancestry.
func TestStackedRebuildCostOfOneDroppedLabel(t *testing.T) {
	const size = 256 << 10
	n := NumLabels(size)
	for L := 1; L <= 6; L++ {
		seed := stackSeed([]byte("validator-key-A"), n, L, 0)
		// Cost to rebuild layer-(L-1) label x when the last layer is otherwise intact: its
		// same-layer parents are stored (1 hash for them: none), but its expander parents need
		// layer L-2, which is absent entirely, and so on down.
		total := 0
		samples := 0
		for x := n / 3; x < n; x += n / 7 {
			need := map[[2]int]bool{}
			var visit func(layer, i int)
			visit = func(layer, i int) {
				k := [2]int{layer, i}
				if need[k] {
					return
				}
				need[k] = true
				if layer < L-1 { // a lower layer is not stored: its in-layer parents are needed too
					if i > 0 {
						visit(layer, i-1)
						for _, p := range stackParents(seed, i) {
							visit(layer, p)
						}
					}
				}
				if layer > 0 {
					for _, p := range expanderParents(seed, layer, i, n) {
						visit(layer-1, p)
					}
				}
			}
			visit(L-1, x)
			total += len(need)
			samples++
		}
		avg := total / samples
		t.Logf("L=%d: rebuilding one dropped last-layer label hashes %d labels on average (%.1f%% of one layer, n=%d)", L, avg, 100*float64(avg)/float64(n), n)
		if L >= 3 && avg < n/4 {
			t.Errorf("L=%d: rebuilding one label costs only %d hashes (< n/4): the stacking does not force a long rebuild", L, avg)
		}
	}
}

// TestStackedPossessionProofs: the final layer's possession proof verifies against its root;
// fails with another seed label, another root or nonce; and a prover whose final layer was
// released cannot answer.
func TestStackedPossessionProofs(t *testing.T) {
	pk := []byte("validator-key-A")
	const size, L = 256 << 10, 3
	sp, err := SealStacked(pk, size, L, 0, newMemLayers(size, false), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	final := sp.Final()
	a, ok := final.AnswerPossession(7)
	if !ok {
		t.Fatal("an honest holder could not answer")
	}
	if !VerifyPossession(sp.Roots[L-1], size, 7, a) {
		t.Fatal("an honest possession proof was rejected")
	}
	forged := a
	forged.SeedLabel = append([]byte(nil), a.SeedLabel...)
	forged.SeedLabel[0] ^= 1
	if VerifyPossession(sp.Roots[L-1], size, 7, forged) {
		t.Fatal("a proof carrying another seed label verified")
	}
	if VerifyPossession(sp.Roots[L-1], size, 7, Answer{PK: a.PK, Labels: a.Labels, Siblings: a.Siblings}) {
		t.Fatal("a proof carrying no seed label verified")
	}
	if VerifyPossession(sp.Roots[L-1], size, 8, a) {
		t.Fatal("a proof for another nonce verified")
	}
	if VerifyPossession(sp.Roots[0], size, 7, a) {
		t.Fatal("a proof verified against another layer's root")
	}
	final.ReleaseBlocks()
	if _, ok := final.AnswerPossession(9); ok {
		t.Fatal("a prover that released its final layer still answered")
	}
}

// TestStackedPossessionCannotGrindTheSampleSet (R3-6, ported): the possession samples are drawn
// from the carried seed label, so a prover that dropped part of its final layer could re-roll them
// if it could carry any label it liked. VerifyPossession binds the carried label to the committed
// one; the control verifier, with only that binding removed, accepts a ground draw.
func TestStackedPossessionCannotGrindTheSampleSet(t *testing.T) {
	pk := []byte("validator-key-A")
	const size, L = 1 << 20, 2
	sp, err := SealStacked(pk, size, L, 0, newMemLayers(size, false), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	c := sp.Final()
	root := sp.Roots[L-1]
	// The partial prover is missing every 12th block of its final layer. It is modelled by refusing
	// any draw that touches a missing block: the opens below come from the full layer only for
	// draws that avoid them, which is exactly what such a prover could produce.
	missing := func(idx []int) bool {
		return slices.ContainsFunc(idx, func(x int) bool { return (x/LabelsPerBlock)%12 == 0 })
	}
	trusting := func(nonce uint64, a Answer) bool {
		n := NumLabels(size)
		idx := possessionIndices(root, n, sampleNonce(challengeSeedST(root, nonce, a.SeedLabel)), seedIndex(root, n, nonce))
		_, ok := checkOpened(root, n, idx, a)
		return ok
	}
	// A nonce whose seed label is held and whose committed draw touches a missing block.
	var nonce uint64
	for nonce = 1; ; nonce++ {
		si := seedIndex(root, c.n, nonce)
		if (si/LabelsPerBlock)%12 == 0 {
			continue
		}
		seedLabel, _ := c.label(si)
		if missing(possessionIndices(root, c.n, sampleNonce(challengeSeedST(root, nonce, seedLabel[:])), si)) {
			break
		}
	}
	si := seedIndex(root, c.n, nonce)
	ground := -1
	for i := 0; i < 8192; i++ {
		y := fakeSeed(i)
		idx := possessionIndices(root, c.n, sampleNonce(challengeSeedST(root, nonce, y)), si)
		if missing(idx) {
			continue
		}
		labels, sib, ok := c.open(idx)
		if !ok {
			t.Fatal("setup: the full layer could not open a draw")
		}
		a := Answer{PK: c.pk, Labels: labels, Siblings: sib, SeedLabel: y}
		if VerifyPossession(root, size, nonce, a) {
			t.Fatalf("a partial final layer passed nonce %d with a chosen seed label (try %d)", nonce, i)
		}
		if ground < 0 && trusting(nonce, a) {
			ground = i
		}
	}
	if ground < 0 {
		t.Fatal("CONTROL FAILED: no chosen seed label passed even the verifier that trusts it")
	}
}

// TestStackedSealRateInMemory measures the whole-plot stacked seal rate with every layer held in
// memory: the rate an attacker who released a plot recomputes it at, which the stacked
// anti-release floor is priced against (cmd/silt DerivedStackedBondFloor). It runs this package's
// sealing code; tuned code could be faster, which StackedAttackerSpeedup prices. Set
// SILT_MEASURE_STACKED_RAM=1 to run (about a minute at 256 MiB on one core).
func TestStackedSealRateInMemory(t *testing.T) {
	if os.Getenv("SILT_MEASURE_STACKED_RAM") == "" {
		t.Skip("measurement: set SILT_MEASURE_STACKED_RAM=1")
	}
	size := int64(256 << 20)
	start := time.Now()
	if _, err := SealStacked([]byte("validator-key-A"), size, 4, 0, newMemLayers(size, false), 256<<20); err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	t.Logf("stacked seal in memory: %d MiB, 4 layers, %v: %.1f MB/s of plot, %.2f µs per label",
		size>>20, d.Round(time.Millisecond), float64(size)/d.Seconds()/1e6, d.Seconds()*1e6/float64(4*size/LabelSize))
}
