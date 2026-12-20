package node

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestIssuerListDisagreementFromALaggingValidatorIsAskedAgain: two honest validators a block
// apart serve different issuer lists until the slower one catches up. The publisher asks again
// instead of failing, and settles once they agree. A disagreement that never resolves is still
// refused, after the bounded retries.
func TestIssuerListDisagreementFromALaggingValidatorIsAskedAgain(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	pub := func(id *identity.Identity) []byte { return append([]byte(nil), id.Signer().Public()...) }
	ahead, behind := identity.FromSeed(901), identity.FromSeed(902)
	heavy, light, anchor := identity.FromSeed(903), identity.FromSeed(904), identity.FromSeed(905)
	reg := func(id *identity.Identity, size int64) chain.BondReg {
		return chain.BondReg{Validator: pub(id), Root: ports.HashBytes(pub(id)), Size: size}
	}
	chainWith := func(signer *identity.Identity, regs []chain.BondReg) *chain.Chain {
		g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("g")}, BondRegs: regs}
		chain.Sign(g, signer.Signer())
		ch := chain.New(chain.Config{Quorum: 1, MinBond: 1 << 20, Anchors: map[ports.NodeID]bool{anchor.NodeID(): true}, MatureValidators: 99},
			func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		return ch
	}
	newer := []chain.BondReg{reg(heavy, 9<<20), reg(light, 3<<20)}
	older := []chain.BondReg{reg(heavy, 9<<20)}
	start := func(id *identity.Identity, regs []chain.BondReg) *Node {
		v := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		v.EnableChain(chainWith(id, regs), id.Signer())
		v.EnableObjectiveChain()
		return v
	}
	start(ahead, newer)
	lagging := start(behind, older)

	cID := identity.FromSeed(906)
	client := New(cID.NodeID(), DefaultConfig(), sched, net.Endpoint(cID.NodeID()), memstore.New())
	client.Bootstrap([]ports.NodeID{ahead.NodeID(), behind.NodeID()}, func() {})
	sched.Run()

	ask := func() ([]ports.NodeID, error) {
		var got []ports.NodeID
		var ferr error
		done := false
		client.FetchPublishRequirementsFromAny([]ports.NodeID{ahead.NodeID(), behind.NodeID()},
			func(ids []ports.NodeID, _ int, e error) { got, ferr, done = ids, e, true })
		sched.Run()
		if !done {
			t.Fatal("the fetch never finished")
		}
		return got, ferr
	}

	// Never catches up: refused after the retries, as before.
	if _, err := ask(); !errors.Is(err, errIssuersDisagree) {
		t.Fatalf("a disagreement that never resolves must still be refused: %v", err)
	}

	// Catches up one second into the wait: the publisher settles on the agreed list.
	sched.AfterFunc(ports.Second, func() {
		lagging.EnableChain(chainWith(behind, newer), behind.Signer())
		lagging.EnableObjectiveChain()
	})
	got, err := ask()
	if err != nil || len(got) != 3 || got[0] != heavy.NodeID() || got[1] != light.NodeID() {
		t.Fatalf("after the lagging validator caught up the lists agree, so the publish must proceed: %v %v", got, err)
	}
}
