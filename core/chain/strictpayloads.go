package chain

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/ports"
)

// STRICT PAYLOADS (Config.StrictPayloads, genesis key 27).
//
// On a network where strangers can propose blocks, every field a stranger can fill must be
// verified structure with a cap, or AE Laboratories' validators would store whatever bytes a
// stranger chose, forever. This file holds the rules that apply only when the genesis turns them
// on; a network whose genesis predates them keeps validating its own history unchanged.

var (
	// ErrStrictSlashForm: on a strict network, slash evidence is either the compact vote form or a
	// false-repair proof. Evidence that embeds whole blocks carries every byte of those blocks,
	// which a culprit chooses.
	ErrStrictSlashForm = errors.New("chain: strict payloads: slash evidence must be the compact vote form or a false-repair proof")
	// ErrStrictSlashCulprit: the culprit was not a qualified validator at the evidence height.
	// Evidence against anyone else slashes nothing, and would let a throwaway key put bytes on
	// chain.
	ErrStrictSlashCulprit = errors.New("chain: strict payloads: slash evidence names a culprit that was not a qualified validator at the evidence height")
	// ErrVoteEvidence: the compact vote form does not prove a double vote.
	ErrVoteEvidence = errors.New("chain: vote evidence does not prove a double vote")
)

// strictRepairPathMax bounds a false-repair proof's Merkle path: 2^24 shards in one object is far
// beyond any object silt places.
const strictRepairPathMax = 24

// VoteEquivocation is compact slash evidence: two of the culprit's own consensus votes at the same
// height, round and step, over different block hashes. A vote signs its scope and the hash, so the
// two blocks themselves prove nothing more and are not carried. Its free bytes are the two hashes
// and the round, all signed by the culprit, who must be a qualified validator and is slashed.
type VoteEquivocation struct {
	Height uint64      `cbor:"1,keyasint"`
	HashA  ports.Hash  `cbor:"2,keyasint"`
	VoteA  Attestation `cbor:"3,keyasint"`
	HashB  ports.Hash  `cbor:"4,keyasint"`
	VoteB  Attestation `cbor:"5,keyasint"`
}

// checkVoteEquivocation verifies the compact form against the verifier's own chain id. Only the
// chain-bound (era-4) vote phases count: an older vote binds no chain id, so a leg harvested from
// another network would convict.
func checkVoteEquivocation(e *Equivocation, chainID ports.Hash) error {
	v := e.Votes
	if e.FalseRepair != nil || !bytes.Equal(Encode(&e.A), Encode(&Block{})) || !bytes.Equal(Encode(&e.B), Encode(&Block{})) {
		return fmt.Errorf("%w: the vote form carries no blocks", ErrVoteEvidence)
	}
	if v.HashA == v.HashB {
		return fmt.Errorf("%w: the same hash voted twice is not a conflict", ErrVoteEvidence)
	}
	a, b := v.VoteA, v.VoteB
	if !bytes.Equal(a.PubKey, e.Culprit) || !bytes.Equal(b.PubKey, e.Culprit) {
		return fmt.Errorf("%w: a vote is not the culprit's", ErrVoteEvidence)
	}
	chainBound := func(p uint8) bool { return p == PhasePrepareV5 || p == PhasePrecommitV5 }
	if !chainBound(a.Phase) || !chainBound(b.Phase) {
		return fmt.Errorf("%w: only chain-bound votes count", ErrVoteEvidence)
	}
	if a.Round != b.Round || canonicalStep(a.Phase) != canonicalStep(b.Phase) {
		return fmt.Errorf("%w: the votes are not in the same round and step", ErrVoteEvidence)
	}
	s := attScope{ChainID: chainID, Height: v.Height}
	if !verifyAtt(a, s, v.HashA) || !verifyAtt(b, s, v.HashB) {
		return fmt.Errorf("%w: a vote does not verify", ErrVoteEvidence)
	}
	return nil
}

// CompactEquivocation turns block-pair evidence into the compact vote form: the culprit's two
// conflicting chain-bound votes found in the two blocks. ok is false when the pair holds no such
// two votes (for instance, an era-1 proposer double-sign), in which case a strict network cannot
// record it.
func CompactEquivocation(e Equivocation, chainID ports.Hash) (Equivocation, bool) {
	if e.FalseRepair != nil || e.Votes != nil || e.A.Height != e.B.Height {
		return e, e.FalseRepair != nil || e.Votes != nil
	}
	ha, hb := e.A.bodyHash(), e.B.bodyHash()
	if ha == hb {
		return Equivocation{}, false
	}
	s := attScope{ChainID: chainID, Height: e.A.Height}
	votes := func(b *Block, h ports.Hash) []Attestation {
		var out []Attestation
		for _, set := range [][]Attestation{b.PrepareQC, b.Atts} {
			for _, a := range set {
				if (a.Phase == PhasePrepareV5 || a.Phase == PhasePrecommitV5) && bytes.Equal(a.PubKey, e.Culprit) && verifyAtt(a, s, h) {
					out = append(out, a)
				}
			}
		}
		return out
	}
	for _, va := range votes(&e.A, ha) {
		for _, vb := range votes(&e.B, hb) {
			if va.Round == vb.Round && canonicalStep(va.Phase) == canonicalStep(vb.Phase) {
				return Equivocation{Culprit: e.Culprit, Votes: &VoteEquivocation{
					Height: e.A.Height, HashA: ha, VoteA: va, HashB: hb, VoteB: vb,
				}}, true
			}
		}
	}
	return Equivocation{}, false
}

// StrictPayloads reports whether this network's genesis turns on the strict-payload rules.
func (c *Chain) StrictPayloads() bool { return c.cfg.StrictPayloads }

// SlashAdmissible reports whether a block carrying e alone would pass this chain's slash rules
// at the current head: proposer POLICY, so a node never folds evidence its own pre-check refuses
// (which would fail every proposal it makes while the evidence stayed queued).
func (c *Chain) SlashAdmissible(e Equivocation) bool {
	return c.validateSlashes(&Block{Slashes: []Equivocation{e}}) == nil
}

// evidenceHeight is the height the evidence convicts at; false-repair evidence carries none.
func (e *Equivocation) evidenceHeight() (uint64, bool) {
	if e.Votes != nil {
		return e.Votes.Height, true
	}
	return 0, false
}

// strictSlashForm is the strict network's form rule for one proof, before the culprit's
// qualification (which the legacy and v5 paths each read their own way).
func strictSlashForm(e *Equivocation) error {
	switch {
	case e.Votes != nil:
		return nil
	case e.FalseRepair != nil:
		// The tree fixes the path's length from (index, total), so the total is the only size
		// the culprit chooses; bound it so the path is at most strictRepairPathMax hashes.
		if e.FalseRepair.Total < 1 || e.FalseRepair.Total > 1<<strictRepairPathMax {
			return fmt.Errorf("%w: false-repair total %d out of range", ErrStrictSlashForm, e.FalseRepair.Total)
		}
		return nil
	default:
		return ErrStrictSlashForm
	}
}
