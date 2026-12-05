package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// matureLightFixture is a v5 chain past the hand-off with a frozen epoch set of two members
// (weights 8 MiB and 4 MiB), and a provider serving its current state.
type matureLightFixture struct {
	c        *Chain
	prop, v2 *hybridsig.PrivateKey
	root     ports.Hash
	prov     *WitnessProvider
}

func buildMatureLightFixture(t *testing.T) matureLightFixture {
	t.Helper()
	f := buildRotateFixture(t)
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("witness provider over the mature fixture")
	}
	return matureLightFixture{c: f.c, prop: f.proposer, v2: key(55002), root: f.prevRoot, prov: prov}
}

func (f matureLightFixture) provenSet(t *testing.T) ([]ports.NodeID, ProvenLeaf, []ProvenLeaf) {
	t.Helper()
	members, ok := f.prov.Members(tagEpochSetRoot)
	if !ok {
		t.Fatal("provider serves no epoch set members")
	}
	dv, dw, ok := f.prov.Leaf(LightEpochSetDigestKey())
	if !ok {
		t.Fatal("provider serves no epoch set digest")
	}
	var ws []ProvenLeaf
	for _, id := range members {
		v, w, ok := f.prov.Leaf(LightEpochSetMemberKey(id))
		if !ok {
			t.Fatalf("provider serves no weight for %s", id)
		}
		ws = append(ws, ProvenLeaf{Value: v, W: w})
	}
	return members, ProvenLeaf{Value: dv, W: dw}, ws
}

// The frozen set is read from a verified state root, member by member, with nothing omitted.
func TestLightEpochSetIsProvenAgainstTheRoot(t *testing.T) {
	f := buildMatureLightFixture(t)
	members, digest, weights := f.provenSet(t)
	set, err := LightEpochSet(f.root, members, digest, weights)
	if err != nil {
		t.Fatal(err)
	}
	if len(set) != len(f.c.epochSet) {
		t.Fatalf("proven set has %d members, the chain froze %d", len(set), len(f.c.epochSet))
	}
	for id, w := range f.c.epochSet {
		if set[id] != w {
			t.Fatalf("member %s: proven weight %d, frozen %d", id, set[id], w)
		}
	}
	// Omitting a member breaks the digest; so does a forged weight.
	if _, err := LightEpochSet(f.root, members[:1], digest, weights[:1]); !errors.Is(err, ErrLightSet) {
		t.Fatalf("a set with a member omitted must be refused: %v", err)
	}
	forged := append([]ProvenLeaf(nil), weights...)
	forged[0] = ProvenLeaf{Value: append([]byte{0x7f}, forged[0].Value[1:]...), W: forged[0].W}
	if _, err := LightEpochSet(f.root, members, digest, forged); !errors.Is(err, ErrLightSet) {
		t.Fatalf("a forged weight must be refused: %v", err)
	}
	if _, err := LightEpochSet(ports.Hash{0x01}, members, digest, weights); !errors.Is(err, ErrLightSet) {
		t.Fatalf("a set served for another state root must be refused: %v", err)
	}
}

// More than two thirds of the frozen weight commits a head; exactly two thirds does not.
func TestLightMatureHeadNeedsMoreThanTwoThirdsOfTheWeight(t *testing.T) {
	f := buildMatureLightFixture(t)
	set := map[ports.NodeID]int64{idOf(f.prop): 8 << 20, idOf(f.v2): 4 << 20}
	chainID := ports.Hash{0xc1}
	root := ports.Hash{0x5e}
	x := Block{Version: BlockVersionWitnessable, Height: 9, Prev: ports.Hash{0x09}, StateRoot: &root}
	Sign(&x, f.v2) // the 4 MiB member proposes
	pre := func(k *hybridsig.PrivateKey) Attestation { return AttestAt(&x, k, 0, PhasePrecommit, chainID) }

	if _, err := VerifyMatureCommittedHead(chainID, set, nil, x, nil); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("a third of the weight (the proposer alone) must not commit: %v", err)
	}
	got, err := VerifyMatureCommittedHead(chainID, set, nil, x, []Attestation{pre(f.prop)})
	if err != nil || got != root {
		t.Fatalf("all of the weight must commit and yield the state root: %x %v", got, err)
	}
	// The 8 MiB member proposing alone holds exactly two thirds: not more, so not committed.
	y := Block{Version: BlockVersionWitnessable, Height: 9, Prev: ports.Hash{0x09}, StateRoot: &root}
	Sign(&y, f.prop)
	if _, err := VerifyMatureCommittedHead(chainID, set, nil, y, nil); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("exactly two thirds must not commit: %v", err)
	}
	// Outsiders and another network's precommits count for nothing.
	out := AttestAt(&x, key(56000), 0, PhasePrecommit, chainID)
	other := AttestAt(&x, f.prop, 0, PhasePrecommit, ports.Hash{0xd2})
	if _, err := VerifyMatureCommittedHead(chainID, set, nil, x, []Attestation{out, other}); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("outsiders and another network's precommits must not commit: %v", err)
	}
	// A declared hash never certifies anything.
	z := x
	z.hashMemoSet = false
	z.Pruned = x.Hash()
	if _, err := VerifyMatureCommittedHead(chainID, set, nil, z, []Attestation{pre(f.prop)}); !errors.Is(err, ErrLightHead) {
		t.Fatalf("a pruned head must be refused: %v", err)
	}
}

// The proposer counts once, and only if it is in the governing set: its own precommit beside its
// authorship adds nothing, and an outsider's authorship adds nothing.
func TestLightMatureProposerCountsOnce(t *testing.T) {
	f := buildMatureLightFixture(t)
	set := map[ports.NodeID]int64{idOf(f.prop): 8 << 20, idOf(f.v2): 4 << 20}
	chainID := ports.Hash{0xc1}
	root := ports.Hash{0x5e}
	x := Block{Version: BlockVersionWitnessable, Height: 9, Prev: ports.Hash{0x09}, StateRoot: &root}
	Sign(&x, f.prop) // 8 of 12: exactly two thirds
	self := AttestAt(&x, f.prop, 0, PhasePrecommit, chainID)
	if _, err := VerifyMatureCommittedHead(chainID, set, nil, x, []Attestation{self, self}); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("the proposer's own precommits must not count twice: %v", err)
	}
	y := Block{Version: BlockVersionWitnessable, Height: 9, Prev: ports.Hash{0x09}, StateRoot: &root}
	Sign(&y, key(56100)) // an outsider proposes
	if _, err := VerifyMatureCommittedHead(chainID, set, nil, y, []Attestation{AttestAt(&y, f.prop, 0, PhasePrecommit, chainID)}); !errors.Is(err, ErrLightWeight) {
		t.Fatalf("an outsider's authorship must add nothing: %v", err)
	}
}
