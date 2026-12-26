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

// THE WEAK-SUBJECTIVITY PERIOD, stated once. silt is weakly subjective, like every proof-of-stake
// chain: a node that last trusted a block longer ago than this cannot tell the real chain from one
// that keys which have since left the bonded set signed, so it needs a recent checkpoint. The full
// node, the light client (cmd/silt) and the docs all use this one period.
const (
	// WeakSubjectivityPeriodSeconds is 30 days.
	WeakSubjectivityPeriodSeconds = 30 * 24 * 3600
	// TargetSecondsPerBlock is the block rate the period is counted in blocks at.
	TargetSecondsPerBlock = 45.9
	// WeakSubjectivityBlocks is the period in blocks: how far past its trusted anchor (its finalized
	// head or its checkpoint) a node may sync. Further than that, it refuses and asks for a recent
	// checkpoint.
	WeakSubjectivityBlocks = uint64(WeakSubjectivityPeriodSeconds * 10 / 459) // 56,470: the period at TargetSecondsPerBlock (45.9 s = 459/10)
	// ArchiveWholeMarginBlocks is how much more than the period an archive keeps whole: another 30
	// days. A node accepts a checkpoint up to one period behind the head it syncs to, so every block
	// above an acceptable checkpoint must be whole; the margin covers blocks arriving up to twice as
	// fast as the target rate within a period, and the archive's own head running ahead of the one
	// the node measured against.
	ArchiveWholeMarginBlocks = WeakSubjectivityBlocks
)

// PrepareQCShedDepth is the depth below an archive's head at which it may shed PrepareQCs: the
// weak-subjectivity period plus the archive's margin, 60 days of blocks. The code bounds no
// evidence age, so the period governs.
const PrepareQCShedDepth = WeakSubjectivityBlocks + ArchiveWholeMarginBlocks

var (
	// ErrPrepareQCShedAboveAnchor is a shed block above the verifier's trusted anchor: the
	// archive shed history this node must check whole. On a joiner it means the checkpoint is
	// older than the archives' shedding window.
	ErrPrepareQCShedAboveAnchor = fmt.Errorf("chain: block is in an archive's shed form (its prepare QC cut to the author's prepare) above this node's trusted anchor; %w", ErrWeakSubjectivityGap)
	// ErrWeakSubjectivityGap is a sync that would carry a node more than the weak-subjectivity period
	// past its trusted anchor: a fresh node with no checkpoint on a network older than the period, a
	// checkpoint older than the period, or a node offline longer than it. The node cannot tell the
	// real chain from a long-range forgery there, and needs a recent checkpoint.
	ErrWeakSubjectivityGap = errors.New("weak subjectivity: this node is more than 30 days behind the network with nothing recent it trusts. " +
		"Like every proof-of-stake chain, joining needs a recent checkpoint from sources you trust; any node prints one (`silt chain-status`, the `checkpoint:` line). " +
		"Restart with -ws-checkpoint HEIGHT:HASH, cross-checked across several independent nodes")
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

// wsPeriodBlocks is this node's weak-subjectivity period in blocks.
func (c *Chain) wsPeriodBlocks() uint64 {
	if c.cfg.WSPeriodBlocks > 0 {
		return c.cfg.WSPeriodBlocks
	}
	return WeakSubjectivityBlocks
}

// wsGap is the refusal for a sync whose head lies more than the period past this node's anchor,
// worded for the node's situation.
func (c *Chain) wsGap(head, anchor uint64) error {
	_, next := c.Head()
	switch {
	case c.cfg.WSCheckpoint.Height > 0 && anchor == c.cfg.WSCheckpoint.Height:
		return fmt.Errorf("%w (the checkpoint at %d is %d blocks behind the network's head %d; the period is %d)",
			ErrWeakSubjectivityGap, anchor, head-anchor, head, c.wsPeriodBlocks())
	case next <= 1:
		return fmt.Errorf("%w (this node holds nothing past its genesis and the network's head is at %d; the period is %d blocks)",
			ErrWeakSubjectivityGap, head, c.wsPeriodBlocks())
	default:
		return fmt.Errorf("%w (this node's history ends at %d, %d blocks behind the network's head %d: offline longer than the %d-block period)",
			ErrWeakSubjectivityGap, anchor, head-anchor, head, c.wsPeriodBlocks())
	}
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
		// Above the anchor the block must be whole. Name it a weak-subjectivity gap only if it is
		// a genuinely committed block that an archive shed (its precommit certificate and author's
		// prepare verify), so a peer serving junk cannot make a node report, or act on, a gap.
		if c.validateCommitArchived(b) == nil {
			return fmt.Errorf("%w (block %d, anchor %d)", ErrPrepareQCShedAboveAnchor, b.Height, anchor)
		}
		return err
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

// PastWeakSubjectivity reports whether a head at height head lies more than the weak-subjectivity
// period past this node's trusted anchor. It is a routing hint for a claimed head, never a verdict:
// Reconcile decides the gap after replaying the fork that reaches it.
func (c *Chain) PastWeakSubjectivity(head uint64) bool {
	return head > c.trustedAnchor()+c.wsPeriodBlocks()
}

// SetWSCheckpoint pins a weak-subjectivity checkpoint learned after construction: the daemon knows
// which release checkpoint applies only once it knows the network's genesis. It replaces the
// configured checkpoint, so the caller passes the newer of the two. A checkpoint naming a different
// block at a height this node already holds is refused: the node's own history and its trusted
// anchor would disagree.
func (c *Chain) SetWSCheckpoint(cp WSCheckpoint) error {
	if cp.Height == 0 {
		return errors.New("chain: a weak-subjectivity checkpoint must be above the genesis")
	}
	if cp.Height < uint64(c.blocks.Len()) {
		if got := c.blocks.At(int(cp.Height)).Hash(); got != cp.Hash {
			return fmt.Errorf("chain: the checkpoint names block %s at %d, but this node's history holds %s there", cp.Hash, cp.Height, got)
		}
	}
	c.cfg.WSCheckpoint = cp
	return nil
}

// WSCheckpointPinned is the weak-subjectivity checkpoint this chain trusts (zero: none).
func (c *Chain) WSCheckpointPinned() WSCheckpoint { return c.cfg.WSCheckpoint }
