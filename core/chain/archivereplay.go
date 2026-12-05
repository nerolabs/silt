package chain

import (
	"errors"
	"fmt"
)

// THE ARCHIVE-REPLAY PATH (deploy/pq/ATTESTATION-SHED.md, "PrepareQC shed at rest").
//
// An archive keeps every block whole within PrepareQCShedDepth of its own head and, below it,
// cuts each v5 block's PrepareQC to the one attestation that carries accountability: the author's
// own round-scoped prepare (requireProposerPrepare). The PrepareQC is not hashed, so the shed block
// keeps its hash. Everything else stays, including the precommit certificate, which is what proves
// the block committed.
//
// A verifier takes a shed block only at or below its own trusted anchor (trustedAnchor: the higher
// of its finalized head and its weak-subjectivity checkpoint), and only on a replay that has already
// hash-linked the whole fork to that anchor (Reconcile checks the fork carries the checkpoint's hash
// and the receiver's head before it applies anything). There the block gets every check
// ValidateCommit makes except the prepare QC's quorum: the proposal composition (state, roots,
// payloads), the author's prepare, and the precommit certificate held to the full quorum stack.
// Above the anchor a shed block is refused, so a server cannot withhold the QC on a recent block,
// and the anchor never comes from the server, the block or the fork.
//
// The depth an archive sheds below is its own retention choice; the verifier never reads it.

// PrepareQCShedDepth is the depth below an archive's head at which it may shed PrepareQCs: 30 days of
// blocks at the 45.9 s block rate, the light client's weak-subjectivity window
// (lightSetStaleAfter). The code bounds no evidence age, so that window governs.
const PrepareQCShedDepth = uint64(56470)

var (
	// ErrPrepareQCShedAboveAnchor is a shed block above the verifier's trusted anchor: the
	// archive shed history this node must check whole. On a joiner it means the checkpoint is
	// older than the archives' shedding window.
	ErrPrepareQCShedAboveAnchor = errors.New("chain: block is in an archive's shed form (its prepare QC cut to the author's prepare) above this node's trusted anchor; " +
		"weak subjectivity: archives keep only the last 30 days of blocks whole, so a checkpoint must be more recent than that — obtain a recent -ws-checkpoint " +
		"out-of-band (several independent nodes' `checkpoint:` lines) and sync again")
	// ErrPrepareQCShedNeedsReplay is a shed block at or below the anchor offered one block at a
	// time: its link to the anchor is not yet proven, so it is taken only on a whole-fork replay
	// (Reconcile), which proves the link first.
	ErrPrepareQCShedNeedsReplay = errors.New("chain: block is in an archive's shed form and is accepted only on a replay that has linked the fork to this node's trusted anchor")
	// ErrPrepareQCShedNoAuthor is a shed block without the author's own round-scoped prepare: the
	// one attestation the shed must keep.
	ErrPrepareQCShedNoAuthor = errors.New("chain: shed block does not carry its author's own round-scoped prepare")
)

// ShedPrepareQC returns b as an archive stores it below its shedding depth: the PrepareQC cut to the
// author's own round-scoped prepare (the first entry requireProposerPrepare would accept). Only a v5
// block is shed; anything else, or a block with no author's prepare to keep, is returned whole. The
// hash does not move: the PrepareQC is not in the preimage.
func (b Block) ShedPrepareQC() Block {
	if b.Version < BlockVersionWitnessable || len(b.PrepareQC) <= 1 {
		return b
	}
	for _, a := range b.PrepareQC {
		if isAuthorPrepare(&b, a) {
			out := b
			out.PrepareQC = []Attestation{a}
			return out
		}
	}
	return b
}

// isAuthorPrepare reports whether a is shaped as b's author's own prepare: the era's prepare phase,
// at or below the commit round, by the proposer. Its signature is checked where it is relied on.
func isAuthorPrepare(b *Block, a Attestation) bool {
	return a.Phase == AttPhase(b.Version, PhasePrepare) && a.Round <= b.CommitRound && a.AttesterID() == b.ProposerID()
}

// PrepareQCShed reports whether b has the shed form's shape: a v5 block whose PrepareQC is exactly
// one prepare by its own author. On a network whose quorum needs other signers this is never a whole
// block (the author's own prepare counts toward no quorum); on one that needs none (a single
// validator, a trusted test swarm) a whole block has this shape too, which is why admitArchived
// tries the full rule before it calls the block shed.
func (b Block) PrepareQCShed() bool {
	return b.Version >= BlockVersionWitnessable && len(b.PrepareQC) == 1 && isAuthorPrepare(&b, b.PrepareQC[0])
}

// trustedAnchor is this node's own trusted anchor: the higher of its finalized head and its
// weak-subjectivity checkpoint.
func (c *Chain) trustedAnchor() uint64 {
	_, next := c.Head()
	head := uint64(0)
	if next > 0 {
		head = next - 1
	}
	if cp := c.cfg.WSCheckpoint.Height; cp > head {
		return cp
	}
	return head
}

// admitArchived decides a block with the shed form's shape. Inside a replay that set archiveAnchor,
// at or below the anchor, it is held to validateCommitArchived. Anywhere else the full rule decides
// it first, so a whole block that merely has the shape (a network whose quorum needs no other
// signer) commits as always; only a block the full rule refuses is called shed, and then refused
// with the error that names why: a weak-subjectivity error above the anchor, or a request for a
// replay at or below it.
func (c *Chain) admitArchived(b *Block) error {
	if c.archiveAnchor != nil && b.Height <= *c.archiveAnchor {
		return c.validateCommitArchived(b)
	}
	err := c.ValidateCommit(b)
	if err == nil {
		return nil
	}
	anchor := c.trustedAnchor()
	if c.archiveAnchor != nil {
		anchor = *c.archiveAnchor
	}
	if b.Height > anchor {
		return fmt.Errorf("%w (block %d, anchor %d): %v", ErrPrepareQCShedAboveAnchor, b.Height, anchor, err)
	}
	return fmt.Errorf("%w (block %d): %v", ErrPrepareQCShedNeedsReplay, b.Height, err)
}

// validateCommitArchived is ValidateCommit for a shed block at or below the anchor, minus exactly the
// prepare QC's quorum: the proposal composition, the author's own prepare, and the precommit
// certificate held to the full quorum stack, over the same composition the commit path runs.
func (c *Chain) validateCommitArchived(b *Block) error {
	out, err := validateCommitArchivedV5(liveView{c}, b)
	if out == Accept {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("chain: archive-replay composition returned %s with no reason", out)
	}
	return err
}

// validateCommitArchivedV5 is ValidateCommitV5 with its prepare-QC quorum (C2/C3) removed and nothing
// else changed: the proposal composition, the author's own prepare (C1), and the precommit
// certificate's quorum stack (C4/C5). A separate function beside ValidateCommitV5, so the commit
// rule itself is not loosened.
func validateCommitArchivedV5(v StateView, b *Block) (FloorBoxOutcome, error) {
	if out, err := ValidateProposalV5(v, b); out != Accept {
		return out, err
	}
	rb, out, err := resolveBlockAtts(b, v.FrozenKey)
	if out != Accept {
		return out, err
	}
	b = &rb
	if out, err := v5RequireProposerPrepare(v, b); out != Accept {
		return out, fmt.Errorf("%w: %v", ErrPrepareQCShedNoAuthor, err)
	}
	seen, out, err := v5CollectQuorumSigs(v, b, b.Atts, PhasePrecommit, b.CommitRound)
	if out != Accept {
		return out, err
	}
	if out, err := v5RequireQuorumStack(v, b, seen); out != Accept {
		return out, err
	}
	return Accept, nil
}
