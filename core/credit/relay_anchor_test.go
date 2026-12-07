package credit

// The relay-lane prepayment anchor: the LEDGER-tier gates. Conservation per
// session: Δ Σ_L = settled − Σ face < 0, where Σ face − settled is the relay burn
// (RelayBurnedCredits) plus the unconsumed remainder; every anchored session is a
// strict loss to the ledger. The guard window equals the keyset window.
// SpendRelayAnchors(anchors) (face, reason): guard-check all, reserve k, durable
// append all, record all, return k × l.fee. RedeemRelayCredit(relay, ephID,
// chainValue, budget) pays RelayNet(min(chainValue, budget)) to acct(relay) only,
// never acct(ephID).
//
// RULES: none of these call fund; T-2/T-4/T-5 burn through the REAL
// ChargePublish path. The buyer is the fetcher's DURABLE identity holding the
// shipped faucet grant (500,000, cmd/silt/daemon.go) — the only honest source.
// The ledger-total oracle is sumConserved (money_pump_test.go's shape), never a
// pair total (closed by).
//
// ABLATIONS that must redden: remove the all-or-nothing check (all_or_nothing /
// restore budget:= S × inc; touch acct(ephID).

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/demand"
	"github.com/nerolabs/silt/ports"
)

const (
	shippedFee   = int64(50_000)  // the shipped --fee; face = Fee
	shippedGrant = int64(500_000) // the shipped faucet grant (cmd/silt/daemon.go) — the durable buyer's honest source
	// relayChainMaxCredit is relaypay.MaxChainLength × RelayIncrementCredit: the value of a
	// FULLY paid maximum-length session — exactly one face (50,000) since the
	// 2026-09-06 re-price (262,144 at the 4 KiB increment). A literal so this package
	// does not import core/relaypay for one number.
	relayChainMaxCredit = int64(50_000)
)

// anchorSerial is a deterministic 32-byte serial (blindtoken.SerialSize) for anchor i.
func anchorSerial(i int) []byte {
	s := make([]byte, blindtoken.SerialSize)
	copy(s, "relay-anchor-serial")
	binary.BigEndian.PutUint64(s[24:], uint64(i))
	return s
}

// anchorsAt builds k (epoch, serial) anchors with serials from.from+k-1.
func anchorsAt(epoch uint64, from, k int) []RelayAnchor {
	out := make([]RelayAnchor, 0, k)
	for i := 0; i < k; i++ {
		out = append(out, RelayAnchor{Epoch: epoch, Serial: anchorSerial(from + i)})
	}
	return out
}

// buyAnchors is the issuance burn: k refusable ChargePublish debits on the PAYING
// ledger against the durable buyer (the exact path answerDemandTokenRequest →
// tokenChargeFor → ChargePublish takes on the wire). It returns the k anchors the
// relay would have blind-signed for those fees.
func buyAnchors(t *testing.T, l *Ledger, buyer ports.NodeID, epoch uint64, from, k int) []RelayAnchor {
	t.Helper()
	for i := 0; i < k; i++ {
		if err := l.ChargePublish(buyer); err != nil {
			t.Fatalf("issuance burn %d/%d: ChargePublish(buyer) = %v (buyer balance %d, fee %d)", i+1, k, err, l.Balance(buyer), l.Fee())
		}
	}
	return anchorsAt(epoch, from, k)
}

func minI64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// TestRelaySettlementRefusesUnanchoredSession is the gate; GREEN by the interim, kept
// as the ablation guard for "touch acct(ephID)": shipped grant, no anchors —
// budget 0 because Σ face of zero spent anchors is 0 — ⇒ paid == 0, the relay's
// balance is unchanged, the ephemeral is never registered (white-box l.accounts),
// and the ledger total does not move.
func TestRelaySettlementRefusesUnanchoredSession(t *testing.T) {
	l := New(shippedFee, shippedGrant)
	relay, eph := id(1), id(2)
	l.Register(relay)
	before := sumConserved(l)
	relayBefore := l.Balance(relay)

	paid := l.RedeemRelayCredit(relay, eph, relayChainMaxCredit, 0)
	if paid != 0 {
		t.Fatalf("an unanchored session (budget = Σ face = 0) settled %d, want 0 — 's per-session mint", paid)
	}
	if got := l.Balance(relay); got != relayBefore {
		t.Fatalf("relay balance moved %d → %d on an unanchored settlement", relayBefore, got)
	}
	if _, ok := l.accounts[eph]; ok {
		t.Fatalf("the fresh ephemeral was registered by an unanchored settlement — a phantom faucet balance was conjured (the acct(ephID) fiction)")
	}
	if got := sumConserved(l); got != before {
		t.Fatalf("ledger total moved %d → %d on an unanchored settlement", before, got)
	}
}

// TestRelayLaneConservesTotalSupplyOnOnePerNodeLedger: on ONE per-node ledger,
// through the REAL ChargePublish burn × k, then open (SpendRelayAnchors) → pay c →
// settle:
//
//	gross   == min(c, k·fee)
//	settled == RelayNet(gross) (the pay rule)
//	burned  == gross − settled (the RelayBurnedCredits delta)
//	before  == after + burned + (k·fee − gross) (supply is accounted for exactly)
//	after   <  before (every anchored session is a strict loss, full consumption included)
//
// And the ephemeral is never registered. The unanchored variant leaves the total
// and the burn counter unchanged.
func TestRelayLaneConservesTotalSupplyOnOnePerNodeLedger(t *testing.T) {
	for _, k := range []int{1, 3, 6} {
		kFee := int64(k) * shippedFee
		for _, c := range []int64{0, 1, kFee - 1, kFee, kFee + 1, relayChainMaxCredit} {
			t.Run(fmt.Sprintf("k=%d/c=%d", k, c), func(t *testing.T) {
				l := New(shippedFee, shippedGrant)
				relay, buyer, eph := id(1), id(2), id(3)
				l.Register(relay)
				l.Register(buyer)
				before := sumConserved(l)

				anchors := buyAnchors(t, l, buyer, 0, 0, k)
				if got := sumConserved(l); got != before-kFee {
					t.Fatalf("after the issuance burn the total is %d, want before − k·fee = %d", got, before-kFee)
				}
				face, reason := l.SpendRelayAnchors(anchors)
				if reason != "" || face != kFee {
					t.Fatalf("SpendRelayAnchors(k=%d) = (face %d, reason %q), want (k·fee = %d, \"\") — face is an identity with the burn", k, face, reason, kFee)
				}

				burnedBefore := l.RelayBurnedCredits()
				settled := l.RedeemRelayCredit(relay, eph, c, face)
				after := sumConserved(l)
				burned := l.RelayBurnedCredits() - burnedBefore
				gross := minI64(c, kFee)
				want := RelayNet(gross)

				if settled != want {
					t.Fatalf("settled %d for chainValue %d against budget %d, want RelayNet(min(c, k·fee)) = RelayNet(%d) = %d", settled, c, face, gross, want)
				}
				if settled > kFee {
					t.Fatalf("settled %d > Σ face %d — a mint", settled, kFee)
				}
				if burned != gross-settled {
					t.Fatalf("relay burn moved by %d, want gross − settled = %d − %d = %d", burned, gross, settled, gross-settled)
				}
				if after-before != settled-kFee {
					t.Fatalf("Δ Σ_L = %d, want settled − k·fee = %d − %d = %d", after-before, settled, kFee, settled-kFee)
				}
				if before != after+burned+(kFee-gross) {
					t.Fatalf("supply before %d != after %d + burned %d + unconsumed remainder %d", before, after, burned, kFee-gross)
				}
				if after >= before {
					t.Fatalf("ledger total %d → %d across acquire→open→pay→settle, want a strict loss at every consumption level", before, after)
				}
				if _, ok := l.accounts[eph]; ok {
					t.Fatalf("the ephemeral was registered by the settlement — acct(ephID) was touched")
				}
			})
		}
	}

	t.Run("unanchored total unchanged", func(t *testing.T) {
		l := New(shippedFee, shippedGrant)
		relay, eph := id(1), id(2)
		l.Register(relay)
		before := sumConserved(l)
		if settled := l.RedeemRelayCredit(relay, eph, relayChainMaxCredit, 0); settled != 0 {
			t.Fatalf("unanchored settle paid %d, want 0", settled)
		}
		if got := sumConserved(l); got != before {
			t.Fatalf("unanchored settle moved the total %d → %d", before, got)
		}
		if got := l.RelayBurnedCredits(); got != 0 {
			t.Fatalf("unanchored settle burned %d, want 0", got)
		}
	})
}

// TestRelayCredentialIsSpentOncePerLedger is the gate, ledger tier: a second spend of
// the same (epoch, serial) is refused; a batch containing one spent anchor is
// refused ALL-OR-NOTHING with nothing recorded (T-10's ledger half); and the guard
// at its cap of LIVE entries REFUSES, never evicts (— the lesson: eviction of
// a live entry is a second payout). The two-relay variant (relay B refuses relay
// A's anchor) is a node-tier property and lives in core/node.
func TestRelayCredentialIsSpentOncePerLedger(t *testing.T) {
	t.Run("second_spend_refused", func(t *testing.T) {
		l := New(shippedFee, 0)
		clock := &mockEpochSource{}
		l.SetEpochSource(clock) // the ledger's clock
		a := anchorsAt(0, 0, 1)
		if face, reason := l.SpendRelayAnchors(a); face != shippedFee || reason != "" {
			t.Fatalf("first spend: (face %d, reason %q), want (%d, \"\")", face, reason, shippedFee)
		}
		if face, reason := l.SpendRelayAnchors(a); face != 0 || reason == "" {
			t.Fatalf("SECOND spend of the same anchor: (face %d, reason %q) — the credential was spent twice on one ledger", face, reason)
		}
		// Under a fresh ephemeral/session on a LATER epoch inside the window, still spent —
		// and refused as already-paid, not as future-dated (which would pass for the wrong
		// reason at a watermark that never moved).
		clock.e = 2
		if face, reason := l.SpendRelayAnchors(a); face != 0 || reason != ReasonAlreadyPaid {
			t.Fatalf("the same anchor spent again at epoch 2: (face %d, reason %q), want (0, %q) — the guard forgot a live entry", face, reason, ReasonAlreadyPaid)
		}
	})

	// presented twice ⇒ face 2·fee ⇒ Δ Σ_L = +fee, a (k−1)·fee mint per burn and
	// was unpinned — removing it left every gate green.
	t.Run("duplicate_within_one_batch_refused", func(t *testing.T) {
		l := New(shippedFee, 0)
		a := anchorsAt(0, 7, 1)[0]
		if face, reason := l.SpendRelayAnchors([]RelayAnchor{a, a}); face != 0 || reason == "" {
			t.Fatalf("one anchor presented TWICE in a batch was accepted (face %d, reason %q) — a (k−1)·fee mint per burn", face, reason)
		}
		// Refusal recorded nothing: the anchor is still spendable once.
		if face, reason := l.SpendRelayAnchors([]RelayAnchor{a}); face != shippedFee || reason != "" {
			t.Fatalf("after the refused duplicate batch the anchor must still spend once: (face %d, reason %q)", face, reason)
		}
	})

	t.Run("all_or_nothing", func(t *testing.T) {
		l := New(shippedFee, 0)
		a1, a2 := anchorsAt(0, 1, 1)[0], anchorsAt(0, 2, 1)[0]
		if face, _ := l.SpendRelayAnchors([]RelayAnchor{a2}); face != shippedFee {
			t.Fatalf("setup: spending a2 alone gave face %d, want %d", face, shippedFee)
		}
		if face, reason := l.SpendRelayAnchors([]RelayAnchor{a1, a2}); face != 0 || reason == "" {
			t.Fatalf("a batch with an already-spent anchor was accepted (face %d, reason %q) — must refuse all-or-nothing", face, reason)
		}
		// a1 was NOT recorded by the refused batch: it is still spendable.
		if face, reason := l.SpendRelayAnchors([]RelayAnchor{a1}); face != shippedFee {
			t.Fatalf("a1 is no longer spendable after a REFUSED batch (face %d, reason %q) — the refused open recorded an anchor; the fetcher lost anchor 1 because anchor 2 was spent", face, reason)
		}
	})

	t.Run("cap_refuses_never_evicts", func(t *testing.T) {
		l := New(shippedFee, 0)
		capClock := &mockEpochSource{}
		l.SetEpochSource(capClock) // the epoch advance below is the LEDGER's
		var accepted []RelayAnchor
		limit := 2 * maxPaidSerial
		refused := false
		for i := 0; i < limit; i += 6 {
			batch := anchorsAt(0, i, 6)
			if face, _ := l.SpendRelayAnchors(batch); face == 0 {
				refused = true
				break
			}
			accepted = append(accepted, batch...)
		}
		if len(accepted) == 0 {
			t.Fatalf("no anchor batch was ever accepted — SpendRelayAnchors is not built")
		}
		if !refused {
			t.Fatalf("%d live same-epoch anchors were recorded without a refusal — the relay guard is unbounded (the paidSerial cap %d is not applied)", len(accepted), maxPaidSerial)
		}
		for _, idx := range []int{0, len(accepted) / 2, len(accepted) - 1} {
			if face, _ := l.SpendRelayAnchors([]RelayAnchor{accepted[idx]}); face != 0 {
				t.Fatalf("at cap, previously spent anchor #%d became spendable again (face %d) — the guard EVICTED a live entry to make room (the eviction pump)", idx, face)
			}
		}
		// A k=6 batch is refused as soon as FEWER than 6 slots remain (all-or-nothing
		// on a k-slot reserve), so the table may still hold up to 5 free slots here
		// (65,536 mod 6 = 4). Fill them one anchor at
		// a time — each k=1 spend must succeed while a slot is free — then the table
		// is EXACTLY full and one more fresh anchor must be refused.
		filled := 0
		for ; filled < 6; filled++ {
			if face, _ := l.SpendRelayAnchors(anchorsAt(0, limit+10+filled, 1)); face == 0 {
				break
			}
		}
		if filled >= 6 {
			t.Fatalf("6 single anchors were accepted after a k=6 batch was refused — the batch refusal was not a cap refusal")
		}
		if face, _ := l.SpendRelayAnchors(anchorsAt(0, limit+20, 1)); face != 0 {
			t.Fatalf("a fresh anchor was accepted at cap (face %d) — a slot was freed by eviction, not expiry", face)
		}
		// The epoch advance is the LEDGER's, not an argument: without moving the
		// clock the epoch-1 anchor is refused as future-dated and this arm proves
		// nothing.
		capClock.e = 1
		if face, reason := l.SpendRelayAnchors(anchorsAt(1, limit+30, 1)); face != 0 || reason != ReasonGuardFull {
			t.Fatalf("an epoch advance INSIDE the window (0 → 1, W = %d): (face %d, reason %q), want (0, %q) — live entries were evicted, not expired", paidSerialWindow, face, reason, ReasonGuardFull)
		}
	})
}

// TestRelaySettlementIgnoresForwardedBytesIsBoundedByAnchor is the gate, ledger
// tier: Count = S_max (the WHOLE chain revealed), forwarded = 0 (the ledger
// cannot see forwarding — that is the whole reason the bound must come from
// the anchor), one anchor ⇒ settled = RelayNet(face) < face, and the ledger
// total moves at settle by exactly settled. Reddens under the ablation
// "budget := S × inc" (settled would be RelayNet(S_max), not RelayNet(face)).
func TestRelaySettlementIgnoresForwardedBytesIsBoundedByAnchor(t *testing.T) {
	l := New(shippedFee, shippedGrant)
	relay, buyer, eph := id(1), id(2), id(3)
	l.Register(relay)
	l.Register(buyer)
	anchors := buyAnchors(t, l, buyer, 0, 0, 1)
	face, reason := l.SpendRelayAnchors(anchors)
	if face != shippedFee || reason != "" {
		t.Fatalf("SpendRelayAnchors(k=1) = (%d, %q), want (%d, \"\")", face, reason, shippedFee)
	}
	afterSpend := sumConserved(l)

	settled := l.RedeemRelayCredit(relay, eph, relayChainMaxCredit, face)
	if settled > face {
		t.Fatalf("settled %d > face %d for a fully revealed S_max chain — settlement is bounded by S, not by the anchor (-3 re-opened)", settled, face)
	}
	if want := RelayNet(minI64(relayChainMaxCredit, face)); settled != want {
		t.Fatalf("settled %d, want RelayNet(min(S_max = %d, face = %d)) = %d", settled, relayChainMaxCredit, face, want)
	}
	if got := sumConserved(l) - afterSpend; got != settled {
		t.Fatalf("the settle moved the ledger total by %d, want exactly settled = %d", got, settled)
	}
	if _, ok := l.accounts[eph]; ok {
		t.Fatalf("the ephemeral was registered by the settlement")
	}
}

// TestRelaySettlementNeverLeavesAnAccountNegative is the gate: a zero-budget settle pays
// 0; a zero-balance buyer cannot burn below zero (ChargePublish refuses, the burn is
// REFUSABLE — (iii)); and after the full flow no account on L is below 0, the settle
// debits NOBODY (the burn already happened at issuance), and the ephemeral is never
// registered.
func TestRelaySettlementNeverLeavesAnAccountNegative(t *testing.T) {
	nonNegative := func(t *testing.T, l *Ledger, when string) {
		t.Helper()
		for n, a := range l.accounts {
			if a.balance < 0 {
				t.Fatalf("%s: account %x has balance %d < 0", when, n[:4], a.balance)
			}
		}
	}

	t.Run("zero_budget_pays_zero", func(t *testing.T) {
		l := New(shippedFee, 0)
		relay, eph := id(1), id(2)
		l.Register(relay)
		if paid := l.RedeemRelayCredit(relay, eph, 1<<40, 0); paid != 0 {
			t.Fatalf("zero-budget settle paid %d, want 0", paid)
		}
		nonNegative(t, l, "after a zero-budget settle")
		if _, ok := l.accounts[eph]; ok {
			t.Fatal("the ephemeral was registered by a zero-budget settle")
		}
	})

	t.Run("zero_balance_buyer_cannot_burn_below_zero", func(t *testing.T) {
		l := New(shippedFee, 0)
		buyer := id(2)
		l.Register(buyer)
		if err := l.ChargePublish(buyer); !errors.Is(err, ports.ErrInsufficientCredit) {
			t.Fatalf("ChargePublish on a zero-balance buyer = %v, want ErrInsufficientCredit — the issuance burn must be refusable", err)
		}
		if got := l.Balance(buyer); got != 0 {
			t.Fatalf("buyer balance %d after a refused burn, want 0", got)
		}
		nonNegative(t, l, "after a refused burn")
	})

	t.Run("full_flow_debits_nobody_at_settle", func(t *testing.T) {
		l := New(shippedFee, shippedGrant)
		relay, buyer, eph := id(1), id(2), id(3)
		l.Register(relay)
		l.Register(buyer)
		const k = 6
		anchors := buyAnchors(t, l, buyer, 0, 0, k)
		buyerAfterBurn := l.Balance(buyer)
		if buyerAfterBurn != shippedGrant-k*shippedFee {
			t.Fatalf("buyer balance after k burns is %d, want %d", buyerAfterBurn, shippedGrant-k*shippedFee)
		}
		face, _ := l.SpendRelayAnchors(anchors)
		relayBefore := l.Balance(relay)
		settled := l.RedeemRelayCredit(relay, eph, 1<<40, face)
		if want := RelayNet(k * shippedFee); settled != want {
			t.Fatalf("settled %d against budget %d for an over-long chain, want RelayNet(budget) = %d", settled, face, want)
		}
		nonNegative(t, l, "after the settle")
		if got := l.Balance(buyer); got != buyerAfterBurn {
			t.Fatalf("the settle moved the BUYER's balance %d → %d — settlement must debit nobody; the burn already happened at issuance", buyerAfterBurn, got)
		}
		if got := l.Balance(relay); got != relayBefore+settled {
			t.Fatalf("relay balance %d, want %d + settled %d", got, relayBefore, settled)
		}
		if _, ok := l.accounts[eph]; ok {
			t.Fatal("the ephemeral was registered by the settlement")
		}
	})
}

// TestRelayAnchorGuardSurvivesRestart is the gate, restart is not an eviction; the F-4
// creditSpent lesson: a spent anchor is in the durable PaidSerialStore BEFORE
// SpendRelayAnchors returns; a new ledger loaded from the same store refuses the
// re-spend; an attached-but-unloaded store refuses EVERY spend (the ledger does
// not yet know what it already accepted); a store whose Append fails refuses the
// spend (an under-pay, never an over-pay).
func TestRelayAnchorGuardSurvivesRestart(t *testing.T) {
	store := &memStore{}
	l1 := New(shippedFee, shippedGrant)
	l1.SetPaidSerialStore(store)
	if err := l1.LoadPaidSerials(); err != nil {
		t.Fatal(err)
	}
	a := anchorsAt(0, 0, 1)
	if face, reason := l1.SpendRelayAnchors(a); face != shippedFee {
		t.Fatalf("first spend: (face %d, reason %q), want (%d, \"\")", face, reason, shippedFee)
	}
	found := false
	for _, e := range store.entries {
		if bytes.Equal(e.Serial, a[0].Serial) && e.Epoch == 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("the spent anchor is not in the durable store after SpendRelayAnchors returned (store holds %d entries) — a crash here re-opens it for a second spend", len(store.entries))
	}

	// Restart: a new ledger from the same store.
	l2 := New(shippedFee, shippedGrant)
	l2.SetPaidSerialStore(store)
	if err := l2.LoadPaidSerials(); err != nil {
		t.Fatal(err)
	}
	if face, reason := l2.SpendRelayAnchors(a); face != 0 || reason == "" {
		t.Fatalf("after a restart the same anchor was spent AGAIN (face %d, reason %q) — restart is an eviction (red-team F2); one fee, two sessions", face, reason)
	}

	// Attached but NOT loaded: refuse everything until the guard is known.
	l3 := New(shippedFee, shippedGrant)
	l3.SetPaidSerialStore(store)
	b := anchorsAt(0, 1, 1)
	if face, reason := l3.SpendRelayAnchors(b); face != 0 || reason == "" {
		t.Fatalf("a spend on an attached-but-unloaded guard was accepted (face %d, reason %q) — the ledger cannot know what it already accepted", face, reason)
	}
	if err := l3.LoadPaidSerials(); err != nil {
		t.Fatal(err)
	}
	if face, _ := l3.SpendRelayAnchors(b); face != shippedFee {
		t.Fatalf("after the load a fresh anchor was still refused (face %d) — refuse-until-loaded must clear on load", face)
	}
	if face, _ := l3.SpendRelayAnchors(a); face != 0 {
		t.Fatalf("after the load the ORIGINAL anchor was spendable (face %d) — the load did not restore the guard", face)
	}

	// A store that cannot append: the spend is refused (under-pay direction).
	l4 := New(shippedFee, shippedGrant)
	l4.SetPaidSerialStore(&failingStore{mem: &memStore{}})
	if err := l4.LoadPaidSerials(); err != nil {
		t.Fatal(err)
	}
	if face, reason := l4.SpendRelayAnchors(anchorsAt(0, 2, 1)); face != 0 || reason == "" {
		t.Fatalf("a spend whose guard entry could not be persisted was accepted (face %d, reason %q)", face, reason)
	}
}

// TestRelayAnchorGuardWindowMatchesKeysetWindow is the gate, the
// TestGuardLifetimeMatchesDemandKeysetLifetime twin on the anchor lane: at every
// epoch, "the keyset still verifies the anchor" and "the guard still remembers
// it" must be the SAME predicate. accepts && !remembers is the eviction pump (a
// second session re-spends); !accepts && remembers only wastes a slot but proves
// the windows are not one W. The guard's "remembers" is observed as a refusal
// labelled ReasonAlreadyPaid (the shipped label for "this serial already paid on
// this ledger"); any other refusal past the window is an expiry, which is fine
// only if the keyset also refuses.
//
// Also: an anchor dated in the FUTURE (epoch > current) is refused — the ledger
// must never record an entry it can never sweep (the delivery lane's
// ReasonBackdated shape).
func TestRelayAnchorGuardWindowMatchesKeysetWindow(t *testing.T) {
	t.Run("future_epoch_refused", func(t *testing.T) {
		l := New(shippedFee, 0)
		if face, reason := l.SpendRelayAnchors(anchorsAt(10, 0, 1)); face != 0 || reason == "" {
			t.Fatalf("an anchor from epoch 10 was spent at current epoch 0 (face %d, reason %q) — a future-dated entry can never be swept", face, reason)
		}
	})

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub := &key.PublicKey
	serial, _ := blindtoken.NewSerial(rand.Reader)
	blinded, secret, err := blindtoken.BlindRelayAnchor(rand.Reader, pub, testChainID, 0, serial)
	if err != nil {
		t.Fatalf("BlindRelayAnchor: %v", err)
	}
	blindSig, err := blindtoken.SignBlinded(rand.Reader, key, blinded)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := blindtoken.UnblindRelayAnchor(pub, testChainID, 0, serial, blindSig, secret)
	if err != nil {
		t.Fatalf("UnblindRelayAnchor: %v", err)
	}
	tok := demand.Token{Serial: serial, Sig: sig}

	l := New(shippedFee, 0)
	src := &mockEpochSource{} // the ledger reads its clock; the loop moves it
	l.SetEpochSource(src)
	a0 := []RelayAnchor{{Epoch: 0, Serial: serial}}
	if face, reason := l.SpendRelayAnchors(a0); face != shippedFee {
		t.Fatalf("setup: the first spend must succeed, got (face %d, reason %q)", face, reason)
	}

	ks := demand.NewKeyset(demand.DefaultWindow)
	for cur := uint64(0); cur <= 2*demand.DefaultWindow+2; cur++ {
		for e := uint64(0); e <= cur; e++ {
			ks.Put(e, pub)
		}
		ks.Prune(cur)
		_, upstreamAccepts := ks.VerifyAnchorInWindow(testChainID, cur, tok)
		if cur == 0 && !upstreamAccepts {
			t.Fatal("liveness: a fresh anchor does not verify at its own issue epoch through Keyset.VerifyAnchorInWindow")
		}

		l.sweptEpoch = 0 // force the expiry sweep to run at cur (the twin's idiom)
		src.e = cur
		face, reason := l.SpendRelayAnchors(a0)
		remembers := face == 0 && reason == ReasonAlreadyPaid

		if upstreamAccepts && !remembers {
			t.Fatalf("epoch %d: the keyset still ACCEPTS the anchor but the guard does not remember it (face %d, reason %q) — the eviction pump: a second session re-spends the same anchor", cur, face, reason)
		}
		if !upstreamAccepts && remembers {
			t.Fatalf("epoch %d: the keyset refuses the anchor but the guard still holds it as paid — the guard window is not the keyset window W = %d", cur, demand.DefaultWindow)
		}
		if !upstreamAccepts {
			return // expired on both sides at the same boundary
		}
	}
	t.Fatal("the anchor never expired within 2W+2 epochs")
}
