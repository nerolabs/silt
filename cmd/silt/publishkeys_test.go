package main

import (
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/chain"
)

// TestTheGenesisCommitsThePublishKeyWindows: a strict genesis that names no token issuers (the one
// kind that takes publish-key registrations) commits the rotation window and the overlap resolved,
// an unset overlap as one epoch or 64 blocks with epochs off; any other genesis commits nothing. A
// joiner adopts both. A node whose flags differ names the difference rather than start.
func TestTheGenesisCommitsThePublishKeyWindows(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		strict               bool
		issuers              int
		rotation, overlap    uint64
		epoch                uint64
		wantRot, wantOverlap uint64
	}{
		{"strict open, defaults", true, 0, chain.DefaultPublishKeyRotationBlocks, 0, 64, chain.DefaultPublishKeyRotationBlocks, 64},
		{"strict open, epochs of 128", true, 0, chain.DefaultPublishKeyRotationBlocks, 0, 128, chain.DefaultPublishKeyRotationBlocks, 128},
		{"strict open, epochs off", true, 0, chain.DefaultPublishKeyRotationBlocks, 0, 0, chain.DefaultPublishKeyRotationBlocks, chain.DefaultPublishKeyOverlapEpochsOff},
		{"strict open, founder's", true, 0, 500, 20, 64, 500, 20},
		{"strict closed", true, 3, chain.DefaultPublishKeyRotationBlocks, 0, 64, 0, 0},
		{"not strict", false, 0, chain.DefaultPublishKeyRotationBlocks, 0, 64, 0, 0},
	} {
		r, o := committedPublishKeyWindows(tc.strict, tc.issuers, tc.rotation, tc.overlap, tc.epoch)
		if r != tc.wantRot || o != tc.wantOverlap {
			t.Fatalf("%s: got %d/%d, want %d/%d", tc.name, r, o, tc.wantRot, tc.wantOverlap)
		}
	}
	rows := map[string]genesisFlag{}
	for _, gf := range genesisFlags {
		rows[gf.flag] = gf
	}
	for _, f := range []string{"publish-key-rotation-blocks", "publish-key-overlap-blocks"} {
		row, ok := rows[f]
		if !ok {
			t.Fatalf("-join must adopt -%s from the genesis", f)
		}
		p := &chain.ConsensusParams{StrictPayloads: true, PublishKeyRotationBlocks: 1882, PublishKeyOverlapBlocks: 64}
		if v, set := row.value(p); !set || (v != "1882" && v != "64") {
			t.Fatalf("-%s: a genesis that commits it must set the flag, got %q %v", f, v, set)
		}
		if _, set := row.value(&chain.ConsensusParams{StrictPayloads: true, TokenQuorum: 2}); set {
			t.Fatalf("-%s: control: a genesis that commits none must leave the flag alone", f)
		}
	}
	a := chain.ParamsFromConfig(chain.Config{PublishKeyRotationBlocks: 1882, PublishKeyOverlapBlocks: 64}, 0, 0)
	b := chain.ParamsFromConfig(chain.Config{PublishKeyRotationBlocks: 1882, PublishKeyOverlapBlocks: 32}, 0, 0)
	if d := a.Diff(b); len(d) != 1 || !strings.Contains(d[0], "-publish-key-overlap-blocks") {
		t.Fatalf("a differing overlap must be named as a genesis disagreement, got %v", d)
	}
}
