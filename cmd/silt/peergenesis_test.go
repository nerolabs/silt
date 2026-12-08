package main

import (
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// TestANodeOnAnotherGenesisThanItsPeersRefusesToStart: a chain-holder whose genesis differs from the
// one its -bootstrap peers serve refuses, naming both networks. Its own genesis served back, or no
// genesis served at all (storage nodes), starts (controls).
func TestANodeOnAnotherGenesisThanItsPeersRefusesToStart(t *testing.T) {
	own, theirs := ports.HashBytes([]byte("own genesis")), ports.HashBytes([]byte("peers' genesis"))
	peers := node.PeerNetwork{ID: theirs, Display: chain.NetworkIdentityOf("", theirs)}
	err := peerGenesisCheck(own, "", peers, true)
	if err == nil || !strings.Contains(err.Error(), own.String()) || !strings.Contains(err.Error(), theirs.String()) || !strings.Contains(err.Error(), "-join") {
		t.Fatalf("a mismatched genesis must refuse, naming both networks and -join: %v", err)
	}
	if err := peerGenesisCheck(own, "", node.PeerNetwork{ID: own}, true); err != nil {
		t.Fatalf("CONTROL: peers serving this node's own genesis: %v", err)
	}
	if err := peerGenesisCheck(own, "", node.PeerNetwork{}, false); err != nil {
		t.Fatalf("CONTROL: peers that serve no genesis are no mismatch: %v", err)
	}
}
