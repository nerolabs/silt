package tcpnet

import (
	"net"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/ports"
)

// TestAddressKeyOfKeysOneAddressAndOneV6Slash64: the per-address serve limit keys a direct peer on
// its IPv4 address or IPv6 /64, so identities on one machine share a key and different machines
// do not. A relayed peer (its socket is to the relay), a loopback peer and a peer with no live
// conversation have no key.
func TestAddressKeyOfKeysOneAddressAndOneV6Slash64(t *testing.T) {
	tr := &Transport{classes: map[ports.NodeID]peerClass{}, v4Width: defaultV4Width, v6Width: defaultV6Width}
	tr.salt[0] = 9
	id := func(seed int64) ports.NodeID { return identity.FromSeed(seed).NodeID() }
	tcp := func(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 4001} }

	tr.observeConn(id(1), tcp("203.0.113.7"), false)
	tr.observeConn(id(2), tcp("203.0.113.7"), false)
	tr.observeConn(id(3), tcp("203.0.113.8"), false)
	tr.observeConn(id(4), tcp("2001:db8:1:2::a"), false)
	tr.observeConn(id(5), tcp("2001:db8:1:2::b"), false)
	tr.observeConn(id(6), tcp("2001:db8:1:3::a"), false)
	tr.observeConn(id(7), tcp("198.51.100.1"), true) // through a relay at that address
	tr.observeConn(id(8), tcp("127.0.0.1"), false)

	key := func(i int64) uint64 {
		k, ok := tr.AddressKeyOf(id(i))
		if !ok {
			t.Fatalf("peer %d has no address key", i)
		}
		return k
	}
	if key(1) != key(2) {
		t.Fatal("two identities on one IPv4 address must share a key")
	}
	if key(1) == key(3) {
		t.Fatal("two IPv4 addresses in one /24 must not share a key")
	}
	if key(4) != key(5) {
		t.Fatal("two addresses in one IPv6 /64 must share a key")
	}
	if key(4) == key(6) {
		t.Fatal("two IPv6 /64s must not share a key")
	}
	for _, i := range []int64{7, 8, 99} {
		if _, ok := tr.AddressKeyOf(id(i)); ok {
			t.Fatalf("peer %d (relayed, loopback or unseen) must have no address key", i)
		}
	}
	delete(tr.classes, id(1)) // the conversation ended
	if _, ok := tr.AddressKeyOf(id(1)); ok {
		t.Fatal("a peer with no live conversation must have no address key")
	}
}
