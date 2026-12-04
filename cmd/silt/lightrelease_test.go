package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// The release date bounds how long a release trusts launch validators, so it must be a date that
// has happened: a future date would extend that trust.
func TestReleaseDateIsNotInTheFuture(t *testing.T) {
	if releaseDate.IsZero() || releaseDate.After(time.Now()) {
		t.Fatalf("releaseDate %v must be the release commit's date, not zero or in the future", releaseDate)
	}
	if launchTrustWindow <= 0 || launchTrustWindow > 90*24*time.Hour || lightSetStaleAfter <= 0 {
		t.Fatalf("light trust windows out of range: %v %v", launchTrustWindow, lightSetStaleAfter)
	}
}

// An operator's checkpoint only narrows the release's: it may be newer, never older and never a
// different block at the same height. The release's is trusted from the release date.
func TestOperatorCheckpointOnlyNarrowsTheRelease(t *testing.T) {
	id := ports.Hash{0x51}
	rel := node.LightCheckpoint{Height: 64, Block: ports.Hash{0x64}}
	releaseCheckpoints[id] = rel
	defer delete(releaseCheckpoints, id)
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	hex := func(h ports.Hash) string { return h.String() }

	cp, err := lightCheckpointFor(id, "", now)
	if err != nil || cp == nil || cp.Height != 64 || cp.At != ports.Time(releaseDate.UnixNano()) {
		t.Fatalf("without a flag the release's checkpoint is used, trusted from the release date: %+v %v", cp, err)
	}
	if _, err := lightCheckpointFor(id, "32:"+hex(ports.Hash{0x32}), now); err == nil || !strings.Contains(err.Error(), "older") {
		t.Fatalf("an operator checkpoint older than the release's must be refused: %v", err)
	}
	if _, err := lightCheckpointFor(id, "64:"+hex(ports.Hash{0x99}), now); err == nil {
		t.Fatal("an operator checkpoint naming another block at the release's height must be refused")
	}
	cp, err = lightCheckpointFor(id, "128:"+hex(ports.Hash{0x12}), now)
	if err != nil || cp.Height != 128 || cp.At != ports.Time(now.UnixNano()) {
		t.Fatalf("a newer operator checkpoint is used, trusted from now: %+v %v", cp, err)
	}
	if cp, err := lightCheckpointFor(ports.Hash{0x52}, "", now); err != nil || cp != nil {
		t.Fatalf("a network the release ships nothing for has no checkpoint: %+v %v", cp, err)
	}
	for _, bad := range []string{"128", "x:" + hex(ports.Hash{1}), "0:" + hex(ports.Hash{1}), "128:abc"} {
		if _, err := lightCheckpointFor(ports.Hash{0x52}, bad, now); err == nil {
			t.Fatalf("malformed -light-checkpoint %q must be refused", bad)
		}
	}
}
