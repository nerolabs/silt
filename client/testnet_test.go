package client

import "github.com/nerolabs/silt/ports"

// testNet is the network the mock issuer and the private withdrawal bind tokens to.
var testNet = ports.HashBytes([]byte("client test network"))
