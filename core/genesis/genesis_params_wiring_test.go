package genesis_test

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/genesis"
	"github.com/nerolabs/silt/ports"
)

// THE WIRING PIN. core/genesis had NO pin at all, and that is exactly how the defect this
// closes shipped: chain.ConsensusParams declared 17 fields at cbor key 20, five gates went
// green over it, and NOTHING populated it on any production path. Every one of those five
// gates hand-constructed `chain.Block{… Params: &p}` in its own fixture.
//
// A GATE THAT CONSTRUCTS THE EXACT STATE WHOSE PRODUCTION ABSENCE IS THE DEFECT CANNOT DETECT
// THAT DEFECT. So these gates never build a Block literal. They call genesis.Build — the function
// the daemon calls — and read what comes back.
//
// The instructive contrast is inside the SAME commit that shipped the inert half: was wired end
// to end (setBlockDigests -> PopulateEra4Roots -> the two chainrole call sites) while the
// genesis-config bind was not, and no gate distinguished the live half from the dead one.
//
// This gate is the runtime half (below). The wiring on the DAEMON path — that Build is called
// with real params rather than nil, and that CheckConsensusParams has its production caller — is
// a source claim and lives with the source it reads: in cmd/silt.

// genesis.Build CARRIES the params it is given, and the genesis HASH COVERS them.
//
// The three assertions are deliberately separate claims:
//
//	(a) Build carries params through to Block.Params at all;
//	(b) the block hash MOVES with the params, so a divergently-configured node computes a
//	 different height-0 identity and Reconcile refuses it — the whole mechanism;
//	(c) the params round-trip by VALUE, so the committed content is the config, not a stub.
//
// (a) alone is what a reader-only pin would check, and it would stay green if Params were carried
// into a field the hash preimage does not fold in. (b) is the one that would go red on that.
func TestGenesisBuildCarriesAndHashCoversTheParams(t *testing.T) {
	p := representativeParams()

	withParams, _, _, err := genesis.Build(memstore.New(), &p)
	if err != nil {
		t.Fatal(err)
	}
	paramless, _, _, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// (a) carried at all.
	if withParams.Params == nil {
		t.Fatal("WIRING BROKEN: genesis.Build was given consensus params and returned a block with Params == nil. " +
			"A network minted by this binary commits NO configuration at height 0, so every consensus-critical flag " +
			"is once again a local knob two honest operators can differ on (canon rule 8).")
	}

	// (b) the hash MOVES with them. Without this the commitment is decoration: a joining node
	// compares genesis hashes, and if the params sit outside the preimage every configuration
	// produces the same hash and every divergent node joins happily.
	if withParams.Hash() == paramless.Hash() {
		t.Fatal("THE COMMITMENT IS DECORATION: a genesis carrying consensus params hashes IDENTICALLY to one " +
			"carrying none, so height-0 identity does not depend on the config. Reconcile compares genesis " +
			"hashes, so a node with a divergent -min-bond/-quorum/-bond-label-k would join anyway and reach " +
			"different validity verdicts on the same block (I1). Params must be folded into Block.bodyHash().")
	}

	// (c) by value, not a stub.
	if !reflect.DeepEqual(*withParams.Params, p) {
		t.Fatalf("genesis.Build altered the committed params.\n  got:  %+v\n  want: %+v\n"+
			"The refusal is DIAGNOSABLE only because values are committed rather than a digest; a mutated "+
			"projection makes the diff lie about which flag differs.", *withParams.Params, p)
	}

	// And every field must actually be non-zero in the fixture, or (b) and (c) are being carried
	// by a handful of fields while the rest ride along untested. This is the value-equality
	// blind spot: a wire scan is blind to any field its fixture leaves at ZERO.
	v := reflect.ValueOf(p)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsZero() {
			t.Fatalf("the fixture leaves ConsensusParams.%s at its ZERO value, so this pin says nothing about it. "+
				"Give it a distinguishing value in representativeParams().", v.Type().Field(i).Name)
		}
	}
}

// THE PARAMS-CARRYING GENESIS HASH IS PINNED, one literal per claim, the same discipline
// TestGenesisBlockHashIsPinned uses for the manifesto's geometry.
//
// WHAT IT ADDS OVER 6(b). 6(b) says the hash MOVES with the params. It cannot say the ENCODING is
// stable, because it compares two hashes computed by the same binary. A cbor key renumbering, a
// field reorder, or an omitempty added to a ConsensusParams field would move every network's
// height-0 identity while leaving 6(b) perfectly green — the two hashes would still differ from
// each other. This literal is what makes that change loud.
//
// The paramless literal is UNCHANGED from TestGenesisBlockHashIsPinned and is repeated here on
// purpose: it is the proof that adding the field cost no committed fixture its hash. Params is a
// POINTER with omitempty, so nil omits cbor key 20 entirely and a pre-bind genesis is byte-
// identical to one written before the field existed.
//
// ABLATION: renumber ConsensusParams.Quorum from cbor key 1 to key 18 -> RED here, GREEN
// on.
func TestTheParamsCarryingGenesisHashIsPinned(t *testing.T) {
	// THE RE-PINS. This gate demands each move be an explicit act, so the record lives beside the
	// literal.
	//
	//	4a305b96…9c46 -> b862f16b…3b57 M1, 2026-09-11: ConsensusParams gained NetworkName at
	//	 cbor key 18, and representativeParams gained a value for
	//	 it (the zero-value sweep refuses a fixture that
	//	 leaves a committed field at zero, so the two are one
	//	 change). The paramless literal did NOT move.
	//	b862f16b…3b57 -> af49c742…95c8, 2026-09-11: manifest.secretsPlainLen pads the
	//	 inner secrets box, so the manifesto's manifest chunk ID
	//	 moves and Entry.ManifestChunks with it. BOTH literals
	//	 move here, and the paramless one moving is the tell that
	//	 this is an ENTRY change and not a params change.
	//	af49c742…95c8 -> f23be065…d95b, 2026-09-19: Layout gained the retrievability
	//	 scheme's per-shard commitment (ShardRoots + the leaf
	//	 width), so the manifesto's manifest chunk ID moves again.
	//	 BOTH literals move, the same tell as the padding move:
	//	 an ENTRY change, not a params change.
	//	fb4d3a5b…1dfa -> 6925d5b9…eee3, 2026-11-25: the version-floor advisory: ConsensusParams gained
	//	 Maintainers and MaintainerThreshold at cbor keys 19 and
	//	 20, and representativeParams gained values for both.
	//	 The paramless literal did NOT move: a params change.
	//
	//	6925d5b9…eee3 -> d8a9ff25…1bb0, 2026-11-26: the maturity floor: ConsensusParams
	//	 gained MatureBondedBytes at cbor key 21, and
	//	 representativeParams a value for it. The paramless
	//	 literal did NOT move: a params change.
	//
	//	d8a9ff25…1bb0 -> 67c1a8a7…d8f7, 2026-11-26: the maturity window: ConsensusParams
	//	 gained MatureWindowBlocks at cbor key 22, and
	//	 representativeParams a value for it. The paramless
	//	 literal did NOT move: a params change.
	//
	//	67c1a8a7…d8f7 -> 7f647b39…4bb1, 2026-12-01: stacked-plot activation (R3-7): ConsensusParams
	//	 gained StackedActivationHeight at cbor key 23 (omitempty), and
	//	 representativeParams a value for it. The production genesis did NOT move: omitempty
	//	 keeps every genesis that leaves it unset byte-identical.
	//
	//	7f647b39…4bb1 -> 9d581675…f12d, 2026-12-01: the stacked init VDF delay (R3-7): ConsensusParams
	//	 gained StackInitVDFDelay at cbor key 24 (omitempty), separate from BondVDFDelay so renewals
	//	 do not pay it; representativeParams a value for it. The production genesis did NOT move.
	//
	//	9d581675…f12d -> 5429b279…c1e4, 2026-12-04: closed publishing: ConsensusParams gained
	//	 TokenIssuers at cbor key 25 (omitempty), the only identities whose signatures count toward a
	//	 token; representativeParams a value for it. The production genesis did NOT move.
	//
	//	5429b279…c1e4 -> 0caeda6e…bfe7, 2026-12-04: the bonded-set cap: ConsensusParams gained
	//	 MaxBonded at cbor key 26 (omitempty); representativeParams a value for it. The production
	//	 genesis did NOT move.
	//
	//	0caeda6e…bfe7 -> e755d4d5…c826, 2026-12-04: strict payloads: ConsensusParams gained
	//	 StrictPayloads at cbor key 27 (omitempty); representativeParams a value for it. The production
	//	 genesis did NOT move.
	//
	//	e755d4d5…c826 -> 0ec0002b…0ad5, 2026-12-05: pinned publish keys: ConsensusParams gained
	//	 TokenIssuerKeys at cbor key 28 (omitempty); representativeParams a value for it. The
	//	 production genesis did NOT move.
	//
	//	0ec0002b…0ad5 -> 814ce3bd…ec13, 2026-12-05: post-quantum bond proofs: ConsensusParams key 17
	//	 (BondVDFDelay, the RSA-2048 VDF inside a bond answer) is RETIRED, not reused; the answer's
	//	 samples come from one hash of the seed label. Key 17 was not omitempty, so the production
	//	 genesis DID move: every network minted by this binary is a new network.
	//
	//	814ce3bd…ec13 -> b45c93ce…14b2, 2026-12-05: the init-challenge beacon: ConsensusParams key 24
	//	 (StackInitVDFDelay, the RSA-2048 VDF a stacked layer's challenge came from) is RETIRED, not
	//	 reused, and representativeParams no longer sets it. It was omitempty, so the production
	//	 genesis did NOT move for this step.
	//
	//	b45c93ce…14b2 -> 319a7123…6bd1, 2026-12-05: quantized init-challenge draws: ConsensusParams
	//	 key 29 (DrawWindowSeconds, the draw window T) is added and representativeParams sets it. It
	//	 is omitempty and the daemon's default is 0 (= 12 hours), so a production genesis that does
	//	 not set -draw-window did NOT move for this step.
	//
	//	319a7123…6bd1 -> ecf76953…b80f, and the paramless c445f7e0…37e5 ->
	//	 c4d38e6d…9dc6, 2026-12-06: hybrid signatures (Ed25519 + ML-DSA-44) merged onto the steps
	//	 above: the fixed public genesis key is now a hybrid key, so the genesis block's Proposer and
	//	 ProposerSig, both hash-covered, grew to the hybrid widths. The production genesis MOVED for
	//	 that reason only: no entry, root, chunk or parameter changed.
	//	ecf76953…b80f -> b26f224f…7512, 2026-12-06: the strict entry ceiling and the token quorum merged
	//	 onto the steps above: ConsensusParams gained EntryBytesCap (cbor key 30) and TokenQuorum
	//	 (cbor key 31), both omitempty, and representativeParams sets both. The paramless and
	//	 production genesis are unchanged (no params, no strict ceiling, no token quorum).
	//	b26f224f…7512 -> 245fc5c9…f098, 2026-12-06: publish keys on chain merged onto the steps above:
	//	 ConsensusParams gained PublishKeyRotationBlocks and PublishKeyOverlapBlocks at cbor keys 32
	//	 and 33 (omitempty), and representativeParams sets both. The paramless and production
	//	 genesis are unchanged (no params, or not a strict network without issuers). The move also
	//	 adds a block field (PublishKeys, key 28) and three SMT tags, priced by the freeze gates.
	//	245fc5c9…f098 -> 7111dcf3…4858, 2026-12-08: a trusted network names its validator:
	//	 ConsensusParams gained SoleProposer at cbor key 34 (a pointer, omitempty), and
	//	 representativeParams sets it. The paramless genesis, and every genesis that names no
	//	 validator (every objective network's), are unchanged: key 34 is omitted.
	//
	//	7111dcf3…4858 -> 358b11c6…303a, and the paramless c4d38e6d…9dc6 -> 365696e5…9289, 2027-01-02:
	//	 the founding charter's text was rewritten, so its root, link and manifest chunk all move.
	//	 BOTH literals move: an ENTRY change, not a params change.
	//
	// WHY IT IS PAID ONCE PER MOVE. Block.Hash covers Params and (*Chain).ChainID is
	// blocks[0].Hash, so every field added here — and every byte of every Entry — re-mints
	// every genesis and re-runs the graded set. Era 4 is open, no live network exists, and the
	// freeze is at the RC, so these are deliberate re-seeds rather than breaks.
	//
	// WHAT NONE OF THE MOVES TOUCHES: the freeze read-set. No SMT tag was added or renamed,
	// StateView.Params is class 3 ("never witnessed, never a parameter"), and no Block keyasint was
	// added — key 18 is INSIDE ConsensusParams, and both the padding and the shard-root
	// commitment are inside a sealed blob that no block field describes. A genesis-hash change
	// and a block-format change have different prices; all three of these are the first kind.
	const (
		wantParamless  = "365696e5092d5a8e6723af6a7f5859a211fd64dd82d1399bb44badce60819289"
		wantWithParams = "358b11c6d9c6c9e20c4025f43ef72432a238b7655ca9b0a82301aad50183303a"
	)
	p := representativeParams()
	withParams, _, _, err := genesis.Build(memstore.New(), &p)
	if err != nil {
		t.Fatal(err)
	}
	paramless, _, _, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ph := paramless.Hash()
	if got := hex.EncodeToString(ph[:]); got != wantParamless {
		t.Fatalf("the PARAMLESS genesis hash is %s, want %s — adding Block.Params was supposed to cost no "+
			"pre-bind genesis its identity (nil pointer + omitempty omits cbor key 20 entirely). It moved.", got, wantParamless)
	}
	wh := withParams.Hash()
	if got := hex.EncodeToString(wh[:]); got != wantWithParams {
		t.Fatalf("the PARAMS-CARRYING genesis hash is %s, want %s — the ConsensusParams ENCODING moved "+
			"(a cbor key, a field order, an omitempty), so every network minted by this binary has a different "+
			"height-0 identity from one minted by the last. Nodes across the change cannot join each other. "+
			"Move this literal only as an explicit, recorded act.", got, wantWithParams)
	}
}

// representativeParams is the fixture: EVERY field distinguishably non-zero, checked by. The
// values are not a real network's — they exist to make each field observable.
func representativeParams() chain.ConsensusParams {
	return chain.ConsensusParams{
		Quorum:                  3,
		ByzantineQuorum:         true,
		Anchors:                 chain.SortedAnchors(map[ports.NodeID]bool{ports.HashBytes([]byte("anchor-a")): true, ports.HashBytes([]byte("anchor-b")): true}),
		AnchorQuorum:            2,
		MatureValidators:        7,
		OperatorMargin:          1,
		MinBond:                 1 << 20,
		MinBondBytes:            2 << 20,
		BondTTLBlocks:           64,
		BondRegHeadWindow:       8,
		EpochBlocks:             32,
		RegGateActivationHeight: 100,
		Era3ActivationHeight:    200,
		Era4ActivationHeight:    300,
		AllowPublisher:          true,
		BondLabelSamples:        64,
		// The name is the first member that reaches no validity verdict, so nothing else in this
		// fixture would have moved if it were left at "" — which is precisely why the zero-value
		// sweep above refuses a zero here. A value-equality pin is blind to any field its fixture
		// leaves at zero, and a committed field nothing exercises is how an inert half ships green.
		NetworkName:              "the fixture network",
		Maintainers:              [][]byte{bytes.Repeat([]byte{0xa1}, 32), bytes.Repeat([]byte{0xb2}, 32)},
		MaintainerThreshold:      2,
		MatureBondedBytes:        16 << 40,
		MatureWindowBlocks:       128,
		StackedActivationHeight:  4242,
		TokenIssuers:             []ports.NodeID{{0xc3}, {0xd4}},
		MaxBonded:                32,
		EntryBytesCap:            24 << 10,
		TokenQuorum:              3,
		StrictPayloads:           true,
		TokenIssuerKeys:          []chain.TokenIssuerKey{{ID: ports.NodeID{0xc3}, Pub: []byte{0x30, 0x01}}},
		DrawWindowSeconds:        43200,
		PublishKeyRotationBlocks: 1777,
		PublishKeyOverlapBlocks:  55,
		SoleProposer:             &fixtureSoleProposer,
	}
}

// fixtureSoleProposer is a distinguishing value for the trusted-network field. The fixture mixes
// fields of both modes on purpose: it pins the encoding, not a network anyone would run.
var fixtureSoleProposer = ports.NodeID{0xe5}
