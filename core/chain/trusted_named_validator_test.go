package chain

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"strings"
	"testing"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// A trusted network (-min-rep 0, -quorum 0) as the daemon mints it: a strict era-4 network whose
// genesis is signed by a fixed public key and commits its params, here naming sole as its one
// validator. A zero sole names no one.
type trustedNet struct {
	cfg Config
	g   Block
}

func newTrustedNet(sole ports.NodeID) *trustedNet {
	cfg := Config{Quorum: 0, StrictPayloads: true, Era3ActivationHeight: 1, Era4ActivationHeight: 1, SoleProposer: sole}
	p := ParamsFromConfig(cfg, 0)
	g := Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}, Params: &p}
	Sign(&g, key(77000)) // the genesis signer is a fixed public key, not the validator
	return &trustedNet{cfg: cfg, g: g}
}

// replica is a node on the network with cfg (the network's own unless a test changes it).
func (n *trustedNet) replica(t *testing.T, cfg Config) *Chain {
	t.Helper()
	c := New(cfg, func(ports.NodeID) int64 { return 0 }) // -min-rep 0: every reputation clears it
	if err := c.AppendGenesis(n.g); err != nil {
		t.Fatal(err)
	}
	return c
}

// block is height h on prev, proposed and two-phase signed by key(seed) alone, carrying one
// publish-key registration by a fresh key: content any key can make.
func (n *trustedNet) block(t *testing.T, c *Chain, seed int64, prev ports.Hash, h uint64) Block {
	t.Helper()
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := SignPublishKeyReg(key(seed*100+int64(h)), rk, c.ChainID())
	if err != nil {
		t.Fatal(err)
	}
	b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, PublishKeys: []PublishKeyReg{reg}}
	if err := c.PopulateEra4Roots(&b); err != nil {
		t.Fatal(err)
	}
	twoPhaseSign(&b, []*hybridsig.PrivateKey{key(seed)}, c.ChainID())
	return b
}

const (
	trustedValidatorSeed = 77001
	trustedStrangerSeed  = 77002
)

func assertForeignProposer(t *testing.T, path string, err error, want ports.NodeID) {
	t.Helper()
	var fe *ForeignProposerError
	if !errors.Is(err, ErrForeignProposer) || !errors.As(err, &fe) {
		t.Fatalf("%s: got %v, want ErrForeignProposer", path, err)
	}
	if fe.Proposer != want {
		t.Fatalf("%s: names %s, want %s", path, fe.Proposer, want)
	}
}

// THE OUT-GROW REPRO. A stranger with a fresh key builds a taller fork on a trusted network's
// public genesis. Every replica of the network refuses it, because the genesis names the validator.
// Controls: the named validator's own taller fork is adopted by a follower that holds only the
// genesis, and on a genesis that names no one the stranger's fork is adopted (the attack the field
// closes).
func TestATrustedNetworkRefusesAStrangersTallerFork(t *testing.T) {
	validator, stranger := idOf(key(trustedValidatorSeed)), idOf(key(trustedStrangerSeed))
	n := newTrustedNet(validator)

	follower := n.replica(t, n.cfg)
	v1 := n.block(t, follower, trustedValidatorSeed, n.g.Hash(), 1)
	if err := follower.Append(v1); err != nil {
		t.Fatalf("CONTROL: a follower must accept the named validator's block: %v", err)
	}

	// The stranger builds [g, s1, s2] on a replica that names no one (its own choice).
	open := n.cfg
	open.SoleProposer = ports.NodeID{}
	scratch := n.replica(t, open)
	s1 := n.block(t, scratch, trustedStrangerSeed, n.g.Hash(), 1)
	if err := scratch.Append(s1); err != nil {
		t.Fatalf("setup: the stranger's block on its own replica: %v", err)
	}
	s2 := n.block(t, scratch, trustedStrangerSeed, s1.Hash(), 2)
	if err := scratch.Append(s2); err != nil {
		t.Fatalf("setup: the stranger's second block: %v", err)
	}

	head, _ := follower.Head()
	adopted, err := follower.Reconcile([]Block{n.g, s1, s2})
	if adopted {
		t.Fatal("the follower adopted a taller fork a stranger proposed")
	}
	assertForeignProposer(t, "Reconcile", err, stranger)
	if h, _ := follower.Head(); h != head {
		t.Fatal("the follower's head moved")
	}

	// CONTROL: the validator's own taller fork is adopted by a follower holding only the genesis.
	builder := n.replica(t, n.cfg)
	w1 := n.block(t, builder, trustedValidatorSeed, n.g.Hash(), 1)
	if err := builder.Append(w1); err != nil {
		t.Fatal(err)
	}
	w2 := n.block(t, builder, trustedValidatorSeed, w1.Hash(), 2)
	if err := builder.Append(w2); err != nil {
		t.Fatal(err)
	}
	fresh := n.replica(t, n.cfg)
	if adopted, err := fresh.Reconcile([]Block{n.g, w1, w2}); err != nil || !adopted {
		t.Fatalf("CONTROL: a follower must adopt the named validator's fork, got adopted=%v err=%v", adopted, err)
	}

	// ABLATION: on a genesis that names no one, the same stranger fork wins.
	u := newTrustedNet(ports.NodeID{})
	uf := u.replica(t, u.cfg)
	if err := uf.Append(u.block(t, uf, trustedValidatorSeed, u.g.Hash(), 1)); err != nil {
		t.Fatal(err)
	}
	us := u.replica(t, u.cfg)
	u1 := u.block(t, us, trustedStrangerSeed, u.g.Hash(), 1)
	if err := us.Append(u1); err != nil {
		t.Fatal(err)
	}
	u2 := u.block(t, us, trustedStrangerSeed, u1.Hash(), 2)
	if err := us.Append(u2); err != nil {
		t.Fatal(err)
	}
	if adopted, err := uf.Reconcile([]Block{u.g, u1, u2}); err != nil || !adopted {
		t.Fatalf("ABLATION: without a named validator the stranger's taller fork must be adopted, got adopted=%v err=%v", adopted, err)
	}
}

// Every validation path refuses a block by another proposer, and names it: ValidateProposal (what
// an attester signs), ValidateCommit and Append (a committed block), on the v5 path. CONTROL: the
// same height proposed by the named validator passes each.
func TestATrustedNetworkRefusesAnotherProposerOnEveryPath(t *testing.T) {
	validator, stranger := idOf(key(trustedValidatorSeed)), idOf(key(trustedStrangerSeed))
	n := newTrustedNet(validator)
	c := n.replica(t, n.cfg)
	s1 := n.block(t, c, trustedStrangerSeed, n.g.Hash(), 1)
	assertForeignProposer(t, "ValidateProposal", c.ValidateProposal(&s1), stranger)
	assertForeignProposer(t, "ValidateCommit", c.ValidateCommit(&s1), stranger)
	assertForeignProposer(t, "Append", c.Append(s1), stranger)
	if c.Len() != 1 {
		t.Fatalf("a refused block was applied: len %d", c.Len())
	}
	v1 := n.block(t, c, trustedValidatorSeed, n.g.Hash(), 1)
	if err := c.ValidateProposal(&v1); err != nil {
		t.Fatalf("CONTROL: ValidateProposal of the named validator's block: %v", err)
	}
	if err := c.Append(v1); err != nil {
		t.Fatalf("CONTROL: Append of the named validator's block: %v", err)
	}
}

// The field is committed and bound: ParamsFromConfig carries it, it survives the genesis encoding,
// and CheckConsensusParams refuses a node whose sole proposer differs from the genesis (or whose
// genesis names none), naming the flag. CONTROL: the same node with the committed value passes. A
// genesis that names no one omits the key entirely, so every genesis minted before it existed
// keeps its hash.
func TestTheSoleProposerIsCommittedAndBound(t *testing.T) {
	a, b := idOf(key(trustedValidatorSeed)), idOf(key(trustedStrangerSeed))
	p := ParamsFromConfig(Config{SoleProposer: a}, 0)
	if p.SoleProposer == nil || *p.SoleProposer != a {
		t.Fatalf("ParamsFromConfig must carry the sole proposer, got %v", p.SoleProposer)
	}
	var back ConsensusParams
	if err := cbor.Unmarshal(mustCBOR(t, p), &back); err != nil {
		t.Fatal(err)
	}
	if back.SoleProposer == nil || *back.SoleProposer != a {
		t.Fatalf("the sole proposer did not survive the encoding: %v", back.SoleProposer)
	}
	if q := ParamsFromConfig(Config{}, 0); q.SoleProposer != nil {
		t.Fatalf("a config naming no one must commit nothing, got %v", q.SoleProposer)
	}
	var keys map[int]any
	if err := cbor.Unmarshal(mustCBOR(t, ParamsFromConfig(Config{}, 0)), &keys); err != nil {
		t.Fatal(err)
	}
	if _, ok := keys[34]; ok {
		t.Fatal("a genesis naming no sole proposer must omit key 34, or every earlier genesis hash moves")
	}

	n := newTrustedNet(a)
	if err := n.replica(t, n.cfg).CheckConsensusParams(0); err != nil {
		t.Fatalf("CONTROL: the founder's own config must match its genesis: %v", err)
	}
	other := n.cfg
	other.SoleProposer = b
	err := n.replica(t, other).CheckConsensusParams(0)
	if !errors.Is(err, ErrParamsDiverge) || !strings.Contains(err.Error(), "-sole-proposer") {
		t.Fatalf("a node naming another validator must be refused, naming -sole-proposer: %v", err)
	}
	unnamed := newTrustedNet(ports.NodeID{})
	err = unnamed.replica(t, n.cfg).CheckConsensusParams(0)
	if !errors.Is(err, ErrParamsDiverge) || !strings.Contains(err.Error(), "-sole-proposer") {
		t.Fatalf("a node naming a validator on a genesis that names none must be refused: %v", err)
	}
}

// Two founders of a trusted network now mint different genesis hashes: the validator is part of
// the network's identity.
func TestTwoTrustedFoundersMintDifferentNetworks(t *testing.T) {
	a := newTrustedNet(idOf(key(trustedValidatorSeed)))
	b := newTrustedNet(idOf(key(trustedStrangerSeed)))
	if a.g.Hash() == b.g.Hash() {
		t.Fatal("two trusted founders minted the same genesis hash")
	}
	if c := newTrustedNet(idOf(key(trustedValidatorSeed))); c.g.Hash() != a.g.Hash() {
		t.Fatal("CONTROL: the same founder must mint the same genesis")
	}
}

// A trusted genesis must name its validator; an objective one must not name one. Old trusted
// genesis blocks (no params, or params without the field) are refused.
func TestATrustedGenesisMustNameItsValidator(t *testing.T) {
	id := idOf(key(trustedValidatorSeed))
	trusted := ParamsFromConfig(Config{Quorum: 0}, 0)
	if err := TrustedGenesisNamesValidator(&trusted); !errors.Is(err, ErrTrustedGenesisUnnamed) {
		t.Fatalf("a trusted genesis that names no validator must be refused, got %v", err)
	}
	if err := TrustedGenesisNamesValidator(nil); !errors.Is(err, ErrTrustedGenesisUnnamed) {
		t.Fatalf("a trusted genesis that commits no params must be refused, got %v", err)
	}
	trusted.SoleProposer = &id
	if err := TrustedGenesisNamesValidator(&trusted); err != nil {
		t.Fatalf("CONTROL: a trusted genesis naming its validator: %v", err)
	}
	objective := ParamsFromConfig(Config{MinBond: 1 << 20, StackedActivationHeight: 1}, 0)
	if err := TrustedGenesisNamesValidator(&objective); err != nil {
		t.Fatalf("CONTROL: an objective genesis names no validator and needs none: %v", err)
	}
	objective.SoleProposer = &id
	if err := TrustedGenesisNamesValidator(&objective); !errors.Is(err, ErrSoleProposerOnObjective) {
		t.Fatalf("an objective genesis naming a sole proposer must be refused, got %v", err)
	}
	if !strings.Contains(ErrTrustedGenesisUnnamed.Error(), "names") {
		t.Fatalf("the refusal must say the genesis names no validator: %s", ErrTrustedGenesisUnnamed)
	}
}

func mustCBOR(t *testing.T, v any) []byte {
	t.Helper()
	b, err := encMode.Marshal(v) // the chain's canonical encoder, as the genesis hash uses
	if err != nil {
		t.Fatal(err)
	}
	return b
}
