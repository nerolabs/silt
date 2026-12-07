package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// lightFixture is a launch-mode v5 network of four genesis anchors whose genesis commits its
// ConsensusParams, as a daemon's does. Height 1 is plain, height 2 commits an issuer key, and
// heights 2 and 3 carry the precommits of the block before them. provs[h] serves leaves against
// height h's committed state, frozen when h was the head.
type lightFixture struct {
	c       *Chain
	id      ports.Hash
	params  ConsensusParams
	keys    []*hybridsig.PrivateKey
	genesis Block
	blocks  map[uint64]Block
	provs   map[uint64]*WitnessProvider
	issuer  ports.NodeID
	fp      ports.Hash
}

func buildLightFixture(t *testing.T) lightFixture {
	t.Helper()
	return buildLightFixtureWith(t, 1024, 3, true)
}

// buildLightFixtureWith builds the anchored launch-mode chain to height top with the given epoch
// length, registering the issuer's key at height 2 when withIssuerKey.
func buildLightFixtureWith(t *testing.T, epochBlocks, top uint64, withIssuerKey bool) lightFixture {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	anchors := map[ports.NodeID]bool{}
	for i := range keys {
		keys[i] = key(int64(91000 + i))
		anchors[idOf(keys[i])] = true
	}
	cfg := withMaintainers(Config{
		Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, StackedActivationHeight: 1, // a committed genesis is stacked from height 1
		Anchors: anchors, AnchorQuorum: 1, MatureValidators: 64, // stays in launch mode
		// An anchored objective network must run epochs (HandOffNeedsEpochs). With epochs on, keys
		// freeze at every boundary, genesis included, so every certificate names its signers by id.
		EpochBlocks: epochBlocks,
	})
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range keys {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	p := ParamsFromConfig(cfg, 0)
	g.Params = &p
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	f := lightFixture{c: c, keys: keys, genesis: *g, blocks: map[uint64]Block{}, provs: map[uint64]*WitnessProvider{}}
	f.fp = ports.Hash{0xfe, 0xed}
	f.issuer = idOf(keys[1])
	sf := structFixture{c: c, keys: keys}
	for h := uint64(1); h <= top; h++ {
		b := sf.mkBlock(t, func(b *Block) {
			b.Entries = []ports.Entry{entry(byte(h))}
			if h >= 2 {
				b.LastCommit = c.HeadCarrier()
			}
			if h == 2 && withIssuerKey {
				b.IssuerKeys = []IssuerKeyReg{SignIssuerKeyReg(keys[1], 0, f.fp)}
			}
		})
		if err := c.Append(b); err != nil {
			t.Fatalf("height %d must commit: %v", h, err)
		}
		prov, ok := NewWitnessProvider(c)
		if !ok {
			t.Fatalf("witness provider at height %d", h)
		}
		f.blocks[h], f.provs[h] = b, prov
	}
	params, err := LightGenesisParams(c.ChainID(), f.genesis)
	if err != nil {
		t.Fatalf("the network's own genesis must authenticate against its chain ID: %v", err)
	}
	f.id, f.params = c.ChainID(), params
	return f
}

// resolve puts a certificate's by-id signers back in inline form the way the node's light client
// does (core/node lightVerifyHead): each signer's key is read from state the peer serves, the frozen
// key first and then the live one, and taken only if it hashes to the signer's id. The served proof
// is not what makes a key trustworthy; its hash is.
func (f lightFixture) resolve(t *testing.T, x Block, cert []Attestation) []Attestation {
	t.Helper()
	prov := f.provs[x.Height]
	if prov == nil {
		return cert
	}
	keys := map[ports.NodeID][]byte{}
	for _, id := range LightBySignerIDs(cert) {
		for _, k := range [][]byte{LightFrozenKeyKey(id), LightLiveKeyKey(id)} {
			if v, _, ok := prov.Leaf(k); ok && LightKeyIs(v, id) {
				keys[id] = v
				break
			}
		}
	}
	return LightResolveCert(cert, keys)
}

// viaChild verifies x with the precommits its child republishes, resolved as a client resolves them.
func (f lightFixture) viaChild(t *testing.T, x, next Block) (ports.Hash, error) {
	t.Helper()
	cert, err := LightCarrierFor(x, next)
	if err != nil {
		return ports.Hash{}, err
	}
	return VerifyLaunchCommittedHead(f.id, f.params, x, f.resolve(t, x, cert))
}

// issuerKey reads the issuer's fingerprint at height h as a client would: verify the head, then
// the leaf served for it.
func (f lightFixture) issuerKey(t *testing.T, h uint64, prov *WitnessProvider) (ports.Hash, bool, error) {
	t.Helper()
	root, err := f.viaChild(t, f.blocks[h], f.blocks[h+1])
	if err != nil {
		return ports.Hash{}, false, err
	}
	v, w, ok := prov.Leaf(LightIssuerKeyKey(0))
	if !ok {
		t.Fatalf("provider has no witness for the issuer-key leaf at height %d", h)
	}
	return LightIssuerKeyFingerprint(root, f.issuer, 0, v, w)
}

// The binding the anchors committed is what the client reads, from genesis alone.
func TestLightClientReadsTheCommittedIssuerKey(t *testing.T) {
	f := buildLightFixture(t)
	fp, ok, err := f.issuerKey(t, 2, f.provs[2])
	if err != nil || !ok || fp != f.fp {
		t.Fatalf("committed binding: got (%x, %v, %v), want (%x, true, nil)", fp, ok, err, f.fp)
	}
	root, err := f.viaChild(t, f.blocks[2], f.blocks[3])
	if err != nil {
		t.Fatal(err)
	}
	v, w, _ := f.provs[2].Leaf(LightHandOffKey(f.params))
	handed, err := LightHandedOff(f.params, root, v, w)
	if err != nil || handed {
		t.Fatalf("a launch-mode head must prove it has not handed off: (%v, %v)", handed, err)
	}
}

// A stale head that predates the binding proves it absent: the client refuses (liveness), and
// never reads a different key (safety).
func TestLightClientStaleHeadLacksTheBinding(t *testing.T) {
	f := buildLightFixture(t)
	_, ok, err := f.issuerKey(t, 1, f.provs[1])
	if err != nil || ok {
		t.Fatalf("a head before the binding must prove it absent: ok=%v err=%v", ok, err)
	}
}

// Precommits from keys outside the genesis anchors count for nothing, however many there are.
func TestLightClientRefusesSignersOutsideTheAnchors(t *testing.T) {
	f := buildLightFixture(t)
	x := f.blocks[2]
	next := f.blocks[3]
	next.LastCommit = nil
	for i := 0; i < 8; i++ {
		next.LastCommit = append(next.LastCommit, AttestAt(&x, key(int64(92000+i)), 0, PhasePrecommit, f.c.ChainID()))
	}
	if _, err := f.viaChild(t, x, next); !errors.Is(err, ErrLightQuorum) {
		t.Fatalf("eight outsider precommits must not commit a head: %v", err)
	}
}

// A Sybil fork: a different block at height 2 binding a different key, signed by the proposer
// anchor, one more anchor and any number of outsiders. Two of four anchors is not a majority.
func TestLightClientRefusesAMinorityFork(t *testing.T) {
	f := buildLightFixture(t)
	fork := f.blocks[2]
	fork.hashMemoSet = false // a copy carries the original's memoised hash
	fork.IssuerKeys = []IssuerKeyReg{SignIssuerKeyReg(f.keys[1], 0, ports.Hash{0xba, 0xd})}
	Sign(&fork, f.keys[0])
	next := Block{Version: BlockVersionWitnessable, Height: 3, Prev: fork.Hash()}
	next.LastCommit = append(next.LastCommit, AttestAt(&fork, f.keys[1], 0, PhasePrecommit, f.c.ChainID()))
	for i := 0; i < 8; i++ {
		next.LastCommit = append(next.LastCommit, AttestAt(&fork, key(int64(93000+i)), 0, PhasePrecommit, f.c.ChainID()))
	}
	if _, err := f.viaChild(t, fork, next); !errors.Is(err, ErrLightQuorum) {
		t.Fatalf("a fork two anchors signed must be refused: %v", err)
	}
	// Ablation: a third anchor makes it a majority, and the check (rightly) accepts it. That is
	// the trust assumption: a majority of anchors double-signing.
	next.LastCommit = append(next.LastCommit, AttestAt(&fork, f.keys[2], 0, PhasePrecommit, f.c.ChainID()))
	if _, err := f.viaChild(t, fork, next); err != nil {
		t.Fatalf("three of four anchors is the launch threshold: %v", err)
	}
}

// Precommits split across rounds do not add up: one certificate is one round.
func TestLightClientCountsOneRound(t *testing.T) {
	f := buildLightFixture(t)
	x := f.blocks[2]
	next := f.blocks[3]
	next.LastCommit = []Attestation{
		AttestAt(&x, f.keys[1], 0, PhasePrecommit, f.c.ChainID()),
		AttestAt(&x, f.keys[2], 1, PhasePrecommit, f.c.ChainID()),
	}
	if _, err := f.viaChild(t, x, next); !errors.Is(err, ErrLightQuorum) {
		t.Fatalf("two anchors in two rounds plus the proposer must not reach three: %v", err)
	}
}

// Another network's commit does not verify: every precommit is bound to the chain ID. And the
// client's parameters come only from a genesis that hashes to the trusted chain ID.
func TestLightClientRefusesAnotherNetworksHead(t *testing.T) {
	f := buildLightFixture(t)
	if _, err := VerifyLaunchCommittedHead(ports.Hash{0x01}, f.params, f.blocks[2], f.resolve(t, f.blocks[2], f.blocks[3].LastCommit)); !errors.Is(err, ErrLightQuorum) {
		t.Fatalf("a head certified on another network must be refused: %v", err)
	}
	if _, err := LightGenesisParams(ports.Hash{0x01}, f.genesis); !errors.Is(err, ErrLightGenesis) {
		t.Fatalf("a genesis that is not the trusted network's must be refused: %v", err)
	}
	noParams := f.genesis
	noParams.Params = nil
	if _, err := LightGenesisParams(f.id, noParams); !errors.Is(err, ErrLightGenesis) {
		t.Fatalf("a genesis without params is no anchor: %v", err)
	}
}

// A served block marked pruned declares its own hash. A forged genesis (other anchors) that
// declares the real network's hash, and a forged head that declares a committed head's hash, are
// both refused: nothing the client trusts comes from a declared hash.
func TestLightClientRefusesDeclaredHashes(t *testing.T) {
	f := buildLightFixture(t)
	forged := f.genesis
	forged.hashMemoSet = false
	attacker := key(94000)
	p := f.params
	p.Anchors = []ports.NodeID{idOf(attacker)}
	forged.Params = &p
	forged.Pruned = f.id
	if forged.Hash() != f.id {
		t.Fatal("fixture: Hash must return the declared value, or this test exercises nothing")
	}
	if _, err := LightGenesisParams(f.id, forged); !errors.Is(err, ErrLightGenesis) {
		t.Fatalf("a pruned genesis declaring the network's hash must be refused: %v", err)
	}
	x := f.blocks[2]
	x.hashMemoSet = false
	real := x.Hash()
	root := ports.Hash{0xee}
	x.StateRoot = &root
	x.Pruned = real
	if _, err := f.viaChild(t, x, f.blocks[3]); !errors.Is(err, ErrLightHead) {
		t.Fatalf("a head declaring a committed hash over a forged state root must be refused: %v", err)
	}
}

// The head and its witness must come from the same height; and a certifying block that does not
// extend the head is refused.
func TestLightClientRefusesMismatchedHeightsAndLinks(t *testing.T) {
	f := buildLightFixture(t)
	if _, _, err := f.issuerKey(t, 2, f.provs[3]); !errors.Is(err, ErrLightProof) {
		t.Fatalf("a witness from height 3 against height 2's root must fail closed: %v", err)
	}
	if _, err := f.viaChild(t, f.blocks[1], f.blocks[3]); !errors.Is(err, ErrLightLink) {
		t.Fatalf("a certifying block two heights up must be refused: %v", err)
	}
}

// A tampered value is not a proven leaf.
func TestLightClientRefusesATamperedLeaf(t *testing.T) {
	f := buildLightFixture(t)
	root, err := f.viaChild(t, f.blocks[2], f.blocks[3])
	if err != nil {
		t.Fatal(err)
	}
	v, w, _ := f.provs[2].Leaf(LightIssuerKeyKey(0))
	bad := append([]byte(nil), v...)
	bad[len(bad)-1] ^= 1
	if _, _, err := LightIssuerKeyFingerprint(root, f.issuer, 0, bad, w); !errors.Is(err, ErrLightProof) {
		t.Fatalf("a tampered bucket must fail closed: %v", err)
	}
	if _, _, err := LightLeaf(root, LightIssuerKeyKey(0), v, statehash.Witness{}); !errors.Is(err, ErrLightProof) {
		t.Fatalf("an empty witness must fail closed: %v", err)
	}
}

// The head's own Atts are a certificate too: a client can verify the current head without
// waiting for its child. A signature that does not verify counts for nothing.
func TestLightClientVerifiesTheHeadFromItsOwnAtts(t *testing.T) {
	f := buildLightFixture(t)
	x := f.blocks[3]
	own := f.resolve(t, x, x.Atts)
	if _, err := VerifyLaunchCommittedHead(f.id, f.params, x, own); err != nil {
		t.Fatalf("the head's own precommits must certify it: %v", err)
	}
	forged := append([]Attestation(nil), own...)
	for i := range forged {
		sig := append([]byte(nil), forged[i].Sig...)
		sig[0] ^= 1
		forged[i].Sig = sig
	}
	if _, err := VerifyLaunchCommittedHead(f.id, f.params, x, forged); !errors.Is(err, ErrLightQuorum) {
		t.Fatalf("precommits whose signatures do not verify must not certify a head: %v", err)
	}
}

// TestLightHandOffKeyFollowsTheCommitRule: the light client reads the hand-off from the leaf the
// commit rule reads (v5HandedOff): matureEpoch on an objective network with epochs, everMature
// otherwise. The anchored fixture above runs epochs, so it covers the first; the second is held
// here directly. An anchored objective network with epochs off, the case that fixture used to
// build, is refused at genesis, so no light client ever meets it.
func TestLightHandOffKeyFollowsTheCommitRule(t *testing.T) {
	if got, want := LightHandOffKeyFor(1024, true), statehash.Key(tagMatureEpoch, nil); string(got) != string(want) {
		t.Fatal("objective with epochs: the hand-off leaf is matureEpoch")
	}
	for _, tc := range []struct {
		epochs    uint64
		objective bool
	}{{0, true}, {0, false}, {1024, false}} {
		if got, want := LightHandOffKeyFor(tc.epochs, tc.objective), statehash.Key(tagEverMature, nil); string(got) != string(want) {
			t.Fatalf("epochs %d objective %v: the hand-off leaf is everMature", tc.epochs, tc.objective)
		}
	}
	if f := buildLightFixture(t); string(LightHandOffKey(f.params)) != string(statehash.Key(tagMatureEpoch, nil)) {
		t.Fatal("the anchored fixture must read matureEpoch, as its commit rule does")
	}

	keys := []*hybridsig.PrivateKey{key(91100), key(91101)}
	anchors := map[ports.NodeID]bool{idOf(keys[0]): true, idOf(keys[1]): true}
	build := func(epochs uint64) error {
		// Stacked from height 1: the launch line refuses any other objective genesis first
		// (ErrSingleLayerBonds), so the epochs rule is what decides here.
		cfg := withMaintainers(Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, StackedActivationHeight: 1,
			Anchors: anchors, AnchorQuorum: 1, MatureValidators: 64, EpochBlocks: epochs})
		c := New(cfg, func(ports.NodeID) int64 { return 0 })
		c.SetBondVerifier(objectiveVerify)
		g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
		for _, k := range keys {
			g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
		}
		p := ParamsFromConfig(cfg, 0)
		g.Params = &p
		Sign(g, keys[0])
		return c.AppendGenesis(*g)
	}
	if err := build(0); !errors.Is(err, ErrHandOffWithoutEpochs) {
		t.Fatalf("an anchored objective genesis with epochs off must be refused, got %v", err)
	}
	if err := build(1024); err != nil {
		t.Fatalf("control: the same genesis with epochs must be accepted: %v", err)
	}
}

// TestLightClientCertifiesPreHandOffHeadsAcrossEpochBoundaries: on an anchored network with epochs
// (Aslan's shape), keys freeze at every boundary from genesis on, so every certificate names its
// signers by id. A light client still certifies every pre-hand-off head, several boundaries in,
// once it resolves those signers to keys that hash to their ids (as core/node does from served
// state). Unresolved, the same certificate counts only the proposer: the reason it must resolve.
// Control: resolved, a certificate with fewer than a majority of the anchors is refused.
func TestLightClientCertifiesPreHandOffHeadsAcrossEpochBoundaries(t *testing.T) {
	const eb, top = 2, 7
	f := buildLightFixtureWith(t, eb, top, false)
	for h := uint64(1); h < top; h++ {
		x, next := f.blocks[h], f.blocks[h+1]
		if f.c.handedOff() {
			t.Fatal("fixture: the network must still be in launch mode")
		}
		if len(LightBySignerIDs(next.LastCommit)) == 0 {
			t.Fatalf("height %d: with epochs on the carrier must name its signers by id, or this test exercises nothing", h)
		}
		if _, err := VerifyLaunchCommittedHead(f.id, f.params, x, next.LastCommit); !errors.Is(err, ErrLightQuorum) {
			t.Fatalf("height %d: unresolved by-id signers must count for nothing: %v", h, err)
		}
		if _, err := f.viaChild(t, x, next); err != nil {
			t.Fatalf("height %d (epoch %d): a resolved pre-hand-off head must be certified: %v", h, h/eb, err)
		}
		// The proposer (an anchor) counts with its block signature, so one more anchor makes two of
		// four: below the majority of three. On the launch line the height's beacon designee
		// proposes, so the proposer is whichever anchor that is, and the one more is any other.
		var kept []Attestation
		for _, a := range f.resolve(t, x, next.LastCommit) {
			if a.AttesterID() != x.ProposerID() && len(kept) == 0 {
				kept = append(kept, a)
			}
		}
		if !f.c.cfg.Anchors[x.ProposerID()] || len(kept) == 0 {
			t.Fatalf("height %d: fixture: the proposer is an anchor and another anchor precommitted", h)
		}
		if _, err := VerifyLaunchCommittedHead(f.id, f.params, x, kept); !errors.Is(err, ErrLightQuorum) {
			t.Fatalf("height %d: the proposer and one more anchor must not certify: %v", h, err)
		}
	}
}
