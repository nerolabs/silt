package chain

import (
	"crypto/ed25519"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// After the hand-off a token signature counts only from a member of the epoch set frozen at the
// last boundary (attesterQualified). The canonical issuer list is what publishers sign with, so it
// must name exactly those members. It used to rank the LIVE bonded set: a validator that bonded
// after the boundary, with the heaviest bond, came first, and a publisher's token carried its
// signature and was refused at commit ("0 of 2" on field sheet 6dcb9644-49902). On an idle chain no
// block commits, no boundary rotates the set, and the wedge holds for good.
func TestCanonicalIssuersAreTheGoverningEpochSet(t *testing.T) {
	prop := key(1)
	vals := []ed25519.PrivateKey{key(2), key(3), key(4)}
	late := key(5) // bonds after the boundary froze the set, with the heaviest bond
	c := New(Config{Quorum: 3, MinBond: 1 << 20, EpochBlocks: 4}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondReg(prop, 2<<20, ports.Hash{}),
		bondReg(vals[0], 2<<20, ports.Hash{}),
		bondReg(vals[1], 2<<20, ports.Hash{}),
		bondReg(vals[2], 2<<20, ports.Hash{}),
		bondReg(late, 9<<20, ports.Hash{}),
	}
	Sign(g, prop)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	// A mature epoch whose frozen set predates late's bond.
	c.matureEpoch = true
	c.epochSet = map[ports.NodeID]int64{}
	for _, k := range append([]ed25519.PrivateKey{prop}, vals...) {
		c.epochSet[idOf(k)] = 2 << 20
	}

	got := c.CanonicalIssuers(0)
	if len(got) != len(c.epochSet) {
		t.Fatalf("canonical issuers: %d, want the %d members of the governing set", len(got), len(c.epochSet))
	}
	for _, id := range got {
		if !c.attesterQualified(id) {
			t.Fatalf("canonical issuer %s is not qualified to sign a token this chain accepts", id)
		}
	}
	if c.attesterQualified(idOf(late)) {
		t.Fatal("test premise: the late bond must not be qualified until the next rotation")
	}

	// Before the hand-off the bonded set governs, and the ranking is unchanged.
	c.matureEpoch = false
	if got := c.CanonicalIssuers(0); len(got) != 5 || got[0] != idOf(late) {
		t.Fatalf("pre-hand-off canonical issuers: %v, want all 5 with the heaviest first", got)
	}
}
