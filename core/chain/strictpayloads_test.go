package chain

import (
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// doubleVote builds block-pair evidence: culprit precommits two different blocks at one height.
func doubleVote(t *testing.T, f structFixture, culprit ed25519.PrivateKey) Equivocation {
	t.Helper()
	prev, h := f.c.Head()
	x := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(201)}}
	y := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(202)}}
	x.Atts = []Attestation{AttestAt(&x, culprit, 0, PhasePrecommit, f.c.ChainID())}
	y.Atts = []Attestation{AttestAt(&y, culprit, 0, PhasePrecommit, f.c.ChainID())}
	return Equivocation{Culprit: append([]byte(nil), culprit.Public().(ed25519.PublicKey)...), A: x, B: y}
}

// slashVerdicts runs a block carrying e through both node doors and the v5 composition.
func slashVerdicts(t *testing.T, f structFixture, e Equivocation) (legacy error, v5 error) {
	t.Helper()
	b := f.mkBlock(t, func(b *Block) { b.Slashes = []Equivocation{e} })
	legacy = f.c.ValidateProposal(&b)
	out, err := ValidateProposalV5(liveView{f.c}, &b)
	if out == Accept {
		err = nil
	} else if err == nil {
		err = errors.New(out.String())
	}
	return legacy, err
}

func TestStrictSlashEvidenceIsCompactAndAgainstAQualifiedCulprit(t *testing.T) {
	f := buildStructFixture(t)
	f.c.cfg.StrictPayloads = true
	full := doubleVote(t, f, f.keys[1]) // keys[1] is a bonded anchor: qualified
	compact, ok := CompactEquivocation(full, f.c.ChainID())
	if !ok || compact.Votes == nil {
		t.Fatal("a real double vote must have a compact form")
	}
	if err := CheckEquivocation(&compact, f.c.ChainID(), f.c.EraFloor()); err != nil {
		t.Fatalf("the compact form must verify: %v", err)
	}
	if l, v := slashVerdicts(t, f, compact); l != nil || v != nil {
		t.Fatalf("compact evidence against a qualified culprit must pass both paths: legacy %v, v5 %v", l, v)
	}
	if l, v := slashVerdicts(t, f, full); !errors.Is(l, ErrStrictSlashForm) || !errors.Is(v, ErrStrictSlashForm) {
		t.Fatalf("whole-block evidence must be refused on a strict network: legacy %v, v5 %v", l, v)
	}
	stranger, _ := CompactEquivocation(doubleVote(t, f, key(91001)), f.c.ChainID())
	if stranger.Votes == nil {
		t.Fatal("setup: the stranger's double vote must compact")
	}
	if l, v := slashVerdicts(t, f, stranger); !errors.Is(l, ErrStrictSlashCulprit) || !errors.Is(v, ErrStrictSlashCulprit) {
		t.Fatalf("evidence against an unqualified key must be refused: legacy %v, v5 %v", l, v)
	}
	// A forged second vote, a reused hash and a wrong-network vote never verify.
	forged := compact
	vf := *compact.Votes
	vf.HashB = vf.HashA
	forged.Votes = &vf
	if err := CheckEquivocation(&forged, f.c.ChainID(), f.c.EraFloor()); err == nil {
		t.Fatal("the same hash twice is not a double vote")
	}
	if err := CheckEquivocation(&compact, ports.Hash{0x99}, f.c.EraFloor()); err == nil {
		t.Fatal("votes signed for another network must not verify here")
	}
}

func TestCompactVoteEvidenceIsRefusedOnAnOlderNetwork(t *testing.T) {
	f := buildStructFixture(t)
	compact, ok := CompactEquivocation(doubleVote(t, f, f.keys[1]), f.c.ChainID())
	if !ok {
		t.Fatal("setup")
	}
	if l, v := slashVerdicts(t, f, compact); l == nil || v == nil {
		t.Fatalf("a network whose genesis predates strict payloads must refuse the compact form: legacy %v, v5 %v", l, v)
	}
}
