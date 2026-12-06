package node

import (
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// A chainless publisher picks its token signers from the canonical issuer list a validator
// serves. Taking the first answer let one lying validator choose a publisher's signers. The
// publisher now takes a list two validators agree on, and refuses conflicting answers.
func TestIssuerListNeedsTwoValidatorsToAgree(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	pub := func(id *identity.Identity) []byte {
		return append([]byte(nil), id.Signer().Public().(ed25519.PublicKey)...)
	}
	honestA, honestB, liar := identity.FromSeed(881), identity.FromSeed(882), identity.FromSeed(883)
	heavy, light := identity.FromSeed(884), identity.FromSeed(885)
	accomplice := identity.FromSeed(886)

	// serve starts a validator whose chain ranks bonds by sizes; the liar's chain ranks its
	// accomplice first. Every replica shares one launch anchor, as a network's replicas do: before
	// the hand-off the canonical list names it after the bonded validators.
	anchor := identity.FromSeed(887)
	serve := func(id *identity.Identity, regs []chain.BondReg) {
		g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("g")}, BondRegs: regs}
		chain.Sign(g, id.Signer())
		cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, Anchors: map[ports.NodeID]bool{anchor.NodeID(): true}, MatureValidators: 99}
		v := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		v.EnableChain(ch, id.Signer())
		v.EnableObjectiveChain()
	}
	reg := func(id *identity.Identity, size int64) chain.BondReg {
		return chain.BondReg{Validator: pub(id), Root: ports.HashBytes(pub(id)), Size: size}
	}
	honest := []chain.BondReg{reg(heavy, 9<<20), reg(light, 3<<20)}
	serve(honestA, honest)
	serve(honestB, honest)
	serve(liar, []chain.BondReg{reg(accomplice, 50<<20), reg(heavy, 9<<20)})

	cID := identity.FromSeed(890)
	client := New(cID.NodeID(), DefaultConfig(), sched, net.Endpoint(cID.NodeID()), memstore.New())
	client.Bootstrap([]ports.NodeID{honestA.NodeID(), honestB.NodeID(), liar.NodeID()}, func() {})
	sched.Run()

	ask := func(vs ...ports.NodeID) ([]ports.NodeID, error) {
		var got []ports.NodeID
		var ferr error
		done := false
		client.FetchPublishRequirementsFromAny(vs, func(ids []ports.NodeID, _ int, e error) { got, ferr, done = ids, e, true })
		sched.Run()
		if !done {
			t.Fatal("the fetch never finished")
		}
		return got, ferr
	}

	// The liar is asked first, and the two honest validators outvote it.
	got, err := ask(liar.NodeID(), honestA.NodeID(), honestB.NodeID())
	if err != nil || len(got) != 3 || got[0] != heavy.NodeID() || got[2] != anchor.NodeID() {
		t.Fatalf("two agreeing validators must settle the list against a liar: %v %v", got, err)
	}

	// One honest validator against the liar: neither list is taken.
	if got, err := ask(liar.NodeID(), honestA.NodeID()); !errors.Is(err, errIssuersDisagree) || IsNoChainAnswer(err) {
		t.Fatalf("conflicting lists must be refused, and not read as a no-chain answer: %v %v", got, err)
	}

	// One honest validator alone (the other asked holds no chain) still answers: an un-synced
	// validator must not push a publisher into the -peers fallback.
	if got, err := ask(cID.NodeID(), honestA.NodeID()); err != nil || len(got) != 3 {
		t.Fatalf("a lone chain-holder's answer must be taken: %v %v", got, err)
	}
}
