package main

import (
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/chain"
)

// TestAStrictGenesisCommitsTheEntryCeiling: the daemon commits -entry-bytes-cap on a strict network,
// where it is a validity rule, and nothing on one without strict payloads, whose genesis then
// encodes as before. A joiner adopts the committed value from any strict genesis, 0 included.
func TestAStrictGenesisCommitsTheEntryCeiling(t *testing.T) {
	if got := strictEntryBytesCap(true, chain.DefaultEntryBytesCap); got != chain.DefaultEntryBytesCap {
		t.Fatalf("a strict genesis must commit the ceiling, got %d", got)
	}
	if got := strictEntryBytesCap(false, chain.DefaultEntryBytesCap); got != 0 {
		t.Fatalf("control: a genesis without strict payloads commits no ceiling, got %d", got)
	}
	var row genesisFlag
	for _, gf := range genesisFlags {
		if gf.flag == "entry-bytes-cap" {
			row = gf
		}
	}
	if row.value == nil {
		t.Fatal("-join must adopt -entry-bytes-cap from the genesis")
	}
	if v, set := row.value(&chain.ConsensusParams{StrictPayloads: true}); !set || v != "0" {
		t.Fatalf("a strict genesis without the field must set the flag to 0, got %q %v", v, set)
	}
	if _, set := row.value(&chain.ConsensusParams{}); set {
		t.Fatal("a genesis without strict payloads must leave the flag alone")
	}
}

// TestTheGenesisCommitsTheTokenQuorum: the daemon derives the committed quorum from the genesis flags
// alone, the same on every node: the founder's -require-tokens when set, else from the token issuers
// on a closed-publishing network, else from the launch anchors on an objective swarm, else none. A
// closed quorum the issuers cannot meet is refused. A node whose -require-tokens differs from the
// committed value computes different params, so it refuses to start rather than judge entries by
// its own number (the -require-tokens line of ConsensusParams.Diff).
func TestTheGenesisCommitsTheTokenQuorum(t *testing.T) {
	for _, tc := range []struct {
		name             string
		flag             int
		set              bool
		issuers, anchors int
		objective        bool
		want             int
		wantErr          bool
	}{
		{"closed, derived", 0, false, 5, 0, true, derivedTokenQuorum(5), false},
		{"closed, founder's", 3, true, 5, 0, true, 3, false},
		{"closed, impossible", 6, true, 5, 0, true, 0, true},
		{"objective, derived", 0, false, 0, 4, true, derivedTokenQuorum(4), false},
		{"objective, opted out", 0, true, 0, 4, true, 0, false},
		{"trusted, none", 0, false, 0, 0, false, 0, false},
	} {
		got, err := committedTokenQuorum(tc.flag, tc.set, tc.issuers, tc.objective, tc.anchors)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Fatalf("%s: got %d %v, want %d (error %v)", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
	a := chain.ParamsFromConfig(chain.Config{TokenQuorum: 2}, 0, 0)
	b := chain.ParamsFromConfig(chain.Config{TokenQuorum: 3}, 0, 0)
	if d := a.Diff(b); len(d) != 1 || !strings.Contains(d[0], "-require-tokens") {
		t.Fatalf("a differing -require-tokens must be named as a genesis disagreement, got %v", d)
	}
}
