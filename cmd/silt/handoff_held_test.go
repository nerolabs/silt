package main

import (
	"strings"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestTheStatusSaysWhyTheHandOffIsHeld: while a network's anchors govern, the node's status prints
// how many of them have bonded and how many the hand-off needs. Control: a network with no anchors
// prints nothing.
func TestTheStatusSaysWhyTheHandOffIsHeld(t *testing.T) {
	a1, a2, a3 := identity.FromSeed(49501), identity.FromSeed(49502), identity.FromSeed(49503)
	anchors := map[ports.NodeID]bool{a1.NodeID(): true, a2.NodeID(): true, a3.NodeID(): true}
	ch := chain.New(chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors, AnchorQuorum: 2, MatureValidators: 3},
		func(ports.NodeID) int64 { return 0 })
	if line := handOffHeldLine(ch); !strings.Contains(line, "hand-off held: 0 of 3 anchors bonded (it needs 2") {
		t.Fatalf("an anchored network before its hand-off must say so, got %q", line)
	}
	if line := handOffHeldLine(chain.New(chain.Config{Quorum: 1}, func(ports.NodeID) int64 { return 0 })); line != "" {
		t.Fatalf("control: a network with no anchors prints nothing, got %q", line)
	}
}
