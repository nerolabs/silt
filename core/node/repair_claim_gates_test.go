package node

// three confirmed breaks on the inbound repair-claim path, landed as
// PINNED_DEFECT gates under
//
// ⚠ READ THE POLARITY BEFORE YOU READ A RESULT, AND IT IS NO LONGER UNIFORM.
//
// A pin asserts the tree's CURRENT, BROKEN behaviour: GREEN while the defect is
// present, RED when it is FIXED. A RED on a pin is not a regression; it is the pin
// doing its job. Skip-until-fixed was explicitly REFUSED, because a t.Skip costs the
// same lines and reports green either way. The mechanism and the precedent are
// core/pipeline's TestSingleDataShardStripeHasSixDistinctShards_PINNED_DEFECT.
//
// THREE OF THE PINS HAVE BEEN REDEEMED and this file holds a MIX:
//
//	PIN 1 arms (a) and (b) are still PINS. Arm (c) is NOT — it is a positive
//	 assertion that an out-of-range position is refused before any fetch.
//	PIN 2 NOT a pin. It asserts the dedup positively, and its name no longer
//	 carries _PINNED_DEFECT.
//	PIN 3 NOT a pin. It asserts that a claim for a never-lost shard is denied
//	 for want of prior loss.
//
// All three conversions followed the same route: the fix reddened the pin, and the
// pin was replaced by the positive assertion of the rule that made it red. No
// test was deleted.
//
// A pin records behaviour. It does NOT ratify that behaviour as correct, and it
// does not price a fix. The remedies routed for this gate are REFUTED on both
// arms: a per-sender rate budget breaks the healing precondition every other
// allowWindowed budget in silt rests on, because emitRepairClaim binds an empty
// reply callback and a refused claim is therefore lost forever
// (T-RETRY-IS-THE-PRECONDITION); and the check-ordering hoist cannot preserve
// the slash. PIN 1 stays pinned with no remedy owner.
//
// The three findings, each confirmed independently by two seats:
//
//	PIN 1 handleRepairClaim applies no per-sender rate limit, and the economy
//	 gate (`if !n.cfg.RepairEconomy`) sits inside settleRepairVerdict,
//	 which runs only AFTER fetchSurvivors. An unbounded stream of small
//	 claims from ONE sender therefore buys an unbounded stream of stripe
//	 fetches on the judge. THIS ONE FIRES ON THE SHIPPED DEFAULT.
//
//	PIN 2 credit.Ledger.PayBounty keys only on the ROOT — (root, repairer,
//	 amount) is its parameter list, not its key, and NO per-position state
//	 existed anywhere in the ledger. The judge kept no record of positions
//	 already paid, so the IDENTICAL claim replayed paid AGAIN out of the same
//	 escrow. ▶ CLOSED 2026-09-12 by node-side (root, stripe, pos) dedup on
//	 PAID; the gate below asserts the rule instead of the defect.
//
//	PIN 3 Nothing on the judge's path ever checked that the claimed shard was
//	 EVER MISSING. Correctness recomputes the position from survivors and
//	 retrievability challenges the named holder; both pass for a shard
//	 that was never lost and was merely COPIED onto a second holder.
//	 ▶ CLOSED by the judge's prior-loss requirement (repairclaim.go priorLoss);
//	 the gate below asserts the rule instead of the defect.
//
// ▶ PIN 1 (c) CLOSED by the position screen in judgeRepairClaim: an
// out-of-range claim.ShardPos is judged against the manifest and refused before the
// survivor loop, so it now costs ZERO fetches where it used to cost all n, four
// times over.
//
// ▶ PIN 1 (b) CLOSED: fetchSurvivors passes fetchStripeByColumn a k-budget and the
// walk ends once k shards are in hand, so an honest in-range claim costs the judge
// k rather than the stripe width — 10 rather than 15 at the shipped k=10/n=16. The
// early exit is on SUCCESSFUL fetches, not on the ref list, so a short fetch still
// walks further rather than failing a claim it could have judged. Repair passes a
// nil budget deliberately: usedDomains is a census the re-seed reads, and a partial
// one would place a rebuilt shard into a domain the walk never looked at.
//
// ▶ ARM (a) IS UNTOUCHED AND STILL PINNED. No per-sender bound exists, and the
// remedy is refuted on its own precondition rather than merely unbuilt: claim
// emission binds an empty reply callback, so a claim a budget refuses is lost
// forever (T-RETRY-IS-THE-PRECONDITION). Budgeting the fetch narrows what each
// claim costs; it does not bound how many claims one sender may send.
//
// ⚠ THE FETCH IS n−1, NOT k — and there is no k anywhere in that path. An earlier
// revision of this file and of the judge's own
// source comment all said "k survivors". All three were false in the SAME
// direction: they understated the amplification this pin exists to hold.
// judgeRepairClaim builds survivorRefs as the COMPLEMENT of claim.ShardPos over
// the stripe's manifest-listed positions, and fetchSurvivors hands the whole
// slice to fetchStripeByColumn, which walks it to the end with no early exit once
// k shards are in hand. So an honest in-range claim costs n−1 fetches (15 at the
// shipped k=10/n=16), and an out-of-range claim.ShardPos — which nothing
// validates before the loop — excludes nothing and costs all n (16), one MORE
// than an honest claim, before VerifyByRecompute rejects it. The requirement is
// k, because repairproof.VerifyByRecompute genuinely needs k survivors; the FETCH
// is not budgeted to it. That gap is the whole of, and the pin's mechanism arms
// below assert it directly. Corrected in canon by.
//
// THE CONTRADICTION OF RECORD IS SETTLED — STATES THE INTENDED RULE. F8 ruled that
// a durability bounty pays for a REPAIR, so a shard that was never missing was
// never repaired. The shipped positive control TestRepair_HonestClaimIsPaid
// (repair_claim_adversary_test.go) used to build the own arrangement — the same
// stageShardOn no-loss staging — and assert the bounty IS paid, which made it an
// assertion that the defect was correct behaviour. It was re-derived over a REAL
// loss on 2026-09-13 and no longer agrees with this pin on anything.
//
// ⚠ THE PIN IS UNCHANGED AND STILL RED-WHEN-FIXED. Nothing about that re-derivation
// touched the judge, so a no-loss claim is still paid and the pin still holds.
// Its closer is the loss witness, and that is gated: a repair erases its own
// evidence. Do not read the positive
// control's new loss fixture as that witness — the fixture stages the loss for
// itself, the JUDGE still cannot see one.

import (
	"context"
	"fmt"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/repairproof"
	"github.com/nerolabs/silt/ports"
)

// repairClaimFor is the one place these gates build a claim, so all three name the
// same five fields in the same order.
func repairClaimFor(root ports.Hash, stripe, pos int, shard ports.ChunkID, holder ports.NodeID) repairproof.RepairClaim {
	return repairproof.RepairClaim{Root: root, Stripe: stripe, ShardPos: pos, ShardID: shard, Holder: holder}
}

// ─────────────────────────────────────────────────────────────────────────────
// countStore wraps a ChunkStore and totals what the judge writes through it. The
// judge's survivor fetch lands chunks in its own store (fetchStripeByColumn) and
// then drops them again (fetchSurvivors' paramedic rule), so cumulative Put bytes
// is the honest measure of what one inbound claim costs the judge — a number that
// survives the drop.
//
// It also records the DISTINCT chunk ids written. That count is the one the
// mechanism arms read, and it is deliberately the retry-invariant measure: the
// judge's deferral path can re-judge the same claim, which multiplies bytes and
// Put calls but never widens the SET of shards a single claim reaches. The set
// size is n−1 or n and nothing else, so it isolates the complement-of-one-position
// mechanism from any question about how many rounds run.
// ─────────────────────────────────────────────────────────────────────────────
type countStore struct {
	inner    ports.ChunkStore
	putBytes int64
	puts     int
	distinct map[ports.ChunkID]bool
}

func newCountStore(inner ports.ChunkStore) *countStore {
	return &countStore{inner: inner, distinct: map[ports.ChunkID]bool{}}
}

func (c *countStore) Put(ctx context.Context, ch ports.Chunk) error {
	if err := c.inner.Put(ctx, ch); err != nil {
		return err
	}
	c.putBytes += int64(len(ch.Data))
	c.puts++
	c.distinct[ch.ID] = true
	return nil
}
func (c *countStore) Get(ctx context.Context, id ports.ChunkID) (ports.Chunk, error) {
	return c.inner.Get(ctx, id)
}
func (c *countStore) Has(ctx context.Context, id ports.ChunkID) (bool, error) {
	return c.inner.Has(ctx, id)
}
func (c *countStore) List(ctx context.Context) ([]ports.ChunkID, error) { return c.inner.List(ctx) }
func (c *countStore) Delete(ctx context.Context, id ports.ChunkID) error {
	return c.inner.Delete(ctx, id)
}

// ─────────────────────────────────────────────────────────────────────────────
// THE SURVIVOR FETCH IS BOUNDED PER CLAIMANT, and it is k wide.
//
// THE RULE: the work one sender can force out of a judge within one window is bounded, and
// the fetch is budgeted to the k survivors VerifyByRecompute consumes. Both were pinned as
// defects and both are now asserted.
//
// The claims here are deliberately NOT punishable: each names the REAL,
// manifest-committed shard id (so the correctness leg passes and nothing is
// slashed) and a holder that does not hold it (so the retrievability leg denies
// and nothing is paid). The sender therefore pays nothing at all — no slash, no
// fee — so whatever the judge fetches on its behalf is pure amplification, and the
// per-claimant window budget (repairClaimBurst) is what bounds it.
// ─────────────────────────────────────────────────────────────────────────────
// Three independently reddenable arms. Each returns "" while the rule holds and the
// diagnosis once it does not. TEETH: TestRTRC_PinsFireOnTheirRemediations.

// rtRC1BoundedPerClaimant: THE POSITIVE ASSERTION THAT REPLACED PIN ARM (a). The pin
// recorded that 8 claims from one sender cost a judge 8× one claim's fetch. A burst of claims
// from one claimant now costs at most repairClaimBurst claims' worth inside the window; the
// rest are deferred with a retry-after before any lookup or fetch. many must also reach at
// least ONE claim's cost, or the fixture never judged anything and the bound is vacuous.
func rtRC1BoundedPerClaimant(claims int, one, many int64, reachedOne int) string {
	limit := int64(repairClaimBurst)*one + one/2
	if many >= one && many <= limit {
		return ""
	}
	if many < one {
		return fmt.Sprintf("ARM (a) VACUOUS — a burst of %d claims cost the judge %d B, below ONE claim's %d B: nothing was judged, so the bound "+
			"is not what held the cost down. Check the fixture reaches fetchSurvivors (%d distinct shards for one claim).", claims, many, one, reachedOne)
	}
	return fmt.Sprintf("ARM (a) IS RED — THE PER-CLAIMANT BOUND IS GONE: a burst of %d claims from ONE claimant cost the judge %d B, above the %d B "+
		"(repairClaimBurst=%d claims) the window budget allows. Restore the allowWindowed check ahead of the lookup in handleRepairClaim.",
		claims, many, limit, repairClaimBurst)
}

// rc1SurvivorBudget: THE POSITIVE ASSERTION THAT REPLACED PIN ARM (b).
// The pin it replaces recorded that survivorRefs is the complement of ONE position
// over the stripe and fetchStripeByColumn walked it to the end, so an honest
// in-range claim reached n−1 where VerifyByRecompute consumes k. fetchSurvivors now
// passes fetchStripeByColumn a k-budget and the walk ends once k shards are in hand,
// which reddened the pin — which is what a pin is for.
//
// ⚠ WHAT THIS COUNTS, AND THE OFF-BY-ONE IS DELIBERATE — measured 2026-09-12, held
// through the budget. It is DISTINCT CHUNKS WRITTEN, which is one MORE than the
// shards fetched (the object's manifest chunk) and one FEWER (the judge already
// hosted one of the refs, and fetchSurvivors does not re-Put what heldBefore
// holds). The two cancel, so the pinned figure was 15 for an n−1 walk and the
// asserted figure is k for a k-budgeted one. It is a correct assertion about store
// writes and NOT a direct count of survivor fetches; the fetch width itself is
// anchored in fetchSurvivors, where the budget is applied.
//
// THE UPPER BOUND IS ASSERTED SEPARATELY FROM THE EXACT VALUE. k alone would pass if
// the budget were replaced by something that happened to reach k for an unrelated
// reason on this fixture; requiring it to be strictly below the old n−1 width is what
// says the walk actually stopped early. The fixture guards n−1 > k, so the two arms
// cannot collapse into one.
// TEETH: TestRTRC_PinsFireOnTheirRemediations.
func rc1SurvivorBudget(reachedOne, k, nShards int) string {
	if reachedOne == k && reachedOne < nShards-1 {
		return ""
	}
	return fmt.Sprintf("THE SURVIVOR FETCH IS NO LONGER BUDGETED TO k — one honest in-range claim gathered %d survivors (fetched + already held), want k = %d and strictly below n−1 = %d (n=%d).\n"+
		"  IF IT IS %d, the k-budget in fetchSurvivors was removed and the walk runs the whole complement again: an unsigned claim costs the judge\n"+
		"  the stripe width for a verification that consumes k, and the per-sender amplification arm above multiplies THAT number.\n"+
		"  IF IT IS BELOW k, the judge can no longer gather enough survivors to recompute and every honest claim now defers — check whether the\n"+
		"  budget is being applied to refs rather than to SUCCESSFUL fetches, which is the failure mode the early exit exists to avoid.\n"+
		"  IF IT IS ANYTHING ELSE, the complement-of-one-position construction in judgeRepairClaim changed; re-derive before re-asserting.",
		reachedOne, k, nShards-1, nShards, nShards-1)
}

// rtRC1OutOfRangeRefused: THE POSITIVE ASSERTION THAT REPLACED PIN ARM (c) ON
// 2026-09-12. The pin it replaces recorded that nothing validated claim.ShardPos
// before the survivor loop, so a position outside 0.n−1 excluded NOTHING and cost
// the judge all n — one MORE fetch than an honest claim — four times over, because
// the deferral predicate could not tell a structurally impossible position from a
// transient short fetch.
//
// judgeRepairClaim now screens the claimed position against the manifest before any
// fetch, direction A, so the cost is ZERO. reachedOne is the anti-vacuity witness:
// an honest in-range claim must still reach shards, or a zero here is a dead
// fixture rather than a screen.
func rtRC1OutOfRangeRefused(outOfRangePos, reachedOOR, reachedOne, nShards int) string {
	if reachedOOR == 0 && reachedOne > 0 {
		return ""
	}
	return fmt.Sprintf("PIN 1 (c) IS RED — a claim naming position %d, outside 0..%d, reached %d distinct shards; the position screen must refuse it at ZERO. "+
		"An honest in-range claim reached %d (n = %d).\n"+
		"  IF reachedOOR IS NOW %d: the screen has been removed or bypassed and the ORIGINAL DEFECT IS BACK — an invalid position excludes no ref, so it costs\n"+
		"  the judge one MORE fetch than an honest claim, and the cerr deferral path multiplies that by four. Restore the screen; do not re-pin.\n"+
		"  IF reachedOne IS 0: the fixture never reached fetchSurvivors at all, so this arm is measuring nothing. Fix the fixture before reading the zero above.",
		outOfRangePos, nShards-1, reachedOOR, reachedOne, nShards, nShards)
}

func TestSurvivorFetchIsBoundedPerClaimant(t *testing.T) {
	const claims = 8

	// measure sends n claims as ONE BURST, inside one budget window, and then lets the judge
	// work. A sequential sender waits out each judgment (about a minute of simulated fetch
	// timeouts here), which is the honest rate and is inside the budget by design; the burst
	// is the attack the bound exists for.
	var deferred, preHeld int
	measure := func(n, pos int) (fetched int64, reached int, wire int, released, slashes, shards int) {
		s := newRepairAdv(t, 1201)
		s.fundEscrow(5_000_000)
		judge := s.careJudge()
		cs := newCountStore(judge.store)
		judge.store = cs

		_, parityID, _ := s.parityTarget()
		preHeld = s.stripeZeroHeldBy(judge, parityID)
		attacker := s.nodes[2]
		s.bond(attacker)
		// A holder that does not hold this parity shard: the retrievability leg
		// denies, so nothing is ever paid and nothing is ever slashed.
		claim := repairClaimFor(s.root, 0, pos, parityID, s.nodes[7].ID())
		data := s.claimData(judge, attacker.ID(), claim)
		for i := 0; i < n; i++ {
			judge.handleRepairClaim(attacker.ID(), ports.Message{Kind: ports.MsgRepairClaim, Data: data})
		}
		s.sched.Run()
		deferred = judge.Stats.RepairClaimsDeferred
		return cs.putBytes, len(cs.distinct), len(data), judge.Stats.BountiesReleased, judge.Stats.FalseRepairSlashes, s.shardFetches(cs)
	}

	// The stripe geometry comes from the fixture's own manifest, so the arms below
	// assert the DERIVATION (n−1, n) and not a transcribed constant.
	geom := newRepairAdv(t, 1201)
	k, nShards := geom.m.K, geom.m.N
	inRangePos, _, _ := geom.parityTarget()
	outOfRangePos := nShards + 5

	one, reachedOne, wire, rel1, sl1, shardsOne := measure(1, inRangePos)
	// The survivors one judgment gathered: the stripe shards it fetched, plus those the judge
	// already held, which the k budget counts without fetching. Placement decides how many it held
	// (1 on one fixture, 2 on another), so the fetched count alone equals k only by coincidence.
	survivorsOne := shardsOne + preHeld
	many, _, _, relN, slN, _ := measure(claims, inRangePos)
	if deferred != claims-repairClaimBurst {
		t.Fatalf("the judge deferred %d of a %d-claim burst; the budget judges %d and defers the rest", deferred, claims, repairClaimBurst)
	}

	t.Logf("PIN 1 MEASURED: k=%d n=%d; claim wire size = %d B; judge store writes for 1 claim = %d B over %d DISTINCT chunks, of which %d are the OBJECT'S OWN shards (+%d stripe shards already held = %d survivors); for %d claims = %d B (%.1f x one claim)",
		k, nShards, wire, one, reachedOne, shardsOne, preHeld, survivorsOne, claims, many, float64(many)/float64(one))
	t.Logf("PIN 1 the sender pays NOTHING for either arm: bounties released 1-arm=%d N-arm=%d, false-repair slashes 1-arm=%d N-arm=%d",
		rel1, relN, sl1, slN)

	// ── Preconditions. A pin that measures nothing is worse than no pin. ──
	if one <= 0 {
		t.Fatalf("PIN 1 VACUOUS: one claim caused %d bytes of survivor fetch — the probe never reached fetchSurvivors, so it measures nothing", one)
	}
	if rel1 != 0 || relN != 0 {
		t.Fatalf("PIN 1 PREMISE BROKEN: a bounty was released (%d/%d) — this probe must be the UNPAID arm so the cost is pure amplification", rel1, relN)
	}
	if sl1 != 0 || slN != 0 {
		t.Fatalf("PIN 1 PREMISE BROKEN: the sender was slashed (%d/%d) — this probe must name the REAL shard id so no punishment offsets the cost", sl1, slN)
	}
	if nShards-1 == k {
		t.Fatalf("PIN 1 FIXTURE DEGENERATE: the fixture stripe has k=%d n=%d, so n−1 == k and the mechanism arm below cannot distinguish "+
			"a fetch budgeted to k from one that is not. Re-point the fixture at a stripe with n−1 > k before believing this pin.", k, nShards)
	}

	// ── (a) — a burst from one claimant costs at most repairClaimBurst claims. ──
	if msg := rtRC1BoundedPerClaimant(claims, one, many, reachedOne); msg != "" {
		t.Fatal(msg)
	}

	// ── PIN (b) — an in-range claim reaches n−1 shards, NOT k. ──
	// This is the arm that holds the record correction. survivorRefs is the
	// complement of ONE position over the stripe, and fetchStripeByColumn walks it
	// to the end; VerifyByRecompute needs only k.
	if msg := rc1SurvivorBudget(survivorsOne, k, nShards); msg != "" {
		t.Fatal(msg)
	}

	// ── (c), NO LONGER A PIN — an OUT-OF-RANGE position is REFUSED BEFORE THE FETCH. ──
	// Converted from a pin to a positive assertion on 2026-09-12 when direction A's
	// position screen landed and reddened it, which is what a pin is for. The screen
	// judges claim.ShardPos against the manifest alone, so an invalid position now
	// matches no ref AND buys no fetch, where it used to buy all n.
	_, reachedOOR, _, relOOR, slOOR, shardsOOR := measure(1, outOfRangePos)
	t.Logf("PIN 1 MEASURED (out-of-range pos=%d): %d of the OBJECT'S OWN shards fetched (%d chunks written in all, the extra one being the manifest); bounties=%d slashes=%d",
		outOfRangePos, shardsOOR, reachedOOR, relOOR, slOOR)
	if msg := rtRC1OutOfRangeRefused(outOfRangePos, shardsOOR, shardsOne, nShards); msg != "" {
		t.Fatal(msg)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// PIN 2 — a replay of the SAME claim pays AGAIN.
//
// THE RULE THIS PIN RECORDS THE ABSENCE OF: a (root, stripe, position) is
// repaired once, so the second byte-identical claim for that position should draw
// nothing from the escrow. It draws the full bounty a second time.
//
// PIN. GREEN today. It goes RED when the dedup lands.
// ─────────────────────────────────────────────────────────────────────────────
// pin2Dedup: THE POSITIVE ASSERTION THAT REPLACED PIN 2.
// The pin it replaces recorded that a byte-identical replay drew a SECOND payment of
// the same size out of the same escrow and released a second time. Node-side dedup
// keyed (root, stripe, position) on PAID landed and reddened it, which is what a pin
// is for, direction D.
//
// The rule asserted now: a position this judge has already PAID for draws ZERO on
// every later claim, releases nothing further, and the refusal is COUNTED. The
// counter matters — a silent refusal reads in the journal exactly like a lost claim.
// The record lives on the Node because credit.Ledger keys its escrow on ROOT ALONE
// and carries no per-position state at all.
// TEETH: TestRTRC_PinsFireOnTheirRemediations.
func pin2Dedup(firstPaid, secondPaid int64, firstReleases, secondReleases, duplicates, pos int, rootPfx, shardPfx []byte, holder string) string {
	if secondPaid == firstPaid && secondReleases == firstReleases && duplicates == 1 {
		return ""
	}
	return fmt.Sprintf("PIN 2 IS RED — a replayed claim for an already-PAID position did not draw zero: EscrowPaid %d -> %d (delta %d, want 0), "+
		"BountiesReleased %d -> %d (want unchanged), duplicates refused = %d (want 1). Claim was root=%x stripe=0 pos=%d shard=%x holder=%s.\n"+
		"  IF THE DELTA IS %d, THE ORIGINAL DEFECT IS BACK: the replay paid the full bounty again, and the drain is DIRECTED — repairproof.RepairClaim\n"+
		"  is unsigned and the payee is claim.Holder, a field of the message — so the size of the per-replay draw is the severity.\n"+
		"  IF THE DELTA IS 0 BUT duplicates IS 0: the claim was refused somewhere EARLIER than the dedup, so this gate is green for a cause it never\n"+
		"  reaches. Find what refused it before believing the zero.\n"+
		"  ⚠ IF THE RECORD WAS MOVED FROM PAID TO JUDGED to make this pass: that is REFUTED. A judged-but-unpaid position must stay payable, and\n"+
		"  TestRepairJudge_DeniedPositionStaysPayable is the control that fires on it.",
		firstPaid, secondPaid, secondPaid-firstPaid, firstReleases, secondReleases, duplicates,
		rootPfx, pos, shardPfx, holder, firstPaid)
}

func TestReplayedClaimForAPaidPositionDrawsNothing(t *testing.T) {
	s := newRepairAdv(t, 1202)
	s.fundEscrow(5_000_000)
	judge := s.careJudge()

	pos, parityID, leafIdx := s.parityTarget()
	holder := s.nodes[9]
	s.stageShardOn(judge, holder, parityID, pos, leafIdx)
	s.sawLost(judge, 0, pos)

	claim := repairClaimFor(s.root, 0, pos, parityID, holder.ID())

	s.deliverClaim(judge, s.nodes[2].ID(), claim)
	firstPaid := s.ledger.EscrowPaid(s.root)
	firstReleases := judge.Stats.BountiesReleased
	if firstPaid <= 0 || firstReleases != 1 {
		t.Fatalf("PIN 2 PREMISE BROKEN: the FIRST claim did not pay (EscrowPaid=%d, BountiesReleased=%d) — a replay gate needs a paid first claim to replay",
			firstPaid, firstReleases)
	}

	// The same claim, byte-identical, delivered again by the same sender.
	s.deliverClaim(judge, s.nodes[2].ID(), claim)
	secondPaid := s.ledger.EscrowPaid(s.root)
	secondReleases := judge.Stats.BountiesReleased

	t.Logf("PIN 2 MEASURED: EscrowPaid after 1st claim = %d, after the identical replay = %d (delta %d); BountiesReleased %d -> %d; duplicates refused = %d",
		firstPaid, secondPaid, secondPaid-firstPaid, firstReleases, secondReleases, judge.Stats.BountyDuplicatePosition)

	if msg := pin2Dedup(firstPaid, secondPaid, firstReleases, secondReleases,
		judge.Stats.BountyDuplicatePosition, pos,
		s.root[:4], parityID[:4], holder.ID().String()[:8]); msg != "" {
		t.Fatal(msg)
	}

	// THE KEY IS THE POSITION, NOT THE ROOT. Without this arm a dedup that refused
	// every second claim on the object would pass the assertion above, and a real
	// second repair of a different position would silently stop being paid.
	otherPos, otherID, otherLeaf := s.m.K+1, s.m.ParityIDs()[1], len(s.m.ChunkIDs())+1
	if otherID == parityID {
		t.Fatal("PIN 2 PREMISE BROKEN: the fixture's first two parity shards share an id, so the second arm does not name a different position")
	}
	s.stageShardOn(judge, holder, otherID, otherPos, otherLeaf)
	s.sawLost(judge, 0, otherPos)
	s.deliverClaim(judge, s.nodes[2].ID(), repairClaimFor(s.root, 0, otherPos, otherID, holder.ID()))
	if judge.Stats.BountiesReleased != firstReleases+1 {
		t.Fatalf("a DIFFERENT position of the same object was refused: BountiesReleased=%d, want %d. The dedup key is (root, stripe, position); "+
			"keying it on the root alone would stop paying every repair after the first",
			judge.Stats.BountiesReleased, firstReleases+1)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// PIN 3, REDEEMED — a claim with NO LOSS is DENIED.
//
// THE RULE: a durability bounty pays for a REPAIR, so a shard that was never missing
// was never repaired, and copying it onto a second holder pays nothing. Both judging
// legs pass for such a copy, so the judge also requires prior loss: its own sweep saw
// the position unreachable, or no holder other than the claimed one serves it now.
//
// The arrangement is the no-loss one, and the test PROVES the no-loss premise before
// it judges: the shard is still retrievable from its ORIGINAL providers at the moment
// the claim is delivered. Nothing was rebuilt; a live copy was moved. Its counterpart
// over a REAL loss is TestRepair_HonestClaimIsPaid, which must stay green beside it.
// TEETH: TestRTRC_PinsFireOnTheirRemediations.
// ─────────────────────────────────────────────────────────────────────────────

// rc3NoLossDenied returns "" when a claim for a never-lost shard paid nothing,
// released nothing, and was refused for want of prior loss (not for another reason).
func rc3NoLossDenied(before, after int64, releases, noPriorLoss int) string {
	if after == before && releases == 0 && noPriorLoss == 1 {
		return ""
	}
	return fmt.Sprintf("a claim for a shard that was NEVER LOST was not refused for want of prior loss: EscrowPaid %d -> %d, "+
		"BountiesReleased=%d, BountyNoPriorLoss=%d (want no payment, no release, one prior-loss refusal). A payment means "+
		"the judge pays for copies again; a refusal with BountyNoPriorLoss=0 means something earlier refused it and this "+
		"test no longer reaches the rule it gates.", before, after, releases, noPriorLoss)
}

func TestClaimWithNoLossIsDenied(t *testing.T) {
	s := newRepairAdv(t, 1203)
	s.fundEscrow(5_000_000)
	judge := s.careJudge()

	pos, parityID, leafIdx := s.parityTarget()
	holder := s.nodes[9]
	s.stageShardOn(judge, holder, parityID, pos, leafIdx)

	// PROVE the no-loss premise: the shard is still live on the swarm, reachable
	// from the column's own providers, independently of the copy just staged.
	probe := s.nodes[3]
	reachable := false
	probe.resolveProviders(colKey(s.root, pos), func(provs []ports.NodeID) {
		for _, p := range provs {
			if p == holder.ID() {
				continue // the freshly-staged copy does not count as a survivor
			}
			reachable = true
		}
	})
	s.sched.Run()
	if !reachable {
		t.Fatalf("PREMISE BROKEN: no provider other than the staged holder answers for column %d — the shard may actually have been lost, so this is not a no-loss arrangement", pos)
	}

	before := s.ledger.EscrowPaid(s.root)
	claim := repairClaimFor(s.root, 0, pos, parityID, holder.ID())
	s.deliverClaim(judge, s.nodes[2].ID(), claim)
	after := s.ledger.EscrowPaid(s.root)

	t.Logf("the shard was NEVER missing (live on its original providers) and a copy was staged on %s; EscrowPaid %d -> %d, BountiesReleased=%d, BountyNoPriorLoss=%d",
		holder.ID().String()[:8], before, after, judge.Stats.BountiesReleased, judge.Stats.BountyNoPriorLoss)
	if msg := rc3NoLossDenied(before, after, judge.Stats.BountiesReleased, judge.Stats.BountyNoPriorLoss); msg != "" {
		t.Fatal(msg)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// THE TEETH. Each PIN pin above is a pure predicate; this test feeds each one the
// value it must FIRE on and the value it must accept.
//
// A pin that cannot fire reports green forever and is indistinguishable from one that
// works. Ablating the product is the right evidence, but an ablation that lives only in
// prose does not survive a context reset. Same mechanism as
// TestPublishedSizeGateRedensOnAnExactCount.
//
// THIS TEST IS NOT A PIN. Its polarity is ordinary: GREEN when each predicate can
// fire. It covers the CONVERTED predicates too — a positive assertion that cannot
// fire is decoration in exactly the way a pin that cannot fire is. Delete it in the
// same commit that retires the last predicate above.
//
// The THREE ARMS ARE EXERCISED SEPARATELY, deliberately. The ablations
// showed each arm is independently reddenable (a k-budget reddens the in-range arm
// alone; a ShardPos validation reddens the out-of-range arm alone), and a teeth test
// that only drove one arm would let the other two rot unobserved.
// ─────────────────────────────────────────────────────────────────────────────

func TestRTRC_PinsFireOnTheirRemediations(t *testing.T) {
	// The shipped geometry PIN 1 measures against: k=10, n=16.
	const k, nShards = 10, 16

	// --- PIN 1 (a), amplification. Pinned: 8 claims cost ~8x one claim. ---
	if msg := rtRC1BoundedPerClaimant(8, 1000, int64(repairClaimBurst)*1000, nShards-1); msg != "" {
		t.Fatalf("rtRC1BoundedPerClaimant fired on the bounded state it asserts: %s", msg)
	}
	if rtRC1BoundedPerClaimant(8, 1000, 8000, nShards-1) == "" {
		t.Fatal("rtRC1BoundedPerClaimant stayed silent when 8 claims cost 8x one — the unbounded state it replaced")
	}
	if rtRC1BoundedPerClaimant(8, 1000, 0, nShards-1) == "" {
		t.Fatal("rtRC1BoundedPerClaimant stayed silent when nothing was judged — a vacuous zero must fire")
	}

	// --- (b), in-range width. NO LONGER A PIN: asserted at the k budget. ---
	if msg := rc1SurvivorBudget(k, k, nShards); msg != "" {
		t.Fatalf("rc1SurvivorBudget fired on the budgeted width it asserts: %s", msg)
	}
	if rc1SurvivorBudget(nShards-1, k, nShards) == "" {
		t.Fatal("rc1SurvivorBudget stayed silent on the OLD n−1 width — the survivor budget " +
			"landing is what this arm exists to detect, and it is the number corrected")
	}

	// --- PIN 1 (c), out-of-range. NO LONGER A PIN: asserts the screen refuses at ZERO. ---
	if msg := rtRC1OutOfRangeRefused(nShards+5, 0, nShards-1, nShards); msg != "" {
		t.Fatalf("rtRC1OutOfRangeRefused fired on the screened state it asserts: %s", msg)
	}
	if rtRC1OutOfRangeRefused(nShards+5, nShards, nShards-1, nShards) == "" {
		t.Fatal("rtRC1OutOfRangeRefused stayed silent when an invalid position fetched all n — that is " +
			"the ORIGINAL defect returning, and this arm exists to catch the screen being removed")
	}
	if rtRC1OutOfRangeRefused(nShards+5, 1, nShards-1, nShards) == "" {
		t.Fatal("rtRC1OutOfRangeRefused stayed silent at ONE fetch — the assertion is zero fetches, not " +
			"fewer than an honest claim, or a screen that leaked a single fetch would land unnoticed")
	}
	if rtRC1OutOfRangeRefused(nShards+5, 0, 0, nShards) == "" {
		t.Fatal("rtRC1OutOfRangeRefused stayed silent when the HONEST arm also reached zero — that is a " +
			"dead fixture reporting a screen, the vacuity this arm's anti-vacuity witness exists to catch")
	}

	// ---, a replay of a PAID position draws nothing. NO LONGER A PIN. ---
	pfx := []byte{1, 2, 3, 4}
	if msg := pin2Dedup(100, 100, 1, 1, 1, 3, pfx, pfx, "holder00"); msg != "" {
		t.Fatalf("pin2Dedup fired on the deduped state it asserts: %s", msg)
	}
	if pin2Dedup(100, 200, 1, 2, 0, 3, pfx, pfx, "holder00") == "" {
		t.Fatal("pin2Dedup stayed silent when the replay paid the full bounty AGAIN and released a " +
			"second time — that is the original PIN 2 defect returning")
	}
	if pin2Dedup(100, 400, 1, 2, 0, 3, pfx, pfx, "holder00") == "" {
		t.Fatal("pin2Dedup stayed silent when the replay paid MORE than the first claim — the WORSE " +
			"case the message names would land unnoticed")
	}
	if pin2Dedup(100, 100, 1, 1, 0, 3, pfx, pfx, "holder00") == "" {
		t.Fatal("pin2Dedup stayed silent when the replay drew zero but NO duplicate was counted — a " +
			"gate green for a cause it never reaches is the fixture-posture scar, and the counter is " +
			"what distinguishes 'the dedup refused it' from 'something earlier refused it'")
	}

	// --- PIN 3, REDEEMED: a no-loss claim is denied for want of prior loss. ---
	if msg := rc3NoLossDenied(0, 0, 0, 1); msg != "" {
		t.Fatalf("rc3NoLossDenied fired on the rule it asserts: %s", msg)
	}
	if rc3NoLossDenied(0, 5000, 1, 0) == "" {
		t.Fatal("rc3NoLossDenied stayed silent when a no-loss claim PAID — the defect it exists to catch")
	}
	if rc3NoLossDenied(0, 0, 0, 0) == "" {
		t.Fatal("rc3NoLossDenied stayed silent on a refusal for some OTHER reason — the counter is what " +
			"shows the prior-loss rule, not an earlier gate, refused it")
	}
}

// TestUnbondedClaimantIsDenied: a claim from a claimant with no committed bond is
// refused before any survivor is fetched, even when everything else about it would
// pay (a real copy on the holder, a recorded loss). A false claim is answered by
// slashing the claimant's bond; with no bond it would cost nothing. The control is
// the same claim from a bonded claimant, which pays.
func TestUnbondedClaimantIsDenied(t *testing.T) {
	s := newRepairAdv(t, 1207)
	s.fundEscrow(5_000_000)
	judge := s.careJudge()
	pos, parityID, leafIdx := s.parityTarget()
	holder := s.nodes[9]
	s.stageShardOn(judge, holder, parityID, pos, leafIdx)
	s.sawLost(judge, 0, pos)

	unbonded, bonded := s.nodes[2].ID(), s.nodes[3].ID()
	judge.claimantBonded = func(id ports.NodeID) bool { return id != unbonded }
	claim := repairClaimFor(s.root, 0, pos, parityID, holder.ID())

	before := s.ledger.EscrowPaid(s.root)
	s.deliverClaim(judge, unbonded, claim)
	if paid := s.ledger.EscrowPaid(s.root); paid != before || judge.Stats.ClaimantUnbonded != 1 || judge.Stats.BountiesReleased != 0 {
		t.Fatalf("an unbonded claimant's claim was not refused for its bond: EscrowPaid %d -> %d, ClaimantUnbonded=%d, BountiesReleased=%d",
			before, paid, judge.Stats.ClaimantUnbonded, judge.Stats.BountiesReleased)
	}
	s.deliverClaim(judge, bonded, claim)
	if judge.Stats.BountiesReleased != 1 {
		t.Fatalf("control: the same claim from a bonded claimant did not pay (BountiesReleased=%d)", judge.Stats.BountiesReleased)
	}
}

// TestFalseClaimBecomesSlashEvidence: a judge holding a chain that catches a signed
// claim naming a shard the manifest does not commit at that leaf turns it into slash
// evidence: one proof, queued, that verifies under the judge's own chain id and era
// floor, naming the claimant. TestFalseRepairClaimIsSlashedOnChain carries such a proof
// to commitment.
func TestFalseClaimBecomesSlashEvidence(t *testing.T) {
	s := newRepairAdv(t, 1211)
	s.fundEscrow(5_000_000)
	judge := s.careJudge()
	// The judge reads the object's entry from its chain, so the chain carries it.
	entry, ok, err := s.reg.Lookup(context.Background(), s.root)
	if err != nil || !ok {
		t.Fatalf("setup: the fixture's object has no registry entry: %v", err)
	}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{entry}}
	jkey := identity.FromSeed(1001).Signer() // s.nodes[1], the fixture's judge
	chain.Sign(g, jkey)
	ch := chain.New(chain.Config{Quorum: 1}, func(ports.NodeID) int64 { return 0 })
	if err := ch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	judge.EnableChain(ch, jkey)

	pos, _, _ := s.parityTarget()
	claimant := s.nodes[2].ID()
	lie := repairClaimFor(s.root, 0, pos, ports.ChunkID(ports.HashBytes([]byte("never committed here"))), s.nodes[9].ID())
	s.deliverClaim(judge, claimant, lie)

	if judge.Stats.FalseRepairReports != 1 || len(judge.pendingSlashes) != 1 {
		t.Fatalf("a false claim did not become one queued slash proof: reports=%d queued=%d", judge.Stats.FalseRepairReports, len(judge.pendingSlashes))
	}
	e := judge.pendingSlashes[0]
	if e.FalseRepair == nil || e.CulpritID() != claimant {
		t.Fatalf("the queued proof is not a false-repair proof against the claimant: %+v", e.CulpritID())
	}
	if err := chain.CheckEquivocation(&e, judge.chainID(), judge.eraFloor()); err != nil {
		t.Fatalf("the judge queued evidence its own chain refuses: %v", err)
	}
}

// TestOverlappingSurvivorFetchesKeepEachOthersShards: two judgments fetching survivors of the
// SAME stripe at once must each end with what they fetched. A judgment drops, when it finishes,
// the survivors it fetched for itself; a second judgment that found one of those already present
// (because the first had just fetched it) counted it without fetching it, and lost it when the
// first one's cleanup ran — leaving it short of k and the claim unjudgeable. The interleave is
// forced: A fetches positions 0-9 and B, started while A is part-way, needs 5-14, so B is still
// fetching 10-14 when A finishes and drops 0-9.
func TestOverlappingSurvivorFetchesKeepEachOthersShards(t *testing.T) {
	s := newRepairAdv(t, 1213)
	judge := s.careJudge()
	refs := s.stripeRefsOf(0)
	k := s.m.K
	if len(refs) < k+5 {
		t.Fatalf("fixture: stripe 0 stores %d shards, need at least k+5 = %d", len(refs), k+5)
	}
	a, b := refs[0:k], refs[5:k+5]
	var aGot, bGot map[int][]byte
	judge.fetchSurvivors(s.root, k, a, func(sv map[int][]byte, _ int) { aGot = sv })
	// Run A until it holds some, but not all, of its survivors.
	held := func() int {
		n := 0
		for _, r := range a {
			if ok, _ := judge.store.Has(bg(), r.id); ok {
				n++
			}
		}
		return n
	}
	for i := 0; i < 400 && held() < 7; i++ {
		s.sched.RunUntil(s.sched.Now().Add(5 * ports.Millisecond))
	}
	if h := held(); h < 6 || h >= k || aGot != nil {
		t.Fatalf("fixture: could not stop A part-way (it holds %d of %d, done=%v)", h, k, aGot != nil)
	}
	judge.fetchSurvivors(s.root, k, b, func(sv map[int][]byte, _ int) { bGot = sv })
	s.sched.Run()
	if len(aGot) < k {
		t.Fatalf("A ended with %d survivors, want %d", len(aGot), k)
	}
	if len(bGot) < k {
		t.Fatalf("B ended with %d survivors, want %d — it lost shards the overlapping judgment dropped", len(bGot), k)
	}
}

// judgeSawHolders runs the judge's own sweep probe for (stripe 0, pos) and records the holders it
// confirms, as a repair sweep does.
func (s *repairAdv) judgeSawHolders(t *testing.T, judge *Node, id ports.ChunkID, pos int) map[ports.NodeID]bool {
	t.Helper()
	var seen map[ports.NodeID]bool
	judge.probeShard(id, colKey(s.root, pos), false, func(ok bool, _ map[uint64]bool, h map[ports.NodeID]bool) {
		if ok {
			judge.noteHolders(bountyPosKey{root: s.root, stripe: 0, pos: pos}, h)
			seen = h
		}
	})
	s.sched.Run()
	if len(seen) == 0 {
		t.Fatalf("fixture: the judge's sweep confirmed no holder for position %d", pos)
	}
	return seen
}

// TestRepairPlacedOnSeveralHoldersIsPaid: a repair that leaves the rebuilt shard on more than one
// new holder (a caretaker places to its replication) is a real repair, and a judge that saw who
// held the position before the loss pays it — none of those holders serves it now. A judge with no
// such record cannot tell the extra copy from a live original, and keeps the strict refusal.
func TestRepairPlacedOnSeveralHoldersIsPaid(t *testing.T) {
	s := newRepairAdv(t, 46)
	s.fundEscrow(5_000_000)
	judge := s.careJudge()
	paramedic := s.nodes[2]
	pos, parityID, leafIdx := s.parityTarget()
	before := s.judgeSawHolders(t, judge, parityID, pos)

	s.loseStripePosition(t, s.nodes[3], parityID, pos)
	holder, extra := s.nodes[9], s.nodes[10]
	if before[holder.ID()] || before[extra.ID()] {
		t.Fatal("fixture: the new holders must not be holders the judge saw before the loss")
	}
	s.rebuildLostShard(t, paramedic, holder, 0, pos, parityID, leafIdx)
	s.stageShardOn(paramedic, extra, parityID, pos, leafIdx) // the repair's second copy
	claim := repairClaimFor(s.root, 0, pos, parityID, holder.ID())

	s.deliverClaim(judge, paramedic.ID(), claim)
	if judge.Stats.BountiesReleased != 1 {
		t.Fatalf("a repair left on two new holders was not paid by a judge that saw the prior holders: BountiesReleased=%d, BountyNoPriorLoss=%d",
			judge.Stats.BountiesReleased, judge.Stats.BountyNoPriorLoss)
	}
	blind := s.careJudgeOn(12)
	s.deliverClaim(blind, paramedic.ID(), claim)
	if blind.Stats.BountiesReleased != 0 || blind.Stats.BountyNoPriorLoss != 1 {
		t.Fatalf("control: a judge with no record of the position must keep the strict refusal (the extra copy could be a live original); released=%d noPriorLoss=%d",
			blind.Stats.BountiesReleased, blind.Stats.BountyNoPriorLoss)
	}
}

// TestCopyOfALiveShardIsDeniedWithHistory: the copy attack against a judge that has swept the
// position — the holders it saw still serve the shard, so nothing was lost and nothing is paid.
func TestCopyOfALiveShardIsDeniedWithHistory(t *testing.T) {
	s := newRepairAdv(t, 1203)
	s.fundEscrow(5_000_000)
	judge := s.careJudge()
	pos, parityID, leafIdx := s.parityTarget()
	s.judgeSawHolders(t, judge, parityID, pos)
	holder := s.nodes[9]
	s.stageShardOn(judge, holder, parityID, pos, leafIdx)
	before := s.ledger.EscrowPaid(s.root)
	s.deliverClaim(judge, s.nodes[2].ID(), repairClaimFor(s.root, 0, pos, parityID, holder.ID()))
	if msg := rc3NoLossDenied(before, s.ledger.EscrowPaid(s.root), judge.Stats.BountiesReleased, judge.Stats.BountyNoPriorLoss); msg != "" {
		t.Fatal(msg)
	}
}

// TestDeferredRepairClaimsAreResentAndJudged is the precondition the per-claimant budget rests
// on: a claim the judge defers is not lost. A paramedic sends a burst of four claims to one judge
// through the real emit path; the judge judges repairClaimBurst of them and defers the rest with a
// retry-after, and the paramedic re-sends each deferred claim until it is judged. All four end up
// judged, at four claims' worth of survivor fetch.
func TestDeferredRepairClaimsAreResentAndJudged(t *testing.T) {
	const claims = 4
	run := func(n int) (fetched int64, deferred, resent, judged int) {
		s := newRepairAdv(t, 1201)
		s.fundEscrow(5_000_000)
		judge := s.careJudge()
		cs := newCountStore(judge.store)
		judge.store = cs
		pos, parityID, _ := s.parityTarget()
		paramedic := s.nodes[2]
		s.bond(paramedic)
		data := s.claimData(judge, paramedic.ID(), repairClaimFor(s.root, 0, pos, parityID, s.nodes[7].ID()))
		for i := 0; i < n; i++ {
			paramedic.sendRepairClaim(judge.ID(), data, 0)
		}
		s.sched.Run()
		return cs.putBytes, judge.Stats.RepairClaimsDeferred, paramedic.Stats.RepairClaimsResent, judge.Stats.RepairClaimsJudged
	}
	one, _, _, _ := run(1)
	all, deferred, resent, judged := run(claims)
	t.Logf("one claim: %d B judged; a burst of %d: %d B judged, %d deferred, %d re-sent, %d judged", one, claims, all, deferred, resent, judged)
	if one <= 0 {
		t.Fatal("VACUOUS: one claim sent through the emit path reached no survivor fetch")
	}
	if deferred < claims-repairClaimBurst || resent < deferred {
		t.Fatalf("the judge deferred %d and the paramedic re-sent %d; want at least %d deferred, each re-sent", deferred, resent, claims-repairClaimBurst)
	}
	// Every claim is judged: the count, not the bytes. Concurrent judgments of one stripe share
	// the survivors one of them already fetched, so a burst's bytes fall short of claims × one by an
	// amount that moves with placement (3.55× on one fixture, 3.37× on another) and cannot tell a
	// lost claim from a shared fetch. Bytes stay as the vacuity check above and the log line.
	if judged != claims {
		t.Fatalf("a burst of %d claims ended with %d judged (%d deferred, %d re-sent): a deferred claim was lost", claims, judged, deferred, resent)
	}
}
