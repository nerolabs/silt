package node

import "github.com/nerolabs/silt/ports"

// testNet is the network a test mints for when the verifier is a keyset, not a node. A node verifies
// under its own chain's ID (chainID), so a token presented to a node is minted for that.
var testNet = ports.HashBytes([]byte("node package test network"))
