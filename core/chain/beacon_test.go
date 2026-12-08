package chain

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// beaconFixture is a governing set of n identities, each with a live onion: chains[i][k] = H^k(s_i).
type beaconFixture struct {
	ids    []ports.NodeID
	gov    map[ports.NodeID]int64
	chains map[ports.NodeID][]ports.Hash
	onions map[ports.NodeID]OnionState
}

func newBeaconFixture(weights ...int64) *beaconFixture {
	f := &beaconFixture{gov: map[ports.NodeID]int64{}, chains: map[ports.NodeID][]ports.Hash{}, onions: map[ports.NodeID]OnionState{}}
	for i, w := range weights {
		id := ports.HashBytes([]byte{0xB0, byte(i)})
		f.ids = append(f.ids, id)
		f.gov[id] = w
		const depth = 4096 // more reveals than any test here makes
		ch := make([]ports.Hash, depth+1)
		x := ports.HashBytes(append([]byte("fixture-onion"), id[:]...))
		for k := range ch {
			ch[k] = x
			x = OnionStep(x)
		}
		f.chains[id] = ch
		f.onions[id] = OnionState{Last: ch[depth], Used: OnionDepth - depth} // live, depth reveals left
	}
	return f
}

// revealOf is id's next reveal under its fixture onion.
func (f *beaconFixture) revealOf(id ports.NodeID) ports.Hash {
	o := f.onions[id]
	left := OnionDepth - int(o.Used) // the committed value is chains[id][left]
	return f.chains[id][left-1]
}

func (f *beaconFixture) inputs(st BeaconState, h uint64, proposer ports.NodeID) beaconInputs {
	in := beaconInputs{state: st, proposer: proposer, governing: f.gov, window: 1}
	if order := designeeOrder(st.R, h, f.gov); len(order) > 0 {
		in.designee = order[0]
	}
	in.onion, in.hasOnion = f.onions[proposer]
	return in
}

// apply commits a delta into the fixture (the onion) and returns the new state.
func (f *beaconFixture) apply(in beaconInputs, d beaconDelta) BeaconState {
	if d.writeOnion {
		f.onions[in.proposer] = d.onion
	}
	return d.state
}

// TestWithholdingGivesAtMostTwoChoicesPerAdversarialSlot is the council's Test 3: at one height,
// enumerate every block any governing member could make (the round-0 designee and every later
// round's designee, i.e. every member as a competing proposer, each with every combination of
// beacon fields) and collect the beacon values the accepted ones commit. There must be at most two:
// the designee's fixed reveal, and no change. Block contents never enter R.
func TestWithholdingGivesAtMostTwoChoicesPerAdversarialSlot(t *testing.T) {
	f := newBeaconFixture(1, 1, 1, 1, 1, 1, 1)
	st := BeaconState{R: ports.Hash{0x42}}
	const h = 1000
	outcomes := map[ports.Hash]bool{}
	designee := designeeOrder(st.R, h, f.gov)[0]
	junk := ports.Hash{0xEE}
	for _, p := range f.ids {
		for _, reveal := range []*ports.Hash{nil, &junk, ptrHash(f.revealOf(p))} {
			for _, tip := range []*ports.Hash{nil, &junk} {
				for _, entries := range [][]ports.Entry{nil, {entry(1)}, {entry(2)}} {
					b := &Block{Height: h, Reveal: reveal, OnionTip: tip, Entries: entries}
					d, err := beaconNext(f.inputs(st, h, p), b)
					if err != nil {
						continue
					}
					outcomes[d.state.R] = true
					if d.state.R != st.R && p != designee {
						t.Fatalf("a block by %s, not the round-0 designee, moved the beacon", p)
					}
				}
			}
		}
	}
	if len(outcomes) != 2 {
		t.Fatalf("one height admits %d beacon values, want exactly 2 (the designee's reveal, and no change)", len(outcomes))
	}
	// CONTROL: if any proposer's reveal counted (the rule Must 2 replaced), the same enumeration
	// would reach one value per member.
	loose := map[ports.Hash]bool{st.R: true}
	for _, p := range f.ids {
		loose[beaconMix(st.R, f.revealOf(p))] = true
	}
	if len(loose) != len(f.ids)+1 {
		t.Fatalf("CONTROL FAILED: %d distinct values when every member's reveal counts", len(loose))
	}
}

func ptrHash(h ports.Hash) *ports.Hash { return &h }

// TestTheDesigneeRotationIsRedrawnEveryHeight: identities adjacent in ID order (what grinding keys
// buys) do not hold adjacent designee slots; the round-0 designee is a function of (R, h).
func TestTheDesigneeRotationIsRedrawnEveryHeight(t *testing.T) {
	f := newBeaconFixture(1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
	r := ports.Hash{0x07}
	seen := map[ports.NodeID]int{}
	sameAsIDOrder := 0
	for h := uint64(1); h <= 600; h++ {
		order := designeeOrder(r, h, f.gov)
		seen[order[0]]++
		idOrder := sortIDs(idsOf(idsOfSizes(f.gov)))
		if order[0] == idOrder[int(h)%len(idOrder)] {
			sameAsIDOrder++
		}
	}
	if len(seen) != len(f.ids) {
		t.Fatalf("only %d of %d members were ever round-0 designee in 600 heights", len(seen), len(f.ids))
	}
	if sameAsIDOrder > 150 {
		t.Fatalf("the designee followed the ID-sorted rotation at %d of 600 heights: the ranking is not re-drawn", sameAsIDOrder)
	}
	if designeeOrder(r, 5, f.gov)[0] == designeeOrder(ports.Hash{0x08}, 5, f.gov)[0] &&
		designeeOrder(r, 6, f.gov)[0] == designeeOrder(ports.Hash{0x08}, 6, f.gov)[0] &&
		designeeOrder(r, 7, f.gov)[0] == designeeOrder(ports.Hash{0x08}, 7, f.gov)[0] {
		t.Fatal("the designee does not depend on the beacon value")
	}
}

// TestADrawClosesOnDistinctGoverningWeight: the threshold counts distinct revealers, by
// governing weight, and closes only above a third.
func TestADrawClosesOnDistinctGoverningWeight(t *testing.T) {
	f := newBeaconFixture(10, 1, 1, 1) // total 13
	big, small1, small2 := f.ids[0], f.ids[1], f.ids[2]
	st := BeaconState{Open: true, Window: 1, Wanted: 1} // draw 0 open and wanted
	reveal := func(id ports.NodeID) beaconDelta {
		t.Helper()
		// Force id to be the designee for the step: search a height where it is.
		for h := uint64(1); h < 10000; h++ {
			in := f.inputs(st, h, id)
			if in.designee != id {
				continue
			}
			d, err := beaconNext(in, &Block{Height: h, Reveal: ptrHash(f.revealOf(id))})
			if err != nil {
				t.Fatal(err)
			}
			st = f.apply(in, d)
			return d
		}
		t.Fatal("no height made the identity designee")
		return beaconDelta{}
	}
	// Two small members: 2/13, below a third. The same member twice still counts once.
	if d := reveal(small1); d.closed != nil {
		t.Fatal("one member of weight 1/13 closed a draw")
	}
	if d := reveal(small1); d.closed != nil || len(st.Revealers) != 1 {
		t.Fatalf("a repeat revealer counted twice (revealers %d)", len(st.Revealers))
	}
	if d := reveal(small2); d.closed != nil {
		t.Fatal("2/13 of the weight closed a draw")
	}
	// The heavy member crosses a third.
	d := reveal(big)
	if d.closed == nil || d.closedIdx != 0 || st.Draw != 1 || len(st.Revealers) != 0 || st.Open {
		t.Fatalf("10/13 + 2/13 of the weight did not close draw 0: %+v", st)
	}
	if d.closed.R != st.R {
		t.Fatal("the closed draw does not carry the beacon value it closed on")
	}
}

// TestTheThresholdCountsOnlyCountedReveals: a tip block and a non-designee block count for nothing;
// a revealer outside the governing set (possible only across a set change) never counts.
func TestTheThresholdCountsOnlyCountedReveals(t *testing.T) {
	f := newBeaconFixture(1, 1, 1)
	outsider := ports.HashBytes([]byte("outsider"))
	st := BeaconState{Open: true, Window: 1, Wanted: 1}
	const h = 77
	in := f.inputs(st, h, outsider)
	d, err := beaconNext(in, &Block{Height: h, OnionTip: &ports.Hash{0x01}})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.state.Revealers) != 0 || d.state.R != st.R {
		t.Fatal("a tip block moved the beacon or counted toward the threshold")
	}
	des := designeeOrder(st.R, h, f.gov)[0]
	for _, id := range f.ids {
		if id == des {
			continue
		}
		d, err := beaconNext(f.inputs(st, h, id), &Block{Height: h})
		if err != nil || len(d.state.Revealers) != 0 || d.state.R != st.R {
			t.Fatalf("a non-designee block moved the beacon or counted (err %v)", err)
		}
	}
	// A designee that is not in the governing set (forced here) moves R but never counts.
	in = beaconInputs{state: st, proposer: outsider, designee: outsider, governing: f.gov, onion: OnionState{Last: OnionStep(ports.Hash{9})}, hasOnion: true, window: 1}
	d, err = beaconNext(in, &Block{Height: h, Reveal: &ports.Hash{9}})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.state.Revealers) != 0 || d.closed != nil {
		t.Fatal("a revealer outside the governing set counted toward the threshold")
	}
}

// TestOnionRules: the reveal must be the onion's next preimage; a tip only without a live onion;
// the round-0 designee must reveal; nobody else may.
func TestOnionRules(t *testing.T) {
	f := newBeaconFixture(1, 1, 1)
	st := BeaconState{R: ports.Hash{0x31}}
	const h = 12
	des := designeeOrder(st.R, h, f.gov)[0]
	var other ports.NodeID
	for _, id := range f.ids {
		if id != des {
			other = id
			break
		}
	}
	good := f.revealOf(des)
	wrong := ports.Hash{0x99}
	cases := []struct {
		name string
		p    ports.NodeID
		b    Block
		ok   bool
	}{
		{"designee reveals its next preimage", des, Block{Height: h, Reveal: &good}, true},
		{"designee reveals a wrong preimage", des, Block{Height: h, Reveal: &wrong}, false},
		{"designee withholds its reveal but proposes", des, Block{Height: h}, false},
		{"designee re-tips a live onion", des, Block{Height: h, Reveal: &good, OnionTip: &wrong}, false},
		{"a non-designee reveals", other, Block{Height: h, Reveal: ptrHash(f.revealOf(other))}, false},
		{"a non-designee proposes without beacon fields", other, Block{Height: h}, true},
		{"a non-designee re-tips a live onion", other, Block{Height: h, OnionTip: &wrong}, false},
	}
	for _, c := range cases {
		_, err := beaconNext(f.inputs(st, h, c.p), &c.b)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
		if err != nil && !errors.Is(err, ErrBeacon) {
			t.Errorf("%s: refused with %v, not ErrBeacon", c.name, err)
		}
	}
	// A proposer with no onion must carry a tip, and may not reveal.
	fresh := ports.HashBytes([]byte("fresh"))
	in := beaconInputs{state: st, proposer: fresh, governing: f.gov}
	if _, err := beaconNext(in, &Block{Height: h}); err == nil {
		t.Error("a proposer with no onion proposed without a tip")
	}
	if _, err := beaconNext(in, &Block{Height: h, Reveal: &good}); err == nil {
		t.Error("a proposer with no onion revealed")
	}
	d, err := beaconNext(in, &Block{Height: h, OnionTip: &wrong})
	if err != nil || !d.writeOnion || d.onion.Gen != 0 || d.onion.Last != wrong {
		t.Fatalf("a first tip was not recorded as generation 0: %+v, %v", d.onion, err)
	}
	// An exhausted onion re-tips at the next generation.
	in.onion, in.hasOnion = OnionState{Gen: 3, Last: wrong, Used: OnionDepth}, true
	if _, err := beaconNext(in, &Block{Height: h, Reveal: &good}); err == nil {
		t.Error("an exhausted onion revealed")
	}
	d, err = beaconNext(in, &Block{Height: h, OnionTip: &good})
	if err != nil || d.onion.Gen != 4 || d.onion.Used != 0 {
		t.Fatalf("an exhausted onion's re-tip is not generation 4: %+v, %v", d.onion, err)
	}
}

// TestTheInitChallengeIsUnknowableAtCommit is the council's Test 2: an adversary that controls
// every governing member but one honest identity, and holds less than a third of the weight, can
// not close the challenge draw without that identity's reveal, so it cannot know the value at
// commit time. CONTROL: with the honest identity removed from the set, the adversary closes the
// draw on its own reveals and can compute the challenge in advance.
func TestTheInitChallengeIsUnknowableAtCommit(t *testing.T) {
	// Adversary: four members of weight 1 (4/14 < 1/3); honest: one member of weight 10.
	f := newBeaconFixture(1, 1, 1, 1, 10)
	honest := f.ids[4]
	adversary := f.ids[:4]
	closeWith := func(fx *beaconFixture, allowed map[ports.NodeID]bool) bool {
		st := BeaconState{Open: true, Window: 1, Wanted: 1} // draw 0 open and wanted
		for h := uint64(1); h < 5000; h++ {
			in := fx.inputs(st, h, ports.NodeID{})
			if !allowed[in.designee] {
				continue // that slot is withheld; nothing moves
			}
			in = fx.inputs(st, h, in.designee)
			d, err := beaconNext(in, &Block{Height: h, Reveal: ptrHash(fx.revealOf(in.designee))})
			if err != nil {
				t.Fatal(err)
			}
			st = fx.apply(in, d)
			if d.closed != nil {
				return true
			}
		}
		return false
	}
	advOnly := map[ports.NodeID]bool{}
	for _, id := range adversary {
		advOnly[id] = true
	}
	if closeWith(f, advOnly) {
		t.Fatal("an adversary below a third of the weight closed a draw without an honest reveal")
	}
	// CONTROL: the governing set without the honest member.
	g := newBeaconFixture(1, 1, 1, 1, 10)
	delete(g.gov, g.ids[4])
	if !closeWith(g, advOnly) {
		t.Fatal("CONTROL FAILED: with the honest member gone the adversary still cannot close a draw, so the threshold is not what refuses it")
	}
	_ = honest
}

// TestDrawsArePrunedAfterTheProveWindow: the oldest closed draw is dropped once every
// Commit that could reference it has expired.
func TestDrawsArePrunedAfterTheProveWindow(t *testing.T) {
	f := newBeaconFixture(1)
	st := BeaconState{Draw: 3, DrawFloor: 1}
	in := f.inputs(st, 10, f.ids[0])
	in.floor, in.hasFloor = BeaconDraw{R: ports.Hash{1}, Close: 100}, true
	in.proposer = ports.HashBytes([]byte("someone"))
	in.onion, in.hasOnion = OnionState{Last: ports.Hash{2}}, true
	for _, c := range []struct {
		h      uint64
		pruned bool
	}{{100 + stackProveWindow, false}, {100 + stackProveWindow + 1, true}} {
		d, err := beaconNext(in, &Block{Height: c.h})
		if err != nil {
			t.Fatal(err)
		}
		if d.pruned != c.pruned || (d.pruned && (d.prunedIdx != 1 || d.state.DrawFloor != 2)) {
			t.Fatalf("at height %d: pruned=%v idx=%d floor=%d", c.h, d.pruned, d.prunedIdx, d.state.DrawFloor)
		}
	}
}

// TestACommitAsksForTheNextDraw: a Commit asks for the next draw to open (draw 5 when none is
// open, draw 6 while 5 is open), and the beacon's Wanted follows. A work-free block is admitted
// once that draw can open at a window boundary, and refused when nothing is waiting.
func TestACommitAsksForTheNextDraw(t *testing.T) {
	f := newBeaconFixture(1)
	p := ports.HashBytes([]byte("p"))
	commit := func(st BeaconState) BeaconState {
		in := f.inputs(st, 10, p)
		in.onion, in.hasOnion = OnionState{Last: ports.Hash{2}}, true
		d, err := beaconNext(in, &Block{Height: 10, Timestamp: st.LastTimestamp, BondInits: []BondInit{{Validator: make([]byte, 32), Root: ports.Hash{1}}}})
		if err != nil {
			t.Fatal(err)
		}
		return d.state
	}
	if st := commit(BeaconState{Draw: 5, Window: 9, LastTimestamp: 8}); st.Wanted != 5+1 || !st.Awaiting() || st.Open {
		t.Fatalf("a Commit with draw 5 unopened: Wanted=%d awaiting=%v open=%v, want draw 5 asked for and not yet open", st.Wanted, st.Awaiting(), st.Open)
	}
	if st := commit(BeaconState{Draw: 5, Open: true, Window: 9, LastTimestamp: 8}); st.Wanted != 6+1 {
		t.Fatalf("a Commit while draw 5 is open asked for draw %d, want 6", st.Wanted-1)
	}
	st := commit(BeaconState{Draw: 5, Window: 9, LastTimestamp: 8})
	in := f.inputs(st, 11, p)
	in.onion, in.hasOnion = OnionState{Last: ports.Hash{2}}, true
	if !emptyBlockRefused(&Block{Height: 11, Timestamp: 8}, true, in) {
		t.Fatal("a work-free block was admitted before the next window boundary")
	}
	if emptyBlockRefused(&Block{Height: 11, Timestamp: 9}, true, in) {
		t.Fatal("the work-free block that opens the waiting draw at the window boundary was refused")
	}
	in.state = BeaconState{Draw: 7, Wanted: 6 + 1, Window: 9, LastTimestamp: 8}
	if !emptyBlockRefused(&Block{Height: 11, Timestamp: 100}, true, in) {
		t.Fatal("a work-free block was admitted after the awaited draw closed")
	}
	if !emptyBlockRefused(&Block{Height: 11}, false, in) {
		t.Fatal("a work-free block was admitted with the beacon inactive")
	}
	if !bytes.Equal(encodeBeaconLeaf(BeaconState{}), nil) {
		t.Fatal("the zero beacon state has a leaf")
	}
}

// TestAnObjectiveStackedChainWithoutFinalityRefusesItsGenesis: the beacon rests on BFT finality, so
// a chain whose configuration is objective (MinBond > 0) with stacked bonds active and no Byzantine
// quorum refuses its genesis (the daemon refuses the same flags first; e2e
// TestAnObjectiveStackedNetworkWithoutFinalityRefusesToStart). CONTROLS: the same configuration
// with the Byzantine quorum, and a legacy (trusted, MinBond 0) one, both accept the same genesis.
func TestAnObjectiveStackedChainWithoutFinalityRefusesItsGenesis(t *testing.T) {
	k := key(93001)
	g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}}
	Sign(g, k)
	try := func(cfg Config) error {
		c := New(cfg, func(ports.NodeID) int64 { return 0 })
		c.SetBondVerifier(objectiveVerify)
		return c.AppendGenesis(*g)
	}
	bad := Config{Quorum: 1, MinBond: 1 << 20, StackedActivationHeight: 1}
	if err := try(bad); !errors.Is(err, ErrBeaconNeedsFinality) {
		t.Fatalf("an objective stacked chain without the Byzantine quorum accepted its genesis: %v", err)
	}
	good := bad
	good.ByzantineQuorum = true
	if err := try(good); err != nil {
		t.Fatalf("CONTROL FAILED: the same chain with the Byzantine quorum refused its genesis: %v", err)
	}
	trusted := Config{Quorum: 1, StackedActivationHeight: 1} // legacy: no MinBond, no objective chain, no beacon
	if err := try(trusted); err != nil {
		t.Fatalf("CONTROL FAILED: a trusted (legacy) chain refused its genesis: %v", err)
	}
}

// TestTheRound0DesigneeIsChosenByWeightNotSeats (MFL Council confirmation read, 5 Dec 2026): an
// adversary holding most governing seats at a minimum bond but under a third of the weight is the
// round-0 designee in proportion to its WEIGHT. CONTROL: a seat-uniform choice (the per-height
// ranking alone, the rule the council's Must replaced) hands it the designee slot in proportion to
// its SEATS, far more often.
func TestTheRound0DesigneeIsChosenByWeightNotSeats(t *testing.T) {
	gov := map[ports.NodeID]int64{}
	adv := map[ports.NodeID]bool{}
	for i := 0; i < 30; i++ { // 30 minimum-bond seats: weight 30
		id := ports.HashBytes([]byte{0xAD, byte(i)})
		gov[id], adv[id] = 1, true
	}
	for i := 0; i < 7; i++ { // 7 honest seats: weight 70
		gov[ports.HashBytes([]byte{0x40, byte(i)})] = 10
	}
	const heights = 20000
	weighted, seats := 0, 0
	r := ports.Hash{0x11}
	for h := uint64(1); h <= heights; h++ {
		if adv[designeeOrder(r, h, gov)[0]] {
			weighted++
		}
		// The control: the old seat-uniform round-0 choice, the lowest per-height rank.
		var best ports.NodeID
		var bestRank ports.Hash
		first := true
		for id := range gov {
			rk := beaconRank(r, h, id)
			if first || bytes.Compare(rk[:], bestRank[:]) < 0 {
				best, bestRank, first = id, rk, false
			}
		}
		if adv[best] {
			seats++
		}
	}
	wShare := float64(weighted) / heights
	sShare := float64(seats) / heights
	if wShare < 0.27 || wShare > 0.33 {
		t.Fatalf("the adversary (30%% of the weight, 81%% of the seats) was round-0 designee at %.1f%% of heights, want about 30%%", 100*wShare)
	}
	if sShare < 0.75 {
		t.Fatalf("CONTROL FAILED: the seat-uniform choice gave the adversary only %.1f%% of heights, so this test does not distinguish weight from seats", 100*sShare)
	}
	t.Logf("adversary round-0 designee share: %.1f%% by weight, %.1f%% under the seat-uniform control", 100*wShare, 100*sShare)
}

// TestAnAnchorsWaitingLayerIsVouchedForOnlyWhileAnchorsGovern: AwaitingInits marks a waiting layer
// as a launch anchor's (proposer work without a bond audit, node beaconWorkFor) only while the
// anchors govern the beacon. After the hand-off the same identity is an ordinary validator and
// must be audited like anyone else. CONTROL: a non-anchor's layer is never marked.
func TestAnAnchorsWaitingLayerIsVouchedForOnlyWhileAnchorsGovern(t *testing.T) {
	anchor := ports.HashBytes([]byte("anchor"))
	other := ports.HashBytes([]byte("other"))
	c := New(Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, StackedActivationHeight: 1,
		Anchors: map[ports.NodeID]bool{anchor: true}, AnchorQuorum: 1}, func(ports.NodeID) int64 { return 0 })
	c.bondInit = map[ports.NodeID]BondInitRec{
		anchor: {Size: 1 << 20, ChalDraw: 1},
		other:  {Size: 1 << 20, ChalDraw: 1},
	}
	marked := func() map[ports.NodeID]bool {
		out := map[ports.NodeID]bool{}
		for _, w := range c.AwaitingInits() {
			out[w.ID] = w.Anchor
		}
		return out
	}
	m := marked()
	if !m[anchor] {
		t.Fatal("a launch anchor's waiting layer is not marked while the anchors govern")
	}
	if m[other] {
		t.Fatal("CONTROL FAILED: a non-anchor's waiting layer is marked as an anchor's")
	}
	c.everMature = true // the hand-off
	if marked()[anchor] {
		t.Fatal("an anchor's waiting layer is still vouched for after the hand-off")
	}
}

// TestTheTimestampNeverDecreases (MFL Council Q1 condition (ii)): a block's timestamp may equal its
// parent's but never be earlier; a proposer whose clock lags stamps the parent's time.
func TestTheTimestampNeverDecreases(t *testing.T) {
	f := newBeaconFixture(1, 1, 1)
	st := BeaconState{LastTimestamp: 1000}
	h := uint64(5)
	des := designeeOrder(st.R, h, f.gov)[0]
	other := f.ids[0]
	if other == des {
		other = f.ids[1]
	}
	try := func(ts uint64) error {
		_, err := beaconNext(f.inputs(st, h, other), &Block{Height: h, Timestamp: ts, Entries: []ports.Entry{entry(1)}})
		return err
	}
	if err := try(999); !errors.Is(err, ErrBeacon) {
		t.Fatalf("a timestamp before the parent's was accepted: %v", err)
	}
	if err := try(1000); err != nil {
		t.Fatalf("a timestamp equal to the parent's (a lagging proposer's copy) was refused: %v", err)
	}
	if err := try(1001); err != nil {
		t.Fatalf("a later timestamp was refused: %v", err)
	}
	c := New(Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, StackedActivationHeight: 1}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	c.beacon.LastTimestamp = 1000
	if got := c.BeaconTimestamp(1, 900); got != 1000 {
		t.Fatalf("a proposer whose clock lags (900) stamped %d, want the parent's 1000", got)
	}
	if got := c.BeaconTimestamp(1, 1200); got != 1200 {
		t.Fatalf("a proposer whose clock leads stamped %d, want its clock 1200", got)
	}
}

// TestADrawOpensAtMostOncePerWindow (quantized draws, MFL Council 5 Dec 2026): every Commit made
// before a window boundary shares the draw that opens at it; once that draw closes, the next one
// cannot open, and no work-free block is admitted, until the following boundary. CONTROL: at the
// following boundary it opens.
func TestADrawOpensAtMostOncePerWindow(t *testing.T) {
	f := newBeaconFixture(1, 1, 1)
	const T = 100
	st := BeaconState{Window: 1, LastTimestamp: 50} // window 0 already used
	step := func(b *Block, proposer ports.NodeID) (beaconDelta, error) {
		in := f.inputs(st, b.Height, proposer)
		in.window = T
		if in.designee == proposer && b.Reveal == nil && b.OnionTip == nil {
			b.Reveal = ptrHash(f.revealOf(proposer))
		}
		d, err := beaconNext(in, b)
		if err == nil {
			st = f.apply(in, d)
		}
		return d, err
	}
	designee := func(h uint64) ports.NodeID { return designeeOrder(st.R, h, f.gov)[0] }
	h := uint64(1)
	// Five identities commit within window 0: all ask for draw 0, none opens it.
	for i := 0; i < 5; i++ {
		p := designee(h)
		if _, err := step(&Block{Height: h, Timestamp: 60, BondInits: []BondInit{{Validator: []byte{byte(i)}, Root: ports.Hash{1}}}}, p); err != nil {
			t.Fatal(err)
		}
		h++
	}
	if st.Open || st.Wanted != 1 {
		t.Fatalf("commits inside window 0 opened a draw or asked for more than one: open=%v wanted=%d", st.Open, st.Wanted)
	}
	// The boundary block opens draw 0; reveals close it.
	closedAt := uint64(0)
	for ts := uint64(100); closedAt == 0 && h < 500; h++ {
		d, err := step(&Block{Height: h, Timestamp: ts}, designee(h))
		if err != nil {
			t.Fatal(err)
		}
		if !d.workFreeOK {
			t.Fatalf("a work-free block in the open draw at height %d was not admitted", h)
		}
		if d.closed != nil {
			closedAt = h
		}
	}
	if closedAt == 0 || st.Draw != 1 || st.Open {
		t.Fatalf("draw 0 did not close in its window: %+v", st)
	}
	// A Commit now asks for draw 1, which may not open in window 1.
	if _, err := step(&Block{Height: h, Timestamp: 150, BondInits: []BondInit{{Validator: []byte{9}, Root: ports.Hash{2}}}}, designee(h)); err != nil {
		t.Fatal(err)
	}
	h++
	d, err := step(&Block{Height: h, Timestamp: 199}, designee(h))
	if err != nil {
		t.Fatal(err)
	}
	if d.workFreeOK || st.Open {
		t.Fatal("a second draw opened, or a work-free block was admitted, in the window that already had its draw")
	}
	h++
	if d, err := step(&Block{Height: h, Timestamp: 200}, designee(h)); err != nil || !d.workFreeOK || !st.Open || st.Draw != 1 {
		t.Fatalf("CONTROL FAILED: draw 1 did not open at the next boundary: ok=%v open=%v draw=%d err=%v", d.workFreeOK, st.Open, st.Draw, err)
	}
}

// TestAWindowAdmitsAtMostBWorkFreeBlocks: an open draw spends at most B = max(64, 2n) work-free
// blocks per window, however long it stays open (an adversary withholding every reveal); a
// block with work is still admitted and still counts reveals; the next window refills B.
func TestAWindowAdmitsAtMostBWorkFreeBlocks(t *testing.T) {
	if beaconWorkFreeCap(37) != 74 || beaconWorkFreeCap(3) != 64 {
		t.Fatalf("B = max(64, 2n): got %d at n=37 and %d at n=3", beaconWorkFreeCap(37), beaconWorkFreeCap(3))
	}
	f := newBeaconFixture(1, 1, 1)
	outsider := ports.HashBytes([]byte("no reveal"))
	f.onions[outsider] = OnionState{Last: ports.Hash{7}}
	st := BeaconState{Open: true, Wanted: 1, Window: 2, LastTimestamp: 100}
	admitted := 0
	for h := uint64(1); h <= 70; h++ {
		in := f.inputs(st, h, outsider) // a non-designee: no reveal, so the draw never closes
		in.window = 100
		d, err := beaconNext(in, &Block{Height: h, Timestamp: 150})
		if err != nil {
			t.Fatal(err)
		}
		if d.workFreeOK {
			admitted++
		}
		st = d.state
	}
	if admitted != 64 {
		t.Fatalf("one window admitted %d work-free blocks, want B = 64", admitted)
	}
	in := f.inputs(st, 71, outsider)
	in.window = 100
	if d, err := beaconNext(in, &Block{Height: 71, Timestamp: 150, Entries: []ports.Entry{entry(1)}}); err != nil || d.workFreeOK {
		t.Fatalf("a block with work was refused, or counted against B: %v", err)
	}
	if d, _ := beaconNext(in, &Block{Height: 71, Timestamp: 200}); !d.workFreeOK || d.state.WorkFree != 1 {
		t.Fatal("CONTROL FAILED: the next window did not refill the budget of a draw still open")
	}
}

// TestEveryInitGetsItsOwnChallengeFromASharedDraw: inits sharing a draw get challenges separated by
// identity, attempt, layer and committed root.
func TestEveryInitGetsItsOwnChallengeFromASharedDraw(t *testing.T) {
	r := ports.Hash{0x42}
	a, b := ports.HashBytes([]byte("a")), ports.HashBytes([]byte("b"))
	base := InitChallenge(r, a, 0, 0, ports.Hash{1})
	for name, other := range map[string]ports.Hash{
		"identity": InitChallenge(r, b, 0, 0, ports.Hash{1}),
		"attempt":  InitChallenge(r, a, 1, 0, ports.Hash{1}),
		"layer":    InitChallenge(r, a, 0, 1, ports.Hash{1}),
		"root":     InitChallenge(r, a, 0, 0, ports.Hash{2}),
	} {
		if other == base {
			t.Errorf("two inits differing only by %s share a challenge", name)
		}
	}
	if InitChallenge(r, a, 0, 0, ports.Hash{1}) != base {
		t.Fatal("CONTROL FAILED: the challenge is not a function of its inputs")
	}
}

// TestANetworkFoundedOnSingleLayerBondsIsRefused (MFL Council Q6, 5 Dec 2026: single-layer v5 bonds
// are removed from the launch era): a committed genesis for an objective network must have stacked
// bonds from height 1. Stacked off (0) and deferred (> 1, a single-layer window) are both refused.
// CONTROLS: stacked from height 1 is accepted, and so is a trusted network (MinBond 0), which has
// no objective chain for bonds to govern.
func TestANetworkFoundedOnSingleLayerBondsIsRefused(t *testing.T) {
	k := key(93101)
	try := func(p ConsensusParams) error {
		g := &Block{Version: 1, Height: 0, Entries: []ports.Entry{entry(0)}, Params: &p}
		Sign(g, k)
		c := New(Config{Quorum: 1, MinBond: p.MinBond, ByzantineQuorum: true, StackedActivationHeight: p.StackedActivationHeight},
			func(ports.NodeID) int64 { return 0 })
		if p.MinBond > 0 {
			c.SetBondVerifier(objectiveVerify)
		}
		return c.AppendGenesis(*g)
	}
	for _, act := range []uint64{0, 2, 100} {
		if err := try(ConsensusParams{Quorum: 1, ByzantineQuorum: true, MinBond: 1 << 20, StackedActivationHeight: act}); !errors.Is(err, ErrSingleLayerBonds) {
			t.Fatalf("an objective genesis with stacked activation %d was accepted: %v", act, err)
		}
	}
	if err := try(ConsensusParams{Quorum: 1, ByzantineQuorum: true, MinBond: 1 << 20, StackedActivationHeight: 1}); err != nil {
		t.Fatalf("CONTROL FAILED: an objective genesis stacked from height 1 was refused: %v", err)
	}
	if err := try(ConsensusParams{Quorum: 1, StackedActivationHeight: 0}); err != nil {
		t.Fatalf("CONTROL FAILED: a trusted (MinBond 0) genesis was refused: %v", err)
	}
}

// TestTheProposerStopsAtTheWindowsWorkFreeBudget: the node's own gate (BeaconWorkFreeAt) offers no
// work-free proposal once a window has spent its B, however prompt the proposer is, so a faster
// cadence cannot raise the archive's beacon ceiling; validity refuses the same block
// (TestAWindowAdmitsAtMostBWorkFreeBlocks). CONTROL: one block short of B it offers, and the next
// window refills the budget of a draw still open.
func TestTheProposerStopsAtTheWindowsWorkFreeBudget(t *testing.T) {
	c := New(Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, StackedActivationHeight: 1, DrawWindowSeconds: 100,
		Anchors: map[ports.NodeID]bool{ports.HashBytes([]byte("a")): true}, AnchorQuorum: 1}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(objectiveVerify)
	B := beaconWorkFreeCap(len(c.beaconGoverning(1)))
	c.beacon = BeaconState{Open: true, Wanted: 1, Window: 2, LastTimestamp: 150, WorkFree: B}
	if c.BeaconWorkFreeAt(1, 160) {
		t.Fatalf("the proposer offered a work-free block after the window spent its %d", B)
	}
	c.beacon.WorkFree = B - 1
	if !c.BeaconWorkFreeAt(1, 160) {
		t.Fatal("CONTROL FAILED: one block short of the budget, no work-free block is offered")
	}
	c.beacon.WorkFree = B
	if !c.BeaconWorkFreeAt(1, 200) {
		t.Fatal("CONTROL FAILED: the next window does not refill an open draw's budget")
	}
}
