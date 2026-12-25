package chain

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/core/advisory"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// doubleVote builds block-pair evidence: culprit precommits two different blocks at one height.
func doubleVote(t *testing.T, f structFixture, culprit *hybridsig.PrivateKey) Equivocation {
	t.Helper()
	prev, h := f.c.Head()
	x := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(201)}}
	y := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(202)}}
	x.Atts = []Attestation{AttestAt(&x, culprit, 0, PhasePrecommit, f.c.ChainID())}
	y.Atts = []Attestation{AttestAt(&y, culprit, 0, PhasePrecommit, f.c.ChainID())}
	return Equivocation{Culprit: append([]byte(nil), culprit.Public()...), A: x, B: y}
}

// slashVerdicts runs a block carrying e through both node doors and the v5 composition.
func slashVerdicts(t *testing.T, f structFixture, e Equivocation) (legacy error, v5 error) {
	t.Helper()
	b := f.mkBlock(t, func(b *Block) { b.Slashes = []Equivocation{e} })
	legacy = f.c.ValidateProposal(&b)
	out, err := ValidateProposalV5(liveView{f.c}, &b)
	if out == Accept {
		err = nil
	} else if err == nil {
		err = errors.New(out.String())
	}
	return legacy, err
}

func TestStrictSlashEvidenceIsCompactAndAgainstAQualifiedCulprit(t *testing.T) {
	f := buildStructFixture(t)
	f.c.cfg.StrictPayloads = true
	full := doubleVote(t, f, f.keys[1]) // keys[1] is a bonded anchor: qualified
	compact, ok := CompactEquivocation(full, f.c.ChainID())
	if !ok || compact.Votes == nil {
		t.Fatal("a real double vote must have a compact form")
	}
	if err := CheckEquivocation(&compact, f.c.ChainID(), f.c.EraFloor()); err != nil {
		t.Fatalf("the compact form must verify: %v", err)
	}
	if l, v := slashVerdicts(t, f, compact); l != nil || v != nil {
		t.Fatalf("compact evidence against a qualified culprit must pass both paths: legacy %v, v5 %v", l, v)
	}
	if l, v := slashVerdicts(t, f, full); !errors.Is(l, ErrStrictSlashForm) || !errors.Is(v, ErrStrictSlashForm) {
		t.Fatalf("whole-block evidence must be refused on a strict network: legacy %v, v5 %v", l, v)
	}
	stranger, _ := CompactEquivocation(doubleVote(t, f, key(91001)), f.c.ChainID())
	if stranger.Votes == nil {
		t.Fatal("setup: the stranger's double vote must compact")
	}
	if l, v := slashVerdicts(t, f, stranger); !errors.Is(l, ErrStrictSlashCulprit) || !errors.Is(v, ErrStrictSlashCulprit) {
		t.Fatalf("evidence against an unqualified key must be refused: legacy %v, v5 %v", l, v)
	}
	// A forged second vote, a reused hash and a wrong-network vote never verify.
	forged := compact
	vf := *compact.Votes
	vf.HashB = vf.HashA
	forged.Votes = &vf
	if err := CheckEquivocation(&forged, f.c.ChainID(), f.c.EraFloor()); err == nil {
		t.Fatal("the same hash twice is not a double vote")
	}
	if err := CheckEquivocation(&compact, ports.Hash{0x99}, f.c.EraFloor()); err == nil {
		t.Fatal("votes signed for another network must not verify here")
	}
}

func TestCompactVoteEvidenceIsRefusedOnAnOlderNetwork(t *testing.T) {
	f := buildStructFixture(t)
	compact, ok := CompactEquivocation(doubleVote(t, f, f.keys[1]), f.c.ChainID())
	if !ok {
		t.Fatal("setup")
	}
	if l, v := slashVerdicts(t, f, compact); l == nil || v == nil {
		t.Fatalf("a network whose genesis predates strict payloads must refuse the compact form: legacy %v, v5 %v", l, v)
	}
}

// The honest block passes the strict rules on both paths (non-vacuity), and every kind of padding a
// stranger could add to a block is refused on both.
func TestStrictPayloadsRefusePaddingOnBothPaths(t *testing.T) {
	f := buildStructFixture(t)
	f.c.cfg.StrictPayloads = true
	honest := f.mkBlock(t, nil)
	assertHonestTwinAccepts(t, f.c, honest)

	both := func(name string, b Block) {
		t.Helper()
		if err := f.c.ValidateCommit(&b); !errors.Is(err, ErrStrictPayload) {
			t.Fatalf("%s: the node must refuse it as strict payload; got %v", name, err)
		}
		if out, err := ValidateCommitV5(liveView{f.c}, &b); out == Accept || !errors.Is(err, ErrStrictPayload) {
			t.Fatalf("%s: the v5 composition must refuse it as strict payload; got %s / %v", name, out, err)
		}
	}
	dup := honest
	dup.Atts = append(append([]Attestation(nil), honest.Atts...), honest.Atts[0])
	both("a repeated attestation", dup)

	junk := honest
	junk.Atts = append(append([]Attestation(nil), honest.Atts...), Attestation{PubKey: []byte("free bytes ride here"), Sig: []byte("and here")})
	both("a malformed attestation", junk)

	stray := honest
	other := f.mkBlock(t, func(b *Block) { b.Entries = []ports.Entry{entry(77)} })
	stray.PrepareQC = append(append([]Attestation(nil), honest.PrepareQC[:len(honest.PrepareQC)-1]...), AttestAt(&other, key(91002), 0, PhasePrepare, f.c.ChainID()))
	both("a prepare signature over another block", stray)

	highRound := honest
	highRound.Atts = append([]Attestation(nil), honest.Atts...)
	highRound.Atts[0].Round = strictRoundMax
	both("a vote at an absurd round", highRound)
}

func TestStrictPayloadFieldRules(t *testing.T) {
	cfg := withMaintainers(Config{StrictPayloads: true})
	chainID := ports.Hash{0x51}
	k := key(91003)
	pub := k.Public()

	honestAnswer := []byte{0xa0} // the canonical empty answer map
	reg := BondReg{Validator: append([]byte(nil), pub...), Answer: append(honestAnswer, 0xff, 0xfe)}
	if err := strictPayload(cfg, chainID, &Block{BondRegs: []BondReg{reg}}); !errors.Is(err, ErrStrictPayload) {
		t.Fatalf("an answer with trailing bytes must be refused; got %v", err)
	}
	extraKey := []byte{0xa2, 0x01, 0x41, 0x00, 0x18, 0x63, 0x43, 'b', 'a', 'd'} // {1: h'00', 99: h'626164'}
	reg.Answer = extraKey
	if err := strictPayload(cfg, chainID, &Block{BondRegs: []BondReg{reg}}); !errors.Is(err, ErrStrictPayload) {
		t.Fatalf("an answer with an unknown key must be refused; got %v", err)
	}

	ik := SignIssuerKeyReg(k, 3, ports.Hash{9})
	if err := strictPayload(cfg, chainID, &Block{IssuerKeys: []IssuerKeyReg{ik, ik}}); !errors.Is(err, ErrStrictPayload) {
		t.Fatalf("a repeated issuer-key registration must be refused; got %v", err)
	}

	adv := signedAdvisory(t, chainID, advisory.Advisory{Seq: 1, Floor: 5}, 0, 1)
	if err := strictPayload(cfg, chainID, &Block{Advisory: adv}); err != nil {
		t.Fatalf("an advisory signed only by distinct maintainers must pass: %v", err)
	}
	padded := *adv
	padded.Signatures = append(append([]advisory.Signature(nil), adv.Signatures...), advisory.Signature{Pub: append([]byte(nil), pub...), Sig: make([]byte, 64)})
	if err := strictPayload(cfg, chainID, &Block{Advisory: &padded}); !errors.Is(err, ErrStrictPayload) {
		t.Fatalf("an advisory padded with a stranger's signature must be refused; got %v", err)
	}

	carrier := make([]Attestation, cfg.strictSignerCap()+1)
	if err := strictPayload(Config{StrictPayloads: true, MaxBonded: 2}, chainID, &Block{LastCommit: carrier[:cfg.strictSignerCap()+1]}); !errors.Is(err, ErrStrictPayload) {
		t.Fatalf("a carrier over the signer cap must be refused; got %v", err)
	}

	plain := BondInit{Validator: append([]byte(nil), pub...), Size: (256 << 20) + 1, Root: ports.Hash{1}}
	if err := strictPayload(Config{}, chainID, &Block{BondInits: []BondInit{plain}}); err != nil {
		t.Fatalf("a network whose genesis predates strict payloads keeps its old rules: %v", err)
	}
}

// On a strict network a Commit holds only a commitment to its root: a Prove must reveal the root
// it committed to, and the size is a whole number of MiB. Elsewhere a Prove reveals nothing.
func TestStrictStackedCommitHoldsOnlyACommitment(t *testing.T) {
	k := key(91004)
	pub := k.Public()
	root := ports.Hash{0x42}
	env := bondInitEnv{chainID: ports.Hash{0x61}, minBond: 1, minBondBytes: 1, shed: true, strict: true,
		draw: func(uint64) (BeaconDraw, bool) { return BeaconDraw{}, true }}

	odd := NewBondInitCommit(k, env.chainID, (1<<20)+1, 0, StackRootCommitment(root, pub))
	if _, err := bondInitNext(env, BondInitRec{}, false, odd, 5, ports.Hash{}); err == nil {
		t.Fatal("a size that is not a whole number of MiB must be refused")
	}
	huge := NewBondInitCommit(k, env.chainID, (1<<40)+(1<<20), 0, StackRootCommitment(root, pub))
	if _, err := bondInitNext(env, BondInitRec{}, false, huge, 5, ports.Hash{}); err == nil {
		t.Fatal("a size above 1 TiB must be refused")
	}
	commit := NewBondInitCommit(k, env.chainID, 1<<20, 0, StackRootCommitment(root, pub))
	rec, err := bondInitNext(env, BondInitRec{}, false, commit, 5, ports.Hash{})
	if err != nil {
		t.Fatalf("a commitment commit must apply: %v", err)
	}
	wrong := NewBondInitProveRevealing(k, env.chainID, 1<<20, 0, ports.Hash{0x43}, []byte("p"))
	if _, err := bondInitNext(env, rec, true, wrong, 6, ports.Hash{}); err == nil {
		t.Fatal("a Prove revealing a root other than the committed one must be refused")
	}
	none := NewBondInitProve(k, env.chainID, 1<<20, 0, []byte("p"))
	if _, err := bondInitNext(env, rec, true, none, 6, ports.Hash{}); err == nil {
		t.Fatal("a Prove revealing nothing must be refused on a strict network")
	}
	good := NewBondInitProveRevealing(k, env.chainID, 1<<20, 0, root, []byte("p"))
	next, err := bondInitNext(env, rec, true, good, 6, ports.Hash{})
	if err != nil || next.Root != root {
		t.Fatalf("the revealing Prove must apply and record the true root: %+v %v", next, err)
	}
	env.strict = false
	if _, err := bondInitNext(env, BondInitRec{Size: 1 << 20, Root: root, CommitHeight: 5}, true, good, 6, ports.Hash{}); err == nil {
		t.Fatal("a network that commits roots in the clear must refuse a revealing Prove")
	}
}

// A strict network removes an abandoned initialization once its cooldown ends, so a key that
// commits and never proves leaves no state behind; the floor box reproduces the index move and
// the reap. Windows shortened for the test.
func TestStrictReapRemovesAnAbandonedInit(t *testing.T) {
	w, g, c := stackProveWindow, stackSealGrace, stackCooldown
	stackProveWindow, stackSealGrace, stackCooldown = 2, 1, 2
	defer func() { stackProveWindow, stackSealGrace, stackCooldown = w, g, c }()

	keys := []*hybridsig.PrivateKey{key(92000), key(92001)}
	anchors := map[ports.NodeID]bool{idOf(keys[0]): true, idOf(keys[1]): true}
	ch := New(withMaintainers(Config{
		Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors, AnchorQuorum: 1,
		StackedActivationHeight: 1, StrictPayloads: true,
	}), func(ports.NodeID) int64 { return 0 })
	ch.SetBondVerifier(objectiveVerify)
	ch.SetStackedVerifiers(
		func([]byte, int64, int, uint64, int, ports.Hash, ports.Hash, ports.Hash, int, []byte) bool {
			return true
		},
		func(ports.Hash, int64, uint64, []byte) bool { return true },
	)
	gen := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range keys {
		gen.BondRegs = append(gen.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(gen, keys[0])
	if err := ch.AppendGenesis(*gen); err != nil {
		t.Fatal(err)
	}
	f := structFixture{c: ch, keys: keys}
	if err := ch.Append(f.mkBlock(t, func(b *Block) { b.Entries = []ports.Entry{entry(1)} })); err != nil {
		t.Fatalf("h1: %v", err)
	}

	x := key(92002)
	pub := x.Public()
	xid := idOf(x)
	commit := f.mkBlock(t, func(b *Block) {
		b.BondInits = []BondInit{NewBondInitCommit(x, ch.ChainID(), 4<<20, 0, StackRootCommitment(ports.Hash{0x55}, pub))}
	})
	commitAndBox(t, f, commit)
	rec, ok := ch.bondInit[xid]
	if !ok {
		t.Fatal("the commit must create a record")
	}
	reap, _ := rec.reapHeight()
	if _, in := ch.initDue[reap][xid]; !in {
		t.Fatalf("the record must be indexed at its reap height %d", reap)
	}
	for {
		_, next := ch.Head()
		if next > reap {
			break
		}
		commitAndBox(t, f, f.mkBlock(t, func(b *Block) { b.Entries = []ports.Entry{entry(byte(100 + next))} }))
	}
	if _, ok := ch.bondInit[xid]; ok {
		t.Fatal("the abandoned record must be gone once its cooldown ended")
	}
	if len(ch.initDue) != 0 {
		t.Fatalf("the reap index must be empty, got %v", ch.initDue)
	}
}

// A reaped re-initialization keeps the identity's earlier finished bond.
func TestStrictReapKeepsAnEarlierFinishedBond(t *testing.T) {
	c := New(Config{StrictPayloads: true}, func(ports.NodeID) int64 { return 0 })
	id := ports.NodeID{0x31}
	final := ports.Hash{0x32}
	c.bondInit[id] = BondInitRec{Size: 8 << 20, Layer: 0, Root: ports.Hash{0x33}, CommitHeight: 5, Final: final, FinalSize: 4 << 20}
	c.initDue[40] = map[ports.NodeID]struct{}{id: {}}
	c.sweepInits(Block{Height: 40})
	rec := c.bondInit[id]
	if !rec.Done() || rec.Final != final || rec.Root != final || rec.Size != 4<<20 {
		t.Fatalf("the reaped record must shrink to its finished bond, got %+v", rec)
	}
	if len(c.initDue) != 0 {
		t.Fatal("the swept bucket must be gone")
	}
}

// On a closed-publishing network a token signature from outside the genesis issuer list is refused
// on every node alike; elsewhere a signer this node cannot place is skipped, as before.
func TestStrictTokenSignersAreTheGenesisIssuers(t *testing.T) {
	issuer, stranger := ports.NodeID{0x71}, ports.NodeID{0x72}
	cfg := Config{StrictPayloads: true, TokenIssuers: []ports.NodeID{issuer}}
	tok := ports.PublishToken{Serial: make([]byte, 32), Sigs: []ports.TokenSig{{Validator: stranger, Sig: []byte("x")}}}
	none := func(ports.NodeID) *rsa.PublicKey { return nil }
	yes := func(ports.NodeID) bool { return true }
	if err := cfg.verifyToken(testNet, tok, 1, none, yes, 0, nil); err == nil {
		t.Fatal("a signer outside the genesis issuer list must be refused")
	}
	// No pinned keys: every token is refused, never checked against a fetched key.
	held := func(ports.NodeID) *rsa.PublicKey { k, _ := rsa.GenerateKey(rand.Reader, 1024); return &k.PublicKey }
	issued := ports.PublishToken{Serial: make([]byte, 32), Sigs: []ports.TokenSig{{Validator: issuer, Sig: []byte("x")}}}
	if err := cfg.verifyToken(testNet, issued, 1, held, yes, 0, nil); err == nil {
		t.Fatal("a closed-publishing network with no pinned keys must accept no token")
	}
}

// With pinned keys, a token's verdict depends only on the genesis: a valid token passes and a bad
// signature fails whether or not the node has fetched the issuer's key, so no two nodes can disagree.
func TestPinnedIssuerKeysDecideEveryTokenAlike(t *testing.T) {
	keyA, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	a := ports.NodeID{0x81}
	cfg := Config{StrictPayloads: true, TokenIssuers: []ports.NodeID{a},
		TokenIssuerKeys: map[ports.NodeID][]byte{a: blindtoken.MarshalPub(&keyA.PublicKey)}}
	rng := mrand.New(mrand.NewSource(9))
	serial, _ := blindtoken.NewSerial(rng)
	iss := blindtoken.NewIssuer(rand.Reader, keyA)
	blinded, secret, err := blindtoken.Blind(rng, iss.Public(), testNet, serial)
	if err != nil {
		t.Fatal(err)
	}
	bs, _ := iss.Issue(testNet, func() error { return nil }, blinded)
	sig, err := blindtoken.Unblind(iss.Public(), testNet, serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	good := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: a, Sig: sig}}}
	// Flip a bit rather than set a byte: setting sig[0] to 0x01 left the signature unchanged
	// whenever it already began with 0x01 (about 1 run in 256), and the "forged" token passed.
	forged := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: a, Sig: append([]byte{sig[0] ^ 0x01}, sig[1:]...)}}}
	yes := func(ports.NodeID) bool { return true }
	for name, cache := range map[string]func(ports.NodeID) *rsa.PublicKey{
		"a node holding the key": func(ports.NodeID) *rsa.PublicKey { return &keyA.PublicKey },
		"a node without it":      func(ports.NodeID) *rsa.PublicKey { return nil },
	} {
		if err := cfg.verifyToken(testNet, good, 1, cache, yes, 0, nil); err != nil {
			t.Fatalf("%s: a valid token must pass: %v", name, err)
		}
		if err := cfg.verifyToken(testNet, forged, 1, cache, yes, 0, nil); err == nil {
			t.Fatalf("%s: a bad signature must fail", name)
		}
	}
	dup := ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{good.Sigs[0], good.Sigs[0]}}
	if err := cfg.verifyToken(testNet, dup, 1, nil, yes, 0, nil); err == nil {
		t.Fatal("a repeated signer must fail")
	}
	if err := cfg.verifyToken(testNet, good, 2, nil, yes, 0, nil); err == nil {
		t.Fatal("fewer signatures than the quorum must fail")
	}
}

// A SUBMITTED REGISTRATION IS CHECKED AS ITS BLOCK WILL BE. Without this a queue holds a
// registration that every block carrying it is refused for.
func TestAStrictNetworkRefusesASubmittedAnswerItsBlocksRefuse(t *testing.T) {
	c := New(Config{Quorum: 1, MinBond: 1 << 20, MatureValidators: 99, StrictPayloads: true}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(func([]byte, ports.Hash, int64, uint64, []byte) bool { return true })
	k := key(91004)
	head, _ := c.Head()
	reg := func(answer []byte) BondReg {
		return NewBondReg(k, ports.Hash{0x61}, 2<<20, answer, head, 0)
	}
	if err := c.ValidateBondRegErr(reg([]byte{0xa0})); errors.Is(err, ErrStrictPayload) {
		t.Fatalf("a canonical answer was refused as a payload: %v", err)
	}
	for name, answer := range map[string][]byte{
		"trailing bytes": {0xa0, 0xff},
		"another key":    {0xa1, 0x01, 0x41, 0x07},
	} {
		if err := c.ValidateBondRegErr(reg(answer)); !errors.Is(err, ErrStrictPayload) {
			t.Fatalf("%s: got %v, want a strict payload refusal", name, err)
		}
	}
}
