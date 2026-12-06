package chain

import "github.com/nerolabs/silt/ports"

// testNet is the network the Config-level token tests mint and verify on (they hold no chain).
var testNet = ports.HashBytes([]byte("chain package test network"))
