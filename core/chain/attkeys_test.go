package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// Attester keys by id, step (b2): the Signer-or-inline rule, over the key fixture's schedule
// (epochkey_test.go): keys[4] lapses at h=7 and the h=8 boundary drops its frozen key; keys[5]
// registers at h=5 and the boundary freezes it; keys[6] never bonds.
//
// Every block runs through the node (Append) and through a floor box fed the production bundle,
// so each rule is checked on both sides. Each refusal has the honest block beside it as its
// positive control.

// entryOf is k's attestation in atts, and whether there is one.
func entryOf(atts []Attestation, k *hybridsig.PrivateKey) (Attestation, bool) {
	id := idOf(k)
	for _, a := range atts {
		if a.AttesterID() == id {
			return a, true
		}
	}
	return Attestation{}, false
}

// byID is a in Signer form; inline is a with its key inline.
func byID(a Attestation) Attestation {
	id := a.AttesterID()
	a.PubKey, a.Signer = nil, &id
	return a
}

func inline(a Attestation, k *hybridsig.PrivateKey) Attestation {
	a.PubKey, a.Signer = pubOf(k), nil
	return a
}

// rewrite replaces k's entry in the list sel picks with f(entry), keeping the block's hash: the
// lists are not hash-covered, and the carrier preimage commits signers by id.
func rewrite(t *testing.T, b Block, sel func(*Block) *[]Attestation, k *hybridsig.PrivateKey, f func(Attestation) Attestation) Block {
	t.Helper()
	h := b.Hash()
	list := sel(&b)
	out := append([]Attestation(nil), (*list)...)
	found := false
	for i := range out {
		if out[i].AttesterID() == idOf(k) {
			out[i] = f(out[i])
			found = true
		}
	}
	if !found {
		t.Fatalf("rig: no entry for %x to rewrite", idOf(k).String()[:8])
	}
	*list = out
	b.hashMemoSet = false
	if b.Hash() != h {
		t.Fatal("rig: re-encoding an attestation moved the block's hash")
	}
	return b
}

func atts(b *Block) *[]Attestation       { return &b.Atts }
func lastCommit(b *Block) *[]Attestation { return &b.LastCommit }

// refusedBoth requires the node and a floor box fed the production bundle to refuse b with want;
// the box's outcome must be wantOut (Reject for a form the frozen set disproves).
func refusedBoth(t *testing.T, f structFixture, name string, b Block, wantOut FloorBoxOutcome, want error) {
	t.Helper()
	if err := f.c.ValidateCommit(&b); !errors.Is(err, want) {
		t.Fatalf("%s: the node must refuse with %v, got %v", name, want, err)
	}
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("provider")
	}
	w, err := prov.Bundle(b)
	if err != nil {
		t.Fatalf("%s: bundle: %v", name, err)
	}
	_, next := f.c.Head()
	box, err := NewBox(f.c, f.c.Blocks(next - 1)[0], BoxConfig{BudgetBytes: 1 << 23, ChainID: f.c.ChainID()}, prov)
	if err != nil {
		t.Fatalf("NewBox: %v", err)
	}
	if out, err := box.Validate(b, w); out != wantOut || !errors.Is(err, want) {
		t.Fatalf("%s: the box must answer %s / %v, got %s / %v", name, wantOut, want, out, err)
	}
}

// TestALapsedMembersAttestationsVerifyWithinTheEpochAndAreRefusedAfter: keys[4]'s bond lapses at
// h=7, mid-epoch. Its frozen key still resolves its precommit by id at h=8, the boundary block, on
// the node and the box; at h=9 the boundary has dropped it, so by id it is refused and inline it is
// the canonical form.
func TestALapsedMembersAttestationsVerifyWithinTheEpochAndAreRefusedAfter(t *testing.T) {
	f := buildKeyFixture(t, 0)
	lapser := f.keys[keyLapser]
	runKeySchedule(t, f, 7, nil)
	if _, live := f.c.validatorKey[idOf(lapser)]; live {
		t.Fatal("rig: the lapser's live key must be gone at h=7")
	}
	b8 := f.keyScheduleBlock(t)
	a, ok := entryOf(b8.Atts, lapser)
	if !ok || a.Signer == nil || len(a.PubKey) != 0 {
		t.Fatal("h=8: the lapsed member, still frozen, must be named by id in the certificate")
	}
	commitAndBox(t, f, b8) // verifies within the epoch, on both sides

	b9 := f.keyScheduleBlock(t)
	if a, ok := entryOf(b9.Atts, lapser); !ok || a.Signer != nil || len(a.PubKey) == 0 {
		t.Fatal("h=9: the dropped member must ride inline")
	}
	bad := rewrite(t, b9, atts, lapser, byID)
	refusedBoth(t, f, "lapsed-signer-by-id", bad, Reject, ErrAttSignerNotFrozen)
	commitAndBox(t, f, b9) // positive control
}

// TestAnInlineKeyThatShouldBeASignerIsRefused and TestASignerWithNoFrozenKeyIsRefused: the two
// directions of the one-encoding rule, at h=9.
func TestAnInlineKeyThatShouldBeASignerIsRefused(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 8, nil)
	b := f.keyScheduleBlock(t)
	kept := f.keys[1]
	if a, ok := entryOf(b.Atts, kept); !ok || a.Signer == nil {
		t.Fatal("rig: a frozen member must be named by id")
	}
	refusedBoth(t, f, "frozen-signer-inline", rewrite(t, b, atts, kept, func(a Attestation) Attestation { return inline(a, kept) }),
		Reject, ErrAttInlineButFrozen)
	commitAndBox(t, f, b)
}

func TestASignerWithNoFrozenKeyIsRefused(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 8, nil)
	b := f.keyScheduleBlock(t)
	never := f.keys[6] // never bonded: no key in any set
	if a, ok := entryOf(b.Atts, never); !ok || a.Signer != nil {
		t.Fatal("rig: an unbonded attester must be inline")
	}
	refusedBoth(t, f, "unfrozen-signer-by-id", rewrite(t, b, atts, never, byID), Reject, ErrAttSignerNotFrozen)
	commitAndBox(t, f, b)
}

// TestACarrierSpanningABoundaryCarriesTheDroppedSignerInline: block 9's carrier holds block 8's
// precommits, made under the outgoing frozen set. It is judged against the set block 8 froze: the
// kept signer keys[1] is named by id, the signer the boundary dropped (keys[4]) rides inline. Both
// flips are refused; HeadCarrier's own output commits on the node and the box.
func TestACarrierSpanningABoundaryCarriesTheDroppedSignerInline(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 8, nil)
	dropped, kept := f.keys[keyLapser], f.keys[1]
	head := f.c.Blocks(8)[0]
	if a, ok := entryOf(head.Atts, dropped); !ok || a.Signer == nil {
		t.Fatal("rig: block 8's own certificate must name the dropped signer by id (it was frozen then)")
	}
	// HeadCarrier itself emits the canonical form; the block's certificate builder is not what
	// makes it so.
	lc := f.c.HeadCarrier()
	if a, ok := entryOf(lc, dropped); !ok || a.Signer != nil || len(a.PubKey) == 0 {
		t.Fatal("HeadCarrier must carry the signer the boundary dropped inline")
	}
	if a, ok := entryOf(lc, kept); !ok || a.Signer == nil {
		t.Fatal("HeadCarrier must name the signer the boundary kept by id")
	}
	b := f.mkBlock(t, func(b *Block) { b.LastCommit = lc }) // what a proposer carries
	if a, ok := entryOf(b.LastCommit, dropped); !ok || a.Signer != nil || len(a.PubKey) == 0 {
		t.Fatal("the carrier must carry the signer the boundary dropped inline")
	}
	if a, ok := entryOf(b.LastCommit, kept); !ok || a.Signer == nil {
		t.Fatal("the carrier must name the signer the boundary kept by id")
	}
	refusedBoth(t, f, "dropped-signer-by-id-in-carrier", rewrite(t, b, lastCommit, dropped, byID), Reject, ErrAttSignerNotFrozen)
	refusedBoth(t, f, "kept-signer-inline-in-carrier", rewrite(t, b, lastCommit, kept, func(a Attestation) Attestation { return inline(a, kept) }),
		Reject, ErrAttInlineButFrozen)
	commitAndBox(t, f, b)
}

// TestALapsedCulpritIsSlashed: keys[4] equivocated while it was frozen. By h=10 its bond has
// lapsed and the boundary has dropped its frozen key, so no state holds its key; the evidence
// carries it whole, and names the culprit by id inside the evidence blocks, as a canonical
// certificate would. The slash commits on the node and the box, and the culprit is barred.
func TestALapsedCulpritIsSlashed(t *testing.T) {
	f := buildKeyFixture(t, 0)
	culprit := f.keys[keyLapser]
	runKeySchedule(t, f, 9, nil)
	if _, ok := f.c.KnownKey(idOf(culprit)); ok {
		if _, frozen := f.c.epochKey[idOf(culprit)]; frozen {
			t.Fatal("rig: the culprit's key must have left the frozen set")
		}
	}
	if _, live := f.c.validatorKey[idOf(culprit)]; live {
		t.Fatal("rig: the culprit's live key must have lapsed")
	}
	prev, _ := f.c.Head()
	e := slashProofV5(f.c.ChainID(), culprit, prev, 0x61, 0x62)
	for _, blk := range []*Block{&e.A, &e.B} {
		for i := range blk.Atts {
			blk.Atts[i] = byID(blk.Atts[i])
		}
	}
	if !VerifyEquivocation(&e, f.c.ChainID(), EraFloor(func(uint64) uint64 { return 0 })) {
		t.Fatal("evidence naming the culprit by id must verify against the key it carries")
	}
	other := e
	other.Culprit = pubOf(f.keys[6])
	if VerifyEquivocation(&other, f.c.ChainID(), EraFloor(func(uint64) uint64 { return 0 })) {
		t.Fatal("control: the same blocks must not convict a key whose id they do not name")
	}
	b := f.mkBlock(t, func(b *Block) { b.Slashes = []Equivocation{e} })
	commitAndBox(t, f, b)
	if !f.c.slashed[idOf(culprit)] {
		t.Fatal("the lapsed culprit must be slashed")
	}
}

// TestSignerFormHistoryReplays: the key fixture's history, through a boundary where the frozen set
// changed, holds attestations by id and inline; a fresh replica replays it, and the key state and
// root match (the replay half of TestEpochKeyReplayAcrossAKeyChange, made non-vacuous for b2).
func TestSignerFormHistoryReplays(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 10, nil)
	byIDs, inlines := 0, 0
	for _, b := range f.c.Blocks(1) {
		for _, set := range [][]Attestation{b.PrepareQC, b.Atts, b.LastCommit} {
			for _, a := range set {
				if a.Signer != nil {
					byIDs++
				} else if isV5Phase(a.Phase) {
					inlines++
				}
			}
		}
	}
	if byIDs == 0 || inlines == 0 {
		t.Fatalf("rig: the history must hold both forms (%d by id, %d inline)", byIDs, inlines)
	}
	replica := New(f.c.cfg, func(ports.NodeID) int64 { return 0 })
	replica.SetBondVerifier(objectiveVerify)
	blocks := f.c.Blocks(0)
	if err := replica.AppendGenesis(blocks[0]); err != nil {
		t.Fatal(err)
	}
	for _, b := range blocks[1:] {
		if err := replica.Append(b); err != nil {
			t.Fatalf("replay height %d: %v", b.Height, err)
		}
	}
	assertSameKeys(t, "replay", f.c, replica)
	reloaded := New(f.c.cfg, func(ports.NodeID) int64 { return 0 })
	reloaded.SetBondVerifier(objectiveVerify)
	if n, err := reloaded.Reload(blocks); err != nil || n != len(blocks) {
		t.Fatalf("reload: %d of %d, %v", n, len(blocks), err)
	}
	assertSameKeys(t, "reload", f.c, reloaded)
}

// lyingKeySource serves every leaf honestly except one frozen key, whose value it swaps.
type lyingKeySource struct {
	*WitnessProvider
	key  []byte
	swap []byte
}

func (s lyingKeySource) Leaf(key []byte) ([]byte, statehash.Witness, bool) {
	v, w, ok := s.WitnessProvider.Leaf(key)
	if string(key) == string(s.key) {
		return s.swap, w, ok
	}
	return v, w, ok
}

// TestAFrozenKeyTheReaderCannotAnchorStallsNeverRejects: the rule that a witness value the box
// cannot anchor stalls, applied to the frozen key a Signer resolves to.
//
//   - A box whose source swaps the value of a frozen key leaf stalls: the leaf proof does not bind
//     the swapped value. That holds with or without the hash check.
//   - A frozen key that does not hash to its id is refused as a stall too, before any signature is
//     checked against it. With the hash check ablated, the same block is REJECTED as a bad
//     signature: an honest block disproved by a key the reader could not anchor. Driven on the
//     node's own view, the one place a committed-but-wrong value can be handed in.
//
// The positive control is the honest block, accepted on both sides.
func TestAFrozenKeyTheReaderCannotAnchorStallsNeverRejects(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 8, nil)
	b := f.keyScheduleBlock(t)
	kept := f.keys[1]
	if a, ok := entryOf(b.Atts, kept); !ok || a.Signer == nil {
		t.Fatal("rig: the kept member must be named by id")
	}
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("provider")
	}
	w, err := prov.Bundle(b)
	if err != nil {
		t.Fatal(err)
	}
	_, next := f.c.Head()
	parent := f.c.Blocks(next - 1)[0]
	id := idOf(kept)
	liar := lyingKeySource{WitnessProvider: prov, key: statehash.Key(tagEpochKey, id[:]), swap: pubOf(f.keys[6])}
	box, err := NewBox(f.c, parent, BoxConfig{BudgetBytes: 1 << 23, ChainID: f.c.ChainID()}, liar)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := box.Validate(b, w); out != IndeterminateTrustlessly || !errors.Is(err, ErrViewNoWitness) {
		t.Fatalf("a swapped frozen key must stall the box, got %s / %v", out, err)
	}

	// A frozen key that does not hash to its id, on the node's own view.
	saved := f.c.epochKey[id]
	f.c.epochKey[id] = pubOf(f.keys[6])
	out, err := ValidateCommitV5(liveView{f.c}, &b)
	f.c.epochKey[id] = saved
	if out != IndeterminateTrustlessly || !errors.Is(err, ErrAttFrozenKeyMismatch) {
		t.Fatalf("a frozen key that does not hash to its id must stall, never disprove: got %s / %v", out, err)
	}

	// Positive control.
	commitAndBox(t, f, b)
}

// keylessSource serves every leaf but the frozen keys, which it says it has no witness for.
type keylessSource struct{ *WitnessProvider }

func (s keylessSource) Leaf(key []byte) ([]byte, statehash.Witness, bool) {
	if len(key) > len(tagEpochKey) && string(key[:len(tagEpochKey)]) == tagEpochKey {
		return nil, statehash.Witness{}, false
	}
	return s.WitnessProvider.Leaf(key)
}

// TestTheBoxResolvesEachFrozenKeyOncePerFrozenSet: a box that proved a frozen key keeps it in the
// shared cache, keyed by the parent's proven epochKeyRoot, and the next box over a parent with the
// SAME frozen set resolves it from there: with a source that serves no frozen-key leaf at all, it
// still accepts. Across a boundary that changes the set the cache does not apply, and the same
// keyless source stalls. The first leg's control is the same keyless source with no cache, which
// stalls.
func TestTheBoxResolvesEachFrozenKeyOncePerFrozenSet(t *testing.T) {
	f := buildKeyFixture(t, 0)
	runKeySchedule(t, f, 4, nil) // h=4 froze the set the blocks at 5, 6 and 7 are validated in
	cache := NewFrozenKeyCache()
	boxFor := func(src WitnessSource, kc *FrozenKeyCache) *Box {
		_, next := f.c.Head()
		box, err := NewBox(f.c, f.c.Blocks(next - 1)[0], BoxConfig{BudgetBytes: 1 << 23, ChainID: f.c.ChainID(), KeyCache: kc}, src)
		if err != nil {
			t.Fatal(err)
		}
		return box
	}
	step := func(src func(*WitnessProvider) WitnessSource, kc *FrozenKeyCache) (Block, FloorBoxOutcome, error) {
		b := f.keyScheduleBlock(t)
		prov, ok := NewWitnessProvider(f.c)
		if !ok {
			t.Fatal("provider")
		}
		w, err := prov.Bundle(b)
		if err != nil {
			t.Fatal(err)
		}
		out, verr := boxFor(src(prov), kc).Validate(b, w)
		return b, out, verr
	}
	honest := func(p *WitnessProvider) WitnessSource { return p }
	keyless := func(p *WitnessProvider) WitnessSource { return keylessSource{p} }

	b5, out, err := step(honest, cache) // h=5: proves the frozen keys into the cache
	if out != Accept {
		t.Fatalf("h=5 honest box: %s / %v", out, err)
	}
	if err := f.c.Append(b5); err != nil {
		t.Fatal(err)
	}
	if _, out, _ := step(keyless, nil); out != IndeterminateTrustlessly {
		t.Fatalf("control: a keyless source with no cache must stall at h=6, got %s", out)
	}
	b6, out, err := step(keyless, cache)
	if out != Accept {
		t.Fatalf("h=6, same frozen set: the cached keys must resolve with a keyless source, got %s / %v", out, err)
	}
	if err := f.c.Append(b6); err != nil {
		t.Fatal(err)
	}
	runKeySchedule(t, f, 8, nil) // the h=8 boundary changes the frozen set
	if _, out, _ := step(keyless, cache); out != IndeterminateTrustlessly {
		t.Fatalf("h=9, a new frozen set: the cache must not apply, so a keyless source stalls; got %s", out)
	}
}
