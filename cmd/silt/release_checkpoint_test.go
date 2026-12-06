package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// releaseNet is an in-process network older than its weak-subjectivity period (period blocks), and
// a fresh joiner holding only its genesis, as the daemon has it once -join adopted the genesis.
func releaseNet(t *testing.T, period uint64, height int) (src *chain.Chain, fresh func() *chain.Chain) {
	t.Helper()
	a1, a2 := identity.FromSeed(48801), identity.FromSeed(48802)
	cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		Anchors: map[ports.NodeID]bool{a1.NodeID(): true, a2.NodeID(): true}, AnchorQuorum: 1,
		MatureValidators: 99, WSPeriodBlocks: period}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("genesis-488"))}}}
	chain.Sign(g, a1.Signer())
	fresh = func() *chain.Chain {
		c := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		if err := c.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		return c
	}
	src = fresh()
	for i := 0; i < height; i++ {
		prev, next := src.Head()
		b := &chain.Block{Version: 1, Height: next, Prev: prev,
			Entries: []ports.Entry{{Root: ports.HashBytes([]byte(fmt.Sprintf("release-net-%d", next))),
				ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte(fmt.Sprintf("release-net-%d/m", next)))}}}}
		chain.Sign(b, a1.Signer())
		b.Atts = []chain.Attestation{chain.Attest(b, a2.Signer())}
		if err := src.Append(*b); err != nil {
			t.Fatalf("rig: block %d: %v", next, err)
		}
	}
	return src, fresh
}

// withRelease ships cp as this release's checkpoint for genesis for the length of the test.
func withRelease(t *testing.T, genesis ports.Hash, cp node.LightCheckpoint) {
	t.Helper()
	old := releaseCheckpoints
	releaseCheckpoints = map[ports.Hash]node.LightCheckpoint{genesis: cp}
	t.Cleanup(func() { releaseCheckpoints = old })
}

// TestAJoinerOfAKnownNetworkSyncsFromTheReleaseCheckpoint: a joiner of a network this release ships a
// checkpoint for, with no -ws-checkpoint, pins the release's and syncs a network older than the
// period. Without it (an unknown network, no flag) the same sync is refused with the
// weak-subjectivity remedy, the error the daemon turns into exit 3
// (TestAWeakSubjectivityGapExitsWithTheRemedy).
func TestAJoinerOfAKnownNetworkSyncsFromTheReleaseCheckpoint(t *testing.T) {
	const period, height = 4, 12
	src, fresh := releaseNet(t, period, height)
	g, recent := src.BlockAt(0), src.BlockAt(height-2)
	gen := g.Hash()
	withRelease(t, gen, node.LightCheckpoint{Height: recent.Height, Block: recent.Hash()})
	now := releaseDate.Add(24 * time.Hour)

	known := fresh()
	out := captureStdout(t, func() {
		if err := applyFullNodeCheckpoint(known, now); err != nil {
			t.Fatal(err)
		}
	})
	if cp := known.WSCheckpointPinned(); cp.Height != recent.Height || cp.Hash != recent.Hash() {
		t.Fatalf("a known network with no flag must pin the release checkpoint, got %+v", cp)
	}
	if want := fmt.Sprintf("checkpoint %d:%s from this release", recent.Height, recent.Hash()); !strings.Contains(out, want) {
		t.Fatalf("the node must log which checkpoint it used and where from (%q):\n%s", want, out)
	}
	if ok, err := known.Reconcile(src.Blocks(0)); !ok || err != nil {
		t.Fatalf("a joiner with the release checkpoint must sync: adopted=%v %v", ok, err)
	}

	releaseCheckpoints = map[ports.Hash]node.LightCheckpoint{} // an unknown network
	unknown := fresh()
	if cp, _, _, err := fullNodeCheckpoint(gen, unknown.WSCheckpointPinned(), now); err != nil || cp.Height != 0 {
		t.Fatalf("an unknown network with no flag has no checkpoint: %+v %v", cp, err)
	}
	ok, err := unknown.Reconcile(src.Blocks(0))
	if ok || !errors.Is(err, chain.ErrWeakSubjectivityGap) || !strings.Contains(err.Error(), "-ws-checkpoint") {
		t.Fatalf("an unknown network with no flag must be refused with the remedy: adopted=%v %v", ok, err)
	}
}

// TestTheNewerCheckpointWins: an operator's -ws-checkpoint newer than the release's wins (the
// control), an older one loses to the release's, and one naming a different block at the release's
// height is refused. A release checkpoint is usable for one period from the release date only.
func TestTheNewerCheckpointWins(t *testing.T) {
	gen := ports.HashBytes([]byte("some network"))
	rel := node.LightCheckpoint{Height: 100, Block: ports.HashBytes([]byte("b100"))}
	withRelease(t, gen, rel)
	now := releaseDate.Add(24 * time.Hour)

	newer := chain.WSCheckpoint{Height: 150, Hash: ports.HashBytes([]byte("b150"))}
	if cp, source, _, err := fullNodeCheckpoint(gen, newer, now); err != nil || cp != newer || !strings.HasPrefix(source, "-ws-checkpoint") {
		t.Fatalf("a flag newer than the release's must win: %+v %q %v", cp, source, err)
	}
	older := chain.WSCheckpoint{Height: 50, Hash: ports.HashBytes([]byte("b50"))}
	if cp, source, _, err := fullNodeCheckpoint(gen, older, now); err != nil || cp.Height != rel.Height || !strings.HasPrefix(source, "this release") {
		t.Fatalf("a flag older than the release's must lose to it: %+v %q %v", cp, source, err)
	}
	clash := chain.WSCheckpoint{Height: rel.Height, Hash: ports.HashBytes([]byte("another b100"))}
	if _, _, _, err := fullNodeCheckpoint(gen, clash, now); err == nil {
		t.Fatal("two checkpoints naming different blocks at one height must be refused")
	}
	late := releaseDate.Add(launchTrustWindow + time.Hour)
	if cp, _, note, err := fullNodeCheckpoint(gen, chain.WSCheckpoint{}, late); err != nil || cp.Height != 0 || !strings.Contains(note, "expired") {
		t.Fatalf("a release checkpoint is usable for one period only: %+v %q %v", cp, note, err)
	}
	if cp, _, _, err := fullNodeCheckpoint(gen, newer, late); err != nil || cp != newer {
		t.Fatalf("an operator's flag still applies after the release's expired: %+v %v", cp, err)
	}
}

// TestSetWSCheckpointRefusesAForeignBlock: a checkpoint naming a block other than the one this node
// already holds at that height is refused, so the node's history and its anchor cannot disagree.
func TestSetWSCheckpointRefusesAForeignBlock(t *testing.T) {
	src, _ := releaseNet(t, 4, 3)
	if err := src.SetWSCheckpoint(chain.WSCheckpoint{Height: 2, Hash: ports.HashBytes([]byte("not ours"))}); err == nil {
		t.Fatal("a checkpoint naming a foreign block at a held height must be refused")
	}
	b2 := src.BlockAt(2)
	if err := src.SetWSCheckpoint(chain.WSCheckpoint{Height: 2, Hash: b2.Hash()}); err != nil {
		t.Fatalf("control: our own block is accepted: %v", err)
	}
}

// TestTheDaemonAppliesTheCheckpointOnceTheGenesisIsKnown is a SOURCE GATE: it checks only that
// daemon.go calls applyFullNodeCheckpoint, by text, after the genesis seed's text.
// RUNTIME GATE: TestAJoinerOfAKnownNetworkSyncsFromTheReleaseCheckpoint runs applyFullNodeCheckpoint
// on a chain holding a network's genesis and observes the pin, the log line and the sync.
// UNGATED: no test runs a whole daemon on a network this release ships a checkpoint for, so the call
// site is seen only as text here.
func TestTheDaemonAppliesTheCheckpointOnceTheGenesisIsKnown(t *testing.T) {
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	call := strings.Index(s, "applyFullNodeCheckpoint(ch, time.Now())")
	seed := strings.Index(s, "if ch.Len() == 0 {\n\t\t\tgp := ch.ConsensusParams(")
	if call < 0 || seed < 0 || call < seed {
		t.Fatalf("SOURCE GATE: in daemon.go the text applyFullNodeCheckpoint(ch, time.Now()) must appear after the genesis seed's text (call at offset %d, seed at %d)", call, seed)
	}
}
