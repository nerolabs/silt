package main

import (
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
