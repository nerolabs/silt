package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// TestAFloorBoxAnchorsLikeAFullNode: a floor box takes its anchor as a full node takes its
// checkpoint. On a network this release ships a checkpoint for, with no flag, it anchors on the
// release's and pins it on its chain; an operator's newer -ws-checkpoint wins over it; a clash at one
// height is refused; and on a network the release does not know, with no flag, it gets the
// weak-subjectivity remedy, which the daemon turns into exit 3 (TestAWeakSubjectivityGapExitsWithTheRemedy).
func TestAFloorBoxAnchorsLikeAFullNode(t *testing.T) {
	gen := ports.HashBytes([]byte("box network"))
	rel := node.LightCheckpoint{Height: 100, Block: ports.HashBytes([]byte("b100"))}
	withRelease(t, gen, rel)
	now := releaseDate.Add(24 * time.Hour)
	newBox := func() *chain.Chain { return chain.New(chain.Config{Quorum: 1}, func(ports.NodeID) int64 { return 0 }) }

	box := newBox()
	cp, source, err := floorBoxAnchor(box, gen, "", now)
	if err != nil || cp.Height != rel.Height || cp.Hash != rel.Block || !strings.HasPrefix(source, "this release") {
		t.Fatalf("a box on a known network with no flag must anchor on the release's checkpoint: %+v %q %v", cp, source, err)
	}
	if box.WSCheckpointPinned() != cp {
		t.Fatal("the box must pin its anchor on its chain, as a full node does")
	}

	newer := fmt.Sprintf("150:%s", ports.HashBytes([]byte("b150")))
	if cp, source, err := floorBoxAnchor(newBox(), gen, newer, now); err != nil || cp.Height != 150 || !strings.HasPrefix(source, "-ws-checkpoint") {
		t.Fatalf("CONTROL: an operator's newer flag wins: %+v %q %v", cp, source, err)
	}
	clash := fmt.Sprintf("100:%s", ports.HashBytes([]byte("another b100")))
	if _, _, err := floorBoxAnchor(newBox(), gen, clash, now); err == nil || errors.Is(err, chain.ErrWeakSubjectivityGap) {
		t.Fatalf("a flag naming another block at the release's height must be refused (and is no gap): %v", err)
	}

	unknown := ports.HashBytes([]byte("a network this release does not know"))
	_, _, err = floorBoxAnchor(newBox(), unknown, "", now)
	if !errors.Is(err, chain.ErrWeakSubjectivityGap) || !strings.Contains(err.Error(), "-ws-checkpoint") {
		t.Fatalf("an unknown network with no flag must get the weak-subjectivity remedy, got %v", err)
	}
	if cp, _, err := floorBoxAnchor(newBox(), unknown, newer, now); err != nil || cp.Height != 150 {
		t.Fatalf("CONTROL: on an unknown network the operator's flag anchors the box: %+v %v", cp, err)
	}
}
