package chain

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"unsafe"

	"github.com/nerolabs/silt/core/advisory"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// RED home #1 (part 2) — snapshot-boot equivalence, the differential half.
//
// Part 1 (modelcheck_state_completeness_test.go) proves the field enumeration
// cannot silently DRIFT. It does not prove the enumeration is SUFFICIENT. This
// file is the other half: a validator that boots from committed state alone —
// never having replayed the history — must reach the same validity verdicts as
// one that replayed. That is the property the whole keystone rests on:
//
//	the root [must] be identical however the state was reached — a
//	snapshot-booted node never replayed the history.
//
// The snapshot-booted replica is built by reflection over the classification,
// not from a hand-written capture list. Note that `blocks` is classified
// `input` rather than `committed`, so "copy every committed field" produces a
// replica with NO history by construction — exactly a snapshot-booted node.
// That falls out of the classification instead of being asserted separately.

// setField writes an unexported field. Reading uses the same trick in part 1;
// the alternative is a hand-written capture list, i.e. another enumeration to
// keep in sync, which is the failure this whole oracle exists to prevent.
func setField(c *Chain, name string, v any) {
	f := reflect.ValueOf(c).Elem().FieldByName(name)
	reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Set(reflect.ValueOf(v))
}

// snapshotCarried is everything a state snapshot must carry: set-valued state,
// the ordered log (the full entry list, per the research), and observables.
// Note this is the same set adopt owes — a snapshot and a reorg swap face the
// identical completeness question.
func snapshotCarried() []string {
	var out []string
	for _, k := range []stateKind{committedSet, committedLog, observable} {
		out = append(out, fieldsOfKind(k)...)
	}
	return out
}

// fieldsOfKind returns the live struct's field names with the given class.
func fieldsOfKind(k stateKind) []string {
	ct := reflect.TypeOf(Chain{})
	var out []string
	for i := 0; i < ct.NumField(); i++ {
		name := ct.Field(i).Name
		if c, ok := stateClass[name]; ok && c.kind == k {
			out = append(out, name)
		}
	}
	return out
}

// deepCopyValue returns an independent copy of a map or slice value, so a replica
// that mutates its carried state (a mutating probe's apply) cannot write through a
// shared reference into src or into a sibling replica. Non-map/slice values (the
// scalars everMature/matureEpoch/epochStart) are returned as-is — they are value
// types, so a copy is automatic on assignment. Maps are copied one level deep,
// which is sufficient here: every committed map's VALUE is a scalar or an array
// (NodeID/Hash/Entry), none of which apply mutates in place.
func deepCopyValue(v any) any {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		for _, k := range rv.MapKeys() {
			out.SetMapIndex(k, rv.MapIndex(k))
		}
		return out.Interface()
	case reflect.Slice:
		if rv.IsNil() {
			return v
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		reflect.Copy(out, rv)
		return out.Interface()
	default:
		return v
	}
}

// snapshotBoot builds the "never replayed" replica: injected configuration
// carried over (identical on every replica by construction), every committed
// field copied EXCEPT those named in omit, and no block history at all.
//
// Carried maps/slices are DEEP-COPIED (deepCopyValue): a snapshot replica is
// handed to mutating probes that call apply, which writes into these maps. If the
// replica shared src's map header, that apply would corrupt src and every sibling
// replica built from it — the leave-one-out loop ablates one field at a time off
// the SAME src, so a mutating probe on the k-th ablation would poison the
// (k+1)-th. That aliasing silently masked bondRootProven's flip (the F1 probe on
// the bondRootOwner ablation displaced src's shared bonded/owner maps before
// bondRootProven was ever ablated). Deep-copying makes each replica own its state.
func snapshotBoot(src *Chain, omit ...string) *Chain {
	skip := map[string]bool{}
	for _, o := range omit {
		skip[o] = true
	}
	dst := &Chain{}
	for _, name := range fieldsOfKind(injected) {
		setField(dst, name, fieldValue(src, name))
	}
	for _, name := range snapshotCarried() {
		if skip[name] {
			// Model the omission faithfully: a snapshot that failed to
			// CARRY a field leaves the booted node with an
			// initialised-but-empty one, not a nil one. Leaving it nil
			// would make apply panic, and a panic masks the finding — the
			// point is to see what the node wrongly ACCEPTS, not that it
			// crashes.
			f := reflect.ValueOf(dst).Elem().FieldByName(name)
			if f.Kind() == reflect.Map {
				setField(dst, name, reflect.MakeMap(f.Type()).Interface())
			}
			continue
		}
		setField(dst, name, deepCopyValue(fieldValue(src, name)))
	}
	return dst
}

// A probe is a validity question whose answer depends on accumulated state.
// Each names the committed field(s) it is designed to detect the loss of.
type probe struct {
	name   string
	detect []string // committed fields whose omission this probe should expose
	// mutates marks a probe that APPLIES a block. Some rules (the F1
	// bond-root dedup) live in apply, not in a validate predicate, so a
	// verdict-only probe is structurally blind to them. Such probes run
	// against throwaway replicas and are skipped by the replay-vs-snapshot
	// comparison, which must not mutate the replayed chain.
	mutates bool
	ask     func(c *Chain) string
}

// A worldGroup binds a set of probes to the replay-booted world they interrogate.
// Most probes run against the launch-phase richHistory world. The consensus-weight
// probes (bonded, epochSet) cannot: bonded is only read for a verdict where
// qualification consults the live bonded map (a non-epoch objective regime), while
// epochSet's frozen-set membership only governs a MATURE epoch — the two regimes are
// mutually exclusive, so each gets its own world (see the deliberation). Keeping the
// world beside the probes lets one leave-one-out loop ablate each field on the world
// where it is actually load-bearing.
type worldGroup struct {
	name   string
	build  func(t *testing.T) *Chain
	probes []probe
}

// askSafely runs a probe and converts a panic into a verdict. A replica missing
// a committed map does not politely disagree — apply writes to a nil map and
// crashes. That is still divergence, and the loudest kind, so it is captured
// rather than allowed to take the suite down.
func askSafely(p probe, c *Chain) (out string) {
	defer func() {
		if r := recover(); r != nil {
			out = "panic"
		}
	}()
	return p.ask(c)
}

// verdict renders an error as a comparable outcome string.
func verdict(err error) string {
	if err == nil {
		return "accept"
	}
	return "reject"
}

// richHistory commits a history that populates the state the probes read, and
// returns the replay-booted chain plus the roots it created.
// The fourth return is the bond root keys[1] already owns (bondReg derives
// Root from the public key), which the F1 dedup probe tries to steal.
func richHistory(t *testing.T) (*Chain, []*hybridsig.PrivateKey, ports.Hash, ports.Hash) {
	t.Helper()
	c, keys, g := roundsWorld(t)

	// Height 1: an entry plus a bond registration — populates byRoot, bonded,
	// bondRootOwner, bondRootProven, bondRegHeight, regVersion, bondDomain.
	published := entry(9)
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(),
		Entries: []ports.Entry{published}}
	b1.BondRegs = append(b1.BondRegs, bondReg(keys[1], twoMiB, g.Hash()))
	commitRounds(b1, keys, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("commit height 1: %v", err)
	}

	// Height 2: revoke the published root — populates revoked and appends to
	// revLog.
	b2 := &Block{Version: BlockVersionRounds, Height: 2, Prev: b1.Hash(),
		Revocations: []ports.Hash{published.Root}}
	commitRounds(b2, keys, 0, ports.Hash{})
	if err := c.Append(*b2); err != nil {
		t.Fatalf("commit height 2: %v", err)
	}

	return c, keys, published.Root, ports.HashBytes(keys[1].Public())
}

// commitRounds attaches a full era-2 two-phase certificate at the given round.
func commitRounds(b *Block, keys []*hybridsig.PrivateKey, round uint64, chainID ports.Hash) {
	Sign(b, keys[0])
	b.CommitRound = round
	b.PrepareQC = append(b.PrepareQC, AttestAt(b, keys[0], round, PhasePrepare, chainID))
	for _, k := range keys[1:] {
		b.PrepareQC = append(b.PrepareQC, AttestAt(b, k, round, PhasePrepare, chainID))
	}
	b.Atts = append(b.Atts, AttestAt(b, keys[0], round, PhasePrecommit, chainID))
	for _, k := range keys[1:] {
		b.Atts = append(b.Atts, AttestAt(b, k, round, PhasePrecommit, chainID))
	}
}

func probes(revokedRoot ports.Hash, keys []*hybridsig.PrivateKey, prev ports.Hash) []probe {
	return []probe{
		{
			name:   "dup-publish must be rejected",
			detect: []string{"byRoot"},
			ask:    func(c *Chain) string { return verdict(c.ValidateEntry(entry(9))) },
		},
		// NOTE: the former "revoking an unknown root must be rejected" probe was
		// REMOVED. Its verdict (validateTakedowns on a never-published root) does
		// not depend on the carried byRoot set at all — an isolated ablation of
		// byRoot showed no flip — so its byRoot detect tag was mis-declared
		// decoration. byRoot is soundly and independently covered by "dup-publish
		// must be rejected" above (a republish rejected ONLY because byRoot
		// carries the height-1 root). Removing the mis-tagged probe loses no field
		// coverage.
		{
			name:   "un-revoking a root that was revoked must be ACCEPTED",
			detect: []string{"revoked"},
			ask: func(c *Chain) string {
				return verdict(c.validateTakedowns(&Block{Unrevocations: []ports.Hash{revokedRoot}}))
			},
		},
		// NOTE: the two bond-root displacement probes ("a second identity cannot take an
		// already-owned bond root" → bondRootOwner, and "a proven bond-root owner cannot be
		// displaced" → bondRootProven) were REMOVED from this launch world. In
		// richHistory the two fields are COUPLED: both probes ask via c.bonded[claimant]
		// where dropping EITHER field admits the challenger, so the leave-one-out loop's
		// first-flipping probe shadows the second — decoration the neuter meta-guard flags.
		// Each field now has its OWN sole-discriminator world (provenDisplaceWorld for
		// bondRootProven, restoreOwnerWorld for bondRootOwner), where dropping it ALONE flips
		// a verdict the other field does not control.
	}
}

// weightWorld is a MATURE-EPOCH world (no anchors, epochs on, MatureValidators unset
// so Mature holds and everMature latches at genesis → rotateEpoch freezes epochSet
// immediately). Four equal 2 MiB bonds are frozen into epochSet. It returns the
// replay-booted chain plus a block the FULL frozen set ACCEPTS (proposer keys[0]
// + two attesters, well clear of any count or weight floor).
//
// The flip on omission is carried by FROZEN-SET MEMBERSHIP, not the ⅔-weight
// predicate. Omitting epochSet restores an EMPTY frozen set, so the PROPOSER fails
// effectiveEpochSet membership in proposerQualifiedAt — the node's first gate
// (ValidateProposal, before the quorum stack) — and the block is rejected. Before
// direction (1) the same membership loss surfaced one stage later: the
// attesters failed attesterQualifiedAt, seen collapsed to 0, and the COUNT floor
// (Config.Quorum) rejected with ErrNoQuorum. In a mature epoch that floor is now 0
// (regime (b)), and the weight predicate requireEpochWeightQuorum never fires — with
// epochSet empty its `total <= 0` branch short-circuits to nil — so the quorum stack
// ALONE no longer discriminates; the probe asks admissionVerdict (proposer gate, then
// the quorum stack, the node's order), and membership is still the sole
// discriminator. This probe proves epochSet MEMBERSHIP is load-bearing; the
// per-member WEIGHT bytes are a separate claim, owed as its own probe (issue,
// the era-3 format-freeze gate).
func weightWorld(t *testing.T) (*Chain, *Block) {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	for i := range keys {
		keys[i] = key(int64(31000 + i))
	}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, EpochBlocks: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)

	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range keys {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("weightWorld genesis: %v", err)
	}

	// A commit at height 1 the FULL frozen set accepts: proposer keys[0] + two
	// attesters, well clear of the ⅔-weight predicate. Omitting epochSet empties
	// frozen membership → the proposer is disqualified (proposerQualifiedAt), not
	// the weight predicate. See the doc comment.
	b := &Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(30)}}
	Sign(b, keys[0])
	b.Atts = []Attestation{Attest(b, keys[1]), Attest(b, keys[2])}
	return c, b
}

// bondedWorld is an ANCHORLESS objective world with epochs disabled. everMature
// latches (MatureValidators unset), so there is no launch-anchor crutch and
// qualification consults the bonded map DIRECTLY (attesterQualifiedAt /
// proposerQualifiedAt fall through to `bonded[id] >= MinBond || launchAnchor(id)`,
// and launchAnchor is false). It returns the replay-booted chain plus a block whose
// quorum is carried by bonded non-proposers. Omitting bonded disqualifies the
// proposer (and drops the attesters from seen), so the same block is REJECTED — the
// bonded flip. This changes which identities are ADMITTED as qualified, not how any
// weight/count is summed (the seam is untouched). Since direction (1) the
// count floor here is bftThreshold(qualifiedCount) with no Config.Quorum term, and it
// collapses to 0 together with the set, so the quorum stack alone no longer flips;
// the probe asks admissionVerdict (the proposer gate first, the node's order).
func bondedWorld(t *testing.T) (*Chain, *Block) {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	for i := range keys {
		keys[i] = key(int64(32000 + i))
	}
	cfg := Config{Quorum: 2, MinBond: 1 << 20, ByzantineQuorum: true}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)

	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range keys {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("bondedWorld genesis: %v", err)
	}

	b := &Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(9)}}
	Sign(b, keys[0])
	b.Atts = []Attestation{Attest(b, keys[1]), Attest(b, keys[2])}
	return c, b
}

// spentWorld is a token-required launch/objective world with ONE serial already
// spent (a committed token entry). It returns the replay-booted chain plus the
// serial that is now spent. The probe re-submits that serial on a FRESH root:
// ValidateEntry rejects it (ErrTokenSpent, chain.go). A snapshot that lost
// `spent` no longer sees the serial as used, re-verifies the still-valid token,
// and ACCEPTS the replay — the double-spend the spent set exists to prevent.
func spentWorld(t *testing.T) (*Chain, []byte, func([]byte) *ports.PublishToken) {
	t.Helper()
	oi := newOrderIssuers(t)
	c, g := orderWorld(t, oi, ports.Hash{}, nil)

	serial := []byte("leaveoneout-spent-serial")
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(),
		Entries: []ports.Entry{tokenEntry(7, oi.mint(serial))}}
	commitRounds(b1, oi.keys, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("spentWorld commit: %v", err)
	}
	return c, serial, oi.mint
}

// slashedWorld is an anchor launch world with ONE anchor slashed by a committed
// equivocation proof. It returns the replay-booted chain plus the slashed anchor
// ID. The probe asks attesterQualified(culprit): a slashed identity is refused
// (chain.go) BEFORE the launchAnchor fallthrough. A snapshot that lost
// `slashed` re-admits the anchor via launchAnchor — the flip depends on `slashed`
// alone, not bonded (the anchor never carried a bond). The culprit is the FIFTH
// key, not one of the four whose quorum commits the slash block, so slashing it
// never disturbs that quorum.
func slashedWorld(t *testing.T) (*Chain, ports.NodeID) {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	anchors := map[ports.NodeID]bool{}
	for i := range keys {
		keys[i] = key(int64(34000 + i))
		anchors[idOf(keys[i])] = true
	}
	culprit := key(34099) // a fifth anchor, not needed for the carrying quorum
	anchors[idOf(culprit)] = true
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("slashedWorld genesis: %v", err)
	}

	// The culprit provably double-signs; height 1 carries the slash. Committed by
	// the four-anchor quorum, which the culprit is not part of.
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(),
		Slashes: []Equivocation{slashProof(culprit, g.Hash(), 101, 102)}}
	commitRounds(b1, keys, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("slashedWorld slash: %v", err)
	}
	return c, idOf(culprit)
}

// setValuedProbes are the leave-one-out probes for `spent` and `slashed`, each
// bound to the world that populates it. block/serial are prebuilt by the world;
// the field's omission (via snapshotBoot) is the only variable.
func spentProbe(serial []byte, mint func([]byte) *ports.PublishToken) probe {
	return probe{
		name:   "re-spending a committed serial on a fresh root must be rejected; a snapshot that lost spent accepts the double-spend",
		detect: []string{"spent"},
		// The snapshot model carries no block history, so a booted node's chain ID is zero and no
		// token signature verifies there (every token is bound to its network). The probe therefore
		// asks only whether the double-spend is refused AS A DOUBLE-SPEND, which ValidateEntry
		// decides before any signature check (TestValidateEntry_SpentTokenRejectedBeforeVerify).
		ask: func(c *Chain) string {
			e := entry(99) // a fresh, never-published root
			e.Token = mint(serial)
			if errors.Is(c.ValidateEntry(e), ErrTokenSpent) {
				return "refused as spent"
			}
			return "not refused as spent"
		},
	}
}

func slashedProbe(culprit ports.NodeID) probe {
	return probe{
		name:   "a slashed anchor must be disqualified; a snapshot that lost slashed re-admits it via launchAnchor",
		detect: []string{"slashed"},
		ask: func(c *Chain) string {
			if c.attesterQualified(culprit) {
				return "qualified"
			}
			return "disqualified"
		},
	}
}

// quorumVerdict runs the real qualification + quorum path for a block WITHOUT the
// head-extension check: collectQuorumSigs admits attesters via attesterQualifiedAt
// (which reads bonded in the objective regime and epochSet in a mature epoch), then
// requireQuorumStack applies the count floor and the mature-epoch weight rule. A
// snapshot-booted node has no block history, so the full ValidateCommit path fails
// its Prev==head check for any real block — the same reason the set-valued probes
// call ValidateEntry/validateTakedowns directly rather than ValidateCommit. This
// isolates exactly the predicate the ablated field feeds.
func quorumVerdict(c *Chain, b *Block) string {
	seen, err := c.collectQuorumSigs(b, b.Atts, PhaseLegacy, 0)
	if err != nil {
		return "reject"
	}
	return verdict(c.requireQuorumStack(b, seen))
}

// admissionVerdict is quorumVerdict preceded by the node's proposer gate
// (proposerQualifiedAt, the first check of ValidateProposal, chain.go) — the order the
// node actually runs. The two MEMBERSHIP probes need it: since direction (1) the
// count floor is derived (0 in a mature epoch; bftThreshold(N) elsewhere, which is 0
// when the set is emptied), so an emptied membership set no longer trips the quorum
// stack on its own — the disqualified PROPOSER is where the loss surfaces first.
func admissionVerdict(c *Chain, b *Block) string {
	if !c.proposerQualifiedAt(b.ProposerID(), b.Height) {
		return "reject"
	}
	return quorumVerdict(c, b)
}

// weightProbes are the two consensus-weight probes, each bound to the world where
// its field flips a verdict. block is prebuilt by the world; the probe asks the
// admission (proposer gate) + quorum verdict, so the field's omission (via
// snapshotBoot) is the ONLY variable.
func weightProbes(epochSetBlock, bondedBlock *Block) ([]probe, []probe) {
	epochSetProbe := probe{
		name:   "a mature-epoch commit by frozen members must be accepted; a snapshot that lost epochSet empties frozen membership and rejects it (the proposer fails proposerQualifiedAt; the count floor is 0 since)",
		detect: []string{"epochSet"},
		ask:    func(c *Chain) string { return admissionVerdict(c, epochSetBlock) },
	}
	bondedProbe := probe{
		name:   "an objective commit by bonded validators must be accepted; a snapshot that lost bonded rejects it (the proposer fails proposerQualifiedAt)",
		detect: []string{"bonded"},
		ask:    func(c *Chain) string { return admissionVerdict(c, bondedBlock) },
	}
	return []probe{epochSetProbe}, []probe{bondedProbe}
}

// ---------------------------------------------------------------------------
// The latch / gate / domain tranche. Six committed fields whose leave-one-out
// flip lives outside the qualification+quorum count path the bonded/epochSet
// probes drive. Each world bakes the exact regime state a snapshot would carry
// (via setField on the built chain, so snapshotBoot deep-copies it into the
// replica) and each probe drives the ONE predicate the ablated field feeds. See
// gate-domain.md for the per-field mechanism and the STOP-boundary analysis.
// ---------------------------------------------------------------------------

// regVerdict validates a bond-registration block against a snapshot-booted node
// via validateBondRegs — the R-rule path (chain.go). A history-less
// replica CAN drive it: recentBondRegNonces returns BondRegNonce(prev) as its
// first window nonce regardless of block history (chain.go appends
// before the blockByHash break), so a reg signed against prev validates. This is
// the ValidateCommit-free entry point the gate fields feed, mirroring how the
// set-valued probes call ValidateEntry directly.
func regVerdict(c *Chain, b *Block) string { return verdict(c.validateBondRegs(b)) }

// era3VersionVerdict evaluates the era-3 (v4) version-boundary rule (step 2c) against
// a snapshot-booted node for block b: at/above era3Active a sub-v4 block is rejected.
// It is the exact predicate ValidateProposal runs (chain.go, before validateEra3Roots),
// driven directly so a history-less replica can be interrogated — mirroring how the
// gate probes call validateBondRegs rather than the full commit path. It reads
// era3LockedIn/era3Height via era3Active, so a snapshot that dropped either flips the verdict.
func era3VersionVerdict(c *Chain, b *Block) string {
	if c.era3Active(b.Height) && b.Version < BlockVersionStateRoot {
		return "reject"
	}
	return "accept"
}

// era4VersionVerdict is the era-4 (v5) version-boundary verdict a snapshot-booted node
// reaches for block b: at/above era4Active a sub-v5 block is rejected. It is the exact
// predicate ValidateProposal runs (validateEra4Version), driven directly so a history-less
// replica can be interrogated — mirroring era3VersionVerdict one era up. It reads
// era4LockedIn/era4Height via era4Active, so a snapshot that dropped either flips the verdict.
func era4VersionVerdict(c *Chain, b *Block) string {
	if c.era4Active(b.Height) && b.Version < BlockVersionWitnessable {
		return "reject"
	}
	return "accept"
}

// deMatureWorld (everMature). Epochs DISABLED, no anchors, so handedOff == the raw
// everMature latch and requireEpochWeightQuorum never fires (it needs
// epochsEnabled) — the de-maturation super-quorum is the ONLY regime gate. The
// ramp latches everMature while decentralized (6 equal bonds, MatureValidators=2);
// the built chain's LIVE bonded is then set to a whale-dominated split so
// matureNow is false. The probed block is a minnow coalition that clears the count
// floor (bftThreshold(6)=4 attesters) but holds far below ⅔ of live bonded weight.
// Full snapshot → requireDeMatureSuperQuorum rejects (ErrDeMatureQuorum); an
// everMature-dropped snapshot skips the bar (chain.go) and accepts. The flip
// changes whether the de-mature bar APPLIES, never how weight is summed.
func deMatureWorld(t *testing.T) (*Chain, *Block) {
	t.Helper()
	whale := key(40000)
	minnows := make([]*hybridsig.PrivateKey, 5)
	for i := range minnows {
		minnows[i] = key(int64(40001 + i))
	}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, MatureValidators: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)

	all := append([]*hybridsig.PrivateKey{whale}, minnows...)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range all {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, whale)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("deMatureWorld genesis: %v", err)
	}
	// A rotating-proposer ramp so all six enter validatorsSeen (the coefficient
	// reads validatorsSeen) → the maturity latch trips → everMature is committed.
	prev := g.Hash()
	n := len(all)
	for h := uint64(1); h <= 3; h++ {
		order := make([]*hybridsig.PrivateKey, n)
		for i := 0; i < n; i++ {
			order[i] = all[(int(h)+i)%n]
		}
		b := &Block{Version: 1, Height: h, Prev: prev, Entries: []ports.Entry{entry(byte(h))}}
		Sign(b, order[0])
		for _, a := range order[1:] {
			b.Atts = append(b.Atts, Attest(b, a))
		}
		if err := c.Append(*b); err != nil {
			t.Fatalf("deMatureWorld block %d: %v", h, err)
		}
		prev = b.Hash()
	}
	if !c.everMature {
		t.Fatalf("deMatureWorld: everMature did not latch (coeff=%d)", c.MatureCoefficient())
	}

	// Realize the de-maturation regime: live decentralization has since
	// dropped — the whale concentrated real bond and minnows shrank. matureNow
	// now false.
	liveBonded := map[ports.NodeID]int64{idOf(whale): 100 << 20}
	for _, m := range minnows {
		liveBonded[idOf(m)] = 1 << 20
	}
	setField(c, "bonded", liveBonded)

	// The probed block: a minnow coalition (proposer + 4 minnow attesters, clearing
	// bftThreshold(6)=4) whose weight is a sliver of the whale-dominated total.
	b := &Block{Version: 1, Height: 4, Prev: prev, Entries: []ports.Entry{entry(44)}}
	Sign(b, minnows[0])
	b.Atts = []Attestation{Attest(b, minnows[1]), Attest(b, minnows[2]),
		Attest(b, minnows[3]), Attest(b, minnows[4])}
	return c, b
}

func everMatureProbe(b *Block) probe {
	return probe{
		name: "a de-matured network must refuse a sub-⅔ real-bond coalition; a snapshot that " +
			"lost everMature skips the de-mature bar (ErrDeMatureQuorum) and accepts it",
		detect: []string{"everMature"},
		ask:    func(c *Chain) string { return quorumVerdict(c, b) },
	}
}

// matureEpochWorld (matureEpoch). Epochs ON; genesis freezes four members into
// epochSet with UNEQUAL weight (two silent whales). The built chain's LIVE bonded
// is then narrowed to just the two coalition members, so in a non-mature regime
// the count floor is bftThreshold(2)=1 (satisfiable by the single attester), while
// the frozen epochSet still weights the silent whales. The probed block is
// proposer+one attester: below ⅔ of frozen epoch weight but clearing the count
// floor. Full snapshot (matureEpoch true) → requireEpochWeightQuorum rejects
// (ErrNoQuorumWeight, chain.go). A matureEpoch-dropped snapshot skips the
// weight quorum AND qualification leaves the frozen-set branch → the count floor
// (now bftThreshold(2)=1) is cleared → accept. The flip changes whether the
// mature-epoch weight rule APPLIES, never how the ⅔ is summed.
func matureEpochWorld(t *testing.T) (*Chain, *Block) {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	for i := range keys {
		keys[i] = key(int64(46000 + i))
	}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, EpochBlocks: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	// Frozen weights: proposer keys[0]=1 MiB, attester keys[1]=1 MiB, silent whales
	// keys[2]/keys[3]=10 MiB each. All ≥ MinBond so all four freeze at genesis.
	weights := []int64{1 << 20, 1 << 20, 10 << 20, 10 << 20}
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for i, k := range keys {
		g.BondRegs = append(g.BondRegs, bondReg(k, weights[i], ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("matureEpochWorld genesis: %v", err)
	}
	if !c.matureEpoch {
		t.Fatalf("matureEpochWorld: matureEpoch did not set (epochSet=%d)", len(c.epochSet))
	}
	// Live bonded (governs the non-mature count floor + qualification once matureEpoch
	// is dropped): only the two coalition members remain, so bftThreshold(2)=1.
	setField(c, "bonded", map[ports.NodeID]int64{
		idOf(keys[0]): 1 << 20, idOf(keys[1]): 1 << 20,
	})

	b := &Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(30)}}
	Sign(b, keys[0])
	b.Atts = []Attestation{Attest(b, keys[1])}
	return c, b
}

func matureEpochProbe(b *Block) probe {
	return probe{
		name: "a mature-epoch commit below ⅔ frozen weight must be refused; a snapshot that lost " +
			"matureEpoch skips the frozen-weight quorum (ErrNoQuorumWeight) and accepts on the count floor",
		detect: []string{"matureEpoch"},
		ask:    func(c *Chain) string { return quorumVerdict(c, b) },
	}
}

// gateWorld (gateLockedIn, gateHeight). Latches maturity and LOCKS the gate at
// a boundary: three ready members (regVersion ≥ BlockVersionRegGate) freeze into
// epochSet, the rotateEpoch tally clears the ⅔-ready super-quorum, so gateLockedIn
// is set and gateHeight = boundary + EpochBlocks. Member x carries a recent
// bondRegHeight (its height-1 re-reg). The two probes validate a within-R re-reg
// for x on this world.
func gateWorld(t *testing.T) *Chain {
	t.Helper()
	const w = int64(2) << 20
	r1, r2, x := key(70001), key(70002), key(70003)
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		EpochBlocks: 2, MatureValidators: 2, BondTTLBlocks: 40}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondRegFull(r1, ports.HashBytes(pubOf(r1)), w, ports.Hash{}, BlockVersionRegGate, 0),
		bondRegFull(r2, ports.HashBytes(pubOf(r2)), w, ports.Hash{}, BlockVersionRegGate, 0),
		bondRegFull(x, ports.HashBytes(pubOf(x)), w, ports.Hash{}, BlockVersionRegGate, 0),
	}
	Sign(g, r1)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("gateWorld genesis: %v", err)
	}
	// Height 1: x re-registers its OWN root (bondRegHeight[x]=1). Proposer r1.
	rootX := ports.HashBytes(pubOf(x))
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(),
		Entries:  []ports.Entry{entry(1)},
		BondRegs: []BondReg{bondRegFull(x, rootX, w, g.Hash(), BlockVersionRegGate, 0)}}
	commitRounds(b1, []*hybridsig.PrivateKey{r1, r2, x}, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("gateWorld height 1: %v", err)
	}
	// Height 2: the epoch boundary. r2 proposes so r1 joins validatorsSeen → three
	// distinct seen bonds → maturity latches, rotateEpoch freezes {r1,r2,x} and the
	// tally locks the gate (all ready). gateHeight = 2 + EpochBlocks = 4.
	b2 := &Block{Version: BlockVersionRounds, Height: 2, Prev: b1.Hash(),
		Entries: []ports.Entry{entry(2)}}
	commitRounds(b2, []*hybridsig.PrivateKey{r2, r1, x}, 0, ports.Hash{})
	if err := c.Append(*b2); err != nil {
		t.Fatalf("gateWorld boundary: %v", err)
	}
	if !c.gateLockedIn {
		t.Fatalf("gateWorld: gate did not lock (gateHeight=%d)", c.gateHeight)
	}
	return c
}

// gateProbes builds the within-R re-registration blocks for x at heights straddling
// gateHeight, and the two probes that drive them. bondRegHeight[x]=1 and R≈10, so a
// reg at any height within 10 of block 1 is "too soon" ONLY where the gate is active.
//
// bondRegHeight is DELIBERATELY not probed here. In gateWorld the gate is armed by
// gateLockedIn (chain.go, the chain-derived lock-in path), so the within-R
// past-gateHeight block is a verdict flip for BOTH gateLockedIn and bondRegHeight —
// they share the block, and the leave-one-out loop breaks on the first probe that
// flips. lockedInProbe runs first and shadows a bondRegHeightProbe here, so such a
// probe would be DECORATION (neuter it and the oracle stays green — the shadowing
// class documented near this file's top, the 2nd instance after bondRootProven).
// bondRegHeight gets its OWN sole-discriminator world (bondRegHeightWorld) where the
// gate is armed by RegGateActivationHeight instead — there gateLockedIn is unset, so
// dropping bondRegHeight is the ONLY committed-field flip and nothing shadows it.
func gateProbes(c *Chain) (probe, probe) {
	x := key(70003)
	rootX := ports.HashBytes(pubOf(x))
	gh := c.gateHeight
	regAt := func(h uint64) *Block {
		return &Block{Version: BlockVersionRounds, Height: h, Prev: ports.Hash{},
			BondRegs: []BondReg{bondRegFull(x, rootX, twoMiB, ports.Hash{}, BlockVersionRegGate, 0)}}
	}
	// gateLockedIn: a within-R re-reg PAST gateHeight. Full → ErrRegGate (gate active);
	// gateLockedIn-dropped (→ false) → regGateActive false → the R-rule never fires → accept.
	past := regAt(gh + 1)
	lockedInProbe := probe{
		name: "a within-R re-registration past H_act must be rejected; a snapshot that lost " +
			"gateLockedIn treats the gate as never armed (ErrRegGate → accept)",
		detect: []string{"gateLockedIn"},
		ask:    func(c *Chain) string { return regVerdict(c, past) },
	}
	// gateHeight: a within-R re-reg BELOW gateHeight (pre-gate, so accepted). Full →
	// accept; gateHeight-dropped (→ 0) makes regGateActive = gateLockedIn && h>0 fire
	// for this height → the R-rule rejects. The flip runs the OPPOSITE way.
	pre := regAt(gh - 1)
	heightProbe := probe{
		name: "a within-R re-registration BELOW H_act must be accepted; a snapshot that lost " +
			"gateHeight collapses H_act to 0, activating the gate early (accept → ErrRegGate)",
		detect: []string{"gateHeight"},
		ask:    func(c *Chain) string { return regVerdict(c, pre) },
	}
	return lockedInProbe, heightProbe
}

// era3World (era3LockedIn, era3Height) — the era-3 (v4) activation lock-in world (step
// 2c). Structurally the gate world, but the three members signal regVersion ≥
// BlockVersionStateRoot (v4), so the rotateEpoch era-3 tally clears the ⅔-ready
// super-quorum: era3LockedIn is set and era3Height = boundary + EpochBlocks = 2 + 2 = 4.
// The two probes present a plain v2 block straddling era3Height and read the
// version-boundary verdict, which flips on the loss of either activation field.
func era3World(t *testing.T) *Chain {
	t.Helper()
	const w = int64(2) << 20
	r1, r2, x := key(70401), key(70402), key(70403)
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		EpochBlocks: 2, MatureValidators: 2, BondTTLBlocks: 40}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondRegFull(r1, ports.HashBytes(pubOf(r1)), w, ports.Hash{}, BlockVersionStateRoot, 0),
		bondRegFull(r2, ports.HashBytes(pubOf(r2)), w, ports.Hash{}, BlockVersionStateRoot, 0),
		bondRegFull(x, ports.HashBytes(pubOf(x)), w, ports.Hash{}, BlockVersionStateRoot, 0),
	}
	Sign(g, r1)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("era3World genesis: %v", err)
	}
	// Height 1: proposer r1. Height 2: the epoch boundary; r2 proposes so r1 joins
	// validatorsSeen → three distinct seen bonds → maturity latches, rotateEpoch freezes
	// {r1,r2,x} and the era-3 tally locks (all ready v4). era3Height = 2 + EpochBlocks = 4.
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(1)}}
	commitRounds(b1, []*hybridsig.PrivateKey{r1, r2, x}, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("era3World height 1: %v", err)
	}
	b2 := &Block{Version: BlockVersionRounds, Height: 2, Prev: b1.Hash(), Entries: []ports.Entry{entry(2)}}
	commitRounds(b2, []*hybridsig.PrivateKey{r2, r1, x}, 0, ports.Hash{})
	if err := c.Append(*b2); err != nil {
		t.Fatalf("era3World boundary: %v", err)
	}
	if !c.era3LockedIn || c.era3Height != 4 {
		t.Fatalf("era3World: era-3 did not lock at H_era3=4 (lockedIn=%v H_era3=%d)", c.era3LockedIn, c.era3Height)
	}
	return c
}

// era3Probes builds the two version-boundary probes on era3World, straddling era3Height.
// - era3LockedIn: a v2 block AT/ABOVE era3Height. Full → reject (v4 required); a snapshot
// That lost era3LockedIn (→ false) makes era3Active false → the v2 block is accepted.
// - era3Height: a v2 block BELOW era3Height. Full → accept; a snapshot that lost era3Height
// (→ 0) makes era3Active = era3LockedIn && h>=0 fire at every height → the v2 block is
// rejected. The flip runs the OPPOSITE way, so the two fields are each a sole discriminator.
func era3Probes(c *Chain) (probe, probe) {
	eh := c.era3Height
	v2At := func(h uint64) *Block {
		return &Block{Version: BlockVersionRounds, Height: h, Prev: ports.Hash{}, Entries: []ports.Entry{entry(byte(h))}}
	}
	past := v2At(eh + 1)
	lockedInProbe := probe{
		name: "a v2 block at/above H_era3 must be rejected (v4 required); a snapshot that lost " +
			"era3LockedIn treats era-3 as never activated (ErrEra3VersionRequired → accept)",
		detect: []string{"era3LockedIn"},
		ask:    func(c *Chain) string { return era3VersionVerdict(c, past) },
	}
	pre := v2At(eh - 1)
	heightProbe := probe{
		name: "a v2 block BELOW H_era3 must be accepted; a snapshot that lost era3Height " +
			"collapses H_era3 to 0, activating era-3 early (accept → ErrEra3VersionRequired)",
		detect: []string{"era3Height"},
		ask:    func(c *Chain) string { return era3VersionVerdict(c, pre) },
	}
	return lockedInProbe, heightProbe
}

// era4World (era4LockedIn, era4Height) — the era-4 (v5) activation lock-in world (step
// 4d), the exact mirror of era3World one era up. The three members signal
// regVersion >= BlockVersionWitnessable (v5), so BOTH the era-3 tally (>= 4, cleared
// because a v5 signaller is also v4-ready) AND the era-4 tally (>= 5) lock in at the same
// boundary: era3LockedIn AND era4LockedIn set, era3Height == era4Height = 2 + EpochBlocks
// = 4. The two probes present a v4 block straddling era4Height and read the era-4
// version-boundary verdict (a v4 block is >= the era-3 minimum, so era3's rule accepts it;
// only era4's rule discriminates), which flips on the loss of either era-4 field.
func era4World(t *testing.T) *Chain {
	t.Helper()
	const w = int64(2) << 20
	r1, r2, x := key(70501), key(70502), key(70503)
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		EpochBlocks: 2, MatureValidators: 2, BondTTLBlocks: 40}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondRegFull(r1, ports.HashBytes(pubOf(r1)), w, ports.Hash{}, BlockVersionWitnessable, 0),
		bondRegFull(r2, ports.HashBytes(pubOf(r2)), w, ports.Hash{}, BlockVersionWitnessable, 0),
		bondRegFull(x, ports.HashBytes(pubOf(x)), w, ports.Hash{}, BlockVersionWitnessable, 0),
	}
	Sign(g, r1)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("era4World genesis: %v", err)
	}
	// Heights 1 and 2 mirror era3World: at the boundary (height 2) maturity latches and
	// rotateEpoch's era-3 AND era-4 tallies both lock (all three ready v5). The commit
	// blocks are v2 — below both activation heights (era{3,4}Height = 4), so no boundary
	// rule fires on them.
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(1)}}
	commitRounds(b1, []*hybridsig.PrivateKey{r1, r2, x}, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("era4World height 1: %v", err)
	}
	b2 := &Block{Version: BlockVersionRounds, Height: 2, Prev: b1.Hash(), Entries: []ports.Entry{entry(2)}}
	commitRounds(b2, []*hybridsig.PrivateKey{r2, r1, x}, 0, ports.Hash{})
	if err := c.Append(*b2); err != nil {
		t.Fatalf("era4World boundary: %v", err)
	}
	if !c.era4LockedIn || c.era4Height != 4 {
		t.Fatalf("era4World: era-4 did not lock at H_era4=4 (lockedIn=%v H_era4=%d)", c.era4LockedIn, c.era4Height)
	}
	// era-3 must have locked at the SAME boundary (v5 signaller ⇒ v4-ready), the layering
	// invariant H_era4 >= H_era3 in a form the probe relies on.
	if !c.era3LockedIn || c.era3Height != 4 {
		t.Fatalf("era4World: era-3 must lock alongside era-4 (v5 ⇒ v4-ready); got lockedIn=%v H_era3=%d",
			c.era3LockedIn, c.era3Height)
	}
	return c
}

// era4Probes builds the two version-boundary probes on era4World, straddling era4Height.
// The probed block is v4 (BlockVersionStateRoot), which satisfies era-3's boundary rule at
// every height, so ONLY era-4's rule can flip the verdict — that is what isolates the two
// era-4 fields as sole discriminators.
// - era4LockedIn: a v4 block AT/ABOVE era4Height. Full → reject (v5 required); a snapshot
// That lost era4LockedIn (→ false) makes era4Active false → the v4 block is accepted.
// - era4Height: a v4 block BELOW era4Height. Full → accept; a snapshot that lost era4Height
// (→ 0) makes era4Active = era4LockedIn && h>=0 fire at every height → the v4 block is
// rejected. The flip runs the OPPOSITE way, so the two fields are each a sole discriminator.
func era4Probes(c *Chain) (probe, probe) {
	eh := c.era4Height
	v4At := func(h uint64) *Block {
		return &Block{Version: BlockVersionStateRoot, Height: h, Prev: ports.Hash{}, Entries: []ports.Entry{entry(byte(h))}}
	}
	past := v4At(eh + 1)
	lockedInProbe := probe{
		name: "a v4 block at/above H_era4 must be rejected (v5 required); a snapshot that lost " +
			"era4LockedIn treats era-4 as never activated (ErrEra4VersionRequired → accept)",
		detect: []string{"era4LockedIn"},
		ask:    func(c *Chain) string { return era4VersionVerdict(c, past) },
	}
	pre := v4At(eh - 1)
	heightProbe := probe{
		name: "a v4 block BELOW H_era4 must be accepted; a snapshot that lost era4Height " +
			"collapses H_era4 to 0, activating era-4 early (accept → ErrEra4VersionRequired)",
		detect: []string{"era4Height"},
		ask:    func(c *Chain) string { return era4VersionVerdict(c, pre) },
	}
	return lockedInProbe, heightProbe
}

// bondRegHeightWorld (bondRegHeight) — the SOLE-DISCRIMINATOR world for bondRegHeight.
// The gate is armed by genesis config (RegGateActivationHeight, chain.go),
// NOT by the maturity lock-in (gateLockedIn). That is what makes bondRegHeight the only
// committed field whose omission flips this world's probe: gateLockedIn is unset and
// gateHeight is 0, so ablating either does nothing (regGateActive takes the
// RegGateActivationHeight branch, chain.go). No epochs, no anchors, no frozen set —
// a minimal trusted-fleet launch chain (the exact deployment mode
// RegGateActivationHeight exists for, chain.go). This is per-world genesis config on
// a throwaway chain selecting the regime; the R-rule itself is untouched (STOP boundary).
//
// x re-registers its own root at height 1 → bondRegHeight[x]=1. R=10 (BondTTLBlocks=40). The
// probed block is a within-R re-reg for x PAST the activation boundary. Full →
// bondRegHeight[x]=1, (h-1) < R, epochs disabled so restoresHeldStanding is false → the R-rule
// fires → ErrRegGate. A snapshot that lost bondRegHeight reads regH,ok=false → the rule never
// fires → the reg falls to validateBondRegWindow, which accepts → a reg-flood identity
// admitted. See.
func bondRegHeightWorld(t *testing.T) *Chain {
	t.Helper()
	const w = int64(2) << 20
	prop, x := key(72001), key(72002)
	// Activation boundary at height 2: the R-rule governs every block of height > 2,
	// with no readiness signalling (the pre-latch genesis-declared mode).
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		BondTTLBlocks: 40, RegGateActivationHeight: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondRegFull(prop, ports.HashBytes(pubOf(prop)), w, ports.Hash{}, BlockVersionRegGate, 0),
		bondRegFull(x, ports.HashBytes(pubOf(x)), w, ports.Hash{}, BlockVersionRegGate, 0),
	}
	Sign(g, prop)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("bondRegHeightWorld genesis: %v", err)
	}
	// Height 1: x re-registers its OWN root → bondRegHeight[x]=1. Height 1 ≤ boundary,
	// so this reg is old-rules valid (the gate is strictly-greater-than, chain.go).
	// Era-1 (legacy) block: this world exercises the version-independent R-rule path
	// (validateBondRegs), not the round certificate.
	rootX := ports.HashBytes(pubOf(x))
	b1 := &Block{Version: 1, Height: 1, Prev: g.Hash(),
		Entries:  []ports.Entry{entry(1)},
		BondRegs: []BondReg{bondRegFull(x, rootX, w, g.Hash(), BlockVersionRegGate, 0)}}
	Sign(b1, prop)
	b1.Atts = []Attestation{Attest(b1, x)}
	if err := c.Append(*b1); err != nil {
		t.Fatalf("bondRegHeightWorld height 1: %v", err)
	}
	if c.gateLockedIn {
		t.Fatalf("bondRegHeightWorld: gateLockedIn must be UNSET (gate armed by "+
			"RegGateActivationHeight, not the latch) — got gateLockedIn=%v gateHeight=%d",
			c.gateLockedIn, c.gateHeight)
	}
	if _, ok := c.bondRegHeight[idOf(x)]; !ok {
		t.Fatalf("bondRegHeightWorld: bondRegHeight[x] not recorded — the field the probe ablates")
	}
	return c
}

// bondRegHeightProbe drives the R-rule against a within-R re-reg PAST the genesis
// activation boundary. In bondRegHeightWorld this is the SOLE committed-field
// discriminator: gateLockedIn is unset and gateHeight is 0, so the flip is carried by
// bondRegHeight alone (chain.go reads regH,ok:= c.bondRegHeight[id]). Its RED is
// the real ErrRegGate rejection, not a panic — a lost bondRegHeight makes the rule
// silently skip and admit a reg-flood identity, a C1/ storm the field prevents.
func bondRegHeightProbe(c *Chain) probe {
	x := key(72002)
	rootX := ports.HashBytes(pubOf(x))
	// A within-R re-reg PAST the activation boundary (height 3 > RegGateActivationHeight=2;
	// 3-1=2 < R=10). Full → ErrRegGate; bondRegHeight-dropped → accept. regVerdict calls
	// validateBondRegs directly (chain.go), which reads b.Height only — the block
	// version is irrelevant on this path (mirrors the set-valued ValidateEntry probes).
	past := &Block{Version: 1, Height: 3, Prev: ports.Hash{},
		BondRegs: []BondReg{bondRegFull(x, rootX, twoMiB, ports.Hash{}, BlockVersionRegGate, 0)}}
	return probe{
		name: "a within-R re-registration past the genesis activation boundary must be rejected on " +
			"the last-reg height; a snapshot that lost bondRegHeight cannot fire the  R-rule (ErrRegGate → accept)",
		detect: []string{"bondRegHeight"},
		ask:    func(c *Chain) string { return regVerdict(c, past) },
	}
}

// regVersionWorld (regVersion). regVersion is read at exactly ONE verdict-relevant
// site: rotateEpoch's lock-in tally (chain.go). It feeds no Validate path,
// so its leave-one-out flip must let rotateEpoch RUN on the snapshot replica. The
// world stops ONE block short of the boundary: everMature not yet latched, gate not
// yet locked, three ready members carrying regVersion. The probe applies the
// boundary block (a mutating probe), which trips the latch and runs the tally.
func regVersionWorld(t *testing.T) *Chain {
	t.Helper()
	const w = int64(2) << 20
	r1, r2, x := key(71001), key(71002), key(71003)
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		EpochBlocks: 2, MatureValidators: 2, BondTTLBlocks: 40}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondRegFull(r1, ports.HashBytes(pubOf(r1)), w, ports.Hash{}, BlockVersionRegGate, 0),
		bondRegFull(r2, ports.HashBytes(pubOf(r2)), w, ports.Hash{}, BlockVersionRegGate, 0),
		bondRegFull(x, ports.HashBytes(pubOf(x)), w, ports.Hash{}, BlockVersionRegGate, 0),
	}
	Sign(g, r1)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("regVersionWorld genesis: %v", err)
	}
	// Height 1 only (r1 proposes → seen={r2,x}); the boundary is deferred to the probe.
	rootX := ports.HashBytes(pubOf(x))
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(),
		Entries:  []ports.Entry{entry(1)},
		BondRegs: []BondReg{bondRegFull(x, rootX, w, g.Hash(), BlockVersionRegGate, 0)}}
	commitRounds(b1, []*hybridsig.PrivateKey{r1, r2, x}, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("regVersionWorld height 1: %v", err)
	}
	if c.gateLockedIn || c.everMature {
		t.Fatalf("regVersionWorld: expected pre-latch pre-lock snapshot, got everMature=%v gateLockedIn=%v",
			c.everMature, c.gateLockedIn)
	}
	return c
}

func regVersionProbe() probe {
	r1, r2, x := key(71001), key(71002), key(71003)
	rootX := ports.HashBytes(pubOf(x))
	// The boundary block at height 2: r2 proposes, r1+x attest, so apply sees the
	// third distinct attester (r1) → the maturity latch trips and rotateEpoch(2)
	// runs the tally over the frozen set's regVersion. gateHeight would be 2+2=4.
	boundary := func() Block {
		b := &Block{Version: BlockVersionRounds, Height: 2, Prev: ports.Hash{},
			Entries: []ports.Entry{entry(2)}}
		Sign(b, r2)
		b.Atts = []Attestation{Attest(b, r1), Attest(b, x)}
		return *b
	}
	// A within-R re-reg for x at height 5 (past the would-be gateHeight 4; 5-1=4 < R).
	reg := &Block{Version: BlockVersionRounds, Height: 5, Prev: ports.Hash{},
		BondRegs: []BondReg{bondRegFull(x, rootX, twoMiB, ports.Hash{}, BlockVersionRegGate, 0)}}
	return probe{
		name: "regVersion carries the readiness super-quorum: applying the boundary must " +
			"lock the gate so a within-R reg is rejected; a snapshot that lost regVersion tallies " +
			"zero ready weight, never locks, and accepts the reg (ErrRegGate → accept)",
		detect:  []string{"regVersion"},
		mutates: true, // it applys the boundary block; runs against throwaway replicas
		ask: func(c *Chain) string {
			c.apply(boundary())
			return regVerdict(c, reg)
		},
	}
}

// domainWorld (bondDomain). bondDomain is NOT metric-only: it feeds matureNow through
// the A-axis Nakamoto coefficient (C2Metric → MatureCoefficient), and matureNow gates
// the maturity LATCH (chain.go) and thereby the launch-anchor shed. The world
// latches nothing yet (everMature false), holds four anchors plus six equal real
// bonds, and its built bondDomain merges every real bond into ONE declared domain — so
// with domains carried, matureNow is FALSE (one address-diverse group), but with
// bondDomain DROPPED the bonds count as independent groups and matureNow rises TRUE.
// The probe applies a block (a mutating probe): full stays immature so the anchors
// keep eligibility and an anchor-only commit is ACCEPTED; a bondDomain-dropped replica
// matures, latches everMature, sheds the anchors, and REJECTS the same commit.
func domainWorld(t *testing.T) (*Chain, *Block, Block) {
	t.Helper()
	anchorKeys := make([]*hybridsig.PrivateKey, 4)
	anchors := map[ports.NodeID]bool{}
	for i := range anchorKeys {
		anchorKeys[i] = key(int64(44000 + i))
		anchors[idOf(anchorKeys[i])] = true
	}
	realKeys := make([]*hybridsig.PrivateKey, 6)
	for i := range realKeys {
		realKeys[i] = key(int64(44100 + i))
	}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		Anchors: anchors, AnchorQuorum: 1, MatureValidators: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, anchorKeys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("domainWorld genesis: %v", err)
	}
	// Bake the regime a snapshot would carry: six equal real bonds, all SEEN, all in
	// one shared declared domain, everMature not yet latched.
	bonded := map[ports.NodeID]int64{}
	domain := map[ports.NodeID]uint64{}
	seen := map[ports.NodeID]bool{}
	for _, k := range realKeys {
		bonded[idOf(k)] = 2 << 20
		domain[idOf(k)] = 0x99 // one shared domain → coefficient capped at one group
		seen[idOf(k)] = true
	}
	setField(c, "bonded", bonded)
	setField(c, "bondDomain", domain)
	setField(c, "validatorsSeen", seen)

	// The anchor-only probe block: proposer + two anchor attesters (clears the
	// count floor while the anchors are eligible), zero real bond behind it.
	pb := &Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(9)}}
	Sign(pb, anchorKeys[0])
	pb.Atts = []Attestation{Attest(pb, anchorKeys[1]), Attest(pb, anchorKeys[2])}

	// The apply-block that re-evaluates Mature (a trivial committed
	// block).
	trigger := Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(5)}}
	return c, pb, trigger
}

func domainProbe(anchorBlock *Block, trigger Block) probe {
	return probe{
		name: "declared bondDomain is load-bearing via the maturity latch: with domains merged the " +
			"network stays immature and an anchor-only commit is accepted; a snapshot that lost " +
			"bondDomain counts the bonds as independent, matures, sheds the anchors, and rejects it",
		detect:  []string{"bondDomain"},
		mutates: true, // it applys the trigger block; runs against throwaway replicas
		ask: func(c *Chain) string {
			c.apply(trigger)
			return quorumVerdict(c, anchorBlock)
		},
	}
}

// validatorsSeenWorld (validatorsSeen). validatorsSeen is NOT legacy-only: in the
// OBJECTIVE regime C2Metric enumerates it (chain.go) to build the participating
// bonded set the Nakamoto coefficient is computed over, and MatureCoefficient →
// matureNow (the objective branch, chain.go) gates the maturity LATCH
// (chain.go) and thereby the launch-anchor shed. It is the SAME verdict path
// bondDomain rides in domainWorld. The world holds four anchors plus six equal real
// bonds each in a DISTINCT declared domain, all SEEN, everMature not yet latched. With
// validatorsSeen carried, C2Metric counts six bonds across six domains → NakamotoDomains
// = NakamotoBonds = 3 (6 MiB > the 4 MiB ⅓-threshold at the third) → MatureCoefficient =
// 3 ≥ MatureValidators = 2 → matureNow TRUE. With validatorsSeen DROPPED (empty), the
// C2Metric loop iterates zero times → total == 0 → coefficient 0 → matureNow FALSE. The
// probe applies a block (mutating): full matures, latches everMature, sheds the anchors,
// and REJECTS an anchor-only commit; a validatorsSeen-dropped replica stays immature so
// the anchors keep eligibility and the same commit is ACCEPTED. The flip changes which
// identities are ADMITTED (the anchors), never how any weight/count is summed.
func validatorsSeenWorld(t *testing.T) (*Chain, *Block, Block) {
	t.Helper()
	anchorKeys := make([]*hybridsig.PrivateKey, 4)
	anchors := map[ports.NodeID]bool{}
	for i := range anchorKeys {
		anchorKeys[i] = key(int64(45000 + i))
		anchors[idOf(anchorKeys[i])] = true
	}
	realKeys := make([]*hybridsig.PrivateKey, 6)
	for i := range realKeys {
		realKeys[i] = key(int64(45100 + i))
	}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		Anchors: anchors, AnchorQuorum: 1, MatureValidators: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, anchorKeys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("validatorsSeenWorld genesis: %v", err)
	}
	// Bake the regime a snapshot would carry: six equal real bonds, each in a DISTINCT
	// declared domain, all SEEN, everMature not yet latched. Distinct domains make the
	// coefficient clear MatureValidators — so validatorsSeen (the enumeration) is the ONLY
	// variable between mature and immature.
	bonded := map[ports.NodeID]int64{}
	domain := map[ports.NodeID]uint64{}
	seen := map[ports.NodeID]bool{}
	for i, k := range realKeys {
		bonded[idOf(k)] = 2 << 20
		domain[idOf(k)] = uint64(0x100 + i) // distinct domain per bond → six groups
		seen[idOf(k)] = true
	}
	setField(c, "bonded", bonded)
	setField(c, "bondDomain", domain)
	setField(c, "validatorsSeen", seen)
	if c.everMature {
		t.Fatalf("validatorsSeenWorld: everMature latched at construction, want pre-latch")
	}
	if !c.matureNow() {
		t.Fatalf("validatorsSeenWorld: want matureNow with validatorsSeen carried (coeff=%d)",
			c.MatureCoefficient())
	}

	// The anchor-only probe block: proposer + two anchor attesters (clears the count
	// floor while the anchors are eligible), zero real bond behind it.
	pb := &Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(9)}}
	Sign(pb, anchorKeys[0])
	pb.Atts = []Attestation{Attest(pb, anchorKeys[1]), Attest(pb, anchorKeys[2])}

	// The apply-block that re-evaluates Mature (a trivial committed
	// block).
	trigger := Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(5)}}
	return c, pb, trigger
}

func validatorsSeenProbe(anchorBlock *Block, trigger Block) probe {
	return probe{
		name: "validatorsSeen is load-bearing via the maturity latch (objective C2Metric, not " +
			"legacy-only): with it carried the network matures, sheds the anchors, and rejects an " +
			"anchor-only commit; a snapshot that lost validatorsSeen enumerates zero participants, " +
			"stays immature, keeps the anchors, and accepts it (ErrNoQuorum → accept)",
		detect:  []string{"validatorsSeen"},
		mutates: true, // it applys the trigger block; runs against throwaway replicas
		ask: func(c *Chain) string {
			c.apply(trigger)
			return quorumVerdict(c, anchorBlock)
		},
	}
}

// provenDisplaceWorld (bondRootProven) — the SOLE-DISCRIMINATOR world for bondRootProven,
// discharging the shadowedProbes debt entry per 2026-08-28 Q4. A PROVEN owner (keys[1], its
// height-1 reg went through validateBondRegs so proven:= b.Height>0 sets
// bondRootProven[root]=true) holds `root`. The probe then applies a PROVEN challenger (keys[2])
// registering the SAME root. This isolates bondRootProven from bondRootOwner: bondRootOwner is
// carried on BOTH the full and ablated replicas, so the flip is carried by bondRootProven
// ALONE.
//
// Full snapshot: the displacement guard (chain.go) is !(proven && !bondRootProven[root]) =
// !(true && !true) = true → continue → the challenger earns nothing (proven-vs-proven, F1 holds).
// bondRootProven-dropped snapshot: !(true && !false) = false → the guard does NOT continue →
// delete(bonded, owner) strips the true owner and the challenger is credited. The verdict flips on
// bondRootProven alone. This is the "proof beats declaration" G3 rule (chain.go) OBSERVED,
// not modified (STOP boundary). See.
//
// It returns the replay-booted chain, the owned root, the challenger keys, and the prev hash the
// challenger reg is bound to.
func provenDisplaceWorld(t *testing.T) (*Chain, ports.Hash, []*hybridsig.PrivateKey, ports.Hash) {
	t.Helper()
	c, keys, g := roundsWorld(t)

	// Height 1: keys[1] proves its OWN root (bondReg derives Root from the public key). Because
	// b.Height>0, apply sets bondRootProven[root]=true — a PROVEN owner, not a genesis
	// declarant.
	ownedRoot := ports.HashBytes(keys[1].Public())
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(),
		Entries: []ports.Entry{entry(9)}}
	b1.BondRegs = append(b1.BondRegs, bondReg(keys[1], twoMiB, g.Hash()))
	commitRounds(b1, keys, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("provenDisplaceWorld height 1: %v", err)
	}
	if !c.bondRootProven[ownedRoot] {
		t.Fatalf("provenDisplaceWorld: bondRootProven[root] not set — the field the probe ablates")
	}
	if c.bondRootOwner[ownedRoot] != idOf(keys[1]) {
		t.Fatalf("provenDisplaceWorld: bondRootOwner[root] != keys[1] — owner must be held constant")
	}
	return c, ownedRoot, keys, b1.Hash()
}

// provenDisplaceProbe applies a PROVEN challenger (keys[2]) claiming the already-proven-owned
// root. It is the sole discriminator for bondRootProven: bondRootOwner is present on both the
// full and ablated replicas, so ONLY dropping bondRootProven flips the displacement verdict. Its
// RED is a real verdict flip (proven-owner-held → displaced-the-proven-owner), not a panic.
func provenDisplaceProbe(ownedRoot ports.Hash, keys []*hybridsig.PrivateKey, prev ports.Hash) probe {
	return probe{
		name:    "a proven bond-root owner cannot be displaced by a later proven claim (owner-held world)",
		detect:  []string{"bondRootProven"},
		mutates: true, // it applys a challenger block; runs against throwaway replicas
		ask: func(c *Chain) string {
			challenger := idOf(keys[2])
			b := Block{Version: BlockVersionRounds, Height: 2, Prev: prev}
			b.BondRegs = append(b.BondRegs, bondRegAt(keys[2], ownedRoot, twoMiB, prev))
			c.apply(b)
			if _, ok := c.bonded[challenger]; ok {
				return "displaced-the-proven-owner"
			}
			return "proven-owner-held"
		},
	}
}

// restoreOwnerWorld (bondRootOwner) — the SOLE-DISCRIMINATOR world for bondRootOwner, discharging
// the shadowedProbes debt entry per Q4. It exploits the coupling ASYMMETRY named here:
// bondRootOwner feeds TWO predicates — displacement (chain.go) AND restoresHeldStanding
// (chain.go, the R-rule exemption) — while bondRootProven feeds only displacement. This
// world drives restoresHeldStanding, which reads bondRootOwner and NEVER bondRootProven, so
// bondRootProven cannot shadow the flip.
//
// The R-rule (chain.go) fires iff regGateActive(h) && (h-regH < R) &&
// !restoresHeldStanding(id, root). restoresHeldStanding (chain.go) returns true iff a mature
// epoch AND bondRootOwner[root]==id AND bonded[id]<MinBond (LAPSED) AND id in epochSet. The gate is
// armed by RegGateActivationHeight (per-world genesis config, chain.go), NOT the latch — so
// gateLockedIn is unset and gateHeight is 0, and dropping either does nothing to regGateActive.
//
// x freezes into epochSet at genesis, re-registers its OWN root at height 1 (bondRegHeight[x]=1),
// then its LIVE bonded[x] is set below MinBond (a lapse) via setField. Full snapshot: a within-R
// re-reg for x on its OWN root past the boundary is EXEMPTED (restoresHeldStanding true) → accept.
// bondRootOwner-dropped snapshot: bondRootOwner[rootX] != x → restoresHeldStanding false → the
// R-rule fires → ErrRegGate. bondRootProven-dropped: no effect (never read here). This OBSERVES the
// R-rule and its exemption; neither is modified (STOP boundary).
func restoreOwnerWorld(t *testing.T) *Chain {
	t.Helper()
	const w = int64(2) << 20
	prop, x := key(73001), key(73002)
	// Two members so epochs freeze a set; RegGateActivationHeight arms the gate independent of
	// the latch. MatureValidators is UNSET so Mature holds trivially (chain.go) and
	// everMature latches at genesis — the same construction matureEpochWorld uses — so
	// rotateEpoch at the height-2 boundary freezes {prop,x} into epochSet (rotateEpoch only
	// freezes once everMature, chain.go). EpochBlocks=2 puts that boundary at height 2.
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true,
		EpochBlocks: 2, BondTTLBlocks: 40, RegGateActivationHeight: 1}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	g.BondRegs = []BondReg{
		bondRegFull(prop, ports.HashBytes(pubOf(prop)), w, ports.Hash{}, BlockVersionRegGate, 0),
		bondRegFull(x, ports.HashBytes(pubOf(x)), w, ports.Hash{}, BlockVersionRegGate, 0),
	}
	Sign(g, prop)
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("restoreOwnerWorld genesis: %v", err)
	}
	// Height 1: x re-registers its OWN root → bondRegHeight[x]=1, bondRootOwner[rootX]=x.
	rootX := ports.HashBytes(pubOf(x))
	b1 := &Block{Version: BlockVersionRounds, Height: 1, Prev: g.Hash(),
		Entries:  []ports.Entry{entry(1)},
		BondRegs: []BondReg{bondRegFull(x, rootX, w, g.Hash(), BlockVersionRegGate, 0)}}
	commitRounds(b1, []*hybridsig.PrivateKey{prop, x}, 0, ports.Hash{})
	if err := c.Append(*b1); err != nil {
		t.Fatalf("restoreOwnerWorld height 1: %v", err)
	}
	// Height 2: the epoch boundary. prop proposes, x attests → the maturity latch trips and
	// rotateEpoch(2) freezes {prop,x} into epochSet.
	b2 := &Block{Version: BlockVersionRounds, Height: 2, Prev: b1.Hash(),
		Entries: []ports.Entry{entry(2)}}
	commitRounds(b2, []*hybridsig.PrivateKey{prop, x}, 0, ports.Hash{})
	if err := c.Append(*b2); err != nil {
		t.Fatalf("restoreOwnerWorld boundary: %v", err)
	}
	if !c.matureEpoch {
		t.Fatalf("restoreOwnerWorld: matureEpoch did not set (epochSet=%d)", len(c.epochSet))
	}
	if _, seated := c.epochSet[idOf(x)]; !seated {
		t.Fatalf("restoreOwnerWorld: x not seated in epochSet — restoresHeldStanding needs it")
	}
	if c.bondRootOwner[rootX] != idOf(x) {
		t.Fatalf("restoreOwnerWorld: bondRootOwner[rootX] != x — the field the probe ablates")
	}
	// Realize the LAPSE: x's live standing has dropped below MinBond (it released its plot and did
	// not renew in time). restoresHeldStanding requires bonded[id] < MinBond, so a still-bonded x
	// would fall through to the storm-protection path. epochSet still seats x for this epoch.
	live := map[ports.NodeID]int64{idOf(prop): w}
	setField(c, "bonded", live)
	if c.bonded[idOf(x)] >= cfg.MinBond {
		t.Fatalf("restoreOwnerWorld: x must be LAPSED (bonded<MinBond) for restoresHeldStanding")
	}
	return c
}

// restoreOwnerProbe drives a within-R re-registration for x on its OWN root past the genesis
// activation boundary in a mature epoch. It is the SOLE discriminator for bondRootOwner: the
// R-rule exemption restoresHeldStanding reads bondRootOwner (chain.go) and NOT
// bondRootProven, so dropping bondRootOwner flips accept→ErrRegGate while dropping bondRootProven
// does nothing. Its RED is the real ErrRegGate rejection, not a panic. It detects ONLY
// bondRootOwner (bondRegHeight, which the R-rule also reads, has its own world; keeping detect
// narrow keeps this probe's unique credit to bondRootOwner).
func restoreOwnerProbe(c *Chain) probe {
	x := key(73002)
	rootX := ports.HashBytes(pubOf(x))
	// A within-R re-reg for x PAST the activation boundary: height 3 > RegGateActivationHeight=1,
	// and 3-1=2 < R=10. Full → restoresHeldStanding exempts → accept; bondRootOwner-dropped →
	// exemption fails → ErrRegGate.
	past := &Block{Version: 1, Height: 3, Prev: ports.Hash{},
		BondRegs: []BondReg{bondRegFull(x, rootX, twoMiB, ports.Hash{}, BlockVersionRegGate, 0)}}
	return probe{
		name: "a lapsed frozen-epoch member re-proving its OWN root within R must be EXEMPTED from the " +
			"gate; a snapshot that lost bondRootOwner cannot match restoresHeldStanding and " +
			"wrongly rejects the restore (accept → ErrRegGate)",
		detect: []string{"bondRootOwner"},
		ask:    func(c *Chain) string { return regVerdict(c, past) },
	}
}

// weightBytesWorld is the era-3 freeze gate: a mature epoch whose FROZEN
// per-member weights are UNEQUAL, and a block whose support coalition clears the
// COUNT floor but whose verdict is carried by the ⅔-WEIGHT predicate. It is the
// discriminator the membership probes cannot reach.
//
// Four members freeze into epochSet at genesis; the bond size IS the frozen weight
// (liveQualifiedSet → rotateEpoch). Weights are UNEQUAL by design: proposer keys[0]
// and one attester keys[1] hold 5 MiB each; the two silent members keys[2]/keys[3]
// hold 1 MiB each. total = 12 MiB, support = proposer+attester = 10 MiB, so
// 3·10 > 2·12 — the ⅔-weight predicate PASSES on the true weights (ACCEPT). Quorum=1,
// seen={keys[1]} clears the count floor honestly (RequiredQuorum returns Quorum in a
// mature epoch, chain.go — the weight rule carries the Byzantine bar), so the
// verdict is carried by requireEpochWeightQuorum, not the count floor.
//
// The ablation is NOT map-omission (that empties membership → the count-floor flip the
// membership probes already own). It FLATTENS the weight bytes to a constant, membership
// intact: support/total collapses to |coalition|/|members| = 2/4 = ½ for ANY constant, so
// 3·support ≤ 2·total → ErrNoQuorumWeight. A validator that lost the true per-member
// weights and knew only membership cannot reproduce the ⅔ verdict — the weight bytes proven
// load-bearing. See.
func weightBytesWorld(t *testing.T) (*Chain, *Block) {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	for i := range keys {
		keys[i] = key(int64(33000 + i))
	}
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, EpochBlocks: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)

	// Unequal frozen weights: the coalition (proposer keys[0] + attester keys[1]) holds
	// 5+5 MiB; the silent members keys[2]/keys[3] hold 1 MiB each. All ≥ MinBond so all
	// freeze into epochSet. The bond amount becomes the frozen weight.
	weights := []int64{5 << 20, 5 << 20, 1 << 20, 1 << 20}
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for i, k := range keys {
		g.BondRegs = append(g.BondRegs, bondReg(k, weights[i], ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("weightBytesWorld genesis: %v", err)
	}

	// The probed block: proposer keys[0] (5 MiB), a single attester keys[1] (5 MiB).
	// support = 10 MiB of 12 MiB total → 3·10=30 > 2·12=24 → weight predicate ACCEPTS.
	// The silent whales keys[2]/keys[3] do NOT attest — the coalition carries ⅔ only
	// because its TRUE weight is concentrated, not by head count.
	b := &Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{entry(33)}}
	Sign(b, keys[0])
	b.Atts = []Attestation{Attest(b, keys[1])}
	return c, b
}

// flattenWeights returns a copy of epochSet with identical membership but every weight
// set to the same constant — the "blinded weight bytes" ablation. This is the defect a
// snapshot-booted node exhibits if it carried WHICH members are frozen but not HOW MUCH
// each is bonded: it can reproduce membership but not the ⅔-weight verdict.
func flattenWeights(src map[ports.NodeID]int64, k int64) map[ports.NodeID]int64 {
	out := make(map[ports.NodeID]int64, len(src))
	for id := range src {
		out[id] = k
	}
	return out
}

// TestEpochWeightBytesAreLoadBearing is the era-3 freeze gate: the committed per-member
// WEIGHT bytes of epochSet — not merely its membership — must flip a finality verdict.
// The membership probes prove omission empties frozen membership and rejects via the
// COUNT floor (ErrNoQuorum); they would still pass if epochSet stored membership with all
// weights set to a constant. This probe closes that: with membership held fixed and the
// weights flattened to a constant, the verdict must flip via the WEIGHT predicate
// (ErrNoQuorumWeight). A validator that committed the true weights accepts; one that lost
// them (flattened) rejects a block the network finalized — the weight bytes are
// load-bearing in the committed root.
func TestEpochWeightBytesAreLoadBearing(t *testing.T) {
	c, b := weightBytesWorld(t)

	// Full: the true unequal weights. The coalition holds >⅔ by real weight → ACCEPT.
	full := snapshotBoot(c)
	if got := quorumVerdict(full, b); got != "accept" {
		t.Fatalf("full (true weights): want accept, got %s — the coalition should clear "+
			"the ⅔-weight predicate on its real weight", got)
	}

	// Ablated: membership intact, weights flattened to a constant (MinBond). support/total
	// collapses to 2/4 = ½ < ⅔ → the WEIGHT predicate rejects. The count floor is
	// untouched (same membership → same seen), so this is unambiguously the weight rule.
	ablated := snapshotBoot(c)
	setField(ablated, "epochSet", flattenWeights(c.epochSet, c.cfg.MinBond))

	// Assert the RED reason is the weight predicate specifically, not the count floor or a
	// panic. quorumVerdict collapses errors to "reject"; call the predicate path directly
	// so the discriminator is named.
	seen, err := ablated.collectQuorumSigs(b, b.Atts, PhaseLegacy, 0)
	if err != nil {
		t.Fatalf("ablated collectQuorumSigs errored (%v) — membership must survive the "+
			"weight-flatten ablation; only the weight bytes change", err)
	}
	stackErr := ablated.requireQuorumStack(b, seen)
	if !errors.Is(stackErr, ErrNoQuorumWeight) {
		t.Fatalf("ablated: want ErrNoQuorumWeight (the weight predicate is the discriminator), "+
			"got %v (len(seen)=%d). If this is ErrNoQuorum the flip is membership/count, not "+
			"the weight bytes — the gap this probe exists to close.", stackErr, len(seen))
	}
	t.Logf("[weight-bytes] epochSet weights: full=accept ablated=reject via %v "+
		"(seen=%d clears the count floor; the ⅔-weight predicate is the discriminator)",
		ErrNoQuorumWeight, len(seen))
}

// bondedWeightBytesWorld is the era-3 freeze gate's SIBLING for `bonded`: a DE-MATURED
// objective world whose LIVE per-member `bonded` weights are UNEQUAL, and a block whose
// support coalition clears the COUNT floor but whose verdict is carried by the
// ⅔-of-live-bonded WEIGHT predicate (requireDeMatureSuperQuorum, chain.go). It is
// the discriminator the everMature path-entry probe (deMatureWorld) cannot reach — that
// probe flips on the everMature BOOL (whether the bar APPLIES), never on how the ⅔ is
// summed.
//
// The regime: everMature LATCHES (ramp of four equal bonds, MatureValidators=2), then live
// `bonded` is reset to UNEQUAL weights and one SHARED declared domain is realized so
// MatureCoefficient (=NakamotoDomains=1) drops below MatureValidators → !matureNow, so the
// de-mature super-quorum is the gate. Epochs DISABLED and NO anchors, so
// requireEpochWeightQuorum never fires and launchAnchor is false — qualification reads
// bonded[id] >= MinBond directly (attesterQualifiedAt, chain.go).
//
// WHY THE DOMAIN AXIS, not weight concentration, holds !matureNow: matureNow itself reads
// bonded weights, so flattening the weights would re-inflate the coefficient and flip the
// path-entry gate — coupling the weight-bytes ablation with the gate. A shared domain
// collapses NakamotoDomains to 1 for ANY weight distribution (flat or unequal), so the gate
// is invariant under the flatten and the ONLY discriminator left is the ⅔-weight rule.
//
// THE ONE SEAM THAT DIFFERS FROM weightBytesWorld — the count floor. In a mature EPOCH
// RequiredQuorum returns 0, so a small heavy coalition can be a weight-majority but a
// HEAD-minority — which is what lets the flatten flip. In the de-mature NON-epoch
// objective regime with ByzantineQuorum, RequiredQuorum is bftThreshold(qualifiedCount)
// (regime (a)), forcing the coalition to ~⅔ of HEADS — and a head-⅔ coalition ALSO clears
// a FLATTENED weight-⅔, so the count floor would mask the weight rule. Fix (the analogue
// of the mature-epoch bypass): ByzantineQuorum=false (regime (c)), so
// RequiredQuorum=Quorum=1. The de-mature branch (chain.go) fires regardless of
// ByzantineQuorum — it depends only on everMature && objective && !matureNow — so the
// weight rule under test is untouched. A proposer + one attester (5+5 MiB of 12 MiB) is a
// weight-majority, head-minority coalition.
//
// Weights: proposer keys[0]=5 MiB, attester keys[1]=5 MiB, silent keys[2]/keys[3]=1 MiB.
// total=12 MiB, coalition=10 MiB, need=⌈2·12/3⌉=8 MiB → 10≥8 → ACCEPT on true weights.
// Flatten to a constant k: total=4k, coalition=2k, need=⌈8k/3⌉ → 2k<3k → ErrDeMatureQuorum.
// The ablation is NOT map-omission (that empties membership → the count-floor ErrNoQuorum
// the everMature/membership probes own). It FLATTENS the weight bytes, membership intact.
// See.
func bondedWeightBytesWorld(t *testing.T) (*Chain, *Block) {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	for i := range keys {
		keys[i] = key(int64(35000 + i))
	}
	// ByzantineQuorum:false → the count floor is Quorum=1, so a head-minority heavy
	// coalition is the discriminator; the de-mature weight rule fires regardless.
	cfg := Config{Quorum: 1, MinBond: 1 << 20, MatureValidators: 2}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)

	// Four equal genesis bonds so everMature latches on the ramp below.
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range keys {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("bondedWeightBytesWorld genesis: %v", err)
	}
	// Rotating-proposer ramp so all four enter validatorsSeen → the maturity latch
	// trips → everMature is committed.
	prev := g.Hash()
	n := len(keys)
	for h := uint64(1); h <= 3; h++ {
		order := make([]*hybridsig.PrivateKey, n)
		for i := 0; i < n; i++ {
			order[i] = keys[(int(h)+i)%n]
		}
		b := &Block{Version: 1, Height: h, Prev: prev, Entries: []ports.Entry{entry(byte(h))}}
		Sign(b, order[0])
		for _, a := range order[1:] {
			b.Atts = append(b.Atts, Attest(b, a))
		}
		if err := c.Append(*b); err != nil {
			t.Fatalf("bondedWeightBytesWorld block %d: %v", h, err)
		}
		prev = b.Hash()
	}
	if !c.everMature {
		t.Fatalf("bondedWeightBytesWorld: everMature did not latch (coeff=%d)", c.MatureCoefficient())
	}

	// Realize the de-maturation regime with UNEQUAL live weights: the coalition
	// (proposer keys[0] + attester keys[1]) holds 5+5 MiB; the silent keys[2]/keys[3]
	// hold 1 MiB each. total=12 MiB, coalition=10 MiB ≥ ⌈2·12/3⌉=8 MiB → the de-mature
	// super-quorum ACCEPTS on the true weights.
	liveBonded := map[ports.NodeID]int64{
		idOf(keys[0]): 5 << 20,
		idOf(keys[1]): 5 << 20,
		idOf(keys[2]): 1 << 20,
		idOf(keys[3]): 1 << 20,
	}
	setField(c, "bonded", liveBonded)

	// Hold !matureNow INDEPENDENT of the weight flatten via the domain axis. matureNow
	// reads bonded weights (matureNow → MatureCoefficient → C2Metric), so a naive
	// weight flatten to N equal bonds would re-inflate the coefficient to ⌊N/3⌋+1 and
	// flip matureNow TRUE — coupling the weight-bytes ablation with the path-entry gate
	// and masking the weight rule. Collapse the coefficient through NakamotoDomains
	// instead: one SHARED declared domain aggregates all bonds into ONE
	// address-diversity group (C2Metric, chain.go), so NakamotoDomains=1 →
	// MatureCoefficient=1 < MatureValidators=2 for ANY weight distribution, flat or
	// unequal. bondDomain is a committed field carried identically by both the full and
	// flattened replicas, so the ONLY variable between them is the bonded WEIGHT bytes.
	// (The ramp above latched with default UNSET domains → distinct groups → coeff high
	// enough to mature; the shared domain is realized only now, as part of the
	// de-maturation regime.)
	domain := map[ports.NodeID]uint64{}
	for _, k := range keys {
		domain[idOf(k)] = 0x99 // one shared domain → NakamotoDomains capped at 1
	}
	setField(c, "bondDomain", domain)
	if c.matureNow() {
		t.Fatalf("bondedWeightBytesWorld: want !matureNow via the shared domain (coeff=%d)", c.MatureCoefficient())
	}

	// The probed block: proposer keys[0] (5 MiB) + a single attester keys[1] (5 MiB).
	// seen={keys[1]} clears the Quorum=1 count floor; the silent whales-of-weight are
	// keys[2]/keys[3] (they do NOT attest). The coalition carries ⅔ only because its
	// TRUE weight is concentrated, not by head count (2 of 4 members).
	b := &Block{Version: 1, Height: 4, Prev: prev, Entries: []ports.Entry{entry(35)}}
	Sign(b, keys[0])
	b.Atts = []Attestation{Attest(b, keys[1])}
	return c, b
}

// TestBondedWeightBytesAreLoadBearing is the era-3 freeze gate's SIBLING for `bonded`:
// the committed per-member WEIGHT bytes of live `bonded` — not merely its membership —
// must flip a de-maturation verdict through requireDeMatureSuperQuorum. The
// everMature/membership probes prove omission empties the bonded map and rejects via the
// COUNT floor (ErrNoQuorum) or skips the bar entirely; they would still pass if `bonded`
// stored membership with all weights set to a constant. This probe closes that:
// membership held fixed and the weights flattened, the verdict must flip via the WEIGHT
// predicate (ErrDeMatureQuorum). A validator that committed the true weights accepts; one
// that lost them (flattened) rejects a block the network finalized — the weight bytes are
// load-bearing in the committed root.
func TestBondedWeightBytesAreLoadBearing(t *testing.T) {
	c, b := bondedWeightBytesWorld(t)

	// Full: the true unequal weights. The coalition holds ≥⅔ by real weight → ACCEPT.
	full := snapshotBoot(c)
	if got := quorumVerdict(full, b); got != "accept" {
		t.Fatalf("full (true weights): want accept, got %s — the coalition should clear "+
			"the ⅔-live-bonded-weight predicate on its real weight", got)
	}

	// Ablated: membership intact, weights flattened to a constant (MinBond). support/total
	// collapses to 2/4 = ½ < ⅔ → the WEIGHT predicate rejects. The count floor is
	// untouched (same membership, still ≥ MinBond → same seen), so this is unambiguously
	// the weight rule.
	ablated := snapshotBoot(c)
	setField(ablated, "bonded", flattenWeights(c.bonded, c.cfg.MinBond))

	// Assert the RED reason is the de-mature weight predicate specifically, not the count
	// floor or a panic. quorumVerdict collapses errors to "reject"; call the predicate
	// path directly so the discriminator is named.
	seen, err := ablated.collectQuorumSigs(b, b.Atts, PhaseLegacy, 0)
	if err != nil {
		t.Fatalf("ablated collectQuorumSigs errored (%v) — membership must survive the "+
			"weight-flatten ablation; only the weight bytes change", err)
	}
	stackErr := ablated.requireQuorumStack(b, seen)
	if !errors.Is(stackErr, ErrDeMatureQuorum) {
		t.Fatalf("ablated: want ErrDeMatureQuorum (the de-mature weight predicate is the "+
			"discriminator), got %v (len(seen)=%d). If this is ErrNoQuorum the flip is "+
			"membership/count, not the weight bytes — the gap this probe exists to close.",
			stackErr, len(seen))
	}
	t.Logf("[weight-bytes] bonded weights: full=accept ablated=reject via %v "+
		"(seen=%d clears the count floor; the ⅔-live-bonded-weight predicate is the discriminator)",
		ErrDeMatureQuorum, len(seen))
}

// TestSnapshotBootStateRootMatchesReplayBoot lifts snapshot-boot equivalence to the
// ROOT: a validator that boots from committed state alone — never having replayed —
// must compute the SAME StateRoot as the replayed one. snapshotBoot copies every
// committed field, so the computed root over that set must be byte-identical. This
// closes the gap between "the snapshot carries the right fields" (the probe-based
// equivalence below) and "the snapshot commits to the right root": if a field were
// carried but encoded differently on the snapshot path, this catches it as a root
// mismatch. It runs across every world the equivalence oracle uses, so it covers the
// launch, mature-epoch, objective-bonded, and latch/gate/domain regimes.
func TestSnapshotBootStateRootMatchesReplayBoot(t *testing.T) {
	stateRoot := func(c *Chain) ports.Hash {
		r, err := c.StateRoot()
		if err != nil {
			t.Fatalf("StateRoot: %v", err)
		}
		return r
	}

	replayed, _, _, _ := richHistory(t)
	weightC, _ := weightWorld(t)
	bondedC, _ := bondedWorld(t)
	spentC, _, _ := spentWorld(t)
	slashedC, _ := slashedWorld(t)
	deMatureC, _ := deMatureWorld(t)
	matureEpochC, _ := matureEpochWorld(t)
	gateC := gateWorld(t)
	bondRegHeightC := bondRegHeightWorld(t)

	for _, w := range []struct {
		name string
		c    *Chain
	}{
		{"launch", replayed},
		{"mature-epoch", weightC},
		{"objective-bonded", bondedC},
		{"token-spent", spentC},
		{"slashed-anchor", slashedC},
		{"de-mature", deMatureC},
		{"mature-epoch-flag", matureEpochC},
		{"gate-lock", gateC},
		{"bondreg-height", bondRegHeightC},
	} {
		snap := snapshotBoot(w.c)
		if rr, rs := stateRoot(w.c), stateRoot(snap); rr != rs {
			t.Errorf("[%s] StateRoot DIVERGES: replay-booted %x, snapshot-booted %x\n"+
				"A snapshot-booted validator commits to a different state root than the "+
				"replayed one over the SAME committed set — the encoding is not stable "+
				"across the two boot paths, which is the unsoundness the root exists to "+
				"prevent.", w.name, rr, rs)
		}
	}
}

// TestSnapshotBootMatchesReplayBoot is the equivalence assertion: with the FULL
// committed set restored, a never-replayed replica must answer every probe
// exactly as the replayed one does.
func TestSnapshotBootMatchesReplayBoot(t *testing.T) {
	replayed, keys, revokedRoot, _ := richHistory(t)
	_, head := replayed.Head()
	prev := replayed.Blocks(0)[head-1].Hash()

	all := probes(revokedRoot, keys, prev)

	// The consensus-weight probes each run against their own mature/objective world.
	weightC, epochSetBlock := weightWorld(t)
	bondedC, bondedBlock := bondedWorld(t)
	epochSetPs, bondedPs := weightProbes(epochSetBlock, bondedBlock)

	// The set-valued spent/slashed probes each run against their own world.
	spentC, spentSerial, spentMint := spentWorld(t)
	slashedC, slashedCulprit := slashedWorld(t)

	// The latch/gate/domain tranche. The mutating probes (regVersion/bondDomain
	// apply a block) are skipped by check — leave-one-out covers them; the
	// read-only everMature/matureEpoch/gate probes must answer identically on
	// either boot.
	deMatureC, deMatureBlock := deMatureWorld(t)
	matureEpochC, matureEpochBlock := matureEpochWorld(t)
	gateC := gateWorld(t)
	lockedInProbe, heightProbe := gateProbes(gateC)
	era3C := era3World(t)
	era3LockedInProbe, era3HeightProbe := era3Probes(era3C)
	era4C := era4World(t)
	era4LockedInProbe, era4HeightProbe := era4Probes(era4C)
	bondRegHeightC := bondRegHeightWorld(t)

	// The bond-root sole-discriminator worlds (2026-08-28 shadowedProbes discharge).
	provenC, provenRoot, provenKeys, provenPrev := provenDisplaceWorld(t)
	restoreC := restoreOwnerWorld(t)

	// The era-4 (v5) committed-root worlds. With the FULL set carried, both
	// the replayed and the snapshot replica recompute the v5 root WITH the field, so both
	// reject the forged block — the equivalence this half asserts.
	qualifiedC := v5RootWorld(t)
	dueBucketC := v5RootWorld(t)
	issuerKeyC := v5RootWorld(t)
	versionFloorC, versionFloorReplay := versionFloorWorld(t)
	matureSinceC := matureSinceWorld(t)

	check := func(replayed *Chain, ps []probe) {
		snap := snapshotBoot(replayed)
		for _, p := range ps {
			if p.mutates {
				// Would mutate the replayed chain; leave-one-out covers these
				// against throwaway replicas instead.
				continue
			}
			want := askSafely(p, replayed)
			got := askSafely(p, snap)
			if want != got {
				t.Errorf("DIVERGENCE on %q: replay-booted says %q, snapshot-booted says %q\n"+
					"A snapshot-booted validator reaches a different verdict than a "+
					"replayed one — the committed set is INSUFFICIENT, which is the "+
					"unsoundness the state root exists to prevent.", p.name, want, got)
			}
		}
	}
	check(replayed, all)
	check(weightC, epochSetPs)
	check(bondedC, bondedPs)
	check(spentC, []probe{spentProbe(spentSerial, spentMint)})
	check(slashedC, []probe{slashedProbe(slashedCulprit)})
	check(deMatureC, []probe{everMatureProbe(deMatureBlock)})
	check(matureEpochC, []probe{matureEpochProbe(matureEpochBlock)})
	check(gateC, []probe{lockedInProbe, heightProbe})
	check(era3C, []probe{era3LockedInProbe, era3HeightProbe})
	check(era4C, []probe{era4LockedInProbe, era4HeightProbe})
	check(bondRegHeightC, []probe{bondRegHeightProbe(bondRegHeightC)})
	check(provenC, []probe{provenDisplaceProbe(provenRoot, provenKeys, provenPrev)})
	check(restoreC, []probe{restoreOwnerProbe(restoreC)})
	check(qualifiedC, []probe{qualifiedRootProbe(t, qualifiedC)})
	check(dueBucketC, []probe{dueBucketRootProbe(t, dueBucketC)})
	check(issuerKeyC, []probe{issuerKeyRootProbe(t, issuerKeyC)})
	bondInitC := v5RootWorld(t)
	check(bondInitC, []probe{bondInitRootProbe(t, bondInitC)})
	beaconC := v5RootWorld(t)
	check(beaconC, []probe{beaconRootProbe(t, beaconC, "beacon"), beaconRootProbe(t, beaconC, "onion"), beaconRootProbe(t, beaconC, "beaconDraw")})
	keyC := v5RootWorld(t)
	check(keyC, []probe{keyRootProbe(t, keyC, "validatorKey"), keyRootProbe(t, keyC, "epochKey")})
	check(versionFloorC, []probe{versionFloorProbe(versionFloorReplay)})
	check(matureSinceC, []probe{matureSinceProbe(matureSinceC)})
}

// ---------------------------------------------------------------------------
// The era-4 (v5) committed-root tranche. Two committed fields —
// `qualified` (the live qualified-set keyspace) and `dueBucket` (the TTL
// due-height index) — whose leave-one-out flip lives in the v5 committed-ROOT
// predicate (validateEra3Roots → StateRootForVersion(5), era3validity.go/152).
// Deferred by probeUncovered to 4c/4d because in 4b no v5 verdict read them; 4c
// and 4d landed the predicate, so the probes are now buildable.
//
// THE MECHANISM (the flip is a wrong-ACCEPT, not a panic). An honest full node
// commits a v5 block whose StateRoot is the SMT over the COMPLETE post-apply
// committed set, qualified/dueBucket leaves included (statehash.go/199). An
// attacker forges a v5 block whose StateRoot was computed over a set that OMITS
// the field. An honest validator recomputes WITH the field present → the roots
// disagree → ErrEra3StateRootMismatch → reject. A snapshot-booted validator that
// LOST the field recomputes WITHOUT those leaves → its recompute equals the
// forged root → it ACCEPTS the forged block the honest node rejects. That is the
// silent mis-validation the committed root exists to prevent: the field's absence
// lets a wrong-rooted block through (claim-succeeded), it does not crash.
//
// STOP boundary: this is ORACLE/TEST coverage only. It ADDS no validity predicate,
// changes no committed format, touches no consensus rule — it drives the EXISTING
// 4c predicate (validateEra3Roots) against a forged block.
// ---------------------------------------------------------------------------

// v5RootWorld builds a minimal era-4 chain whose committed set populates BOTH
// `qualified` and `dueBucket`: an epochless (no rotateEpoch to read qualified),
// TTL-enabled (dueBucket live) genesis with four bonds ≥ MinBond. Every bond is
// qualified (bonded, unslashed, ≥ MinBond) so qualified has four entries, and TTL
// is on so each id sits in a due-height bucket. everMature is irrelevant to the
// root; the world stays pre-latch and epochless deliberately so no boundary freeze
// reads qualified and no path other than the committed-root predicate is in play.
func v5RootWorld(t *testing.T) *Chain {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	for i := range keys {
		keys[i] = key(int64(88000 + i))
	}
	// Epochs OFF (no EpochBlocks), TTL ON (BondTTLBlocks). No anchors, no maturity
	// config — the world exists only to populate qualified/dueBucket and drive the
	// v5 committed-root recompute.
	cfg := Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, BondTTLBlocks: 40}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	for _, k := range keys {
		g.BondRegs = append(g.BondRegs, bondReg(k, twoMiB, ports.Hash{}))
	}
	Sign(g, keys[0])
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatalf("v5RootWorld genesis: %v", err)
	}
	if len(c.qualified) != 4 {
		t.Fatalf("v5RootWorld: want qualified populated (4 bonds), got %d — the field the probe ablates", len(c.qualified))
	}
	if len(c.dueBucket) == 0 {
		t.Fatalf("v5RootWorld: want dueBucket populated (TTL on), got empty — the field the probe ablates")
	}
	// populate the per-epoch issuer-key binding so its leaves move the v5 root and
	// issuerKeyRootProbe is not vacuous. Set DIRECTLY rather than via a
	// registration block: this world runs epochless (EpochBlocks == 0, so every
	// height is epoch 0) and its genesis is v1, while a registration is v5-only.
	// The probe asks whether the committed ROOT depends on this field, not how the
	// field was written — the write path (signature, era gate, backdating,
	// first-write-wins, pruning) is driven separately in issuerkey_test.go.
	c.issuerKeyCommit = map[uint64]map[ports.NodeID]ports.Hash{
		0: {ports.HashBytes([]byte("v5RootWorld-issuer")): ports.Hash{0x5A}},
	}
	// populate one stacked-plot initialization record so bondInitRootProbe is not vacuous. Set
	// DIRECTLY for the same reason as issuerKeyCommit: the probe asks whether the committed ROOT
	// depends on the field; the write path is driven in bondinit_test.go.
	c.bondInit = map[ports.NodeID]BondInitRec{
		ports.HashBytes([]byte("v5RootWorld-stacker")): {Size: 1 << 21, Layer: 1, Root: ports.Hash{0x6B}, CommitHeight: 1},
	}
	// the init-challenge beacon's three keyspaces, set directly for the same reason: the probes ask
	// whether the committed ROOT depends on them; the write path is driven in beacon_test.go and
	// bondinit_integration_test.go.
	c.beacon = BeaconState{R: ports.Hash{0x7C}, Draw: 2, DrawStart: 1, DrawFloor: 1, Wanted: 3}
	c.onion = map[ports.NodeID]OnionState{ports.HashBytes([]byte("v5RootWorld-proposer")): {Last: ports.Hash{0x7D}, Used: 4}}
	c.beaconDraw = map[uint64]BeaconDraw{1: {R: ports.Hash{0x7E}, Close: 1}}
	// The genesis registrations fill the live key registry. This world runs epochless, so no
	// boundary freezes it: the frozen key set is copied DIRECTLY, for the same reason as above —
	// the probe asks whether the root depends on the field; the freeze is driven in epochkey_test.go.
	if len(c.validatorKey) != 4 {
		t.Fatalf("v5RootWorld: want validatorKey populated (4 bonds), got %d — the field the probe ablates", len(c.validatorKey))
	}
	c.epochKey = cloneKeyMapID(c.validatorKey)
	return c
}

// forgedV5Block returns a v5 block that carries the StateRoot a node WHICH LOST
// `omit` would compute, and the true (field-independent) LogRoot. It is the block
// an attacker forges: its StateRoot matches the field-less recompute, so a
// snapshot that dropped `omit` accepts it while a full snapshot rejects it.
//
// The forged StateRoot is computed by running the SAME post-apply recompute the
// predicate runs (postApplyRoots → StateRootForVersion(5)) on a copy of the chain
// with `omit` emptied, guaranteeing byte-identity with what the ablated snapshot
// recomputes. The block carries NO bond regs / slashes and sits at a low height,
// so apply does not re-touch qualified/dueBucket (no reg, no TTL sweep at height
// 1 with TTL=40, no epoch boundary) — the field's absence is the ONLY variable
// between accept and reject.
func forgedV5Block(t *testing.T, c *Chain, omit string) *Block {
	t.Helper()
	// The trivial v5 probe block: an entry-only block one height past genesis.
	// No regs/slashes, so apply runs no qualified/dueBucket maintenance;
	// TTL=40 so height-1 sweeps nothing; epochs off so no boundary freeze.
	fieldless := snapshotBoot(c, omit) // a copy of c with `omit` emptied (deep-copied)
	probe := Block{Version: BlockVersionWitnessable, Height: 1, Prev: ports.Hash{},
		Entries: []ports.Entry{entry(1)}}
	// The StateRoot a field-less node computes over the post-apply set — exactly what
	// the ablated snapshot will recompute in validateEra3Roots.
	forgedState, forgedLog, err := fieldless.postApplyRoots(probe)
	if err != nil {
		t.Fatalf("forgedV5Block: post-apply recompute (omit=%s): %v", omit, err)
	}
	// Sanity: the forged (field-less) root MUST differ from the honest (field-present)
	// root, or the ablation is vacuous — a probe that "flips" on identical roots proves
	// nothing (the empty-map-not-nil-panic discipline demands a real accept/reject flip).
	honestState, _, err := c.postApplyRoots(probe)
	if err != nil {
		t.Fatalf("forgedV5Block: honest post-apply recompute: %v", err)
	}
	if forgedState == honestState {
		t.Fatalf("forgedV5Block(omit=%s): field-less root == field-present root — omitting %s "+
			"changes no leaf, so the forged block is indistinguishable and the probe is vacuous. "+
			"The world must populate %s so its leaves move the v5 root.", omit, omit, omit)
	}
	probe.StateRoot = &forgedState
	probe.LogRoot = &forgedLog
	return &probe
}

// keyRootProbe is the sibling for the two key keyspaces, validatorKey and epochKey: a v5 block
// whose committed StateRoot omits the field's leaves must be REJECTED; a snapshot that lost the
// field recomputes the same key-less root and wrongly ACCEPTS it. That accept is the hazard the
// commitment exists to close: a replica that lost the frozen keys could not resolve a signer
// named by id, and one that lost the live keys would freeze an empty set at the next boundary.
func keyRootProbe(t *testing.T, c *Chain, field string) probe {
	forged := forgedV5Block(t, c, field)
	return probe{
		name: "a v5 block whose committed StateRoot omits the " + field + " leaves must be REJECTED " +
			"(ErrEra3StateRootMismatch); a snapshot that lost " + field + " recomputes the same " +
			"field-less root and wrongly ACCEPTS it",
		detect: []string{field},
		ask:    func(c *Chain) string { return verdict(c.validateEra3Roots(forged)) },
	}
}

// qualifiedRootProbe drives the v5 committed-root predicate against a block whose
// StateRoot omits the `qualified` leaves. A full snapshot recomputes WITH qualified
// → the roots disagree → ErrEra3StateRootMismatch (reject). A snapshot that lost
// qualified recomputes WITHOUT those leaves → the roots agree → it ACCEPTS the
// wrong-rooted block (claim-succeeded). The flip is carried by qualified alone:
// the forged LogRoot is the true one, and no other committed field's leaf moved.
func qualifiedRootProbe(t *testing.T, c *Chain) probe {
	forged := forgedV5Block(t, c, "qualified")
	return probe{
		name: "a v5 block whose committed StateRoot omits the qualified leaves must be REJECTED " +
			"(ErrEra3StateRootMismatch); a snapshot that lost qualified recomputes the same " +
			"field-less root and wrongly ACCEPTS it",
		detect: []string{"qualified"},
		ask:    func(c *Chain) string { return verdict(c.validateEra3Roots(forged)) },
	}
}

// dueBucketRootProbe is the sibling for `dueBucket`: the forged v5 block's StateRoot
// omits the due-height bucket leaves. A full snapshot recomputes WITH the buckets →
// mismatch → reject; a snapshot that lost dueBucket recomputes the field-less root and
// ACCEPTS the TTL-completeness violation the bucket leaf exists to commit.
func dueBucketRootProbe(t *testing.T, c *Chain) probe {
	forged := forgedV5Block(t, c, "dueBucket")
	return probe{
		name: "a v5 block whose committed StateRoot omits the dueBucket leaves must be REJECTED " +
			"(ErrEra3StateRootMismatch); a snapshot that lost dueBucket recomputes the same " +
			"field-less root and wrongly ACCEPTS the TTL-completeness violation",
		detect: []string{"dueBucket"},
		ask:    func(c *Chain) string { return verdict(c.validateEra3Roots(forged)) },
	}
}

// issuerKeyRootProbe is the sibling for `issuerKeyCommit`: the forged v5
// block's StateRoot omits the per-epoch issuer-key binding leaves. A full snapshot
// recomputes WITH them -> mismatch -> reject; a snapshot that lost the binding
// recomputes the field-less root and ACCEPTS it.
//
// That accept is the real hazard, not a bookkeeping one. The binding is what a
// redeemer resolves key_E against; a replica whose committed root does not cover it
// cannot detect a validator having committed a DIFFERENT key_E, which is exactly the
// targeted-key fingerprinting channel the binding exists to close.
func issuerKeyRootProbe(t *testing.T, c *Chain) probe {
	forged := forgedV5Block(t, c, "issuerKeyCommit")
	return probe{
		name: "a v5 block whose committed StateRoot omits the issuerKeyCommit leaves must be " +
			"REJECTED (ErrEra3StateRootMismatch); a snapshot that lost issuerKeyCommit " +
			"recomputes the same field-less root and wrongly ACCEPTS it, losing the " +
			"anti-fingerprinting E->key_E binding",
		detect: []string{"issuerKeyCommit"},
		ask:    func(c *Chain) string { return verdict(c.validateEra3Roots(forged)) },
	}
}

// bondInitRootProbe is the sibling for `bondInit`: a v5 block whose committed StateRoot omits
// the stacked-plot initialization records must be REJECTED; a snapshot that lost bondInit
// recomputes the same record-less root and wrongly ACCEPTS it, and with it would accept a v6 bond
// registration for a root no initialization proved.
func bondInitRootProbe(t *testing.T, c *Chain) probe {
	forged := forgedV5Block(t, c, "bondInit")
	return probe{
		name: "a v5 block whose committed StateRoot omits the bondInit leaves must be REJECTED " +
			"(ErrEra3StateRootMismatch); a snapshot that lost bondInit recomputes the same " +
			"field-less root and wrongly ACCEPTS it",
		detect: []string{"bondInit"},
		ask:    func(c *Chain) string { return verdict(c.validateEra3Roots(forged)) },
	}
}

// beaconRootProbe is the sibling for the init-challenge beacon's keyspaces (beacon, onion,
// draw): a v5 block whose committed StateRoot omits one of them must be REJECTED; a snapshot
// that lost it recomputes the same field-less root and wrongly ACCEPTS it, and would then derive
// init challenges and designees from a beacon it no longer holds.
func beaconRootProbe(t *testing.T, c *Chain, field string) probe {
	forged := forgedV5Block(t, c, field)
	return probe{
		name: "a v5 block whose committed StateRoot omits the " + field + " leaves must be REJECTED " +
			"(ErrEra3StateRootMismatch); a snapshot that lost " + field + " recomputes the same " +
			"field-less root and wrongly ACCEPTS it",
		detect: []string{field},
		ask:    func(c *Chain) string { return verdict(c.validateEra3Roots(forged)) },
	}
}

// versionFloorWorld is a v5 world with the test maintainers configured and an advisory in force,
// and the block that replays that advisory. Set DIRECTLY, as v5RootWorld sets issuerKeyCommit: the
// probe asks whether validity depends on the record, not how the record was written (that path is
// driven in versionfloor_test.go).
func versionFloorWorld(t *testing.T) (*Chain, *Block) {
	c := v5RootWorld(t)
	c.cfg = withMaintainers(c.cfg)
	in := advisory.Advisory{Seq: 1, Floor: 2, Tier: advisory.TierEnforce, GraceBlocks: 3}
	c.versionFloor = &versionFloorState{Advisory: in, CommittedAt: 0}
	prev, h := c.Head()
	// The snapshot model carries no block history, so a booted node's chain id is the zero hash.
	// The replay is signed for the network the probe's booted nodes believe they are on, so the
	// advisory record is the only variable between the two verdicts.
	id := snapshotBoot(c).ChainID()
	replay := &Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Advisory: signedAdvisory(t, id, in, 0, 1)}
	return c, replay
}

// versionFloorProbe: the replay of the advisory in force must be REFUSED as stale; a snapshot that
// lost the record sees no advisory in force and ADMITS it. The hazard is real: a replayed advisory
// restarts its grace period from the replay's height, and a replayed advisory that a recall
// withdrew re-imposes the floor the maintainers lifted.
func versionFloorProbe(replay *Block) probe {
	return probe{
		name: "a replay of the version-floor advisory in force must be REFUSED (ErrAdvisoryStale); a " +
			"snapshot that lost versionFloor sees none in force and wrongly ADMITS it",
		detect: []string{"versionFloor"},
		ask:    func(c *Chain) string { return verdict(c.validateVersionFloor(replay)) },
	}
}

// matureSinceWorld is a chain inside a maturity run: a 3-block window, mature at every block
// (MatureValidators 0), and a run that began two blocks before the next one.
func matureSinceWorld(t *testing.T) *Chain {
	c := v5RootWorld(t)
	c.cfg.MatureWindowBlocks = 3
	c.cfg.MatureValidators = 0
	c.everMature = false
	c.matureSince = matureSinceProbeHeight - 1 // the run began two blocks before the probe height
	return c
}

// matureSinceProbeHeight is the height the probe asks about: the third block of the world's run.
const matureSinceProbeHeight = 10

// matureSinceProbe: the next block completes the window and trips the latch; a snapshot that lost
// matureSince restarts the run there and does NOT latch — the anchors would stay required for two
// more blocks than the committed history says, a different validity regime.
func matureSinceProbe(_ *Chain) probe {
	h := uint64(matureSinceProbeHeight)
	return probe{
		name:   "the block that completes a 3-block maturity window must trip the latch; a snapshot that lost matureSince restarts the run and does not",
		detect: []string{"matureSince"},
		ask: func(c *Chain) string {
			d := c.cloneForDryRun()
			d.applyMaturityLatch(h)
			return fmt.Sprint(d.everMature)
		},
	}
}

// probeUncovered names committed fields for which no probe yet exists. It is a
// DECLARED, SHRINKING debt, asserted below so it cannot grow silently: a field
// nobody probes is a field whose necessity is unproven.
//
// Each entry says what a probe would have to construct — these are honest gaps,
// not fields believed irrelevant.
var probeUncovered = map[string]string{
	// initDue moves no validity verdict: a Layer-0 commit over an expired record whose cooldown has
	// ended is accepted whether the record was reaped or not, and a reaped record keeps its earlier
	// finished bond (finishedOnly), which is all a v6 registration reads. Its loss is a state-root
	// divergence, which the leaf-diff scenario "strict-init-reap-index" and the cap and strict box
	// tests catch; a verdict probe would have to construct a verdict that depends on it, and none does.
	"initDue": "no validity verdict reads it; covered as a committed-root effect (leaf-diff strict-init-reap-index)",
	// EMPTY: every committed field now has a leave-one-out probe with a
	// demonstrated ablation RED. The last two closed this tranche
	// 2026-08-28-keystone-leaveoneout-bondregheight-validatorsseen.md:
	// - bondRegHeight: gateWorld is a gate-active world where x carries
	// bondRegHeight[x]=1; a within-R re-reg past gateHeight is ErrRegGate-rejected
	// with the field and accepted without it (the R-rule, chain.go). The
	// prior "no gate-active world" reason was stale.
	// - validatorsSeen: NOT legacy-only — C2Metric enumerates it in the objective
	// regime (chain.go) → MatureCoefficient → matureNow → the maturity latch →
	// the anchor shed (validatorsSeenWorld/validatorsSeenProbe). The prior
	// "legacy mode only" reason was wrong.
	// If a NEW committed field is added, add its probe (in some world) or record here
	// what a probe would have to construct — never leave it silent.
	//
	// era-4 (v5) maintenance spine. `qualified` and `dueBucket` are now PROBED: the
	// v5 committed-root predicate landed in 4c / 4d, so a snapshot leave-one-out CAN
	// flip a real validity verdict — qualifiedRootProbe and dueBucketRootProbe
	// (v5RootWorld) drive validateEra3Roots against a v5 block whose forged StateRoot
	// omits the field's leaves: a full snapshot rejects it
	// (ErrEra3StateRootMismatch), a field-dropped snapshot wrongly accepts it. The
	// prior "no v5 verdict in 4b" deferral is discharged. `epochStart` stays below.
	"epochStart": "era-4 O-1 (4b). CERTIFIED narrowly: no quorum/validity predicate reads it " +
		"(its only reader is Regime()), so by construction NO snapshot omission can flip a " +
		"validity verdict — that is WHY it is safe to commit. Its commitment (not its necessity " +
		"for a verdict) is exercised by the v5 marshaller tests. This entry is permanent, not a " +
		"shrinking debt: a validity probe cannot exist for a field no predicate reads.",

	// The class-M poisoning / validatorsSeenRoot path, enumerated by STAGE (A1/A2/A3) so the
	// poisoning-path coverage is named, not silent. These are cross-reference entries, NOT
	// committed-field omission debt: their keys are stage labels (never field names), so the
	// field-omission guard above never matches them. Each names the DRIVEN gate in
	// floorbox_recompute_adversarialroot_v5_test.go that closes it. The poisoning is traced
	// end-to-end in.
	"A1-spurious-validatorsSeen-add": "STAGE A1 (class-A screen source). An UNANCHORED class-A screen " +
		"(Slashed/InEpochSet/BondedSize/BondedPresent) that flips qualification emits a spurious " +
		"validatorsSeen||id ADD. CLOSED by the screen Resolve anchors; driven by " +
		"TestAdversarialRoot_ClassA_ForgedInEpochSet and _ForgedSlashed (a forged screen cannot prove " +
		"the qualification predicate against prevStateRoot ⇒ stall at source).",
	"A2-inflated-validatorsSeenRoot": "STAGE A2 (committed digest). The spurious A1 ADD inflates the " +
		"validatorsSeenRoot digest the attacker commits as b.StateRoot. CLOSED at source: with A1 " +
		"anchored, the honest seen-set is the only set that reconstructs, so the committed digest cannot " +
		"be inflated. Driven by the class-M cross-class gate (forges the screen AND the committed root).",
	"A3-classM-inherits-inflated-set": "STAGE A3 (class-M inheritance). class-M's " +
		"recomputeMatureNow(committedStateRoot) reconstructs the SAME inflated set and can latch " +
		"everMature early. CLOSED at source by A1: TestAdversarialRoot_ClassM_PoisonedBySpuriousAtt drives " +
		"the poison through the full entry and asserts the class-A anchor STALLS before the spurious ADD " +
		"can inflate the seen-set class-M inherits. This is a review Q2 REQUIRED cross-class pin.",
}

// TestLeaveOneOutProvesEachFieldLoadBearing is the sharp half. For every
// committed field with a probe, omitting it from the snapshot MUST change a
// verdict. A field that can be dropped with no observable effect is a finding
// either way — either it does not belong in the committed set (bloat on a
// forever-growing term), or the probe is not adversarial enough. Per the
// consensus-correctness discipline, an oracle that sees something it cannot
// explain FLAGS; it never assumes-benign.
func TestLeaveOneOutProvesEachFieldLoadBearing(t *testing.T) {
	worlds := buildLeaveOneOutWorlds(t)

	// Guard the declared debt against the live struct first: a newly added
	// committed field must be probed (in SOME world) or explicitly recorded as
	// unprobed.
	covered := coveredFields(worlds)
	for _, name := range fieldsOfKind(committedSet) {
		if covered[name] {
			if _, dup := probeUncovered[name]; dup {
				t.Errorf("%q is both probed and listed in probeUncovered — remove the stale entry", name)
			}
			continue
		}
		if _, ok := probeUncovered[name]; !ok {
			t.Errorf("committed field %q has no probe and is not declared in probeUncovered.\n"+
				"Its necessity is unproven: add a probe that exposes its loss, or "+
				"record what a probe would have to construct. Do not leave it silent.", name)
		}
	}

	// The ablation itself: for each world, drop one committed field that world's
	// probes cover and expect a changed verdict. A field is proven load-bearing
	// once ANY world's probe flips on its omission.
	flipped := leaveOneOutFlipped(t, worlds, t.Logf)
	for name := range covered {
		if !flipped[name] {
			t.Errorf("omitting committed field %q changed NO verdict in any world.\n"+
				"Either the field is not actually load-bearing (so committing it "+
				"is bloat on the snapshot — revisit the Q2 enumeration and the Q3 "+
				"growth analysis), or the probes are not adversarial enough. This "+
				"is a finding to route, not a test to relax.", name)
		}
	}
}

// buildLeaveOneOutWorlds constructs the full leave-one-out world set. It is a
// FACTORY, called fresh by both the oracle and the neuter meta-guard: the guard
// mutates a probe in a returned copy, so each call must yield independent probes.
//
// The latch/gate/domain tranche: each field's leave-one-out flip lives
// outside the count path, so each gets the world where it is load-bearing. bondRegHeight
// has its OWN sole-discriminator world (bondRegHeightWorld) — see gateProbes for why it
// cannot share the gate-lock world without becoming decoration.
func buildLeaveOneOutWorlds(t *testing.T) []worldGroup {
	t.Helper()
	replayed, keys, revokedRoot, _ := richHistory(t)
	_, head := replayed.Head()
	prev := replayed.Blocks(0)[head-1].Hash()

	weightC, epochSetBlock := weightWorld(t)
	bondedC, bondedBlock := bondedWorld(t)
	epochSetPs, bondedPs := weightProbes(epochSetBlock, bondedBlock)
	spentC, spentSerial, spentMint := spentWorld(t)
	slashedC, slashedCulprit := slashedWorld(t)

	deMatureC, deMatureBlock := deMatureWorld(t)
	matureEpochC, matureEpochBlock := matureEpochWorld(t)
	gateC := gateWorld(t)
	lockedInProbe, heightProbe := gateProbes(gateC)
	era3C := era3World(t)
	era3LockedInProbe, era3HeightProbe := era3Probes(era3C)
	era4C := era4World(t)
	era4LockedInProbe, era4HeightProbe := era4Probes(era4C)
	bondRegHeightC := bondRegHeightWorld(t)
	regVersionC := regVersionWorld(t)
	domainC, domainAnchorBlock, domainTrigger := domainWorld(t)
	seenC, seenAnchorBlock, seenTrigger := validatorsSeenWorld(t)

	// The bond-root sole-discriminator worlds (2026-08-28 shadowedProbes discharge). Each
	// isolates ONE of the coupled displacement fields on the world where it alone flips a verdict.
	provenC, provenRoot, provenKeys, provenPrev := provenDisplaceWorld(t)
	restoreC := restoreOwnerWorld(t)

	// The era-4 (v5) committed-root worlds: qualified and dueBucket each flip
	// the v5 committed-root predicate (validateEra3Roots) on a forged block whose StateRoot
	// omits the field's leaves. Both share v5RootWorld (the forged block differs per field),
	// so each gets its own build closure over an independent chain to keep the probes' state
	// disjoint under snapshotBoot deep-copy.
	qualifiedC := v5RootWorld(t)
	dueBucketC := v5RootWorld(t)
	issuerKeyC := v5RootWorld(t)
	bondInitC := v5RootWorld(t)
	beaconC := v5RootWorld(t)
	keyC := v5RootWorld(t)
	versionFloorC, versionFloorReplay := versionFloorWorld(t)
	matureSinceC := matureSinceWorld(t)
	pkC, pkProbes := publishKeyWorld(t)

	return []worldGroup{
		{"launch", func(*testing.T) *Chain { return replayed }, probes(revokedRoot, keys, prev)},
		{"mature-epoch", func(*testing.T) *Chain { return weightC }, epochSetPs},
		{"objective-bonded", func(*testing.T) *Chain { return bondedC }, bondedPs},
		{"token-spent", func(*testing.T) *Chain { return spentC }, []probe{spentProbe(spentSerial, spentMint)}},
		{"slashed-anchor", func(*testing.T) *Chain { return slashedC }, []probe{slashedProbe(slashedCulprit)}},
		{"de-mature", func(*testing.T) *Chain { return deMatureC }, []probe{everMatureProbe(deMatureBlock)}},
		{"mature-epoch-flag", func(*testing.T) *Chain { return matureEpochC }, []probe{matureEpochProbe(matureEpochBlock)}},
		{"gate-lock", func(*testing.T) *Chain { return gateC }, []probe{lockedInProbe, heightProbe}},
		{"era3-activation", func(*testing.T) *Chain { return era3C }, []probe{era3LockedInProbe, era3HeightProbe}},
		{"era4-activation", func(*testing.T) *Chain { return era4C }, []probe{era4LockedInProbe, era4HeightProbe}},
		{"bondreg-height", func(*testing.T) *Chain { return bondRegHeightC }, []probe{bondRegHeightProbe(bondRegHeightC)}},
		{"gate-tally", func(*testing.T) *Chain { return regVersionC }, []probe{regVersionProbe()}},
		{"domain-latch", func(*testing.T) *Chain { return domainC }, []probe{domainProbe(domainAnchorBlock, domainTrigger)}},
		{"validators-seen", func(*testing.T) *Chain { return seenC }, []probe{validatorsSeenProbe(seenAnchorBlock, seenTrigger)}},
		{"proven-displace", func(*testing.T) *Chain { return provenC }, []probe{provenDisplaceProbe(provenRoot, provenKeys, provenPrev)}},
		{"restore-owner", func(*testing.T) *Chain { return restoreC }, []probe{restoreOwnerProbe(restoreC)}},
		{"v5-qualified-root", func(*testing.T) *Chain { return qualifiedC }, []probe{qualifiedRootProbe(t, qualifiedC)}},
		{"v5-duebucket-root", func(*testing.T) *Chain { return dueBucketC }, []probe{dueBucketRootProbe(t, dueBucketC)}},
		{"v5-issuerkey-root", func(*testing.T) *Chain { return issuerKeyC }, []probe{issuerKeyRootProbe(t, issuerKeyC)}},
		{"v5-bondinit-root", func(*testing.T) *Chain { return bondInitC }, []probe{bondInitRootProbe(t, bondInitC)}},
		{"v5-beacon-root", func(*testing.T) *Chain { return beaconC }, []probe{beaconRootProbe(t, beaconC, "beacon"), beaconRootProbe(t, beaconC, "onion"), beaconRootProbe(t, beaconC, "beaconDraw")}},
		{"v5-key-roots", func(*testing.T) *Chain { return keyC }, []probe{keyRootProbe(t, keyC, "validatorKey"), keyRootProbe(t, keyC, "epochKey")}},
		{"v5-version-floor", func(*testing.T) *Chain { return versionFloorC }, []probe{versionFloorProbe(versionFloorReplay)}},
		{"maturity-window", func(*testing.T) *Chain { return matureSinceC }, []probe{matureSinceProbe(matureSinceC)}},
		{"publish-keys", func(*testing.T) *Chain { return pkC }, pkProbes},
	}
}

// coveredFields is the union of every probe's detect set — the committed fields the
// oracle claims to prove load-bearing.
func coveredFields(worlds []worldGroup) map[string]bool {
	covered := map[string]bool{}
	for _, w := range worlds {
		for _, p := range w.probes {
			for _, f := range p.detect {
				covered[f] = true
			}
		}
	}
	return covered
}

// leaveOneOutFlipped runs the pure ablation loop and returns the set of committed
// fields whose omission flipped SOME world's probe. It asserts nothing — the caller
// decides what a flip (or its absence) means. logf receives a per-flip line; pass a
// no-op to run it silently (the meta-guard neuters probes and does not want the noise).
func leaveOneOutFlipped(t *testing.T, worlds []worldGroup, logf func(string, ...any)) map[string]bool {
	t.Helper()
	flipped := map[string]bool{}
	for _, w := range worlds {
		wcov := map[string]bool{}
		for _, p := range w.probes {
			for _, f := range p.detect {
				wcov[f] = true
			}
		}
		src := w.build(t)
		for _, name := range fieldsOfKind(committedSet) {
			if !wcov[name] {
				continue
			}
			ablated := snapshotBoot(src, name)

			// Baseline is a FULL snapshot replica, not the replayed chain: apply-time
			// probes mutate, so both sides must be throwaways for a fair comparison.
			full := snapshotBoot(src)
			for _, p := range w.probes {
				fv, av := askSafely(p, full), askSafely(p, ablated)
				if fv != av {
					// Logged so the pass is evidence, not an assertion: CI shows
					// which world+probe caught which field, and a field that starts
					// "diverging" only via an unrelated panic is visible here.
					logf("[%s] omitting %-16s → probe %q: full=%s ablated=%s", w.name, name, p.name, fv, av)
					flipped[name] = true
					break
				}
				// Rebuild after a mutating probe so later probes see clean state.
				if p.mutates {
					full = snapshotBoot(src)
					ablated = snapshotBoot(src, name)
				}
			}
		}
	}
	return flipped
}

// TestNeuteringAnyProbeBreaksCompleteness is the structural anti-DECORATION guard. It
// closes the shared-block SHADOWING class: two probes bound to the same world+block, so
// the leave-one-out loop (which breaks on the FIRST flipping probe) lets an earlier probe
// catch a later probe's field, leaving the later probe proving nothing — neuter it and the
// oracle stays green. This has bitten twice: bondRootProven aliasing (documented near this
// file's top,._test.go) and bondRegHeightProbe shadowed by lockedInProbe in
// gateWorld (fixed here by giving bondRegHeight its own sole-discriminator world).
//
// The guard: EVERY probe must be the SOLE catcher for at least one committed field. For
// each probe in turn, neuter it (force its ask to a constant, keep its detect tag) and
// re-run the ablation. If the oracle's completeness guard would STILL pass — every covered
// field still flips in some world — that probe caught nothing no other probe catches: it is
// shadowed decoration, and this test FAILS naming it. A neuter that drops at least one field
// out of the flipped set is the probe doing real work.
//
// Neutering is non-destructive: buildLeaveOneOutWorlds is a factory, so each iteration gets
// fresh probes and mutating one copy's ask cannot leak into the next iteration or the real
// oracle.
//
// shadowedProbes is a DECLARED, SHRINKING debt (the probeUncovered discipline applied to
// probes, not fields): probes that this guard proves are NOT yet sole discriminators, each
// with the reason and the routing owed. It exists because running the guard honestly for the
// FIRST time surfaced pre-existing shadowing this fix did not create — a finding to route, not
// to suppress by weakening the guard. bondRegHeightProbe was on this list before its fix
// (bondRegHeightWorld) and is now OFF it — the guard is what proved the fix. Any NEW probe that
// lands shadowed FAILS here unless it is added to this list with a routing note; the list must
// only shrink. Removing a probe from this map without making it a sole discriminator RED-flags
// this test, so the debt cannot be quietly abandoned either.
var shadowedProbes = map[string]string{
	// EMPTY: all three prior debt entries are DISCHARGED as in-scope fixture
	// work per Q4:
	// - "revoking an unknown root must be rejected": REMOVED. Its verdict did not depend on the
	// carried byRoot set (mis-tagged decoration); byRoot stays covered by "dup-publish".
	// - "a second identity cannot take an already-owned bond root" (bondRootOwner): the launch
	// probe was decoration (owner/proven coupled in richHistory). bondRootOwner now has its
	// OWN sole-discriminator world (restoreOwnerWorld), driving restoresHeldStanding
	// (chain.go) — a predicate bondRootProven never reads.
	// - "a proven bond-root owner cannot be displaced by a later proven claim" (bondRootProven):
	// The launch probe was decoration. bondRootProven now has its OWN sole-discriminator
	// world (provenDisplaceWorld), where dropping it ALONE flips the displacement verdict
	// while bondRootOwner is held constant. If a NEW probe lands shadowed,
	// TestNeuteringAnyProbeBreaksCompleteness FAILS naming it unless it is added here with
	// a routing note. The list must only SHRINK.
}

func TestNeuteringAnyProbeBreaksCompleteness(t *testing.T) {
	// The full covered set, computed once from an unmodified world set. Every neuter is
	// judged against this: a probe is load-bearing iff neutering it drops some field.
	fullCovered := coveredFields(buildLeaveOneOutWorlds(t))

	// Enumerate (world, probe) coordinates by index so a neuter can target exactly one.
	type coord struct{ wi, pi int }
	var coords []coord
	{
		w0 := buildLeaveOneOutWorlds(t)
		for wi := range w0 {
			for pi := range w0[wi].probes {
				coords = append(coords, coord{wi, pi})
			}
		}
	}

	stillShadowed := map[string]bool{}
	for _, co := range coords {
		worlds := buildLeaveOneOutWorlds(t) // fresh probes: mutation stays local
		target := &worlds[co.wi].probes[co.pi]
		name := target.name

		// Neuter: force the verdict constant, keep detect. A constant ask returns the
		// same value for the full and ablated replicas, so this probe can never be the
		// one that flips — exactly a decoration probe.
		target.ask = func(*Chain) string { return "NEUTERED" }

		flipped := leaveOneOutFlipped(t, worlds, func(string, ...any) {})

		// With this one probe neutered, is any field it was supposed to catch now caught
		// by NOTHING? If every field still flips, this probe was redundant (shadowed).
		soleCatcher := false
		for f := range fullCovered {
			if !flipped[f] {
				soleCatcher = true // this probe is the ONLY one that flips f
				break
			}
		}
		if soleCatcher {
			// A load-bearing probe that is (wrongly) still on the debt list is itself a
			// finding: the debt must reflect reality.
			if _, listed := shadowedProbes[name]; listed {
				t.Errorf("probe %q is a SOLE discriminator but is still listed in shadowedProbes — "+
					"remove the stale entry; the debt list must only shrink.", name)
			}
			continue
		}
		// Shadowed: neutering it changed nothing the guard sees. Accept ONLY if declared.
		stillShadowed[name] = true
		if _, allowed := shadowedProbes[name]; !allowed {
			t.Errorf("neutering probe %q left the completeness guard GREEN — every committed "+
				"field still flips in some world without it. That probe is the SOLE catcher of "+
				"NO field: it is shadowed DECORATION (the shared-block shadowing class, "+
				"..._test.go:90-102). Give the field it claims its OWN sole-discriminator world "+
				"(as bondRegHeightWorld does), or record it in shadowedProbes with a routing note.", name)
		}
	}

	// The debt may only SHRINK: a name declared shadowed that is no longer shadowed must be
	// removed from the list. This is what forces bondRegHeightProbe off the list once fixed.
	for name := range shadowedProbes {
		if !stillShadowed[name] {
			t.Errorf("probe %q is declared in shadowedProbes but is NO LONGER shadowed "+
				"(it is now a sole discriminator or was removed) — delete the stale debt entry.", name)
		}
	}
}
