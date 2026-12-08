package publishtoken

import "github.com/nerolabs/silt/ports"

// testChainID is the network these tests mint and verify on: every token kind is bound to one.
var testChainID = ports.HashBytes([]byte("silt test network"))
