package bond

// THE STACKED PLOT (format v6; third red team, R3-7).
//
// The v4/v5 plot is one layer of a depth-robust graph, and a prover could drop every label whose
// predecessor and parents it kept: each dropped label is then one hash from stored data, and
// about 27% of a plot could be discarded at a recompute cost that does not grow with the plot.
// That is the known space gap of single-layer graph labelings.
//
// v6 stacks L layers of n labels. Layer 0 is a DRSample labeling. A node in layer j > 0 also
// depends on ExpanderDegree parents drawn uniformly from layer j−1, which makes consecutive layers
// a bipartite expander (the construction of Ren–Devadas, "Proof of Space from Stacked Expanders",
// TCC 2016, and Filecoin's SDR). ONLY THE LAST LAYER IS KEPT. A missing last-layer label can be
// rebuilt only from layer L−2, which is not kept either, so rebuilding even one costs a walk back
// through every lower layer, not one hash.
//
// Labeling consistency is proved ONCE, layer by layer, at initialization (ProveLayer /
// VerifyLayer): each layer's root is committed, a challenge is drawn from chain randomness the
// prover cannot choose, and k nodes are opened with their in-layer parents and their expander
// parents in the layer below. After that the last layer's root is bound to the identity, and
// renewals and audits prove possession of it only. Design and review:
// deploy/redteam-2/R3-7-stacked-plot-design.md.
//
// ADVERSARY-SHAPE: capability=InconsistentLayer fixture=TestStackedLayerProofCatchesAnInconsistentLayer

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/core/vdf"
	"github.com/nerolabs/silt/ports"
)

const (
	// stackDomain names the v6 format and namespaces its seed.
	stackDomain = "silt/bond/plot/v6"
	// stackDRSParents is how many DRSample parents a node has inside its layer, on top of its
	// predecessor: in-layer degree 6, SDR's base degree.
	stackDRSParents = 5
	// ExpanderDegree is how many parents a node in layer j > 0 draws from layer j−1 (SDR's 8).
	ExpanderDegree = 8

	tagStackLabel   = 0x03
	tagStackParents = 0x04
	tagExpParents   = 0x05
	tagInitChal     = 0x06

	// stackLabelInput is the largest label hash input: tag, seed, layer, index, predecessor,
	// in-layer parents and expander parents.
	stackLabelInput = 1 + LabelSize + 4 + 8 + (1+stackDRSParents+ExpanderDegree)*LabelSize
)

// stackSeed is the public v6 seed H(domain ‖ pk ‖ n ‖ L ‖ attempt). Folding L binds the plot to its
// depth: a plot sealed with fewer layers is not a valid deeper one. Folding the initialization
// attempt binds the plot to one attempt: the chain counts an identity's initializations
// (BondInitRec.Attempt, known before sealing), so a plot sealed for one attempt is not valid for
// the next, and every retry of a failed initialization is a full reseal. That reseal is the price
// of drawing another challenge (MFL Council, 5 Dec 2026), now that no delay function prices it.
func stackSeed(pk []byte, n, layers int, attempt uint64) []byte {
	h := sha256.New()
	h.Write([]byte(stackDomain))
	h.Write(pk)
	var b [20]byte
	binary.BigEndian.PutUint64(b[:8], uint64(n))
	binary.BigEndian.PutUint32(b[8:12], uint32(layers))
	binary.BigEndian.PutUint64(b[12:], attempt)
	h.Write(b[:])
	return h.Sum(nil)
}

// stackParents draws node i's in-layer DRSample parents, all in [0, i). The same draw serves
// every layer, as in SDR. i must be at least 1.
func stackParents(seed []byte, i int) [stackDRSParents]int {
	var buf [1 + LabelSize + 8]byte
	buf[0] = tagStackParents
	copy(buf[1:], seed)
	binary.BigEndian.PutUint64(buf[1+LabelSize:], uint64(i))
	sum := sha256.Sum256(buf[:])
	sum2 := sha256.Sum256(sum[:])
	words := append(sum[:], sum2[:]...)
	var out [stackDRSParents]int
	for j := range out {
		out[j] = drSampleParent(i, binary.BigEndian.Uint64(words[8*j:]))
	}
	return out
}

// expanderParents draws node i's ExpanderDegree parents in layer−1, uniformly over [0, n).
// layer must be at least 1.
func expanderParents(seed []byte, layer, i, n int) [ExpanderDegree]int {
	var buf [1 + LabelSize + 4 + 8]byte
	buf[0] = tagExpParents
	copy(buf[1:], seed)
	binary.BigEndian.PutUint32(buf[1+LabelSize:], uint32(layer))
	binary.BigEndian.PutUint64(buf[1+LabelSize+4:], uint64(i))
	sum := sha256.Sum256(buf[:])
	sum2 := sha256.Sum256(sum[:])
	words := append(sum[:], sum2[:]...)
	var out [ExpanderDegree]int
	for j := range out {
		out[j] = int(binary.BigEndian.Uint64(words[8*j:]) % uint64(n))
	}
	return out
}

// stackLabel is the one definition of a v6 label. same supplies labels of this layer (the
// predecessor and DRSample parents); prev supplies labels of layer−1 (the expander parents) and
// is not called for layer 0. Sealing passes the plot's own labels; VerifyLayer passes opened,
// Merkle-proven ones.
func stackLabel(seed []byte, layer, i, n int, same, prev func(int) ports.Hash) ports.Hash {
	var buf [stackLabelInput]byte
	buf[0] = tagStackLabel
	copy(buf[1:], seed)
	binary.BigEndian.PutUint32(buf[1+LabelSize:], uint32(layer))
	binary.BigEndian.PutUint64(buf[1+LabelSize+4:], uint64(i))
	off := 1 + LabelSize + 4 + 8
	if i > 0 {
		l := same(i - 1)
		copy(buf[off:], l[:])
		off += LabelSize
		for _, p := range stackParents(seed, i) {
			l = same(p)
			copy(buf[off:], l[:])
			off += LabelSize
		}
	} else {
		off += (1 + stackDRSParents) * LabelSize // node 0: all-zero predecessor and parents
	}
	if layer > 0 {
		for _, p := range expanderParents(seed, layer, i, n) {
			l := prev(p)
			copy(buf[off:], l[:])
			off += LabelSize
		}
	}
	return sha256.Sum256(buf[:off])
}

// LayerStores supplies where each layer is written while sealing. Layer returns a store for
// layer j (created empty); Drop releases one the seal no longer needs.
type LayerStores interface {
	Layer(j int) (ports.PlotBlocks, error)
	Drop(j int) error
}

// StackedPlot is a sealed v6 plot. Roots holds each layer's commitment root, published layer by
// layer at initialization. Layers holds the commitments still on disk (nil once dropped);
// Final is the last layer, the plot that renewals and audits prove possession of.
type StackedPlot struct {
	Size int64
	L    int
	// Attempt is the initialization attempt the plot is sealed for (stackSeed).
	Attempt uint64
	Roots   []ports.Hash
	Layers  []*Commitment
	pk      []byte
	seed    []byte
	n       int
}

// Final is the last layer's commitment.
func (s *StackedPlot) Final() *Commitment { return s.Layers[s.L-1] }

// SealLayer seals layer j of a stacked plot into dst, reading layer j−1 from below (nil for
// layer 0). It keeps the most recent window bytes of layer j in memory and reads older same-layer
// parents back from dst. Layer j−1 is read at random (the expander parents), through a small
// block cache; on a real disk that is the cost the stacking adds.
func SealLayer(pk []byte, size int64, layers int, attempt uint64, j int, below *Commitment, dst ports.PlotBlocks, window int) (*Commitment, error) {
	nb := NumBlocks(size)
	n := nb * LabelsPerBlock
	seed := stackSeed(pk, n, layers, attempt)
	if j > 0 && below == nil {
		return nil, fmt.Errorf("bond: sealing layer %d needs layer %d", j, j-1)
	}
	w := min(max(window/BlockSize, 1)*LabelsPerBlock, n)
	ring := make([]byte, w*LabelSize)
	far := make([]byte, BlockSize)
	farBlock := -1
	roots := make([]ports.Hash, nb)
	var scratch blockScratch
	cache := newBlockCache(below, 64)

	i := 0
	var readErr error
	same := func(x int) (l ports.Hash) {
		if x >= i-w {
			off := (x % w) * LabelSize
			copy(l[:], ring[off:off+LabelSize])
			return l
		}
		if b := x / LabelsPerBlock; b != farBlock {
			if err := dst.ReadBlock(b, far); err != nil {
				readErr = fmt.Errorf("bond: reading layer %d block %d back while sealing: %w", j, b, err)
				return l
			}
			farBlock = b
		}
		off := (x % LabelsPerBlock) * LabelSize
		copy(l[:], far[off:off+LabelSize])
		return l
	}
	prev := func(x int) ports.Hash {
		l, ok := cache.label(x)
		if !ok && readErr == nil {
			readErr = fmt.Errorf("bond: reading layer %d label %d while sealing layer %d", j-1, x, j)
		}
		return l
	}
	for ; i < n; i++ {
		l := stackLabel(seed, j, i, n, same, prev)
		if readErr != nil {
			return nil, readErr
		}
		copy(ring[(i%w)*LabelSize:], l[:])
		if (i+1)%LabelsPerBlock == 0 {
			b := i / LabelsPerBlock
			start := ((b * LabelsPerBlock) % w) * LabelSize
			blk := ring[start : start+BlockSize]
			if err := dst.WriteBlock(b, blk); err != nil {
				return nil, fmt.Errorf("bond: writing layer %d block %d: %w", j, b, err)
			}
			roots[b] = blockRoot(blk, &scratch)
		}
	}
	return commit(pk, size, seed, n, roots, nil, dst), nil
}

// SealStacked seals every layer in order, keeping at most two on disk: it drops layer j−1 once
// layer j is sealed, so the result holds only the last layer. Use it where no initialization
// proof is needed between layers (tests, measurement); a node initializing on chain seals with
// SealLayer and proves each layer before dropping the one below it.
func SealStacked(pk []byte, size int64, layers int, attempt uint64, stores LayerStores, window int) (*StackedPlot, error) {
	if layers < 1 {
		return nil, fmt.Errorf("bond: a stacked plot needs at least one layer")
	}
	n := NumLabels(size)
	sp := &StackedPlot{Size: size, L: layers, Attempt: attempt, Roots: make([]ports.Hash, layers),
		Layers: make([]*Commitment, layers), pk: append([]byte(nil), pk...), seed: stackSeed(pk, n, layers, attempt), n: n}
	for j := 0; j < layers; j++ {
		dst, err := stores.Layer(j)
		if err != nil {
			return nil, err
		}
		var below *Commitment
		if j > 0 {
			below = sp.Layers[j-1]
		}
		c, err := SealLayer(pk, size, layers, attempt, j, below, dst, window)
		if err != nil {
			return nil, err
		}
		sp.Layers[j], sp.Roots[j] = c, c.Root
		if j > 0 {
			sp.Layers[j-1] = nil
			if err := stores.Drop(j - 1); err != nil {
				return nil, err
			}
		}
	}
	return sp, nil
}

// LayerProof is the initialization proof for one layer j: k nodes of layer j opened with their
// predecessors and in-layer parents (Labels/Siblings, against Roots[j]) and, for j > 0, their
// expander parents in layer j−1 (PrevLabels/PrevSiblings, against Roots[j−1]). Indices are not
// sent: the verifier derives them from the challenge.
type LayerProof struct {
	Layer        int    `cbor:"1,keyasint"`
	Labels       []byte `cbor:"2,keyasint,omitempty"`
	Siblings     []byte `cbor:"3,keyasint,omitempty"`
	PrevLabels   []byte `cbor:"4,keyasint,omitempty"`
	PrevSiblings []byte `cbor:"5,keyasint,omitempty"`
}

// initTargets derives the k nodes of layer j an initialization challenge opens, from public data
// only: the seed, the layer, the layer's committed root and the chain challenge. Folding the root
// in means the root must be fixed before the challenge is known, and folding the challenge in
// means the prover cannot pick it. (Choosing WHICH chain value is the challenge is the chain's
// job: one fixed head D blocks after the root is committed.)
//
// ADVERSARY-SHAPE: capability=ChosenInitChallenge fixture=TestBondInitRefusesOutOfOrderAndEarlyAndForged
func initTargets(seed []byte, layer int, root, chal ports.Hash, n, k int) []int {
	out := make([]int, k)
	for t := range out {
		h := sha256.New()
		h.Write([]byte{tagInitChal})
		h.Write(seed)
		var b [12]byte
		binary.BigEndian.PutUint32(b[:4], uint32(layer))
		binary.BigEndian.PutUint64(b[4:], uint64(t))
		h.Write(b[:])
		h.Write(root[:])
		h.Write(chal[:])
		out[t] = int(binary.BigEndian.Uint64(h.Sum(nil)[:8]) % uint64(n))
	}
	return out
}

// layerOpenings returns, sorted and de-duplicated, the indices of layer j and of layer j−1 that
// the targets need: each target, its predecessor and DRSample parents in its own layer, and its
// expander parents below.
func layerOpenings(seed []byte, layer, n int, targets []int) (same, prev []int) {
	for _, x := range targets {
		same = append(same, x)
		if x > 0 {
			same = append(same, x-1)
			for _, p := range stackParents(seed, x) {
				same = append(same, p)
			}
		}
		if layer > 0 {
			for _, p := range expanderParents(seed, layer, x, n) {
				prev = append(prev, p)
			}
		}
	}
	slices.Sort(same)
	slices.Sort(prev)
	return slices.Compact(same), slices.Compact(prev)
}

// ProveLayer builds layer j's initialization proof for chain challenge chal. Layers j and j−1
// must still be on disk.
func (s *StackedPlot) ProveLayer(j int, chal ports.Hash, k int) (LayerProof, error) {
	if j < 0 || j >= s.L || s.Layers[j] == nil || (j > 0 && s.Layers[j-1] == nil) {
		return LayerProof{}, fmt.Errorf("bond: layer %d (and the one below it) must be held to prove it", j)
	}
	targets := initTargets(s.seed, j, s.Roots[j], chal, s.n, k)
	same, prev := layerOpenings(s.seed, j, s.n, targets)
	p := LayerProof{Layer: j}
	var ok bool
	if p.Labels, p.Siblings, ok = s.Layers[j].open(same); !ok {
		return LayerProof{}, fmt.Errorf("bond: layer %d no longer folds to its root", j)
	}
	if j > 0 {
		if p.PrevLabels, p.PrevSiblings, ok = s.Layers[j-1].open(prev); !ok {
			return LayerProof{}, fmt.Errorf("bond: layer %d no longer folds to its root", j-1)
		}
	}
	return p, nil
}

// VerifyLayer checks layer j's initialization proof: the opened labels fold to the committed
// roots, and every target's label recomputes from its opened parents under the public seed for
// (pk, size, L). rootBelow is ignored for layer 0. An ε-inconsistent layer passes with
// probability (1−ε)^k per challenge; the chain bounds how many challenges an identity can draw.
func VerifyLayer(pk []byte, size int64, layers int, attempt uint64, j int, root, rootBelow, chal ports.Hash, k int, p LayerProof) bool {
	if j < 0 || j >= layers || p.Layer != j || k <= 0 {
		return false
	}
	n := NumLabels(size)
	seed := stackSeed(pk, n, layers, attempt)
	targets := initTargets(seed, j, root, chal, n, k)
	same, prev := layerOpenings(seed, j, n, targets)
	sameL, ok := checkOpened(root, n, same, Answer{Labels: p.Labels, Siblings: p.Siblings})
	if !ok {
		return false
	}
	var prevL []ports.Hash
	if j > 0 {
		if prevL, ok = checkOpened(rootBelow, n, prev, Answer{Labels: p.PrevLabels, Siblings: p.PrevSiblings}); !ok {
			return false
		}
	} else if len(p.PrevLabels) != 0 || len(p.PrevSiblings) != 0 {
		return false
	}
	lookup := func(idx []int, labels []ports.Hash) func(int) ports.Hash {
		return func(x int) ports.Hash {
			i, _ := slices.BinarySearch(idx, x)
			return labels[i]
		}
	}
	sameF, prevF := lookup(same, sameL), lookup(prev, prevL)
	for _, x := range targets {
		if stackLabel(seed, j, x, n, sameF, prevF) != sameF(x) {
			return false
		}
	}
	return true
}

// BlockRefs is an optional PlotBlocks extension for a store that can hand out a block without
// copying it: a plot in memory or memory-mapped from disk. Sealing a stacked layer reads
// ExpanderDegree random labels of the layer below per label, so a copy of a whole block per read
// dominates sealing time; with BlockRefs a read is one 32-byte copy (and, on an mmap, a page
// fault the first time).
type BlockRefs interface {
	BlockRef(i int) []byte
}

// blockCache reads labels of a layer through a small cache of recent blocks, for the random
// expander-parent reads sealing makes into the layer below.
type blockCache struct {
	c     *Commitment
	order []int
	blks  map[int][]byte
	max   int
}

func newBlockCache(c *Commitment, max int) *blockCache {
	return &blockCache{c: c, blks: make(map[int][]byte, max), max: max}
}

func (bc *blockCache) label(x int) (ports.Hash, bool) {
	var h ports.Hash
	if bc.c == nil {
		return h, false
	}
	if r, ok := bc.c.src.(BlockRefs); ok && !bc.c.released { // zero-copy: memory or mmap
		if blk := r.BlockRef(x / LabelsPerBlock); blk != nil {
			off := (x % LabelsPerBlock) * LabelSize
			copy(h[:], blk[off:off+LabelSize])
			return h, true
		}
		// The store could not map (e.g. no mmap on this platform): copy the block instead.
	}
	b := x / LabelsPerBlock
	blk, ok := bc.blks[b]
	if !ok {
		blk = bc.c.block(b)
		if blk == nil {
			return h, false
		}
		if len(bc.order) >= bc.max {
			delete(bc.blks, bc.order[0])
			bc.order = bc.order[1:]
		}
		bc.order = append(bc.order, b)
		bc.blks[b] = blk
	}
	off := (x % LabelsPerBlock) * LabelSize
	copy(h[:], blk[off:off+LabelSize])
	return h, true
}

// PossessionSamples is how many last-layer labels a v6 possession proof opens. With no labeling
// opens (consistency was proved at initialization), samples are the only check, so there are more
// of them than v5's 20: a prover missing a fraction f of the last layer must rebuild at least one
// opened label with probability 1−(1−f)^64 (f = 5% → 96%), and each rebuild walks every lower
// layer (TestStackedRebuildCostOfOneDroppedLabel).
const PossessionSamples = 64

// possessionIndices derives the labels a v6 possession proof opens from public data: the final
// root, n, and the effective nonce (sampleNonce over the seed label), plus the seed index.
func possessionIndices(root ports.Hash, n int, effNonce uint64, seedIdx int) []int {
	set := []int{seedIdx}
	buf := make([]byte, 0, 64)
	for j := 0; j < PossessionSamples; j++ {
		buf = buf[:0]
		buf = append(buf, "silt/bond/v6/possess"...)
		buf = append(buf, root[:]...)
		buf = binary.BigEndian.AppendUint64(buf, effNonce)
		buf = binary.BigEndian.AppendUint64(buf, uint64(j))
		h := sha256.Sum256(buf)
		set = append(set, int(binary.BigEndian.Uint64(h[:8])%uint64(n)))
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// AnswerPossession is the v6 possession proof over the final layer: read the seed label, then open
// PossessionSamples labels drawn from one hash of it (sampleNonce over challengeSeedST). It carries
// no labeling opens. The sample set is unique per (root, nonce, seed label) and unknowable until
// the seed label is read; it is not a time proof (see the package note on SPACE-TIME).
func (c *Commitment) AnswerPossession(nonce uint64) (Answer, bool) {
	si := seedIndex(c.Root, c.n, nonce)
	seedLabel, ok := c.label(si)
	if !ok {
		return Answer{}, false
	}
	labels, sib, ok := c.open(possessionIndices(c.Root, c.n, sampleNonce(challengeSeedST(c.Root, nonce, seedLabel[:])), si))
	if !ok {
		return Answer{}, false
	}
	return Answer{PK: c.pk, Labels: labels, Siblings: sib, SeedLabel: seedLabel[:]}, true
}

// VerifyPossession checks a v6 possession proof against the final layer's root, which the chain
// bound to the identity at initialization: the samples are the ones the carried seed label
// derives, every sampled label folds to the root, and the carried seed label is the committed one.
func VerifyPossession(root ports.Hash, size int64, nonce uint64, a Answer) bool {
	if len(a.SeedLabel) != LabelSize {
		return false
	}
	n := NumLabels(size)
	si := seedIndex(root, n, nonce)
	idx := possessionIndices(root, n, sampleNonce(challengeSeedST(root, nonce, a.SeedLabel)), si)
	labels, ok := checkOpened(root, n, idx, a)
	if !ok {
		return false
	}
	j, _ := slices.BinarySearch(idx, si)
	return string(labels[j][:]) == string(a.SeedLabel)
}

// NewStackedPlot starts a stacked plot for key pk, size and depth, to be sealed layer by layer
// with SealLayerInto: the initializing node's flow, which proves each layer on chain before
// dropping the one below it.
func NewStackedPlot(pk []byte, size int64, layers int, attempt uint64) *StackedPlot {
	n := NumLabels(size)
	return &StackedPlot{Size: size, L: layers, Attempt: attempt, Roots: make([]ports.Hash, layers),
		Layers: make([]*Commitment, layers), pk: append([]byte(nil), pk...), seed: stackSeed(pk, n, layers, attempt), n: n}
}

// SealLayerInto seals layer j into dst. Layer j−1 must still be held (for j > 0).
func (s *StackedPlot) SealLayerInto(j int, dst ports.PlotBlocks, window int) error {
	if j < 0 || j >= s.L {
		return fmt.Errorf("bond: layer %d of %d", j, s.L)
	}
	var below *Commitment
	if j > 0 {
		if below = s.Layers[j-1]; below == nil {
			return fmt.Errorf("bond: sealing layer %d needs layer %d, which was dropped", j, j-1)
		}
	}
	c, err := SealLayer(s.pk, s.Size, s.L, s.Attempt, j, below, dst, window)
	if err != nil {
		return err
	}
	s.Layers[j], s.Roots[j] = c, c.Root
	return nil
}

// DropLayer releases layer j once it is no longer needed (its proof and the next layer's seal
// are done). The final layer is the plot and is never dropped this way.
func (s *StackedPlot) DropLayer(j int) {
	if j >= 0 && j < s.L-1 {
		s.Layers[j] = nil
	}
}

// EncodeLayerProof / DecodeLayerProof serialize a layer proof for a BondInit's Proof field.
func EncodeLayerProof(p LayerProof) ([]byte, error) { return cbor.Marshal(p) }

func DecodeLayerProof(b []byte) (LayerProof, error) {
	var p LayerProof
	err := cbor.Unmarshal(b, &p)
	return p, err
}

// LayerChallenge derives a layer's initialization challenge from its challenge VDF output, through
// the canonical value (y and N−y give one challenge, as R3-6 requires of every VDF-derived draw).
// The prover runs vdf.Eval over the chain's challenge input; the verifier checks the VDF and calls
// this with the same output, so both derive the same challenge.
func LayerChallenge(p vdf.Params, y []byte) ports.Hash {
	return sha256.Sum256(append([]byte("silt/bond/v6/layerchal"), vdf.CanonicalY(p, y)...))
}

// VerifyLayerWithVDF checks a layer proof whose challenge comes from a VDF of delay squarings over
// chalInput: the VDF first (sequential work over the committed input), then the layer proof under
// the challenge derived from its output.
func VerifyLayerWithVDF(pk []byte, size int64, layers int, attempt uint64, layer int, root, below ports.Hash, chalInput, vdfY, vdfPi []byte, k int, proof LayerProof, p vdf.Params, delay uint64) bool {
	if delay == 0 || !vdf.Verify(p, chalInput, vdf.Proof{Y: vdfY, Pi: vdfPi, T: delay}) {
		return false
	}
	return VerifyLayer(pk, size, layers, attempt, layer, root, below, LayerChallenge(p, vdfY), k, proof)
}

// AdoptFinal installs a reloaded final layer (a restart after the chain bound it): the plot then
// holds only its final layer, which is all renewals and audits read.
func (s *StackedPlot) AdoptFinal(c *Commitment) {
	s.Layers[s.L-1], s.Roots[s.L-1] = c, c.Root
}
