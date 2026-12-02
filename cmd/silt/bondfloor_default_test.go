package main

import (
	"testing"
	"time"

	"github.com/nerolabs/silt/core/bond"
)

// Build-immutable #3/#4: the anti-release floor is sized against a COMPUTE window
// (re-seal time × plot throughput), DECOUPLED from any transport timeout — so
// raising -request-timeout for durability never moves it and never prices out
// small validators. Lock the derivation in: the floor must equal the
// compute-window arithmetic exactly, proving it is not sourced from a network
// deadline. If someone re-couples it to RequestTimeout, this fails.
func TestAntiReleaseFloorIsComputeSourcedNotTransport(t *testing.T) {
	wantSecs := int64(AntiReleaseComputeWindow / time.Second)
	want := int64(2) * (wantSecs * bond.PlotSealThroughput) // 2× margin over window×throughput
	if DerivedBondFloor != want {
		t.Fatalf("anti-release floor must be derived from the compute window (2 × %ds × %d B/s = %d), got %d — is it (wrongly) coupled to a transport timeout?",
			wantSecs, int64(bond.PlotSealThroughput), want, DerivedBondFloor)
	}
	if AntiReleaseComputeWindow <= 0 {
		t.Fatal("the anti-release compute window must be a positive, explicit budget")
	}
}

// INVERTED as a regression: the anti-release floor must be ON
// BY DEFAULT for an untrusted (objective) validator. shipped the mechanism
// but defaulted both knobs to 0, so a stock/doc-following open M0 validator still
// admitted a sub-floor, releasable bond to full objective standing —
// "fixed but off by default" is not fixed.
func TestAntiReleaseFloorDefaultsOnForUntrustedValidator(t *testing.T) {
	// The stock untrusted-validator posture (no -min-bond-floor passed): the floor
	// is derived, not left off.
	got, defaulted := effectiveBondFloor(false, 0, true, false)
	if !defaulted || got != DerivedBondFloor {
		t.Fatalf("G4-residual regression: an untrusted validator that sets no floor must GET one: got %d (defaulted=%v), want %d", got, defaulted, DerivedBondFloor)
	}
	// The derived floor must actually exceed what re-plots inside a challenge
	// window (~270 MB/s x ~2s ≈ 540 MiB) — otherwise it denies nothing.
	const replotInWindow = int64(540) << 20
	if got <= replotInWindow {
		t.Fatalf("the derived floor (%d MiB) must exceed the ~%d MiB re-plottable inside one challenge window", got>>20, replotInWindow>>20)
	}
	// It must also deny the daemon's own default 64M bond, the exact posture the
	// red team's PoC exercised.
	if int64(64)<<20 >= got {
		t.Fatal("the derived floor must deny the default 64M bond on an untrusted swarm")
	}

	// An EXPLICIT choice always wins — including 0, the trusted/demo opt-out.
	if got, defaulted := effectiveBondFloor(true, 0, true, false); got != 0 || defaulted {
		t.Fatalf("an explicit -min-bond-floor 0 must opt out of the floor: got %d (defaulted=%v)", got, defaulted)
	}
	if got, _ := effectiveBondFloor(true, 2<<30, true, false); got != 2<<30 {
		t.Fatalf("an explicit floor must be honored verbatim: got %d", got)
	}

	// A TRUSTED swarm (or any non-objective path) is unaffected: no floor is
	// imposed, so demos and single-box deployments keep working.
	if got, defaulted := effectiveBondFloor(false, 0, false, false); got != 0 || defaulted {
		t.Fatalf("a trusted/non-objective node must get no imposed floor: got %d (defaulted=%v)", got, defaulted)
	}
}

// TestAStackedNetworkFloorIsDerivedFromTheStackedSealRate: on a network whose every bond is a
// stacked plot, the default floor is the stacked one. It must cover the formula re-derived here from
// its parts, and stay small enough that a 2 GB machine can seal it (a 1 GiB stacked plot could not
// be sealed on one, measured 2 Dec 2026; 256 MiB sealed in 11 minutes).
func TestAStackedNetworkFloorIsDerivedFromTheStackedSealRate(t *testing.T) {
	formula := int64(StackedAttackerSpeedup) * 2 * int64(AntiReleaseComputeWindow/time.Second) * bond.StackedSealThroughput
	if stackedFloorFormula != formula {
		t.Fatalf("stackedFloorFormula = %d, want %d from its parts", stackedFloorFormula, formula)
	}
	if DerivedStackedBondFloor < formula {
		t.Fatalf("the stacked floor %d B is under its own formula's %d B", DerivedStackedBondFloor, formula)
	}
	if DerivedStackedBondFloor > 300<<20 {
		t.Fatalf("the stacked floor %d B is over 300 MiB: a 2 GB machine may no longer be able to seal it", DerivedStackedBondFloor)
	}
	if got, defaulted := effectiveBondFloor(false, 0, true, true); !defaulted || got != DerivedStackedBondFloor {
		t.Fatalf("an all-stacked untrusted network did not default to the stacked floor: %d (defaulted %v)", got, defaulted)
	}
	if got, _ := effectiveBondFloor(false, 0, true, false); got != DerivedBondFloor {
		t.Fatalf("a network without stacked bonds from height 1 must keep the single-layer floor, got %d", got)
	}
}
