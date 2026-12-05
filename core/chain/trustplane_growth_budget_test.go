package chain

import (
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// The trust plane is only as decentralized as the number of people who can afford to hold
// it. An archival node retains every heavy proof to genesis and is the only tier that can
// serve the deep past a pruning swarm has dropped, so the cost of being archival sets how
// many independent parties can offer that service. If it costs more than a volunteer will
// spend, the deep past has a handful of custodians — a permanent center arrived at through
// a storage bill rather than through anyone's decision.
//
// The comparison that matters is a volunteer-run network that already works: tens of
// thousands of people hold a few hundred gigabytes each, because a few hundred gigabytes
// is what a spare drive costs. That is the budget this gate holds the design to.
const (
	// What a volunteer will plausibly dedicate to holding full history.
	enthusiastArchivalBudgetBytes = 600 << 30 // a spare drive

	// The window that budget has to cover before re-provisioning is a new decision.
	archivalHorizonYears = 5

	// Seconds per committed block on the deployed configuration.
	secondsPerBlock = 45.9

	// Bonded standing lapses after DerivedBondTTL blocks unless the validator
	// re-registers with a fresh space-time proof, and the renewal loop runs at half
	// that, so each bonded validator writes a heavy proof on-chain this often.
	bondRenewalBlocks = 32 / 2

	// Measured encoded size of a bond space-time answer. It is dominated by the
	// labeling opens, so it stays near-constant as the plot grows.
	bondAnswerBytes = 1500 << 10

	// The capped signer count the gate is priced at: Aslan's bonded-set cap (MaxBonded 32)
	// plus its five launch anchors, which always seat and never count toward the cap. Every
	// list a block carries is bounded by it.
	cappedSigners = 32 + 5

	// The beacon draw window T, a genesis parameter of the sequential-work beacon, accepted for
	// launch at 12 h. It is read from the consensus params once the beacon's block timestamp
	// and T are there; until then this names the accepted default.
	beaconDrawWindowHours = 12
)

// beaconWorkFreeBlocks is B: the most work-free (beacon-only) blocks one draw can admit, at most one
// draw per window (Track B's ceiling, max(64, 2n)).
func beaconWorkFreeBlocks(n int) int {
	if 2*n > 64 {
		return 2 * n
	}
	return 64
}

// beaconTypicalBlocksPerWindow is the work-free blocks a window carries in ordinary use.
const beaconTypicalBlocksPerWindow = 16

// TestTrustPlaneGrowthFitsAVolunteerArchivalTier prices the archival tier against the
// number of signers, and rejects a growth rate that leaves full history affordable only to a few.
//
// Three terms, each the design's own:
//   - LIGHT: every block's certificate, as stored: the precommits and the prepare QC with each
//     frozen signer named by id (attester keys by id, step b2), and the LastCommit carrier with its
//     signatures deduplicated at rest against the parent's certificate (step c). Measured on the
//     shipped encoding at the signer count.
//   - HEAVY: the possession proof each bonded validator re-publishes to keep its standing,
//     bounded by the archival heavy-proof window, so a standing volume rather than a rate.
//   - BEACON: Track B's adversarial ceiling on work-free (beacon-only) blocks: B = max(64, 2n)
//     per draw window T, at the largest such block. Reached only under attack; ordinary use is
//     about 16 per window.
//
// THE CLAIM AND ITS ASSUMPTIONS. "Full history fits a 600 GiB volunteer archive for 5 years up to
// N signers", assuming a block every 45.9 s, EpochBlocks > 0 (keys freeze only at boundaries; with
// no epochs every attestation is inline), honest attesters' clocks within ±30 s of each other
// (Track B's beacon), and a network that caps its signer count. It is priced at the capped count,
// 37 on Aslan, and the margin there is stated. N is derived, not asserted: the largest signer count
// whose total fits. Beyond N, a larger archive or the council's shed tier.
func TestTrustPlaneGrowthFitsAVolunteerArchivalTier(t *testing.T) {
	blocksPerYear := (365.0 * 24 * 3600) / secondsPerBlock
	const maxProbe = 160

	keys := make([]*hybridsig.PrivateKey, maxProbe+1)
	for i := range keys {
		keys[i] = key(int64(20000 + i))
	}
	chainID := ports.HashBytes([]byte("archival-gate"))
	prev := ports.HashBytes([]byte("parent"))

	// lightBlockBytes is one block's stored size at n signers: the proposer, n precommits and n
	// prepares by id, and the carrier of the parent's n precommits, shed at rest.
	lightBlockBytes := func(n int) int {
		parent := &Block{Version: BlockVersionWitnessable, Height: 1, Prev: prev, Entries: []ports.Entry{entry(2)}}
		Sign(parent, keys[0])
		b := &Block{Version: BlockVersionWitnessable, Height: 2, Entries: []ports.Entry{entry(1)}}
		for i := 1; i <= n; i++ {
			parent.Atts = append(parent.Atts, AttestAt(parent, keys[i], 0, PhasePrecommit, chainID))
		}
		b.Prev = parent.Hash()
		b.LastCommit = append([]Attestation(nil), parent.Atts...)
		Sign(b, keys[0])
		for i := 1; i <= n; i++ {
			b.PrepareQC = append(b.PrepareQC, byID(AttestAt(b, keys[i], 0, PhasePrepare, chainID)))
			b.Atts = append(b.Atts, byID(AttestAt(b, keys[i], 0, PhasePrecommit, chainID)))
		}
		if !CarrierRestorableFrom(*b, parent.Atts) {
			t.Fatal("GATE VACUOUS: the carrier is not restorable from its parent, so it is not priced as stored")
		}
		stored := b.ShedCarrierSignatures()
		for i := range stored.LastCommit {
			stored.LastCommit[i] = byID(stored.LastCommit[i])
		}
		return len(EncodeBlocks([]Block{stored}))
	}
	if lightBlockBytes(100) <= lightBlockBytes(10) {
		t.Fatal("GATE VACUOUS: block size does not grow with signer count — the measurement is not observing the encoding")
	}

	gib := func(b float64) float64 { return b / (1 << 30) }
	windows := float64(archivalHorizonYears) * 365 * 24 / beaconDrawWindowHours
	type terms struct{ light, heavy, heavyUnbounded, beacon, beaconTypical, total float64 }
	price := func(n int) terms {
		lb := float64(lightBlockBytes(n))
		var tm terms
		tm.light = lb * blocksPerYear * archivalHorizonYears
		heavyPerBlock := float64(n) / float64(bondRenewalBlocks) * float64(bondAnswerBytes)
		tm.heavy = heavyPerBlock * float64(DefaultArchiveProofHeavyWindow)
		tm.heavyUnbounded = heavyPerBlock * blocksPerYear * archivalHorizonYears
		tm.beacon = windows * float64(beaconWorkFreeBlocks(n)) * lb
		tm.beaconTypical = windows * beaconTypicalBlocksPerWindow * lb
		tm.total = tm.light + tm.heavy + tm.beacon
		return tm
	}

	at := price(cappedSigners)
	if at.heavyUnbounded <= at.heavy {
		t.Fatal("GATE VACUOUS: shedding past the window frees nothing — the window is not bounding anything")
	}
	// N: the largest signer count whose total fits. Total grows with n, so the first that does not
	// fit ends the search.
	maxFit := 0
	for n := 1; n <= maxProbe; n++ {
		if price(n).total > enthusiastArchivalBudgetBytes {
			break
		}
		maxFit = n
	}
	if maxFit == maxProbe {
		t.Fatalf("GATE VACUOUS: every signer count up to %d fits, so the probe does not reach the ceiling", maxProbe)
	}
	margin := enthusiastArchivalBudgetBytes - at.total
	t.Logf("at %d signers (the cap), a block every %.1f s: light %.1f GiB + heavy %.1f GiB resident over a %d-block "+
		"window + beacon ceiling %.1f GiB (typical %.1f GiB) = %.1f GiB over %d years; margin %.1f GiB (%.1f%%) of %d GiB. "+
		"Fits up to %d signers.",
		cappedSigners, secondsPerBlock, gib(at.light), gib(at.heavy), DefaultArchiveProofHeavyWindow,
		gib(at.beacon), gib(at.beaconTypical), gib(at.total), archivalHorizonYears,
		gib(margin), 100*margin/enthusiastArchivalBudgetBytes, enthusiastArchivalBudgetBytes>>30, maxFit)
	t.Logf("for scale, at 100 signers the total would be %.1f GiB", gib(price(100).total))

	if at.total > enthusiastArchivalBudgetBytes {
		t.Fatalf("FULL HISTORY OUTGROWS A VOLUNTEER ARCHIVAL TIER at the capped signer count — %d signers reach "+
			"%.1f GiB over %d years against a %d GiB volunteer budget (light %.1f, heavy %.1f, beacon ceiling %.1f GiB). "+
			"The claim assumes a block every %.1f s, EpochBlocks > 0 (keys freeze at boundaries, so certificates name "+
			"signers by id), honest attesters' clocks within ±30 s, and a capped signer count. The beacon term is Track "+
			"B's adversarial ceiling, max(64, 2n) work-free blocks per %d h draw window at the largest block, reached only "+
			"under attack (typical use: about %d per window, %.1f GiB). Each bonded validator also re-publishes a %d KiB "+
			"possession proof every %d blocks, so the stored volume grows with the number of independent operators, "+
			"and the deep past ends up held by whoever can afford terabytes rather than by the many.",
			cappedSigners, gib(at.total), archivalHorizonYears, enthusiastArchivalBudgetBytes>>30,
			gib(at.light), gib(at.heavy), gib(at.beacon), secondsPerBlock, beaconDrawWindowHours,
			beaconTypicalBlocksPerWindow, gib(at.beaconTypical), bondAnswerBytes>>10, bondRenewalBlocks)
	}
	if maxFit < cappedSigners {
		t.Fatalf("GATE INCONSISTENT: the cap (%d) fits but the derived ceiling N is %d", cappedSigners, maxFit)
	}
}

// prepareQCShedDepthBlocks is the depth below which option (a) would shed the PrepareQC at rest:
// the larger of the light client's weak-subjectivity window (cmd/silt lightSetStaleAfter, 30 days,
// in blocks at secondsPerBlock) and the evidence window, which the code does not bound (a slash
// proof carries its own blocks and has no age limit; see deploy/pq/ATTESTATION-SHED.md), so the
// weak-subjectivity window governs.
var prepareQCShedDepthBlocks = func() uint64 { d := float64(30*24*3600) / secondsPerBlock; return uint64(d) }()

// TestPrepareQCShedArchivalMeasurement MEASURES option (a) for the council: archives keep every block
// whole above prepareQCShedDepthBlocks and, below it, keep only the author's own round-scoped prepare
// from the PrepareQC (requireProposerPrepare's accountability) and drop the rest. Nothing here
// changes validation; it prices the stored history and derives N, the largest signer count that
// fits, so the write-up's numbers are reproducible.
func TestPrepareQCShedArchivalMeasurement(t *testing.T) {
	blocksPerYear := (365.0 * 24 * 3600) / secondsPerBlock
	horizonBlocks := blocksPerYear * archivalHorizonYears
	const maxProbe = 160
	keys := make([]*hybridsig.PrivateKey, maxProbe+1)
	for i := range keys {
		keys[i] = key(int64(20000 + i))
	}
	chainID := ports.HashBytes([]byte("archival-gate"))
	prev := ports.HashBytes([]byte("parent"))
	// stored returns a block's stored size at n signers, whole and with the PrepareQC shed to the
	// author's prepare. The proposer is one of the n signers, as on a live network.
	stored := func(n int) (whole, shed int) {
		parent := &Block{Version: BlockVersionWitnessable, Height: 1, Prev: prev, Entries: []ports.Entry{entry(2)}}
		Sign(parent, keys[1])
		for i := 1; i <= n; i++ {
			parent.Atts = append(parent.Atts, AttestAt(parent, keys[i], 0, PhasePrecommit, chainID))
		}
		b := &Block{Version: BlockVersionWitnessable, Height: 2, Prev: parent.Hash(), Entries: []ports.Entry{entry(1)}}
		b.LastCommit = append([]Attestation(nil), parent.Atts...)
		Sign(b, keys[1])
		for i := 1; i <= n; i++ {
			b.PrepareQC = append(b.PrepareQC, byID(AttestAt(b, keys[i], 0, PhasePrepare, chainID)))
			b.Atts = append(b.Atts, byID(AttestAt(b, keys[i], 0, PhasePrecommit, chainID)))
		}
		s := b.ShedCarrierSignatures()
		for i := range s.LastCommit {
			s.LastCommit[i] = byID(s.LastCommit[i])
		}
		whole = len(EncodeBlocks([]Block{s}))
		author := s
		author.PrepareQC = nil
		for _, a := range s.PrepareQC {
			if a.AttesterID() == b.ProposerID() {
				author.PrepareQC = []Attestation{a}
			}
		}
		if len(author.PrepareQC) != 1 {
			t.Fatal("rig: the author's prepare must be in the QC")
		}
		return whole, len(EncodeBlocks([]Block{author}))
	}
	depth := float64(prepareQCShedDepthBlocks)
	windows := float64(archivalHorizonYears) * 365 * 24 / beaconDrawWindowHours
	recentShare := depth / horizonBlocks // the beacon blocks that fall inside the unshed depth
	total := func(n int) (float64, float64, float64, float64) {
		w, s := stored(n)
		light := depth*float64(w) + (horizonBlocks-depth)*float64(s)
		heavy := float64(n) / float64(bondRenewalBlocks) * float64(bondAnswerBytes) * float64(DefaultArchiveProofHeavyWindow)
		beaconBlocks := windows * float64(beaconWorkFreeBlocks(n))
		beacon := beaconBlocks * (recentShare*float64(w) + (1-recentShare)*float64(s))
		return light, heavy, beacon, light + heavy + beacon
	}
	gib := func(b float64) float64 { return b / (1 << 30) }
	w, s := stored(cappedSigners)
	if s >= w {
		t.Fatal("GATE VACUOUS: shedding the PrepareQC saves nothing")
	}
	light, heavy, beacon, sum := total(cappedSigners)
	maxFit := 0
	for n := 1; n <= maxProbe; n++ {
		if _, _, _, tt := total(n); tt > enthusiastArchivalBudgetBytes {
			break
		}
		maxFit = n
	}
	t.Logf("option (a), the PrepareQC shed below %d blocks (30 days at %.1f s) keeping the author's prepare: "+
		"a block at %d signers is %d B whole, %d B shed (saves %d B). Over %d years: light %.1f + heavy %.1f + beacon "+
		"ceiling %.1f = %.1f GiB of %d GiB, margin %.1f GiB (%.1f%%). Fits up to %d signers.",
		prepareQCShedDepthBlocks, secondsPerBlock, cappedSigners, w, s, w-s, archivalHorizonYears,
		gib(light), gib(heavy), gib(beacon), gib(sum), enthusiastArchivalBudgetBytes>>30,
		gib(enthusiastArchivalBudgetBytes-sum), 100*(enthusiastArchivalBudgetBytes-sum)/enthusiastArchivalBudgetBytes, maxFit)
}
