package chain

import (
	"errors"
	"strings"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// The archive-replay path (archivereplay.go), driven on a struct-fixture chain of 30 v5 blocks. The
// archive sheds below its head minus archiveTestDepth; a joiner is pinned to a checkpoint and syncs
// the archive's fork through Reconcile. In 30-day terms: a checkpoint 20 days old is 2/3 of the
// depth behind the head, one 40 days old is 4/3 of it.
const (
	archiveTestHead  = 30
	archiveTestDepth = 12
)

func buildArchiveSource(t *testing.T) structFixture {
	t.Helper()
	f := buildStructFixture(t)
	for {
		_, next := f.c.Head()
		if next > archiveTestHead {
			return f
		}
		if err := f.c.Append(f.mkBlock(t, nil)); err != nil {
			t.Fatalf("archive source height %d: %v", next, err)
		}
	}
}

// archiveFork is the archive's history as it serves it: whole within the depth, shed below.
func archiveFork(t *testing.T, f structFixture) []Block {
	t.Helper()
	blocks := f.c.Blocks(0)
	shedBelow := uint64(archiveTestHead - archiveTestDepth)
	shed := 0
	for i := range blocks {
		if blocks[i].Height > 0 && blocks[i].Height < shedBelow {
			h := blocks[i].Hash()
			blocks[i] = blocks[i].ShedPrepareQC()
			if !blocks[i].PrepareQCShed() || blocks[i].Hash() != h {
				t.Fatalf("rig: block %d did not shed to the author's prepare under its own hash", blocks[i].Height)
			}
			shed++
		}
	}
	if shed == 0 {
		t.Fatal("rig: the archive shed nothing")
	}
	return blocks
}

// joiner is a fresh replica of the fixture's network pinned to a checkpoint at height cp (0: none).
func joiner(t *testing.T, f structFixture, cp uint64) *Chain {
	t.Helper()
	cfg := f.c.cfg
	cfg.WSCheckpoint = WSCheckpoint{}
	if cp > 0 {
		cfg.WSCheckpoint = WSCheckpoint{Height: cp, Hash: f.c.Blocks(cp)[0].Hash()}
	}
	j := New(cfg, func(ports.NodeID) int64 { return 0 })
	j.SetBondVerifier(objectiveVerify)
	if err := j.AppendGenesis(f.c.Blocks(0)[0]); err != nil {
		t.Fatal(err)
	}
	return j
}

// TestAJoinerWithARecentCheckpointSyncsFromAShedArchive: a checkpoint inside the shedding window
// (20 days of 30) sits above every shed block, so the whole fork replays: shed blocks at or below
// the anchor on the archive-replay path, every block above it whole on the full rule.
func TestAJoinerWithARecentCheckpointSyncsFromAShedArchive(t *testing.T) {
	f := buildArchiveSource(t)
	fork := archiveFork(t, f)
	j := joiner(t, f, archiveTestHead-archiveTestDepth*2/3)
	ok, err := j.Reconcile(fork)
	if !ok || err != nil {
		t.Fatalf("a joiner with a recent checkpoint must sync from a shed archive: adopted=%v %v", ok, err)
	}
	if hj, _ := j.Head(); hj != fork[len(fork)-1].Hash() {
		t.Fatal("the joiner must reach the archive's head")
	}
}

// TestAJoinerWithACheckpointOlderThanTheShedWindowIsRefused: a checkpoint 40 days old leaves shed
// blocks above the joiner's anchor, which it must check whole. It is refused with a weak-subjectivity
// error that names the remedy, and nothing is adopted. Positive control: the same checkpoint syncs
// from an archive that kept every block whole.
func TestAJoinerWithACheckpointOlderThanTheShedWindowIsRefused(t *testing.T) {
	f := buildArchiveSource(t)
	old := uint64(archiveTestHead - archiveTestDepth*4/3)
	j := joiner(t, f, old)
	ok, err := j.Reconcile(archiveFork(t, f))
	if ok || !errors.Is(err, ErrPrepareQCShedAboveAnchor) {
		t.Fatalf("a checkpoint older than the shedding window must be refused: adopted=%v %v", ok, err)
	}
	if !strings.Contains(err.Error(), "weak subjectivity") || !strings.Contains(err.Error(), "-ws-checkpoint") {
		t.Fatalf("the refusal must say it is weak subjectivity and name the remedy: %v", err)
	}
	if _, next := j.Head(); next != 1 {
		t.Fatal("a refused sync must adopt nothing")
	}
	whole := joiner(t, f, old)
	if ok, err := whole.Reconcile(f.c.Blocks(0)); !ok || err != nil {
		t.Fatalf("control: whole blocks sync at any depth: adopted=%v %v", ok, err)
	}
}

// TestAJoinerWithNoCheckpointRefusesShedHistory: with no checkpoint the anchor is the genesis, so
// every shed block is above it. The sync fails at once with the weak-subjectivity error rather than
// stalling.
func TestAJoinerWithNoCheckpointRefusesShedHistory(t *testing.T) {
	f := buildArchiveSource(t)
	j := joiner(t, f, 0)
	if ok, err := j.Reconcile(archiveFork(t, f)); ok || !errors.Is(err, ErrPrepareQCShedAboveAnchor) {
		t.Fatalf("a joiner with no checkpoint must refuse shed history with the weak-subjectivity error: adopted=%v %v", ok, err)
	}
}

// TestAServerWithholdingTheQCOnARecentBlockIsRefused: a block above the verifier's anchor served in
// the shed form is refused, on a live node's catch-up (Append) and on a replay. Positive control: the
// same block whole is accepted.
func TestAServerWithholdingTheQCOnARecentBlockIsRefused(t *testing.T) {
	f := buildArchiveSource(t)
	next := f.mkBlock(t, nil)
	if err := f.c.Append(next.ShedPrepareQC()); !errors.Is(err, ErrPrepareQCShedAboveAnchor) {
		t.Fatalf("catch-up: a recent block with its QC withheld must be refused, got %v", err)
	}
	j := joiner(t, f, archiveTestHead-archiveTestDepth*2/3)
	fork := archiveFork(t, f)
	fork[len(fork)-1] = fork[len(fork)-1].ShedPrepareQC() // the head, above the joiner's checkpoint
	if ok, err := j.Reconcile(fork); ok || !errors.Is(err, ErrPrepareQCShedAboveAnchor) {
		t.Fatalf("replay: a recent block with its QC withheld must be refused: adopted=%v %v", ok, err)
	}
	if err := f.c.Append(next); err != nil {
		t.Fatalf("control: the whole block must commit: %v", err)
	}
}

// TestAShedBlockMissingItsAuthorsPrepareIsRefused: below the anchor, a block whose PrepareQC was cut
// to someone else's prepare is not the shed form, so the full rule judges it and refuses it; one
// whose kept author's prepare does not verify is refused on the replay path.
func TestAShedBlockMissingItsAuthorsPrepareIsRefused(t *testing.T) {
	f := buildArchiveSource(t)
	cp := uint64(archiveTestHead - archiveTestDepth*2/3)

	fork := archiveFork(t, f)
	victim := 5
	whole := f.c.Blocks(uint64(victim))[0]
	for _, a := range whole.PrepareQC {
		if a.AttesterID() != whole.ProposerID() {
			fork[victim].PrepareQC = []Attestation{a}
			break
		}
	}
	if ok, err := joiner(t, f, cp).Reconcile(fork); ok || err == nil {
		t.Fatal("a block cut to a non-author's prepare must be refused")
	}

	fork = archiveFork(t, f)
	bad := fork[victim].PrepareQC[0]
	bad.Sig = append([]byte(nil), bad.Sig...)
	bad.Sig[0] ^= 0x01
	fork[victim].PrepareQC = []Attestation{bad}
	if ok, err := joiner(t, f, cp).Reconcile(fork); ok || !errors.Is(err, ErrPrepareQCShedNoAuthor) {
		t.Fatalf("a shed block whose author's prepare does not verify must be refused: adopted=%v %v", ok, err)
	}
}

// TestAForgedDepthDoesNotMoveTheAnchor: the anchor is the joiner's own, so neither a longer fork nor
// a shed block offered one at a time is taken above it. A shed block at or below the checkpoint
// offered outside a replay is refused (its link to the checkpoint is not yet proven), and a fork that
// does not carry the checkpoint's hash is refused before any block applies.
func TestAForgedDepthDoesNotMoveTheAnchor(t *testing.T) {
	f := buildArchiveSource(t)
	cp := uint64(archiveTestHead - archiveTestDepth*2/3)
	fork := archiveFork(t, f)

	// A server that says its head is far ahead and sheds everything older than the joiner's
	// checkpoint plus a few blocks: those blocks are above the joiner's anchor, so refused.
	forged := append([]Block(nil), fork...)
	for i := range forged {
		if h := forged[i].Height; h > cp && h <= cp+3 {
			forged[i] = forged[i].ShedPrepareQC()
		}
	}
	if ok, err := joiner(t, f, cp).Reconcile(forged); ok || !errors.Is(err, ErrPrepareQCShedAboveAnchor) {
		t.Fatalf("shed blocks above the joiner's own anchor must be refused whatever the server claims: adopted=%v %v", ok, err)
	}

	j := joiner(t, f, cp)
	if err := j.Append(fork[1]); !errors.Is(err, ErrPrepareQCShedNeedsReplay) {
		t.Fatalf("a shed block below the checkpoint offered alone must wait for a replay, got %v", err)
	}

	other := joiner(t, f, cp)
	other.cfg.WSCheckpoint.Hash = ports.Hash{0xee}
	if ok, err := other.Reconcile(fork); ok || !errors.Is(err, ErrPreCheckpointReorg) {
		t.Fatalf("a fork that does not carry the checkpoint's hash must be refused first: adopted=%v %v", ok, err)
	}
}
