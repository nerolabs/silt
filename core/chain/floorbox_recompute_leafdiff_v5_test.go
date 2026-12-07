package chain

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/nerolabs/silt/core/advisory"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// THE PERMANENT GUARD — emission-keyed differential leaf-diff completeness:
//
//
// The whole point is to STOP catching unreproduced committed-leaf writes ONE AT A TIME. Seven were
// caught by hand; the everMature off-boundary latch was the eighth. The existing …AgreesWithApply
// tests are all root-equality on hand-built fixtures — they only exercise the paths the fixture
// builds, so a write on a fixture nobody built (the off-boundary maturity crossing) HID. That is the
// "green check with no demonstrated red" failure mode.
//
// THE PROPERTY (for every v5 block a generator can produce):
//
//	{ committed-leaf DIFF a real apply produces } == { keys the recompute FOLDS }
//
// Not "every tag has a fold op somewhere," but "for THIS block, every leaf apply actually changed is
// a leaf the recompute actually folded." The diff is computed from the LIVE marshaller
// (stateRootLeavesV5), so a FUTURE committed leaf tag is caught with ZERO guard edits: an added tag
// shows up in the pre/post diff automatically, and if its write has no reproducer the diff-minus-fold
// set is non-empty on the first generated block that writes it, reddening the guard by NAME.
//
// THE ABLATION (a guard with no demonstrated red is decoration): with class M removed from the
// recompute, the guard MUST fail naming everMature on the off-boundary crossing block. That RED is
// demonstrated by TestLeafDiffGuardAblationClassMRemoved below, which assembles the recompute ops
// with class M forced off and confirms the diff-minus-fold set is exactly {everMature}.

// committedLeafDiff returns the set of leaf KEYS whose committed value a real apply of b changes:
// keys added, deleted, or value-changed between the PRE-apply and POST-apply stateRootLeavesV5. It
// is the authoritative ground truth — the LIVE committed marshaller, not a hand list.
func committedLeafDiff(pre, post *Chain) map[string]struct{} {
	preMap := leafValueMap(pre.stateRootLeavesV5())
	postMap := leafValueMap(post.stateRootLeavesV5())
	diff := map[string]struct{}{}
	for k, pv := range preMap {
		nv, ok := postMap[k]
		if !ok || !bytes.Equal(pv, nv) {
			diff[k] = struct{}{} // deleted or value-changed
		}
	}
	for k, nv := range postMap {
		if pv, ok := preMap[k]; !ok || !bytes.Equal(pv, nv) {
			diff[k] = struct{}{} // added or value-changed
		}
	}
	return diff
}

func leafValueMap(leaves []statehash.Leaf) map[string][]byte {
	m := make(map[string][]byte, len(leaves))
	for _, lf := range leaves {
		m[string(lf.Key)] = lf.Value
	}
	return m
}

// foldedChangeKeys returns the set of leaf KEYS the recompute's ops actually CHANGE (OldValue !=
// NewValue). An op whose value does not change (an idempotent set-marker overwrite) is NOT a committed
// diff, so it is excluded — matching committedLeafDiff, which is value-change-based.
func foldedChangeKeys(ops []statehash.FoldOp) map[string]struct{} {
	out := map[string]struct{}{}
	for _, op := range ops {
		if !bytes.Equal(op.OldValue, op.NewValue) {
			out[string(op.Key)] = struct{}{}
		}
	}
	return out
}

// tagOfKey decodes a leaf key's field tag (the bytes up to and including the first NUL) for readable
// failure messages. statehash.Key(tag, rawKey) = tag || rawKey, and every tag ends in "\x00".
func tagOfKey(key string) string {
	if i := bytes.IndexByte([]byte(key), 0); i >= 0 {
		return key[:i]
	}
	return key
}

func sortedKeyTags(keys map[string]struct{}) []string {
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, tagOfKey(k))
	}
	sort.Strings(out)
	return out
}

// assertLeafDiffEqualsFold is the guard assertion: the committed-leaf diff a real apply produces must
// equal the key-set the recompute folds. A key apply changed but the recompute did NOT fold ⇒ an
// UNREPRODUCED write (the everMature class of bug) ⇒ FAIL naming the tag. A key the recompute folds
// but apply did NOT change ⇒ an OVER-emission (latent double-write) ⇒ also FAIL.
func assertLeafDiffEqualsFold(t testingFataler, diff, folded map[string]struct{}) {
	if h, ok := t.(interface{ Helper() }); ok {
		h.Helper()
	}
	var missing, extra []string
	for k := range diff {
		if _, ok := folded[k]; !ok {
			missing = append(missing, tagOfKey(k))
		}
	}
	for k := range folded {
		if _, ok := diff[k]; !ok {
			extra = append(extra, tagOfKey(k))
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Fatalf("GUARD RED: apply() changed committed leaves the recompute did NOT fold (unreproduced writes): %v\n"+
			"  full committed diff: %v\n  full folded set: %v", missing, sortedKeyTags(diff), sortedKeyTags(folded))
	}
	if len(extra) > 0 {
		t.Fatalf("GUARD RED: the recompute folded committed leaves apply() did NOT change (over-emission / latent double-write): %v\n"+
			"  full committed diff: %v\n  full folded set: %v", extra, sortedKeyTags(diff), sortedKeyTags(folded))
	}
}

// testingFataler is the minimal surface assertLeafDiffEqualsFold needs. *testing.T satisfies it, so
// the guard's real callers are unchanged; the S/B/T dropped-leaf ablations pass a capturing
// implementation so they can drive the PRODUCTION naming assertion and assert on its RED without
// failing the parent test.
type testingFataler interface {
	Fatalf(format string, args ...any)
}

// leafDiffScenario is one generated block + its honest witness, plus the PRE chain and prevRoot. The
// generator schedule (below) INCLUDES an OFF-boundary maturity crossing — the exact gap the existing
// fixtures hid — plus an ON-boundary crossing and the steady-state E/R/A/boundary blocks.
type leafDiffScenario struct {
	name     string
	pre      *Chain
	prevRoot ports.Hash
	b        Block
	w        StateRootWitness
}

// generateLeafDiffScenarios builds the reachability schedule the guard runs. Each scenario trips a
// distinct write condition; the OFF-boundary maturity crossing is the one no positive …AgreesWithApply
// test built before this change.
func generateLeafDiffScenarios(t *testing.T) []leafDiffScenario {
	t.Helper()
	var out []leafDiffScenario

	// (1) OFF-boundary maturity crossing (THE GAP): everMature latches at an ordinary height.
	{
		f := buildOffBoundaryMaturityFixture(t)
		b := f.crossingBlock()
		applied := f.applied(b)
		if !applied.everMature || b.Height%f.c.cfg.EpochBlocks == 0 {
			t.Fatalf("scenario off-boundary-crossing: precondition failed (mature=%v height=%d)", applied.everMature, b.Height)
		}
		out = append(out, leafDiffScenario{"off-boundary-maturity-crossing", f.c, f.prevRoot, b, f.witnessForCrossing(t, b)})
	}

	// (2) ON-boundary maturity crossing (the case) — regression lock.
	{
		f := buildHandoffFixture(t)
		b := f.handoffBoundaryBlock()
		out = append(out, leafDiffScenario{"on-boundary-maturity-crossing", f.c, f.prevRoot, b, f.witnessForHandoff(t, b)})
	}

	// (2b) Class I — an issuer-key registration that adds a bucket AND prunes one. The prune
	// fixture holds an epoch-0 bucket and sits at epoch 5; a registration for epoch 5 adds
	// that bucket, and the registration-carrying branch prunes epoch 0 (out of band), so the
	// block writes a new bucket, deletes an old one and rewrites the index.
	{
		f := buildPruneFixture(t, true)
		b := f.boundaryBlock(nil)
		cur := f.c.blockEpoch(b.Height)
		b.IssuerKeys = []IssuerKeyReg{SignIssuerKeyReg(key(55002), cur, ports.Hash{0x88})}
		Sign(&b, f.proposer)
		if f.c.issuerKeyCommit[0] == nil || !issuerKeyEpochOutOfBand(0, cur) {
			t.Fatalf("scenario issuer-key: precondition failed (epoch-0 bucket %v, out of band %v)", f.c.issuerKeyCommit[0] != nil, issuerKeyEpochOutOfBand(0, cur))
		}
		out = append(out, leafDiffScenario{"issuer-key-add-and-prune", f.c, f.prevRoot, b,
			f.withIssuerKeyLeaves(t, b, f.witnessForBoundary(t, b))})
	}

	// (2c) A version-floor advisory: the block writes the advisory leaf, absent before.
	{
		f := buildStateRootFixtureWith(t, withMaintainers)
		b := f.nextERBlock()
		b.Advisory = signedAdvisory(t, f.c.ChainID(), advisory.Advisory{Seq: 1, Floor: 2, Tier: advisory.TierNotice}, 0, 1)
		out = append(out, leafDiffScenario{"version-floor-advisory", f.c, f.prevRoot, b,
			f.withKeys(t, f.witnessForBlock(t, b), versionFloorReadKeys(b))})
	}

	// (2d) Class BI — a stacked-plot initialization Commit: the block creates one bondInit record,
	// absent before. The box derives the leaf from the witnessed (absent) pre-state and the step.
	{
		f := buildStateRootFixture(t)
		b := f.nextERBlock()
		b.BondInits = []BondInit{NewBondInitCommit(key(55003), f.c.ChainID(), 4<<20, 0, ports.Hash{0x77})}
		out = append(out, leafDiffScenario{"bond-init-commit", f.c, f.prevRoot, b,
			f.withKeys(t, f.witnessForBlock(t, b), bondInitReadKeys(b))})
	}

	// (2e) Class ID — a strict network's reap index: a stacked-plot Commit indexes its record at
	// its reap height. Witnessed by the production bundle, which serves the reap buckets.
	{
		f := buildStateRootFixtureWith(t, func(cfg Config) Config { cfg.StrictPayloads = true; return cfg })
		b := f.nextERBlock()
		b.BondInits = []BondInit{NewBondInitCommit(key(55004), f.c.ChainID(), 4<<20, 0, ports.Hash{0x78})}
		prov, ok := NewWitnessProvider(f.c)
		if !ok {
			t.Fatal("provider over the strict fixture")
		}
		w, err := prov.Bundle(b)
		if err != nil {
			t.Fatalf("bundle: %v", err)
		}
		out = append(out, leafDiffScenario{"strict-init-reap-index", f.c, f.prevRoot, b, w})
	}

	// (2f) Class BC — the init-challenge beacon on a stacked network: the proposer's first block
	// starts its onion (tagOnion) and its Commit asks for a draw (tagBeacon); the next block,
	// by the height's designee, reveals and closes the draw (tagBeaconDraw). Each witnessed by
	// the production bundle.
	{
		f := buildStateRootFixtureWith(t, func(cfg Config) Config { cfg.StackedActivationHeight = 1; return cfg })
		b := f.nextERBlock()
		b.BondInits = []BondInit{NewBondInitCommit(key(55005), f.c.ChainID(), 4<<20, 0, ports.Hash{0x79})}
		first := beaconLeafDiffScenario(t, f, "beacon-tip-and-commit", b)
		out = append(out, first, beaconRevealScenario(t, first))
	}

	// (2g) Class BC on a network with a short draw window (a genesis -draw-window): the Commit opens
	// a draw in one window and the designee's work-free reveal lands in the next, so the draw's
	// window budget refills. The box must read the window from its own config, or it computes a
	// different beacon leaf (the e2e floor box refused such a block).
	{
		f := buildStateRootFixtureWith(t, func(cfg Config) Config {
			cfg.StackedActivationHeight, cfg.DrawWindowSeconds = 1, 5
			return cfg
		})
		b := f.nextERBlock()
		b.Timestamp = 7
		b.BondInits = []BondInit{NewBondInitCommit(key(55005), f.c.ChainID(), 4<<20, 0, ports.Hash{0x79})}
		first := beaconLeafDiffScenario(t, f, "beacon-commit-opens-a-short-window", b)
		reveal := beaconRevealScenario(t, first)
		reveal.name = "beacon-work-free-reveal-in-the-next-short-window"
		reveal.b.Entries, reveal.b.Timestamp = nil, 12
		prov, ok := NewWitnessProvider(reveal.pre)
		if !ok {
			t.Fatal("provider over the short-window fixture")
		}
		w, err := prov.Bundle(reveal.b)
		if err != nil {
			t.Fatalf("bundle: %v", err)
		}
		reveal.w = w
		out = append(out, first, reveal)
	}

	// (2h) Class PK — a publish-key rotation on a strict network that pins no issuer keys: the
	// block writes the registrant's current and previous key leaves and the new key's index entry.
	{
		f := buildStateRootFixtureWith(t, func(cfg Config) Config { cfg.StrictPayloads = true; return cfg })
		prop := key(51001)
		reg := func(seed int64) PublishKeyReg {
			r, err := SignPublishKeyReg(prop, testRSAKey(t, seed), f.c.ChainID())
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		prev, h := f.c.Head()
		first := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(30)},
			PublishKeys: []PublishKeyReg{reg(11)}}
		f.c.apply(first)
		f = rebaseStateRootFixture(t, f)
		prev, h = f.c.Head()
		b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(31)},
			PublishKeys: []PublishKeyReg{reg(12)}}
		prov, ok := NewWitnessProvider(f.c)
		if !ok {
			t.Fatal("provider over the strict fixture")
		}
		w, err := prov.Bundle(b)
		if err != nil {
			t.Fatalf("bundle: %v", err)
		}
		out = append(out, leafDiffScenario{"publish-key-rotation", f.c, f.prevRoot, b, w})
	}

	// (3) Steady-state E/R block (no maturity change; already-latched chain).
	{
		f := buildStateRootFixture(t)
		b := f.nextERBlock()
		out = append(out, leafDiffScenario{"steady-state-E/R", f.c, f.prevRoot, b, f.witnessForBlock(t, b)})
	}

	// (4) Steady-state epoch boundary (already-latched chain, no crossing).
	{
		f := buildRotateFixture(t)
		b := f.boundaryBlock(nil)
		out = append(out, leafDiffScenario{"steady-state-boundary", f.c, f.prevRoot, b, f.witnessForBoundary(t, b)})
	}

	// (5) Class S — slash of a bonded+qualified culprit. Exercises slashed(+Root),
	// bonded(+Root), qualified(+Root) diffs. Reuses the slash fixture + witness.
	{
		f := buildSlashFixture(t)
		b := f.slashBlock()
		out = append(out, leafDiffScenario{"class-S-slash", f.c, f.prevRoot, b, f.witnessForSlash(t, b)})
	}

	// (6) Class T — a firing TTL sweep. Exercises dueBucket, bondRegHeight, regVersion,
	// bonded(+Root), qualified(+Root) diffs. Reuses the TTL fixture + witness.
	{
		f := buildTTLFixture(t)
		b := f.sweepBlock()
		expired := f.expiredMembers()
		if len(expired) == 0 {
			t.Fatalf("scenario class-T-sweep: no expired members in dueBucket[%d]", f.sweepH)
		}
		out = append(out, leafDiffScenario{"class-T-ttl-sweep", f.c, f.prevRoot, b, f.ttlSweepWitness(t, b, expired)})
	}

	// (7) Class B — a FRESH bond registration. Exercises bondDomain, bondRegHeight, bondRootOwner,
	// bondRootProven, regVersion, bonded(+Root), qualified(+Root), dueBucket diffs.
	{
		f := buildBondFixture(t)
		prev, h := f.c.Head()
		fresh := key(81009)
		b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev,
			BondRegs: []BondReg{bondRegFull(fresh, ports.HashBytes(pubOf(fresh)), 4<<20, prev, 5, 9)}}
		newDue := h + f.c.cfg.BondTTLBlocks + 1
		out = append(out, leafDiffScenario{"class-B-bondreg-fresh", f.c, f.prevRoot, b, f.bondWitness(t, b, []uint64{newDue})})
	}

	// (8) Class B — a DISPLACEMENT: an honest prover beats a genesis squatter on a shared root. The
	// squatter (an id NOT in the payload) is stripped from bonded+qualified — the derived-delta path the
	// per-fixture guard must exercise for B.
	{
		f := buildBondFixture(t)
		prev, h := f.c.Head()
		honest := key(81003)
		b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev,
			BondRegs: []BondReg{bondRegFull(honest, f.sharedRoot, 4<<20, prev, 5, 3)}}
		newDue := h + f.c.cfg.BondTTLBlocks + 1
		out = append(out, leafDiffScenario{"class-B-bondreg-displacement", f.c, f.prevRoot, b, f.bondWitness(t, b, []uint64{newDue})})
	}

	// (9) Class K — the boundary key freeze where the frozen set changes: a key that lapsed
	// mid-epoch leaves it and a key registered mid-epoch joins it (epochKey, epochKeyRoot).
	// Witnessed by the production bundle.
	{
		f := buildKeyFixture(t, 0)
		runKeySchedule(t, f, 7, nil)
		b := f.keyScheduleBlock(t)
		prov, ok := NewWitnessProvider(f.c)
		if !ok {
			t.Fatal("provider over the key fixture")
		}
		w, err := prov.Bundle(b)
		if err != nil {
			t.Fatalf("bundle: %v", err)
		}
		prevRoot, err := f.c.StateRootForVersion(BlockVersionWitnessable)
		if err != nil {
			t.Fatalf("prev root: %v", err)
		}
		out = append(out, leafDiffScenario{"class-K-key-freeze", f.c, prevRoot, b, w})
	}

	return out
}

// v5EmittedLeafTags is EVERY committed-leaf field tag stateRootLeavesV5 emits on a
// fully-populated chain, derived from the LIVE marshaller — NOT a hardcoded list.
// populateCommitted sets every committed keyspace and scalar (it is itself reflection-pinned
// to the committed classification by TestAdoptCopiesEveryCommittedField, so it cannot silently
// drop a field), and the marshaller then emits one leaf per keyspace/scalar.
//
// This is the ROOT-COVERAGE question — "what does a v5 block commit" — and it takes NO
// exclusions. TestStateRootV5CoversExactlyTheV5Fields uses it.
func v5EmittedLeafTags(t *testing.T) map[string]struct{} {
	t.Helper()
	c := &Chain{}
	populateCommitted(c)
	tags := map[string]struct{}{}
	for _, lf := range c.stateRootLeavesV5() {
		tags[tagOfKey(string(lf.Key))] = struct{}{}
	}
	return tags
}

// v5EmittableLeafTags is v5EmittedLeafTags minus the tags the diff-minus-fold guard cannot
// exercise (leafDiffOutOfScopeTags). That is a DIFFERENT question from root coverage: "which
// tags can a scenario in this file drive to agreement". A tag excluded here is still in the
// committed root — it is only out of reach of THIS guard, because the recompute stalls on the
// block class that writes it.
//
// The two were one function until the rebase onto, and that was a real defect: the new
// root-coverage pin inherited the leaf-diff guard's exclusion list and reported
// issuerKeyCommit as NOT COMMITTED when the marshaller emits it on every v5 block. Keep them
// separate. A FUTURE committed-leaf tag shows up in both automatically (populateCommitted must
// set its backing field, or the adopt guard reddens), which grows the coverage bar the
// meta-assertion below enforces — with ZERO edits to either function.
func v5EmittableLeafTags(t *testing.T) map[string]struct{} {
	t.Helper()
	tags := v5EmittedLeafTags(t)
	for tag := range leafDiffOutOfScopeTags {
		delete(tags, tag)
	}
	return tags
}

// leafDiffOutOfScopeTags names committed-leaf tags the diff-minus-fold guard CANNOT
// exercise, because the O(payload) recompute does not reproduce the block class that
// writes them and STALLS on it instead. A scenario for such a tag could not be added
// to generateLeafDiffScenarios at all: that guard requires the recompute to AGREE,
// and a stalling recompute never agrees.
//
// This is NOT the coverage debt the meta-assertion exists to catch. A dropped
// emission of one of these tags cannot become a silent wrong-Accept, because the box
// refuses the whole block. The exclusion is EARNED, not asserted:
// TestLeafDiffOutOfScopeTagsActuallyStall drives a block writing each excluded tag
// through the real scope gate and requires a stall — so if a future increment brings
// the class in scope, that test reddens and forces the tag out of this set and into a
// real scenario.
var leafDiffOutOfScopeTags = map[string]string{}

// TestLeafDiff_IssuerKeyCommitIsPayloadOnly earns the WORD "ONLY" in the exemption above.
//
// The exemption was FALSE when it was written, 2026-09-03: applyIssuerKeys pruned the keyspace
// by BLOCK HEIGHT on every apply, so a block carrying no registrations deleted committed
// issuerKeyCommit leaves at every epoch turn — writes the scope gate waved through and the
// fold never reproduced, measured as a two-way box/full-node split. Stalling on the payload
// predicate is only sound if the payload predicate is EXACT, so the "only" clause needs its
// own gate, not just a stall gate for the positive case.
//
// It sweeps a run of registration-free blocks ACROSS several epoch turns over a pre-state that
// holds committed issuer keys, and requires that not one of them changes an issuerKeyCommit
// leaf. Re-introducing any height-driven write to the keyspace reddens it.
func TestLeafDiff_IssuerKeyCommitIsPayloadOnly(t *testing.T) {
	if _, ok := leafDiffOutOfScopeTags["issuerKeyCommit"]; !ok {
		t.Skip("issuerKeyCommit is in scope now; it needs a real leaf-diff scenario instead")
	}
	cfg := Config{Quorum: 1, MinBond: era4MinBond, ByzantineQuorum: true,
		EpochBlocks: 2, MatureValidators: 0, BondTTLBlocks: 4096}
	c := New(cfg, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	prop := key(91200)
	g := &Block{Version: BlockVersionWitnessable, Height: 0}
	g.BondRegs = append(g.BondRegs,
		bondRegFull(prop, ports.HashBytes(pubOf(prop)), 8<<20, ports.Hash{}, 5, 1))
	g.IssuerKeys = []IssuerKeyReg{SignIssuerKeyReg(prop, 0, ports.Hash{0x77})}
	Sign(g, prop)
	c.apply(*g)

	committedIssuerKeyLeaves := func(ch *Chain) map[string]string {
		out := map[string]string{}
		for _, lf := range ch.stateRootLeavesV5() {
			if tagOfKey(string(lf.Key)) == "issuerKeyCommit" {
				out[string(lf.Key)] = string(lf.Value)
			}
		}
		return out
	}
	if len(committedIssuerKeyLeaves(c)) != 1 {
		t.Fatalf("fixture: expected one committed issuerKeyCommit leaf")
	}

	// 24 registration-free blocks = 12 epoch turns at EpochBlocks=2, well past the point the
	// height-driven prune dropped epoch 0 (it fired at cur=5, height 10).
	for h := uint64(1); h <= 24; h++ {
		before := committedIssuerKeyLeaves(c)
		prev, hh := c.Head()
		b := Block{Version: BlockVersionWitnessable, Height: hh, Prev: prev,
			Entries: []ports.Entry{entry(byte(h))}}
		Sign(&b, prop)
		c.apply(b)
		after := committedIssuerKeyLeaves(c)
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("height %d (epoch %d): a block carrying NO IssuerKeys changed the "+
				"issuerKeyCommit leaf set (%d leaves -> %d). The exemption's word ONLY is false "+
				"again: the scope gate's len(b.IssuerKeys) > 0 predicate cannot see this write "+
				"and the O(payload) fold cannot reproduce it — a box/full-node split at every "+
				"such block.", hh, c.blockEpoch(hh), len(before), len(after))
		}
	}
}

// TestLeafDiffOutOfScopeTagsActuallyStall earns every leafDiffOutOfScopeTags entry:
// the block class that writes the tag must make the real scope gate STALL. Without
// this the exclusion list would be an unchecked escape hatch — exactly the blind spot
// the coverage meta-assertion exists to close.
func TestLeafDiffOutOfScopeTagsActuallyStall(t *testing.T) {
	if _, ok := leafDiffOutOfScopeTags["issuerKeyCommit"]; ok {
		f := buildStateRootFixture(t)
		b := f.nextERBlock()
		b.IssuerKeys = []IssuerKeyReg{
			SignIssuerKeyReg(key(91100), f.c.blockEpoch(b.Height), ports.Hash{0x77}),
		}
		err := f.c.stateRootScopeGate(f.prevRoot, b, f.witnessForBlock(t, b))
		if !errors.Is(err, ErrRecomputeStateRootScopeStall) {
			t.Fatalf("a block carrying IssuerKeys did NOT stall the scope gate (err=%v). "+
				"The class is in scope now, so issuerKeyCommit must LEAVE leafDiffOutOfScopeTags "+
				"and gain a real generateLeafDiffScenarios scenario.", err)
		}
	}
}

// TestLeafDiffGuardCompleteness is the permanent emission-keyed guard: for every generated block, the
// committed-leaf diff a real apply produces equals the key-set the recompute folds. It runs the
// reachability schedule — INCLUDING the off-boundary maturity crossing the …AgreesWithApply fixtures
// hid. GREEN with the class-M fix in; the ablation below demonstrates the RED.
func TestLeafDiffGuardCompleteness(t *testing.T) {
	for _, sc := range generateLeafDiffScenarios(t) {
		t.Run(sc.name, func(t *testing.T) {
			pre := sc.pre
			post := pre.cloneForDryRun()
			post.apply(sc.b)
			committed, err := post.StateRootForVersion(BlockVersionWitnessable)
			if err != nil {
				t.Fatalf("post StateRootForVersion: %v", err)
			}

			// Ground truth: the committed-leaf diff from the LIVE marshaller.
			diff := committedLeafDiff(pre, post)

			// The recompute's folded change-set (assembled via the real op pipeline). It must also AGREE
			// (fold to the committed root) — a guard over an already-stalling recompute would be vacuous.
			if err := recomputeViaHead(pre, sc.prevRoot, committed, sc.b, sc.w); err != nil {
				t.Fatalf("recompute must AGREE for the guard to be meaningful, got %v", err)
			}
			ops, err := assembleOpsViaHead(pre, sc.prevRoot, committed, sc.b, sc.w)
			if err != nil {
				t.Fatalf("assembleStateRootRecomputeOps: %v", err)
			}
			folded := foldedChangeKeys(ops)

			assertLeafDiffEqualsFold(t, diff, folded)
		})
	}
}

// TestLeafDiffGuardAblationClassMRemoved is the ABLATION (RED demonstrated): with class M removed from
// the recompute (the pre-fix state on an off-boundary crossing), the guard's diff-minus-fold set is
// non-empty and is EXACTLY {everMature}. This proves the guard reddens on the exact gap it exists to
// catch — a guard with no demonstrated red is decoration. Restoring class M (the other guard test)
// makes it GREEN.
func TestLeafDiffGuardAblationClassMRemoved(t *testing.T) {
	f := buildOffBoundaryMaturityFixture(t)
	b := f.crossingBlock()
	pre := f.c
	post := pre.cloneForDryRun()
	post.apply(b)
	committed, err := post.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatalf("post StateRootForVersion: %v", err)
	}
	w := f.witnessForCrossing(t, b)

	diff := committedLeafDiff(pre, post)

	// Assemble the recompute ops with class M FORCED OFF (nil the maturity witness's SeenSet path by
	// modelling the pre-fix pipeline: the E/R + A ops WITHOUT the everMature op).
	foldedPreFix := foldedChangeKeys(f.nonMaturityOps(t, b, w))

	// The guard must go RED: diff-minus-fold is non-empty and is exactly {everMature}.
	var missing []string
	for k := range diff {
		if _, ok := foldedPreFix[k]; !ok {
			missing = append(missing, tagOfKey(k))
		}
	}
	sort.Strings(missing)
	if len(missing) == 0 {
		t.Fatalf("ABLATION FAILED: with class M removed the guard stayed GREEN — the off-boundary everMature write was not detected as unreproduced")
	}
	// Class M owns two writes at a crossing: the latch and the maturity window's run start.
	want := []string{tagOfKey(tagEverMature), tagOfKey(tagMatureSince)} // NUL-stripped, as tagOfKey reports
	sort.Strings(want)
	if len(missing) != len(want) || missing[0] != want[0] || missing[1] != want[1] {
		t.Fatalf("ABLATION: expected the guard to redden naming exactly %v, got %v", want, missing)
	}

	// And with class M IN (the real pipeline), the same block is GREEN — the RED→GREEN pair.
	ops, err := assembleOpsViaHead(pre, f.prevRoot, committed, b, w)
	if err != nil {
		t.Fatalf("assembleStateRootRecomputeOps (fixed): %v", err)
	}
	assertLeafDiffEqualsFold(t, diff, foldedChangeKeys(ops))
}

// TestLeafDiffGuardCoversEveryEmittableTag is the SELF-CHECKING coverage meta-assertion (
// ledgerdecision acceptance bar: E/R/S/B/T/A/P all driven through the diff assertion, and the
// generator's OWN blind spot closed permanently). It asserts the UNION of committed-leaf tags the
// guard's scenarios actually exercise (as a real apply diff) EQUALS the FULL tag set the live
// marshaller can emit (v5EmittableLeafTags, derived from populateCommitted — not a hand list).
//
// WHY THIS CLOSES THE GENERATOR BLIND SPOT: the diff-minus-fold guard reddens on a dropped emission
// ONLY for a tag some scenario produces a block for. Before this change the generator drove 16 of 28
// tags, so a future dropped S/B/T (or any of the other missing) emission would not redden the shipped
// suite — the guard that exists to END the per-fixture blind spot HAD it. This meta-assertion makes
// that gap SELF-DETECTING forever: a future format tag added to the marshaller grows the emittable set
// (see v5EmittableLeafTags), and if no scenario exercises it THIS test FAILS naming the tag — forcing a
// scenario before merge. Its teeth are demonstrated by TestLeafDiffCoverageMetaHasTeeth below (drop a
// scenario ⇒ this assertion fails).
func TestLeafDiffGuardCoversEveryEmittableTag(t *testing.T) {
	want := v5EmittableLeafTags(t)
	got := exercisedLeafDiffTags(t, generateLeafDiffScenarios(t))
	assertTagSetsEqual(t, want, got)
}

// exercisedLeafDiffTags returns the UNION of committed-leaf field tags that appear in the real apply
// diff of every scenario — the set the guard actually exercises. Keyed on the live stateRootLeavesV5
// marshaller (committedLeafDiff), so it tracks the real emission, not a hand list.
func exercisedLeafDiffTags(t *testing.T, scenarios []leafDiffScenario) map[string]struct{} {
	t.Helper()
	out := map[string]struct{}{}
	for _, sc := range scenarios {
		post := sc.pre.cloneForDryRun()
		post.apply(sc.b)
		for k := range committedLeafDiff(sc.pre, post) {
			out[tagOfKey(k)] = struct{}{}
		}
	}
	return out
}

// assertTagSetsEqual fails if want != got, naming the tags a scenario must add (uncovered) or the tags
// exercised but not emittable (a stale key). Uncovered is the load-bearing direction: a marshaller tag
// no scenario drives is the generator blind spot.
func assertTagSetsEqual(t *testing.T, want, got map[string]struct{}) {
	t.Helper()
	var uncovered, extra []string
	for tag := range want {
		if _, ok := got[tag]; !ok {
			uncovered = append(uncovered, tag)
		}
	}
	for tag := range got {
		if _, ok := want[tag]; !ok {
			extra = append(extra, tag)
		}
	}
	sort.Strings(uncovered)
	sort.Strings(extra)
	if len(uncovered) > 0 {
		t.Fatalf("COVERAGE GAP: the live marshaller can emit committed-leaf tag(s) NO guard scenario "+
			"exercises: %v\n  A dropped emission of these would NOT redden the diff-minus-fold guard — the "+
			"exact generator blind spot this meta-assertion exists to close. Add a scenario to "+
			"generateLeafDiffScenarios that drives a block writing each tag.\n  emittable(%d): %v\n  exercised(%d): %v",
			uncovered, len(want), sortedSet(want), len(got), sortedSet(got))
	}
	if len(extra) > 0 {
		t.Fatalf("STALE COVERAGE: guard scenarios exercise tag(s) the live marshaller does NOT emit "+
			"(a removed/renamed committed leaf): %v", extra)
	}
}

func sortedSet(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestLeafDiffCoverageMetaHasTeeth proves the coverage meta-assertion is not decoration: DROP one
// scenario (the class-S slash) and the emittable-vs-exercised comparison MUST report the tags that
// scenario uniquely covered as uncovered. A meta-assertion with no demonstrated red is a comment that
// compiles (the rule). With the full set wired it passes (asserted in
// TestLeafDiffGuardCoversEveryEmittableTag).
func TestLeafDiffCoverageMetaHasTeeth(t *testing.T) {
	full := generateLeafDiffScenarios(t)

	// Drop the class-S slash scenario. slashed(+Root) are covered ONLY by that scenario, so removing it
	// MUST leave the emittable set strictly larger than the exercised set.
	var reduced []leafDiffScenario
	var dropped bool
	for _, sc := range full {
		if sc.name == "class-S-slash" {
			dropped = true
			continue
		}
		reduced = append(reduced, sc)
	}
	if !dropped {
		t.Fatalf("meta-teeth: class-S-slash scenario not found — generator drifted, update this test")
	}

	want := v5EmittableLeafTags(t)
	got := exercisedLeafDiffTags(t, reduced)

	var uncovered []string
	for tag := range want {
		if _, ok := got[tag]; !ok {
			uncovered = append(uncovered, tag)
		}
	}
	if len(uncovered) == 0 {
		t.Fatalf("META-TEETH FAILED: dropping the class-S scenario left the coverage assertion GREEN — "+
			"the meta-assertion cannot detect a missing scenario, so it is decoration.\n  emittable: %v",
			sortedSet(want))
	}
	// slashed and slashedRoot are the tags the slash scenario uniquely drives; confirm at least one shows.
	sort.Strings(uncovered)
	foundSlashed := false
	for _, tag := range uncovered {
		if tag == tagOfKey(tagSlashed) || tag == tagOfKey(tagSlashedRoot) {
			foundSlashed = true
		}
	}
	if !foundSlashed {
		t.Fatalf("META-TEETH: expected dropping the slash scenario to leave slashed/slashedRoot uncovered, got %v", uncovered)
	}
}

// dropLeafScenario is one class-scoped dropped-emission ablation: a fixture block whose real apply diff
// includes dropTag, with an honest witness. The REAL recompute ops are assembled, the ops carrying
// dropTag are removed (modelling a dropped emission of that class's leaf), and the PRODUCTION
// assertLeafDiffEqualsFold is driven — it MUST redden naming dropTag.
type dropLeafScenario struct {
	name     string
	pre      *Chain
	prevRoot ports.Hash
	b        Block
	w        StateRootWitness
	dropTag  string // the tagOfKey(...) form
}

// TestLeafDiffNamingPathPerClassSBT exercises the diff-minus-fold NAMING assertion for a representative
// committed-leaf tag of each of class S, B, and T, driving the REAL recompute ops and the PRODUCTION
// assertLeafDiffEqualsFold. For each: assemble the honest folded set from assembleStateRootRecomputeOps
// and confirm it AGREES with the diff (GREEN, the assertion does NOT fatal); then DROP the class's
// representative tag from the folded set and confirm assertLeafDiffEqualsFold reddens naming exactly
// that tag. This reaches the naming assertion directly for S/B/T — the path the AGREE-first completeness
// pre-check would short-circuit on a full break. Red-before-green, same style as the class-M ablation
// above.
func TestLeafDiffNamingPathPerClassSBT(t *testing.T) {
	for _, tc := range perClassDropScenarios(t) {
		t.Run(tc.name, func(t *testing.T) {
			post := tc.pre.cloneForDryRun()
			post.apply(tc.b)
			committed, err := post.StateRootForVersion(BlockVersionWitnessable)
			if err != nil {
				t.Fatalf("post StateRootForVersion: %v", err)
			}
			diff := committedLeafDiff(tc.pre, post)

			// The dropped tag must genuinely be in the apply diff (else the ablation is
			// vacuous).
			if !diffHasTag(diff, tc.dropTag) {
				t.Fatalf("ablation vacuous: tag %q not in the apply() diff for scenario %s", tc.dropTag, tc.name)
			}

			// The REAL folded set from the production op pipeline. It must AGREE (fold to committed) and
			// the honest folded==diff, so the PRODUCTION assertion stays GREEN (does NOT fatal).
			if err := recomputeViaHead(tc.pre, tc.prevRoot, committed, tc.b, tc.w); err != nil {
				t.Fatalf("recompute must AGREE for the ablation to be meaningful, got %v", err)
			}
			ops, err := assembleOpsViaHead(tc.pre, tc.prevRoot, committed, tc.b, tc.w)
			if err != nil {
				t.Fatalf("assembleStateRootRecomputeOps: %v", err)
			}
			folded := foldedChangeKeys(ops)
			if failed, _ := runLeafDiffAssertion(diff, folded); failed {
				t.Fatalf("GREEN pre-check (%s): assertLeafDiffEqualsFold reddened on the honest folded set", tc.name)
			}

			// DROP every folded leaf of the class's representative tag (model a dropped emission), then
			// drive the PRODUCTION assertLeafDiffEqualsFold naming path and confirm it reddens naming that tag.
			droppedFolded := dropTagFromKeySet(folded, tc.dropTag)
			failed, msg := runLeafDiffAssertion(diff, droppedFolded)
			if !failed {
				t.Fatalf("ABLATION FAILED (%s): dropping tag %q stayed GREEN — the naming path did not redden", tc.name, tc.dropTag)
			}
			if !strings.Contains(msg, tc.dropTag) {
				t.Fatalf("ABLATION (%s): expected the guard to redden naming %q, got message: %s", tc.name, tc.dropTag, msg)
			}
		})
	}
}

// perClassDropScenarios returns one dropped-emission scenario per class S/B/T, each keyed on a
// committed-leaf tag that class writes. Each carries the honest witness so the REAL recompute agrees.
func perClassDropScenarios(t *testing.T) []dropLeafScenario {
	t.Helper()
	var out []dropLeafScenario

	// Class S: the slash writes the slashed leaf.
	{
		f := buildSlashFixture(t)
		b := f.slashBlock()
		out = append(out, dropLeafScenario{"class-S-drop-slashed", f.c, f.prevRoot, b, f.witnessForSlash(t, b), tagOfKey(tagSlashed)})
	}
	// Class B: a fresh bond reg writes bondRootOwner.
	{
		f := buildBondFixture(t)
		prev, h := f.c.Head()
		fresh := key(81009)
		b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev,
			BondRegs: []BondReg{bondRegFull(fresh, ports.HashBytes(pubOf(fresh)), 4<<20, prev, 5, 9)}}
		newDue := h + f.c.cfg.BondTTLBlocks + 1
		out = append(out, dropLeafScenario{"class-B-drop-bondRootOwner", f.c, f.prevRoot, b, f.bondWitness(t, b, []uint64{newDue}), tagOfKey(tagBondRootOwner)})
	}
	// Class T: the sweep expires the member, deleting its bondRegHeight leaf.
	{
		f := buildTTLFixture(t)
		b := f.sweepBlock()
		expired := f.expiredMembers()
		if len(expired) == 0 {
			t.Fatalf("class-T fixture: no expired members")
		}
		out = append(out, dropLeafScenario{"class-T-drop-bondRegHeight", f.c, f.prevRoot, b, f.ttlSweepWitness(t, b, expired), tagOfKey(tagBondRegHeight)})
	}
	return out
}

// diffHasTag reports whether any key in the set has the given tag.
func diffHasTag(set map[string]struct{}, tag string) bool {
	for k := range set {
		if tagOfKey(k) == tag {
			return true
		}
	}
	return false
}

// dropTagFromKeySet returns a copy of in with every key carrying tag removed.
func dropTagFromKeySet(in map[string]struct{}, tag string) map[string]struct{} {
	out := make(map[string]struct{}, len(in))
	for k := range in {
		if tagOfKey(k) == tag {
			continue
		}
		out[k] = struct{}{}
	}
	return out
}

// fatalCapturingT records the first Fatalf a helper makes and stops it by panicking (unwound by the
// goroutine in runLeafDiffAssertion). It lets the S/B/T ablations drive the PRODUCTION
// assertLeafDiffEqualsFold and assert on its RED without failing the parent test.
type fatalCapturingT struct {
	failed bool
	msg    string
}

func (f *fatalCapturingT) Fatalf(format string, args ...any) {
	f.failed = true
	f.msg = fmt.Sprintf(format, args...)
	panic(errAssertionFatal)
}

var errAssertionFatal = errors.New("leafdiff assertion fatal")

// runLeafDiffAssertion drives the PRODUCTION assertLeafDiffEqualsFold against a fatalCapturingT so a
// dropped-emission ablation exercises the real naming assertion (not a re-implementation) and the
// caller can assert on the RED and its message. It runs on its own goroutine because a captured Fatalf
// panics to unwind; the panic is recovered here.
func runLeafDiffAssertion(diff, folded map[string]struct{}) (failed bool, msg string) {
	captured := &fatalCapturingT{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil && r != errAssertionFatal {
				panic(r)
			}
		}()
		assertLeafDiffEqualsFold(captured, diff, folded)
	}()
	<-done
	return captured.failed, captured.msg
}

// beaconLeafDiffScenario builds the init-challenge beacon scenarios from a stacked fixture: b is
// proposed by the fixture's sole validator with its first onion tip (tagOnion, and tagBeacon for
// the Commit b carries); a second scenario, after b applies, is that validator's reveal as the
// height's designee, which closes a draw (tagBeaconDraw). Both witnessed by the production
// bundle. It returns the first; the second is appended by the caller through the returned chain.
func beaconLeafDiffScenario(t *testing.T, f stateRootFixture, name string, b Block) leafDiffScenario {
	t.Helper()
	prop := key(51001) // buildStateRootFixtureWith's validator
	onion := sharedBeaconKeys(prop).onionChainOf(idOfKey(prop), 0)
	tip := onion[OnionDepth]
	b.Proposer = append([]byte(nil), prop.Public()...)
	b.OnionTip = &tip
	prov, ok := NewWitnessProvider(f.c)
	if !ok {
		t.Fatal("provider over the beacon fixture")
	}
	w, err := prov.Bundle(b)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	return leafDiffScenario{name, f.c, f.prevRoot, b, w}
}

// beaconRevealScenario applies first to a copy of its chain and builds the designee's reveal that
// closes the draw first's Commit asked for.
func beaconRevealScenario(t *testing.T, first leafDiffScenario) leafDiffScenario {
	t.Helper()
	c := first.pre.cloneForDryRun()
	c.apply(first.b)
	prop := key(51001)
	prev, h := c.Head()
	onion := sharedBeaconKeys(prop).onionChainOf(idOfKey(prop), 0)
	reveal := onion[OnionDepth-1]
	b := Block{Version: BlockVersionWitnessable, Height: h, Prev: prev, Entries: []ports.Entry{entry(30)}, Reveal: &reveal,
		Proposer: append([]byte(nil), prop.Public()...)}
	if d, ok := c.DesignatedProposer(h, 0); !ok || d != idOfKey(prop) {
		t.Fatal("setup: the fixture's sole validator is not the designee")
	}
	prevRoot, err := c.StateRootForVersion(BlockVersionWitnessable)
	if err != nil {
		t.Fatal(err)
	}
	prov, ok := NewWitnessProvider(c)
	if !ok {
		t.Fatal("provider over the beacon fixture after the tip block")
	}
	w, err := prov.Bundle(b)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	return leafDiffScenario{"beacon-reveal-closes-a-draw", c, prevRoot, b, w}
}
