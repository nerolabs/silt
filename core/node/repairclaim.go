// H7 proof-of-correct-repair — the node/network wiring (design doc §6, §8, §8b).
//
// A caretaker that rebuilds a lost shard and pushes it to a fresh holder emits a
// MsgRepairClaim (repairStripe, repair.go). This file is the OTHER side: a
// caretaker-judge that receives such a claim and independently decides whether to
// release the object's durability bounty to the holder — never trusting the claim
// on its face.
//
// The judge runs the two legs the pure core/repairproof package defines, split by
// their trust properties (design §6):
//
// - CORRECTNESS (deterministic, publicly recomputable): first SCREEN the claimed
// position against the manifest alone, at zero network cost — a position the
// manifest does not list for that stripe DENIES, and a listed position whose
// committed id disagrees with claim.ShardID SLASHES. Only then fetch the
// stripe's survivor shards — EVERY manifest-listed position except the one the
// claim names, so n−1 on a full stripe and NOT k. There is no early exit once k
// are in hand. Each survivor is verified against its own manifest-committed id,
// then the claimed position is recomputed (repairproof.VerifyByRecompute, which
// NEEDS k; the fetch is simply not budgeted to k).
//
// ⚠ THE SCREEN IS THE ONLY LIVE ROUTE TO THE SLASH (credit.SlashFalseRepair). This
// paragraph used to say a claim whose RECOMPUTE disagrees with the committed shard
// id is a self-attributing lie. Corrected 2026-09-12: since the screen that case has
// no reachable instance. Over the claimant's whole input set the screen forces
// claim.ShardID == the manifest-committed id, fetchSurvivors hash-verifies every
// survivor against its OWN committed id, and realData comes from the judge's
// manifest — so correctnessOK is a function of the MANIFEST ALONE. A false return
// from the recompute leg is a manifest-consistency failure (ReconstructStripe
// failing, or the recomputed target mis-hashing — publisher faults), not a
// claimant-attributable lie, even though repairproof.Decide still slashes it. The
// lie is now caught EARLIER and MORE attributably, at zero network cost, by the
// screen: the id comparison needs no survivors and cannot be confounded by a
// publisher-inconsistent manifest. That is why the screen must SLASH and not merely
// deny, direction A — a screen that denied would land as a validation and silently
// RETIRE the punishment. The recompute leg is also unreachable by an HONEST
// paramedic: repairStripe hash-checks every ref of the stripe against its committed
// id and bails before emitRepairClaim, so a self-inconsistent stripe never produces
// a claim at all.
//
// - RETRIEVABILITY (where independent verifiers add value): challenge the named
// holder with an identity-bound spot check (repairproof.RepairChallengeSeed
// closes the relay/double-count), so a data-less relay can't collect. A
// retrievability shortfall DENIES the bounty but does not slash — it may be
// transient.
//
// The verdict is applied to THIS node's own ledger (PayBounty the holder /
// SlashFalseRepair the claimant): credit is per-node-local accounting, so each
// caretaker-judge settles independently and the τ-of-q quorum is the emergent
// property that τ honest judges independently reach release. Nothing here mints
// standing — PayBounty is `neutral`, SlashFalseRepair is `reduces` — so the γ→1/N
// firewall holds (the one load-bearing invariant, core/credit/invariant_a_test.go).
//
// ADVERSARY-SHAPE: capability=UntrustedClaimFields UNCOVERED: no fixture GRANTS AND CONTROLS FOR 'never trusting the claim on its face'. NARROWED 2026-09-12: the already-paid half is CLOSED -- node-side (root, stripe, pos) dedup on PAID, asserted by TestReplayedClaimForAPaidPositionDrawsNothing -- and the claimed position is now screened against the manifest before any fetch. That the position was ever LOST is now required (priorLoss), and TestClaimWithNoLossIsDenied drives attacker-chosen claim fields straight at the judge to assert it; its control is TestRepair_HonestClaimIsPaid over a real loss.
package node

import (
	"bytes"
	"fmt"
	"math"
	"slices"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/erasure"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/core/repairproof"
	"github.com/nerolabs/silt/ports"
)

// handleRepairClaim is the caretaker-judge for an inbound MsgRepairClaim. It runs
// the correctness + retrievability legs, settles the verdict on the local ledger,
// and replies MsgRepairVote{OK} with whether it released the bounty. A node that
// isn't a caretaker of the claimed object (no matching CareHandle → no layout key)
// cannot judge and replies OK=false without side effects.
//
// ADVERSARY-SHAPE: capability=JudgeWithoutCareHandle UNCOVERED: no fixture GRANTS AND CONTROLS FOR a non-caretaker a CareHandle or a layout key it should not have.
func (n *Node) handleRepairClaim(from ports.NodeID, msg ports.Message) {
	// Every deny NAMES ITS REASON in the journal.
	var claim repairproof.RepairClaim
	deny := func(reason string) {
		n.logf(ports.LogInfo, "repair claim denied", "reason", reason,
			"root", claim.Root, "shard", claim.ShardID, "claimant", from)
		n.reply(from, msg, ports.Message{Kind: ports.MsgRepairVote, OK: false})
	}

	signed, err := repairproof.UnmarshalSignedClaim(msg.Data)
	if err != nil {
		deny("malformed claim")
		return
	}
	claim = signed.Claim
	// THE ECONOMY GATE, AND IT BELONGS AHEAD OF EVERYTHING BELOW IT. A node not
	// running the repair economy pays no bounty, so every byte it spends judging is
	// spent for nothing — and this test used to sit at SETTLEMENT, after the registry
	// lookup, the manifest fetch and the whole survivor walk had already run. Measured
	// on the shipped geometry (k=10, n=16): a 110-byte unsigned claim cost such a node
	// 4,719,978 B over 10 distinct chunks, about 42,900x, and eight claims cost eight
	// times that, linearly.
	//
	// IT IS THE THIRD GATE IN A SET OF TWO, not a new policy. announceRepairQuorum and
	// emitRepairClaim are both already gated on this same switch, so a node with the
	// economy off never plants itself under careKey(root) and is never DISCOVERABLE as
	// a caretaker-judge, and never emits a claim of its own. Its honest inbound claim
	// traffic is therefore zero by construction: every claim reaching here arrived from
	// a peer that did not resolve it through the honest rendezvous. There was no honest
	// case to protect and the whole cost was attacker-directed.
	//
	// WHAT IT GIVES UP, stated rather than left to be found: an economy-off node no
	// longer slashes a claimant that names a shard id the manifest does not commit at
	// that position. That punishment was a reduction on a local ledger the node never
	// pays out of, delivered by a judge nobody could discover, and reported in a vote
	// the emitting paramedic discards (emitRepairClaim binds an empty reply callback).
	// A node that wants to judge turns the economy on.
	//
	// It narrows the work; it does not bound the count. The count is bounded below, for
	// a node running the economy, by the bonded-claimant check and the per-claimant
	// window budget (TestSurvivorFetchIsBoundedPerClaimant).
	//
	// ADVERSARY-SHAPE: NOT-A-DEFENCE: the careKey sentence above says why refusing costs nothing LEGITIMATE, not what stops an attack. The defence is the unconditional refusal on the next line, which holds against any sender whatever it knows: an adversary that planted a careKey record for an economy-off node, or simply dialled it directly, still gets the refusal and still buys 0 B. Nothing here assumes an adversary cannot reach or discover this node. The discoverability claim is checked anyway, by TestRepairClaimEconomyGateIsWhereTheOtherTwoAre, because the ARGUMENT for the gate rests on it even though the gate does not.
	if !n.cfg.RepairEconomy {
		deny("not running the repair economy — this node is not a caretaker-judge and plants no careKey record, so it judges nothing and pays nothing")
		return
	}
	// THE CLAIMANT SIGNED IT, AND IS THE SENDER. The signature is what makes a false
	// claim slashable on chain; a claim signed by someone other than the peer that sent
	// it would let a sender put a third party's name to a lie, so it is refused.
	if err := signed.Verify(n.chainID()); err != nil {
		deny("claim signature does not verify")
		return
	}
	if signed.Claimant() != from {
		deny("claim signed by a key other than its sender's")
		return
	}
	// BONDED CLAIMANTS ONLY. A false claim is answered by slashing the claimant's bond,
	// so a claimant with no committed bond on this judge's chain risks nothing and its
	// claim is a free bet on the escrow. Checked before any lookup or fetch: it costs
	// one chain read.
	if !n.claimantBonded(from) {
		n.Stats.ClaimantUnbonded++
		deny("the claimant holds no committed bond on this judge's chain")
		return
	}
	// THE PER-CLAIMANT BUDGET. Judging a claim fetches k survivor shards, so each claim a
	// sender can make costs this judge k shards of bandwidth. repairClaimBurst claims per
	// window are judged; the rest are refused with a retry-after, before any lookup or
	// fetch, and the paramedic re-sends them (emitRepairClaim), so an honest burst is
	// delayed rather than lost.
	if !n.allowWindowed(n.repairClaimRate, from, repairClaimBurst) {
		n.Stats.RepairClaimsDeferred++
		n.logf(ports.LogDebug, "repair claim over the claimant's budget; asked to retry", "claimant", from, "root", claim.Root)
		n.reply(from, msg, ports.Message{Kind: ports.MsgRepairVote, OK: false,
			Data: []byte(repairClaimRetry), Height: uint64(n.repairClaimRetryAfter(from) / ports.Second)})
		return
	}
	n.Stats.RepairClaimsJudged++
	n.logf(ports.LogDebug, "repair claim received",
		"root", claim.Root, "shard", claim.ShardID, "holder", claim.Holder, "claimant", from)
	ch, ok := n.careHandleFor(claim.Root)
	if !ok || n.reg == nil {
		deny("not a caretaker of this root, or no registry")
		return
	}
	n.lookupEntryAsync(n.reg, claim.Root, func(entry ports.Entry, ok bool, err error) {
		if err != nil || !ok {
			deny("registry lookup failed")
			return
		}
		// (Re)acquire the manifest — mostly a local cache hit for a caretaker — then
		// judge on the LAYOUT alone (the content keys stay sealed, M11).
		n.fetchManifestToKeep(entry, func(ferr error) {
			if ferr != nil {
				deny("manifest unreachable (transient)")
				return
			}
			if opens, ok := n.careHandleThatOpens(entry); ok {
				ch = opens
			}
			n.judgeRepairClaim(from, msg, signed, ch, entry, 0)
		})
	})
}

// judgeRetryAttempts bounds the deferred re-judgments of a transiently
// unjudgeable claim: three attempts spaced HolderCooldown apart span
// the negative-cache window and its first decay doubling.
const judgeRetryAttempts = 3

// judgeRepairClaim runs the two legs once the manifest is in hand and settles.
func (n *Node) judgeRepairClaim(from ports.NodeID, msg ports.Message, signed repairproof.SignedClaim, ch link.CareHandle, entry ports.Entry, attempt int) {
	claim := signed.Claim
	deny := func(reason string) {
		n.logf(ports.LogInfo, "repair claim denied", "reason", reason,
			"root", claim.Root, "shard", claim.ShardID, "claimant", from)
		n.reply(from, msg, ports.Message{Kind: ports.MsgRepairVote, OK: false})
	}

	m, err := pipeline.LoadLayout(bg(), n.store, entry, ch)
	if err != nil || m.K == 0 || len(m.Chunks) == 0 {
		deny("layout not loadable")
		return
	}
	p := erasure.Params{K: m.K, N: m.N}
	refs := storedShards(m, p)

	// Gather this stripe's shard refs: the target the claim names, its real-data
	// count, and every OTHER position as a candidate survivor.
	var stripeRefs, survivorRefs []shardRef
	realData := 0
	var targetRef shardRef
	targetListed := false
	for _, r := range refs {
		if r.stripe != claim.Stripe {
			continue
		}
		stripeRefs = append(stripeRefs, r)
		if r.pos < p.K {
			realData++
		}
		if r.pos != claim.ShardPos {
			survivorRefs = append(survivorRefs, r)
			continue
		}
		targetRef, targetListed = r, true
	}
	if len(stripeRefs) == 0 || realData == 0 {
		deny("no such stripe in this manifest")
		return
	}

	// POSITION SCREEN — the claimed position judged against the manifest ALONE,
	// before a single survivor is fetched. storedShards already built a ref for the
	// claimed position carrying its manifest-committed id; until 2026-09-12 the loop
	// above threw that ref away and nothing ever compared it to claim.ShardID.
	//
	// The two outcomes are deliberately DIFFERENT, and the difference is the
	// whole point of the screen, direction A:
	//
	// - A position the manifest does not list for this stripe is STRUCTURALLY
	// IMPOSSIBLE — out of range, or implicit-zero padding that is never stored and
	// never repaired. That is malformed input, so it DENIES, matching how every
	// other malformed claim on this path is treated. It is also the case that
	// never heals: VerifyByRecompute returns a structural error for it, the
	// deferral path below cannot tell that from a transient short-survivor fetch,
	// and the claim therefore cost the judge FOUR full stripe fetches — all n, one
	// MORE than an honest claim, because an out-of-range position excludes no ref.
	// Screened here it costs zero fetches and zero deferrals.
	// - A WELL-FORMED position whose claimed id disagrees with the id the manifest
	// commits to is a SELF-ATTRIBUTING LIE, and it is already slashable today
	// through the recompute leg. So this screen must SLASH it, not merely deny it.
	// A screen that denied would land as a validation and act as a silent RETIREMENT
	// of an existing punishment, leaving silt strictly weaker against the exact
	// adversary the slash was built for. The id comparison is MORE attributable than
	// the recompute path, not less: it needs no survivors and cannot be confounded
	// by a publisher-inconsistent manifest.
	if !targetListed {
		// No fetch, no deferral. Named separately from "no such stripe" so the journal
		// distinguishes a bad stripe from a bad position within a real stripe.
		deny(fmt.Sprintf("claimed position %d is not a stored position of stripe %d (out of range, or implicit-zero padding)",
			claim.ShardPos, claim.Stripe))
		return
	}
	if claim.LeafIndex != targetRef.leafIdx {
		// The claim names a leaf that is not this position's. Inconsistent, but not a
		// statement the root refutes, so it is denied rather than slashed.
		deny(fmt.Sprintf("claimed leaf %d is not the leaf of stripe %d position %d (%d)",
			claim.LeafIndex, claim.Stripe, claim.ShardPos, targetRef.leafIdx))
		return
	}
	if targetRef.id != claim.ShardID {
		n.logf(ports.LogWarn, "repair claim names a shard id the manifest does not commit at that position",
			"root", claim.Root, "stripe", claim.Stripe, "pos", claim.ShardPos,
			"claimed", claim.ShardID, "committed", targetRef.id, "claimant", from)
		n.settleRepairVerdict(from, claim, p, 0, 0, repairproof.Decision{Release: false, Slash: true})
		n.reportFalseRepair(signed, m)
		n.reply(from, msg, ports.Message{Kind: ports.MsgRepairVote, OK: false})
		return
	}

	// CORRECTNESS leg — fetch the survivors, verify each against its committed id,
	// recompute the claimed position and check it against the manifest anchor.
	//
	// ⚠ THE FETCH IS n−1 SHARDS ON A FULL STRIPE, NOT k. survivorRefs above
	// is the COMPLEMENT of claim.ShardPos over this stripe's
	// manifest-listed positions, and fetchSurvivors walks all of it — there
	// is no early exit once k are in hand. VerifyByRecompute needs k;
	// nothing budgets the FETCH to k, and no per-sender bound exists
	// refuted the remedy on its precondition. So one honest in-range claim
	// still costs the judge n−1 fetches. (Record correction 2026-09-12: the
	// entry and this comment both said "k survivors". Both were false in
	// the same direction — they understated the amplification the pin
	// exists to hold.)
	//
	// WHAT THE POSITION SCREEN ABOVE DID CLOSE: the all-n case. An out-of-range
	// claim.ShardPos used to exclude no ref, fetch all n — one MORE than an honest
	// claim — and then error out of VerifyByRecompute into the deferral path below,
	// which retries a structurally impossible claim FOUR times because its predicate
	// is `cerr != nil` and cannot tell "too few survivors" (transient) from "target
	// out of range" (never heals). That claim now costs zero fetches and zero
	// deferrals. Every cerr that still reaches the deferral path is a genuine
	// short-survivor fetch, and with the short-final-stripe `present` fix in
	// repairproof it is genuinely transient: padding now counts toward k, so no
	// geometry is permanently unjudgeable.
	n.fetchSurvivors(m.Root(), m.K, survivorRefs, func(survivors map[int][]byte, reachable int) {
		correctnessOK, cerr := repairproof.VerifyByRecompute(p, survivors, realData, claim.ShardPos, claim.ShardID)
		if cerr != nil {
			// Structurally un-judgeable — usually TOO FEW SURVIVORS, and
			// usually TRANSIENT: a claim arrives moments after the
			// repair-time fetch storm, when live-but-slow holders sit
			// freshly stamped in the negative cache (a single 2s holder
			// dial misses under load) and the judge's own working set was
			// just dropped. Claim emission is one-shot, so a terminal deny
			// here loses the bounty FOREVER for a 30s condition — the
			// captured sub-mode (survivors fetched=2.5 of k=10, 4ms after
			// the judge's own rebuild). DEFER instead: re-judge after
			// HolderCooldown (the duration of the very transient being
			// waited out), bounded; deny with the reason only when retries
			// exhaust. Never a slash — not an attributable lie either way.
			if attempt < judgeRetryAttempts {
				n.logf(ports.LogInfo, "repair claim deferred — survivors transiently short",
					"root", claim.Root, "shard", claim.ShardID,
					"fetched", len(survivors), "need", p.K, "attempt", attempt+1)
				n.clock.AfterFunc(n.cfg.HolderCooldown, func() {
					n.judgeRepairClaim(from, msg, signed, ch, entry, attempt+1)
				})
				return
			}
			deny(fmt.Sprintf("unjudgeable: %v (survivors fetched=%d of k=%d needed, %d attempts)", cerr, len(survivors), p.K, attempt+1))
			return
		}

		// shardBytes for the relative bounty price: every shard in a stripe is
		// equal-length, so any survivor's length is the shard size. The price
		// FORMULA is credit.RepairBountyBase's and is deliberately not restated
		// in this package: it moved at and again at F1, and every
		// restatement here went stale both times.
		shardBytes := int64(0)
		for _, s := range survivors {
			shardBytes = int64(len(s))
			break
		}

		// RETRIEVABILITY leg — challenge the named holder under an identity-bound
		// seed. `reachable` counts the survivors in hand. The bounty is priced on those, the
		// freshly placed target, and the rest of the stripe still served (countServed).
		n.challengeHolderRetrievability(m, ch, claim, func(retrOK bool) {
			n.logf(ports.LogDebug, "repair claim holder challenge",
				"root", claim.Root, "holder", claim.Holder, "ok", retrOK)
			decision := repairproof.Decide(correctnessOK, []bool{retrOK}, n.cfg.RepairQuorumTau)
			if !decision.Release {
				n.settleRepairVerdict(from, claim, p, shardBytes, reachable+1, decision)
				n.reply(from, msg, ports.Message{Kind: ports.MsgRepairVote, OK: false})
				return
			}
			// PRIOR LOSS. Both legs above pass for a live shard merely COPIED to a new
			// holder, and a bounty pays for a repair: nothing was repaired unless the
			// position had been lost. No evidence of loss is a denial, never a slash —
			// a holder that came back, or a duplicate rebuild, is not a lie.
			n.priorLoss(claim, from, func(lost bool) {
				if !lost {
					n.Stats.BountyNoPriorLoss++
					deny(fmt.Sprintf("no prior loss: stripe %d position %d is still served by a holder it had before, and this node never saw it lost",
						claim.Stripe, claim.ShardPos))
					return
				}
				var unvisited []shardRef
				for _, r := range survivorRefs {
					if survivors[r.pos] == nil {
						unvisited = append(unvisited, r)
					}
				}
				// The padding of a short stripe is never stored and never lost.
				alive := reachable + 1 + (p.K - realData)
				n.countServed(m.Root(), unvisited, func(more int) {
					n.settleRepairVerdict(from, claim, p, shardBytes, alive+more, decision)
					n.reply(from, msg, ports.Message{Kind: ports.MsgRepairVote, OK: true}) // only once it is paid
				})
			})
		})
	})
}

// bountyPosKey is the coordinate a durability bounty is paid AGAINST: one shard
// position of one stripe of one object. It is the key of Node.bountyPaid, and it
// is deliberately NOT the shard's content id — see that field's doc for why.
type bountyPosKey struct {
	root   ports.Hash
	stripe int
	pos    int
}

// settleRepairVerdict applies the verdict to THIS node's local ledger: release
// pays the holder from the object's escrow (capped by the rarest-shard multiplier),
// a correctness lie slashes the claimant. Both are balance/standing motions on the
// local ledger only — never consensus state (design §8b).
func (n *Node) settleRepairVerdict(claimant ports.NodeID, claim repairproof.RepairClaim, p erasure.Params, shardBytes int64, reachable int, d repairproof.Decision) {
	if n.ledger == nil {
		return
	}
	if d.Slash {
		n.ledger.SlashFalseRepair(claimant)
		n.Stats.FalseRepairSlashes++
		n.logf(ports.LogWarn, "false repair claim slashed", "root", claim.Root, "claimant", claimant, "shard", claim.ShardID)
		return
	}
	// The OFF path is a true no-op: economy off ⇒ no bounty disburses,
	// even though escrows still fill via the serve auto-skim.
	if !n.cfg.RepairEconomy {
		return
	}
	if !d.Release {
		// Verified but not released (retrievability shortfall past tau): name it —
		// a silent non-release reads as a lost claim in the journal.
		n.logf(ports.LogInfo, "repair claim not released", "root", claim.Root,
			"shard", claim.ShardID, "holder", claim.Holder)
		return
	}
	// DEDUP — a (root, stripe, position) is repaired once, so the second claim for
	// that position draws nothing. See Node.bountyPaid for why the record lives here
	// and not in the ledger, why it is keyed on the POSITION and not on claim.ShardID,
	// and why it is written on PAID and never on judged.
	pos := bountyPosKey{root: claim.Root, stripe: claim.Stripe, pos: claim.ShardPos}
	if n.bountyPaid[pos] {
		n.Stats.BountyDuplicatePosition++
		n.logf(ports.LogInfo, "repair bounty already paid for this position — claim draws nothing",
			"root", claim.Root, "stripe", claim.Stripe, "pos", claim.ShardPos,
			"shard", claim.ShardID, "holder", claim.Holder)
		return
	}
	{
		// Protocol price, relative to the erasure geometry: a repair is worth
		// the byte basis credit.RepairBountyCoeffNum/Den derives, scaled by the
		// rarest-shard multiplier, and credit.RepairBounty divides that whole
		// product into credits once.
		base := credit.RepairBountyBase(p.K, shardBytes)
		if base == 0 {
			// The geometry is below one credit of fetch, so the bounty is OFF for
			// this object. A bounty silently off reads as a lost claim; name it
			// and count it — the daemon has no chunk geometry at start-up to
			// refuse on. The zero is read on the UNMULTIPLIED base, never on the
			// price paid, so a stripe near the cliff (whose multiplier can lift
			// the price above zero) can never mask a geometry that pays nothing
			// on a healthy stripe.
			n.Stats.BountyBaseZero++
			n.logf(ports.LogWarn, "repair bounty base is ZERO for this geometry", "root", claim.Root,
				"k", p.K, "shardBytes", shardBytes, "bytesPerCredit", int64(credit.DeliveryBytesPerCredit),
				"fix", "publish with -chunk-size >= "+fmt.Sprint(credit.MinBountyChunkBytesFor(p.K, crypto.Overhead)))
		}
		// The whole price in ONE division, at the END: ⌊basis·(lost+1)/(U/p)⌋, not
		// ⌊basis/(U/p)⌋·(lost+1), with `basis` the per-repair byte quantity
		// credit.RepairBountyCoeffNum/Den derives. Flooring before the multiplier threw
		// away up to (n−k+1)−1 credits of the repairer's wage on every rare-stripe repair.
		bounty := credit.RepairBounty(p.K, p.N, reachable, shardBytes)
		paid := n.ledger.PayBounty(claim.Root, claim.Holder, bounty)
		if paid == 0 {
			// A release that pays NOTHING is an empty escrow on THIS judge's
			// ledger — narrate it, or paid=0 is unattributable.
			n.logf(ports.LogWarn, "repair bounty release paid nothing — escrow empty on this judge",
				"root", claim.Root, "holder", claim.Holder, "bounty", bounty)
			return
		}
		if paid > 0 {
			// Record the position ONLY here, where a payment actually happened. The
			// paid == 0 arm above returned without recording on purpose: an empty
			// escrow is not a payment, and the position stays claimable when the
			// object is re-endowed.
			n.bountyPaid[pos] = true
			n.Stats.BountiesReleased++
			if claim.Holder == n.id {
				// this judge just paid a bounty to itself. Counted where `paid`
				// returns and both ids are in hand. An honest judge never gets here.
				n.Stats.BountyPaidToSelf++
				n.Stats.BountyCreditsPaidToSelf += paid
			}
			// Narrate the funded horizon and the realised cost-per-repair (the g
			// input) so an operator watches the finite-but-renewable reserve draw
			// down, not just an opaque payment (D-S7; acceptance F7-style).
			snap := n.ledger.DurabilitySnapshot(claim.Root)
			n.logf(ports.LogInfo, "repair bounty released",
				"root", claim.Root, "holder", claim.Holder, "paid", paid,
				"reserve", snap.Balance, "cost/repair", credit.CostPerRepair(snap))
		}
	}
}

// fetchSurvivors pulls the stripe's survivor shards by column into the store,
// verifies each against its committed id, and returns the verified bytes keyed by
// stripe position plus the count reachable. It is a paramedic, not a hoarder:
// copies it did not already host are dropped afterwards, so judging a claim never
// silently turns a judge into a holder.
//
// THE FETCH IS BUDGETED TO k, WHICH IS WHAT THE VERIFIER NEEDS. survivorRefs is the
// complement of ONE position over the stripe, so it is n−1 long; walking it to the
// end cost the judge 15 shard fetches at the shipped k=10/n=16 for a verification
// that consumes 10. An inbound repair claim is UNSIGNED and free to send, so the
// gap between what the message costs its sender and what judging it costs the judge
// is pure amplification, and it was 50% wider than it needed to be. The budget does
// not close that gap — the per-sender half of it has no remedy that survives its own
// precondition, since claim emission is one-shot and a refused claim is lost
// forever — but it does stop the judge paying for shards no verdict will read.
//
// k COMES FROM THE MANIFEST THE JUDGE LOADED, never from the claim: a claimant that
// could name its own k would set it to 1 and the recompute would have nothing to
// check against.
func (n *Node) fetchSurvivors(root ports.Hash, k int, refs []shardRef, done func(survivors map[int][]byte, reachable int)) {
	// SHARED BORROWS. A survivor this node fetched for a judgment is borrowed, and dropped when
	// the judgment is done — unless another judgment of the same stripe still has it borrowed.
	// Concurrent judgments are ordinary (every position a caretaker rebuilds is claimed at once),
	// and a judgment that found a survivor present because ANOTHER had just fetched it would
	// otherwise lose it to that judgment's cleanup and come up short of k. A shard this node
	// already held is not a borrow, and it stays where it is.
	var borrowed []ports.ChunkID
	for _, r := range refs {
		if n.judgeBorrows[r.id] > 0 {
			n.judgeBorrows[r.id]++
			borrowed = append(borrowed, r.id)
			continue
		}
		if ok, _ := n.store.Has(bg(), r.id); ok {
			continue // genuinely held: not a borrow
		}
		n.judgeBorrows[r.id]++
		borrowed = append(borrowed, r.id)
	}
	enough := func(fetched int) bool { return k > 0 && fetched >= k }
	survivors := make(map[int][]byte, len(refs))
	arrived := func(r shardRef, data []byte) {
		// Trust a survivor only as far as its bytes hash to the id the manifest
		// committed — a survivor whose bytes don't match isn't a survivor.
		if ports.HashBytes(data) == r.id {
			survivors[r.pos] = data
		}
	}
	n.fetchStripeByColumn(root, refs, enough, dialSoleCandidate, arrived, func(_ []ports.ChunkID, _ map[uint64]int) {
		// The walk stops at k. The positions past it that this node already has cost nothing to
		// read, and each one counted lowers the bounty a stripe short of pieces would be paid.
		for _, r := range refs {
			if survivors[r.pos] == nil {
				if c, err := (workingStore{n}).Get(bg(), r.id); err == nil {
					arrived(r, c.Data)
				}
			}
		}
		for _, id := range borrowed {
			if _, still := n.judgeBorrows[id]; !still {
				continue // placed here for keeping while the judgment ran: no longer a borrow
			}
			if n.judgeBorrows[id]--; n.judgeBorrows[id] <= 0 {
				delete(n.judgeBorrows, id)
				n.dropHosted(id) // the last judgment to borrow it returns it
			}
		}
		done(survivors, len(survivors))
	})
}

// challengeHolderRetrievability issues one identity-bound spot check to the claim's
// holder for the repaired shard and reports whether it verifies: the holder must
// present a Merkle proof binding the shard to the object's root, the committed full
// leaf count, and the opened bytes of every leaf a seed bound to the holder's own
// identity samples (so a relayed answer opened the wrong leaves).
//
// "BINDING THE SHARD TO THE ROOT" IS NOW TRUE. The root is m.Root() — recomputed by
// this judge from the layout it loaded under its own care handle — and never
// claim.Root or the response's. claim.Root names which object's escrow pays the
// bounty and arrives from the claimant, so binding to it would let a claimant
// nominate the tree its own proof is checked against; and the judge already refuses
// a claim whose root is not the object it cares for, so the honest case is
// unaffected. Before this the leg read the RESPONSE's root, which made it a
// tautology: a holder that kept a shard id could name a one-leaf tree over it and
// satisfy the inclusion check while holding nothing of this object.
func (n *Node) challengeHolderRetrievability(m *manifest.Layout, ch link.CareHandle, claim repairproof.RepairClaim, done func(bool)) {
	// THE COMMITMENT OR NOTHING, the same rule the audit sweep runs: with no
	// committed shard root there is no number of the judge's own to check an
	// opened leaf against, so the leg denies rather than passing an unchecked
	// claim. Denying a bounty is recoverable; paying an unproven one is not.
	shardRoot, leafBytes, ok := shardCommitment(m, claim.ShardID)
	if !ok {
		done(false)
		return
	}
	want := shardLeaves(m.ChunkSize, leafBytes)
	n.rid++ // fresh deterministic base nonce, as the audit path draws one
	base := porChallengeSeed(n.rid)
	seed := repairproof.RepairChallengeSeed(base, claim.Holder)
	n.request(claim.Holder, ports.Message{
		Kind: ports.MsgChallenge, ChunkID: claim.ShardID,
		// The base rides along so the holder can confirm this challenge is bound to
		// IT and not forwarded from somewhere else; the derived seed is unchanged.
		PorSeed: seed[:], PorBase: base[:], PorCount: porSampleCount,
	}, func(resp ports.Message, err error) {
		if err != nil || !resp.Found || resp.Proof == nil ||
			!verifyStorageProofAgainst(*resp.Proof, claim.ShardID, m.Root()) || !blocksOK(resp.PorBlocks, want) {
			done(false)
			return
		}
		done(repairproof.VerifyRetrievability(shardRoot, want, leafBytes, claim.Holder, base,
			porSampleCount, parseOpenings(resp, min(porSampleCount, want))))
	})
}

// shardCommitment finds one shard's spot-check root in the layout it belongs to.
// The lookup is by SHARD ID against the committed leaf order, so a claim naming a
// shard this object does not contain resolves to nothing rather than to whichever
// root sat at the index the claimant supplied.
func shardCommitment(m *manifest.Layout, id ports.ChunkID) (ports.Hash, int, bool) {
	if m.LeafBytes <= 0 {
		return ports.Hash{}, 0, false
	}
	leaves := m.Leaves()
	if len(m.ShardRoots) != len(leaves) {
		return ports.Hash{}, 0, false
	}
	for i, leaf := range leaves {
		if ports.ChunkID(leaf) == id {
			var root ports.Hash
			copy(root[:], m.ShardRoots[i])
			return root, m.LeafBytes, true
		}
	}
	return ports.Hash{}, 0, false
}

// careKey is the rendezvous DHT key the caretakers of an object register under:
// hash(root ‖ "silt/care/v1"). It is how the quorum becomes DISCOVERABLE — only a
// care-link holder can judge a claim (it needs the layout key), and caretakers
// cluster near the manifest-chunk keys, not the root, so a repairer can't find
// them by walking to the root. Each caretaker announces itself here (Care), and a
// repairer resolves this key to reach the quorum. The domain separator keeps it
// from ever colliding with a real chunk hash's preimage.
//
// ADVERSARY-SHAPE: capability=CaretakerDiscoveryWithoutCareKey UNCOVERED: no fixture GRANTS AND CONTROLS FOR an adversary the caretaker set by walking to the root instead of the careKey rendezvous.
func careKey(root ports.Hash) ports.Hash {
	buf := make([]byte, 0, len(root)+len("silt/care/v1"))
	buf = append(buf, root[:]...)
	buf = append(buf, "silt/care/v1"...)
	return ports.HashBytes(buf)
}

// announceRepairQuorum makes this node discoverable as a caretaker-judge of root,
// by planting a provider record under careKey(root) on the nodes near that key. A
// no-op unless the bounty economy is on — non-bounty sims keep their exact prior
// traffic. Called from Care.
func (n *Node) announceRepairQuorum(root ports.Hash) {
	if !n.cfg.RepairEconomy {
		return
	}
	key := careKey(root)
	n.provs.Add(n.providerRecord(key)) // findable locally too
	n.announceAll([]ports.ChunkID{ports.ChunkID(key)}, func() {})
}

// emitRepairClaim is the claim-emit hook (design §8b): after a caretaker rebuilds
// a lost shard and places it on a fresh holder, it sends a MsgRepairClaim naming
// that holder to the object's caretaker quorum — resolved via the careKey
// rendezvous, so it reaches nodes that actually hold the layout key and can judge.
// Each judge verifies the two legs and settles the bounty on its own ledger; the
// paramedic keeps nothing and does not settle its own ledger from the claim (the
// holder is the payee).
//
// No-op unless the bounty economy is enabled (cfg.RepairEconomy) and the shard
// carries PoR tags (porKey != nil ⇒ the holder can answer the retrievability leg);
// a claim the holder could never satisfy is never worth emitting.
//
// ADVERSARY-SHAPE: NOT-A-DEFENCE: 'a claim the holder could never satisfy is never worth emitting' is an emit-side economy rule about the HONEST paramedic's own behaviour. It asserts no incapability of any adversary, and suppressing an emit an adversary would not make is not a defence.
func (n *Node) emitRepairClaim(root ports.Hash, r shardRef, holder ports.NodeID, auditable bool) {
	if !n.cfg.RepairEconomy || !auditable || holder == (ports.NodeID{}) {
		return
	}
	if !n.claimantBonded(n.id) {
		// Judges pay only a bonded claimant, so an unbonded one's claim is refused
		// everywhere; sending it only costs every judge a round trip.
		n.logf(ports.LogDebug, "repair claim not emitted: this node holds no committed bond", "root", root, "pos", r.pos)
		return
	}
	if n.signer == nil {
		return // a claim is signed by its claimant; an unkeyed node can make none
	}
	claim := repairproof.RepairClaim{
		Root: root, Stripe: r.stripe, ShardPos: r.pos, ShardID: r.id, Holder: holder, LeafIndex: r.leafIdx,
	}
	if n.forgeRepairClaims {
		claim.ShardID = ports.ChunkID(ports.HashBytes(append([]byte("forged:"), r.id[:]...)))
	}
	signed, err := repairproof.SignClaim(n.signer, n.chainID(), claim)
	if err != nil {
		return
	}
	data, err := signed.Marshal()
	if err != nil {
		return
	}
	n.Stats.RepairClaims++
	n.resolveProviders(ports.ChunkID(careKey(root)), func(quorum []ports.NodeID) {
		sent := 0
		for _, t := range quorum {
			if t == n.id || t == holder {
				continue // the paramedic doesn't judge its own claim; the holder isn't a judge
			}
			n.sendRepairClaim(t, data, 0)
			sent++
		}
		// A claim with no eligible judge dies silently and no bounty can ever
		// pay — reachable with a 2-caretaker quorum whenever the rebuilt shard
		// landed ON the other caretaker (self and holder are both excluded).
		// Narrate it: judge starvation must be a named event in the journal,
		// not an unexplained paid=0.
		if sent == 0 {
			n.logf(ports.LogWarn, "repair claim found no eligible judge",
				"root", root, "shard", r.id, "holder", holder, "quorum", len(quorum))
		}
	})
}

// careHandleFor returns this node's care-link for root, if it is a caretaker of
// it — the layout key that gates verification.
func (n *Node) careHandleFor(root ports.Hash) (link.CareHandle, bool) {
	for _, ch := range n.care {
		if ch.Root == root {
			return ch, true
		}
	}
	return link.CareHandle{}, false
}

// careHandleThatOpens returns the care link whose key opens entry's layout. A node can hold two
// links for one file, one of them wrong (Care). The manifest must be in the store.
func (n *Node) careHandleThatOpens(entry ports.Entry) (link.CareHandle, bool) {
	for _, ch := range n.care {
		if ch.Root != entry.Root {
			continue
		}
		if _, err := pipeline.LoadLayout(bg(), n.store, entry, ch); err == nil {
			return ch, true
		}
	}
	return link.CareHandle{}, false
}

// maxLossSeen bounds Node.lossSeen; lossEvidenceWindow is how long a loss this node's
// sweep observed stays evidence for a claim. A repair claim follows its loss within a
// few sweeps; an hour leaves margin for a slow, deferred judgment and no more.
const (
	maxLossSeen        = 4096
	lossEvidenceWindow = 3600 * ports.Second
)

// noteLoss records that this node's sweep just found a cared position unreachable.
func (n *Node) noteLoss(k bountyPosKey) {
	if _, ok := n.lossSeen[k]; !ok {
		if len(n.lossSeenOrder) >= maxLossSeen {
			delete(n.lossSeen, n.lossSeenOrder[0])
			n.lossSeenOrder = n.lossSeenOrder[1:]
		}
		n.lossSeenOrder = append(n.lossSeenOrder, k)
	}
	n.lossSeen[k] = n.clock.Now()
}

// holderSeen is when a judge's sweeps first and last confirmed a peer holding a position.
type holderSeen struct{ first, last ports.Time }

// heldByAge is how long a holder no sweep has re-confirmed stays in a judge's record, and
// maxHoldersPerPos bounds the record per position. A day outlasts any restart wave or
// connectivity blip, which is what a judge must see through (R3-2); a real holder that is gone
// longer than that is not evidence the position is live anyway.
const (
	heldByAge        = 24 * 3600 * ports.Second
	maxHoldersPerPos = 32
)

// noteHolders records the peers a sweep just confirmed holding a cared position. It ADDS to the
// record; it never replaces it. Replacing it was the third red team's R3-2: one sweep that
// missed a position's original holders (a restart wave, a judge's own connectivity blip) left
// the record naming only a copier's copy, the judge stopped asking the originals, and a bonded
// claimant drew a bounty for "repairing" a shard that was never lost.
//
// ADVERSARY-SHAPE: capability=CopyDuringHolderBlip fixture=TestABriefOutageOfTheOriginalHoldersDoesNotPayForALiveCopy
func (n *Node) noteHolders(k bountyPosKey, holders map[ports.NodeID]bool) {
	if len(holders) == 0 {
		return
	}
	now := n.clock.Now()
	rec, ok := n.heldBy[k]
	if !ok {
		if len(n.heldByOrder) >= maxLossSeen {
			delete(n.heldBy, n.heldByOrder[0])
			n.heldByOrder = n.heldByOrder[1:]
		}
		n.heldByOrder = append(n.heldByOrder, k)
		rec = make(map[ports.NodeID]holderSeen, len(holders))
		n.heldBy[k] = rec
	}
	for id := range holders {
		hs, seen := rec[id]
		if !seen {
			hs.first = now
		}
		hs.last = now
		rec[id] = hs
	}
	for id, hs := range rec {
		if now-hs.last > ports.Time(heldByAge) {
			delete(rec, id)
		}
	}
	for len(rec) > maxHoldersPerPos { // drop the least recently confirmed
		var oldest ports.NodeID
		first := true
		for id, hs := range rec {
			if first || hs.last < rec[oldest].last || (hs.last == rec[oldest].last && bytes.Compare(id[:], oldest[:]) < 0) {
				oldest, first = id, false
			}
		}
		delete(rec, oldest)
	}
}

// priorHolders returns the peers this node's sweeps confirmed for the position BEFORE they first
// confirmed the claimed holder: the holders a real repair replaced. The claimed holder, the
// claimant and this node are never among them. A holder first confirmed in the same sweep as the
// claimed one, or later, is a sibling of the repair (a rebuilt shard goes to several holders at
// once), not a prior holder. Sorted, for a deterministic walk.
//
// ADVERSARY-SHAPE: capability=SiblingAsPriorHolder fixture=TestPriorHoldersAreThoseConfirmedBeforeTheClaimedHolder
func (n *Node) priorHolders(k bountyPosKey, claim repairproof.RepairClaim, claimant ports.NodeID) []ports.NodeID {
	rec := n.heldBy[k]
	cut := ports.Time(math.MaxInt64)
	if hs, ok := rec[claim.Holder]; ok {
		cut = hs.first
	}
	var out []ports.NodeID
	for id, hs := range rec {
		if id == n.id || id == claim.Holder || id == claimant || hs.first >= cut {
			continue
		}
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b ports.NodeID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

// priorLoss reports whether the claimed position was lost before the repair the claim is for.
//
//   - If this node's sweeps confirmed holders for the position before the claimed holder
//     appeared, the claim stands only if NONE of those prior holders still serves the bytes.
//     Each is asked directly with a HasChunk round-trip, whether or not the DHT still lists it.
//     This holds even when this node's own sweep recorded the position lost: a sweep that
//     missed every original holder for a moment is not proof they lost it (R3-2).
//   - With no prior holder on record, a loss this node's sweep observed within
//     lossEvidenceWindow is the evidence.
//   - With neither, the strict form: no current provider but the claimed holder and the
//     claimant may serve it.
//
// The judge's own store never counts: judging other claims pulls survivors into it, so its
// copy says nothing about the swarm.
func (n *Node) priorLoss(claim repairproof.RepairClaim, claimant ports.NodeID, done func(bool)) {
	k := bountyPosKey{root: claim.Root, stripe: claim.Stripe, pos: claim.ShardPos}
	if prior := n.priorHolders(k, claim, claimant); len(prior) > 0 {
		n.noneServes(claim, prior, done)
		return
	}
	if at, ok := n.lossSeen[k]; ok && n.clock.Now()-at <= ports.Time(lossEvidenceWindow) {
		done(true)
		return
	}
	n.resolveProviders(colKey(claim.Root, claim.ShardPos), func(provs []ports.NodeID) {
		var others []ports.NodeID
		for _, pr := range provs {
			if pr != n.id && pr != claim.Holder && pr != claimant {
				others = append(others, pr)
			}
		}
		n.noneServes(claim, others, done)
	})
}

// countServed reports how many of refs another node still holds. The caller has counted the good ones
// this node holds, so one left in refs that is in its own store is damaged. A judge fetches only the k survivors it
// needs to check a repair, so without asking about the rest it would price every repair as one of a
// stripe about to be lost.
func (n *Node) countServed(root ports.Hash, refs []shardRef, done func(int)) {
	if !n.cfg.RepairEconomy {
		done(0) // nothing is paid, so nothing is priced
		return
	}
	served := 0
	var next func(i int)
	next = func(i int) {
		if i == len(refs) {
			done(served)
			return
		}
		n.probeShard(refs[i].id, colKey(root, refs[i].pos), false, func(ok bool, _ map[uint64]bool, _ map[ports.NodeID]bool) {
			if ok {
				served++
			}
			next(i + 1)
		})
	}
	next(0)
}

// noneServes asks each of peers, in order, whether it holds the claimed shard, and reports true
// only if none does.
func (n *Node) noneServes(claim repairproof.RepairClaim, peers []ports.NodeID, done func(bool)) {
	var try func(i int)
	try = func(i int) {
		if i >= len(peers) {
			done(true)
			return
		}
		pr := peers[i]
		n.request(pr, ports.Message{Kind: ports.MsgHasChunk, ChunkID: claim.ShardID},
			func(resp ports.Message, err error) {
				if err == nil && resp.Found {
					n.logf(ports.LogDebug, "repair claim: position still served by a prior holder",
						"root", claim.Root, "pos", claim.ShardPos, "by", pr)
					done(false)
					return
				}
				try(i + 1)
			})
	}
	try(0)
}

// reportFalseRepair turns a signed claim the manifest refutes into on-chain slash
// evidence: the claim beside the Merkle path of the leaf it names, from the object's
// root. Any validator verifies it with nothing but the root (chain.FalseRepairProof),
// and the slash evicts the claimant's bond on every replica.
func (n *Node) reportFalseRepair(signed repairproof.SignedClaim, m *manifest.Layout) {
	leaves := m.Leaves()
	idx := signed.Claim.LeafIndex
	pr, err := manifest.Prove(leaves, idx)
	if err != nil {
		return
	}
	e := chain.Equivocation{Culprit: signed.Pub, FalseRepair: &chain.FalseRepairProof{
		Claim: signed, Leaf: leaves[idx], Total: pr.Total, Path: pr.Path}}
	if err := chain.CheckEquivocation(&e, n.chainID(), n.eraFloor()); err != nil {
		n.logf(ports.LogWarn, "false repair claim could not be made into evidence", "claimant", signed.Claimant(), "err", err)
		return
	}
	n.Stats.FalseRepairReports++
	n.logf(ports.LogWarn, "false repair claim reported for on-chain slashing", "claimant", signed.Claimant(), "root", signed.Claim.Root)
	n.SubmitSlash(e)
}

// repairClaimBurst is how many claims ONE claimant may have judged per window
// (ChainSyncInterval, 30 s by default). Each judged claim fetches k survivor shards, so the
// burst bounds what one bonded sender can make a judge fetch: two claims' worth per window,
// however many it sends. An honest paramedic emits a claim per repair it completed, and a
// repair costs it k shard fetches of its own, so its rate is far below the burst except after
// a sweep that rebuilt several shards at once; those claims are refused with a retry-after and
// re-sent, delayed rather than lost.
const repairClaimBurst = 2

// repairClaimRetry marks a refusal that is a deferral: the judge has not judged the claim and
// asks the claimant to send it again after the vote's Height seconds.
const repairClaimRetry = "retry"

// maxRepairClaimSends bounds how many times a paramedic sends one claim to one judge.
const maxRepairClaimSends = 12

// repairClaimRetryAfter is when the claimant's window reopens at this judge.
func (n *Node) repairClaimRetryAfter(from ports.NodeID) ports.Duration {
	window := n.cfg.ChainSyncInterval
	if window <= 0 {
		window = 30 * ports.Second
	}
	r := n.repairClaimRate[from]
	if r == nil {
		return ports.Second
	}
	left := window - ports.Duration(n.clock.Now()-r.windowStart)
	if left < ports.Second {
		left = ports.Second
	}
	return left
}

// sendRepairClaim sends a signed claim to one judge, and sends it again when the judge defers
// it for the claimant's budget, after the delay the judge names. Any other answer settles it:
// each judge settles its own ledger.
func (n *Node) sendRepairClaim(judge ports.NodeID, data []byte, sends int) {
	n.request(judge, ports.Message{Kind: ports.MsgRepairClaim, Data: data}, func(reply ports.Message, err error) {
		if err != nil || reply.OK || string(reply.Data) != repairClaimRetry {
			return
		}
		if sends+1 >= maxRepairClaimSends {
			n.logf(ports.LogWarn, "repair claim deferred by its judge too many times; giving up", "judge", judge, "sends", sends+1)
			return
		}
		after := ports.Duration(reply.Height) * ports.Second
		if after < ports.Second {
			after = ports.Second
		}
		n.Stats.RepairClaimsResent++
		n.clock.AfterFunc(after, func() { n.sendRepairClaim(judge, data, sends+1) })
	})
}
