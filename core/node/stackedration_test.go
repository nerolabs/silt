package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

type stubAddrKeys map[ports.NodeID]uint64

func (s stubAddrKeys) AddressKeyOf(id ports.NodeID) (uint64, bool) { k, ok := s[id]; return k, ok }

// One address holds at most one starting (layer-0) commit in the queue at a time; another address,
// the same identity, an unknown address and proof steps are not limited by it.
func TestOneStartingCommitPerAddress(t *testing.T) {
	a, b, c, d := identity.FromSeed(9601), identity.FromSeed(9602), identity.FromSeed(9603), identity.FromSeed(9604)
	n := &Node{}
	n.SetAddressKeyer(stubAddrKeys{a.NodeID(): 1, b.NodeID(): 1, c.NodeID(): 2})
	n.pendingBondInits = []chain.BondInit{chain.NewBondInitCommit(a.Signer(), ports.Hash{1}, 4<<20, 0, ports.Hash{2})}
	cases := []struct {
		name string
		from ports.NodeID
		want bool
	}{
		{"another identity on the same address", b.NodeID(), true},
		{"an identity on another address", c.NodeID(), false},
		{"the same identity replacing its own step", a.NodeID(), false},
		{"an identity whose address is unknown", d.NodeID(), false},
	}
	for _, tc := range cases {
		if got := n.startingCommitFromSameAddress(tc.from); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	n.pendingBondInits = []chain.BondInit{chain.NewBondInitProve(a.Signer(), ports.Hash{1}, 4<<20, 0, []byte("p"), nil, nil)}
	if n.startingCommitFromSameAddress(b.NodeID()) {
		t.Fatal("a queued proof step does not hold the address's starting slot")
	}
	if (&Node{}).startingCommitFromSameAddress(b.NodeID()) {
		t.Fatal("without an address keyer nothing is limited")
	}
}
