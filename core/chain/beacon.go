package chain

// THE INIT-CHALLENGE BEACON (post-quantum build; MFL Council review of 5 Dec 2026).
//
// A stacked-plot layer's challenge must be unknowable when its root is committed and unsteerable
// by the prover or by a proposer colluding with it. It was the output of an RSA-2048 VDF, which one
// factoring would skip for every bond at once. It is now drawn from a hash-onion commit-reveal
// beacon (RANDAO-style), which rests on SHA-256 alone:
//
//   - ONIONS. Every proposer commits once to a tip c = H^M(s) and reveals successive preimages.
//     A reveal is unique (the next preimage) and costs one hash to check. s is derived from the
//     identity's own seed (core/node), so an onion is lost or leaked only with the identity.
//   - ONLY THE ROUND-0 DESIGNEE COUNTS (Must 2). The designee of height h is the first identity of
//     the governing set ranked by H(R ‖ h ‖ id): a ranking re-drawn every height, so grinding
//     identities buys no adjacent positions. A block by the round-0 designee must carry its next
//     reveal, and R becomes H(R ‖ reveal); every other block (a later round's, a competing one, a
//     non-designee's) carries none and leaves R unchanged. So an adversarial designee chooses
//     between exactly two outcomes, its fixed reveal or nothing, by proposing or withholding.
//   - DRAWS. A draw closes once the distinct identities whose reveals it absorbed hold
//     more than a third of the governing weight (the frozen epoch weight after the hand-off, one
//     per anchor before it). A Commit's challenge is the R of the first draw that STARTS after
//     it: against an adversary below a third, that draw holds at least one honest reveal made
//     after the root was committed, so the challenge was unknowable then.
//
// The council's arithmetic for k and the attempt price is in deploy/pq/SEQUENTIAL-WORK.md §3.4.
// The beacon rests on BFT finality: one committed block per height, never reorged. An untrusted
// network always has it (the daemon defaults -byzantine-quorum on, and every committed block is
// then super-quorum final). A trusted configuration that opts out can reorg a committed block,
// and its beacon is only as strong as the operators it already trusts; it still works, so a local
// or demo network initializes stacked bonds the same way.
//
// The transition is one pure function, beaconNext, over inputs every validation path supplies
// from its own view of the parent state, so the chain and the floor box cannot disagree.

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/ports"
)

// OnionDepth is M, the number of reveals one onion holds. At one round-0 designee slot every few
// dozen blocks it lasts months; when it is used up the proposer's next block carries a new tip.
const OnionDepth = 1 << 16

// Errors a block's beacon fields are refused with.
var (
	ErrBeacon              = errors.New("chain: beacon field refused")
	ErrBeaconNeedsFinality = errors.New("chain: an objective network with stacked bonds must size its quorum at the Byzantine threshold (BFT finality), which the init-challenge beacon rests on")
)

// beaconFinalityRefused is the one gate on the beacon's finality assumption: an objective network
// (MinBond > 0) with stacked bonds active must commit with the Byzantine quorum, under which every
// committed block is final, so no committed block, and no beacon draw, is ever reorged. A trusted
// configuration that opts out of the Byzantine quorum runs the legacy path (no MinBond, so no
// objective chain and no beacon) or no stacked bonds. The daemon refuses the same configuration
// before it builds a chain (cmd/silt), and AppendGenesis refuses it here, so neither a flag nor a
// hand-built Config can reach an objective, stacked, non-final chain.
func beaconFinalityRefused(cfg Config) bool {
	return cfg.StackedActivationHeight > 0 && cfg.MinBond > 0 && !cfg.ByzantineQuorum
}

// BeaconState is the beacon's committed scalar state (tagBeacon).
type BeaconState struct {
	// R is the running beacon value.
	R ports.Hash `cbor:"1,keyasint,omitempty"`
	// Draw is the index of the open draw; DrawStart the height of its first block.
	Draw      uint64 `cbor:"2,keyasint,omitempty"`
	DrawStart uint64 `cbor:"3,keyasint,omitempty"`
	// Revealers are the distinct identities whose reveals the open draw has absorbed, sorted.
	Revealers []ports.NodeID `cbor:"4,keyasint,omitempty"`
	// DrawFloor is the lowest closed draw not yet pruned.
	DrawFloor uint64 `cbor:"5,keyasint,omitempty"`
	// Wanted is one more than the highest draw any Commit has asked for (0 = none). While
	// Wanted > Draw some layer is waiting for its challenge.
	Wanted uint64 `cbor:"6,keyasint,omitempty"`
	// Open is true while draw Draw is counting reveals. A draw opens at most once per window,
	// only when wanted, and closes when its reveals pass the threshold.
	Open bool `cbor:"7,keyasint,omitempty"`
	// Window is one more than the index of the window the open (or last) draw was opened or
	// refilled in; 0 = no draw has opened yet.
	Window uint64 `cbor:"8,keyasint,omitempty"`
	// WorkFree is the number of work-free blocks admitted in Window, at most beaconWorkFreeCap.
	WorkFree uint64 `cbor:"9,keyasint,omitempty"`
	// LastTimestamp is the last beacon block's Timestamp: the next one may not be earlier.
	LastTimestamp uint64 `cbor:"10,keyasint,omitempty"`
}

// DefaultDrawWindowSeconds is T when the genesis does not set it: 12 hours. It is sized so the
// beacon's worst-case work-free blocks fit the archival headroom at n = 37 (SEQUENTIAL-WORK.md,
// "Quantized draws"): 3,650 windows in five years × 74 blocks × 161 KiB ≈ 41.5 GiB.
const DefaultDrawWindowSeconds = 12 * 60 * 60

// beaconWorkFreeCap is B, the work-free blocks one window admits: max(64, 2n) over the governing
// set. It covers honest-only closure, an adversary under a third withholding every reveal,
// with margin: the measured maximum over 200,000 draws at n = 37 is 63 blocks.
func beaconWorkFreeCap(governing int) uint64 { return uint64(max(64, 2*governing)) }

// NextDrawable is the draw a Commit made now is challenged by: the next one to open. A draw
// already open was opened before the Commit and cannot serve it.
func (s BeaconState) NextDrawable() uint64 {
	if s.Open {
		return s.Draw + 1
	}
	return s.Draw
}

func (s BeaconState) clone() BeaconState {
	s.Revealers = slices.Clone(s.Revealers)
	return s
}

func (s BeaconState) isZero() bool {
	return s.R == (ports.Hash{}) && s.Draw == 0 && s.DrawStart == 0 && len(s.Revealers) == 0 && s.DrawFloor == 0 &&
		s.Wanted == 0 && !s.Open && s.Window == 0 && s.WorkFree == 0 && s.LastTimestamp == 0
}

// Awaiting reports whether some committed layer is still waiting for its challenge draw.
func (s BeaconState) Awaiting() bool { return s.wanted() }

// wanted reports whether a Commit is waiting for draw Draw (open or not yet opened).
func (s BeaconState) wanted() bool { return s.Wanted > s.Draw }

// OnionState is one proposer's committed onion (tagOnion).
type OnionState struct {
	// Gen is the onion's generation: 0 for the first, one more per exhaustion re-tip.
	Gen uint32 `cbor:"1,keyasint,omitempty"`
	// Last is the tip, then the most recent reveal: the next reveal must hash to it.
	Last ports.Hash `cbor:"2,keyasint"`
	// Used is how many reveals the onion has given.
	Used uint32 `cbor:"3,keyasint,omitempty"`
}

// Live reports whether the onion has reveals left.
func (o OnionState) Live() bool { return o.Used < OnionDepth }

// BeaconDraw is a closed draw (tagBeaconDraw): the beacon value it closed on, and the height.
type BeaconDraw struct {
	R     ports.Hash `cbor:"1,keyasint"`
	Close uint64     `cbor:"2,keyasint"`
}

// drawRawKey is a draw leaf's raw key: its index, uint64BE.
func drawRawKey(ms uint64) []byte {
	var k [8]byte
	binary.BigEndian.PutUint64(k[:], ms)
	return k[:]
}

func encodeCanon(v any) []byte {
	b, err := encModeBuf.Marshal(v)
	if err != nil {
		panic(err) // canonical encoding of our own value types cannot fail
	}
	return b
}

func decodeBeaconState(raw []byte) (BeaconState, bool) {
	var s BeaconState
	if err := cbor.Unmarshal(raw, &s); err != nil || !bytes.Equal(encodeCanon(s), raw) {
		return BeaconState{}, false
	}
	return s, true
}

func decodeOnionState(raw []byte) (OnionState, bool) {
	var o OnionState
	if err := cbor.Unmarshal(raw, &o); err != nil || !bytes.Equal(encodeCanon(o), raw) {
		return OnionState{}, false
	}
	return o, true
}

func decodeBeaconDraw(raw []byte) (BeaconDraw, bool) {
	var m BeaconDraw
	if err := cbor.Unmarshal(raw, &m); err != nil || !bytes.Equal(encodeCanon(m), raw) {
		return BeaconDraw{}, false
	}
	return m, true
}

// OnionStep is one hash step of an onion: H("silt/onion/step/v1" ‖ x).
func OnionStep(x ports.Hash) ports.Hash {
	return sha256.Sum256(append([]byte("silt/onion/step/v1"), x[:]...))
}

// beaconMix folds a counted reveal into the beacon value.
func beaconMix(r, reveal ports.Hash) ports.Hash {
	b := append([]byte("silt/beacon/v1"), r[:]...)
	return sha256.Sum256(append(b, reveal[:]...))
}

// beaconRank is an identity's rank key at height h under beacon value r: the designee rotation
// is the governing set sorted by it.
func beaconRank(r ports.Hash, h uint64, id ports.NodeID) ports.Hash {
	b := append([]byte("silt/beacon/rank/v1"), r[:]...)
	b = binary.BigEndian.AppendUint64(b, h)
	return sha256.Sum256(append(b, id[:]...))
}

// designeeOrder is the designee rotation of height h. The round-0 designee, the one whose reveal
// counts, is chosen BY WEIGHT: H(R ‖ h) modulo the governing set's total weight, over cumulative
// weight intervals in ID order (MFL Council confirmation read, 5 Dec 2026). So the chance that a
// height's designee is adversarial is the adversary's share of the governing WEIGHT, below a third,
// which is what the draw threshold assumes; under a seat-uniform choice it would be the adversary's
// share of SEATS, which minimum bonds make cheap. Later rounds' designees follow in the
// per-height ranking H(R ‖ h ‖ id), so grinding identities into adjacent IDs buys nothing either.
func designeeOrder(r ports.Hash, h uint64, governing map[ports.NodeID]int64) []ports.NodeID {
	ids := make([]ports.NodeID, 0, len(governing))
	var total uint64
	for id, w := range governing {
		ids = append(ids, id)
		if w > 0 {
			total += uint64(w)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.SortFunc(ids, func(a, b ports.NodeID) int { return bytes.Compare(a[:], b[:]) })
	first := ids[0]
	if total > 0 {
		pick := beaconWeightPick(r, h) % total
		var acc uint64
		for _, id := range ids {
			if w := governing[id]; w > 0 {
				acc += uint64(w)
				if pick < acc {
					first = id
					break
				}
			}
		}
	}
	rest := make([]ports.NodeID, 0, len(ids)-1)
	for _, id := range ids {
		if id != first {
			rest = append(rest, id)
		}
	}
	slices.SortFunc(rest, func(a, b ports.NodeID) int {
		ra, rb := beaconRank(r, h, a), beaconRank(r, h, b)
		if c := bytes.Compare(ra[:], rb[:]); c != 0 {
			return c
		}
		return bytes.Compare(a[:], b[:])
	})
	return append([]ports.NodeID{first}, rest...)
}

// beaconWeightPick is the uniform 64-bit draw that picks the round-0 designee by weight.
func beaconWeightPick(r ports.Hash, h uint64) uint64 {
	b := append([]byte("silt/beacon/designee/v1"), r[:]...)
	sum := sha256.Sum256(binary.BigEndian.AppendUint64(b, h))
	return binary.BigEndian.Uint64(sum[:8])
}

// InitChallenge is a committed layer's challenge: the closing value of its draw, bound to the
// identity, the initialization attempt, the layer and what its Commit committed. Every init that
// shares a draw gets its own challenge, domain-separated by identity and attempt.
func InitChallenge(drawR ports.Hash, id ports.NodeID, attempt uint64, layer uint32, committed ports.Hash) ports.Hash {
	b := append([]byte("silt/chain/bondinit/chal/v4"), drawR[:]...)
	b = append(b, id[:]...)
	b = binary.BigEndian.AppendUint64(b, attempt)
	b = binary.BigEndian.AppendUint32(b, layer)
	return sha256.Sum256(append(b, committed[:]...))
}

// beaconInputs is everything beaconNext reads, each taken from the parent state by the caller.
type beaconInputs struct {
	state     BeaconState
	proposer  ports.NodeID
	onion     OnionState
	hasOnion  bool
	designee  ports.NodeID           // the height's round-0 designee
	governing map[ports.NodeID]int64 // the governing set and its weights
	// floor is the draw at state.DrawFloor, if one exists, for pruning.
	floor    BeaconDraw
	hasFloor bool
	// window is T in seconds (own config); always > 0.
	window uint64
}

// beaconDelta is what a block changes.
type beaconDelta struct {
	state      BeaconState
	onion      OnionState
	writeOnion bool
	closed     *BeaconDraw // the draw closed by this block, at index (old state).Draw
	closedIdx  uint64
	pruned     bool // the draw at (old state).DrawFloor is deleted
	prunedIdx  uint64
	// workFreeOK is true when b carries no other work and the beacon admits it: a draw is open
	// (or opens in b) and the window's work-free budget is not spent.
	workFreeOK bool
}

// beaconClock is the ONLY reader of Block.Timestamp in core (TestOnlyDrawOpeningReadsTheTimestamp):
// it refuses a timestamp earlier than the parent's, and opens or refills a draw when b's
// timestamp crosses a window boundary. Nothing else in validity, TTLs, the latency trigger or
// finality may read the timestamp: its only job is to pace how often the work-free budget B
// can be spent.
func beaconClock(st *BeaconState, b *Block, window uint64) error {
	if b.Timestamp < st.LastTimestamp {
		return fmt.Errorf("%w: timestamp %d is before the parent's %d", ErrBeacon, b.Timestamp, st.LastTimestamp)
	}
	st.LastTimestamp = b.Timestamp
	if window == 0 {
		window = DefaultDrawWindowSeconds
	}
	w := b.Timestamp/window + 1
	switch {
	case !st.Open && st.wanted() && w > st.Window:
		st.Open, st.Window, st.WorkFree = true, w, 0
		st.DrawStart, st.Revealers = b.Height, nil
	case st.Open && w > st.Window:
		st.Window, st.WorkFree = w, 0 // a draw still open in a new window gets a new budget
	}
	return nil
}

// beaconNext validates b's beacon fields against the parent-state inputs and returns the change.
// It is the ONLY definition of the transition.
func beaconNext(in beaconInputs, b *Block) (beaconDelta, error) {
	d := beaconDelta{state: in.state.clone()}
	// Every Commit in the block asks for the next draw to open (bondInitNext).
	for _, e := range b.BondInits {
		if !e.IsProve() {
			d.state.Wanted = max(d.state.Wanted, in.state.NextDrawable()+1)
			break
		}
	}
	if err := beaconClock(&d.state, b, in.window); err != nil {
		return d, err
	}
	if emptyOfWork(b) && d.state.Open && d.state.WorkFree < beaconWorkFreeCap(len(in.governing)) {
		d.state.WorkFree++
		d.workFreeOK = true
	}
	live := in.hasOnion && in.onion.Live()
	switch {
	case !live:
		// No live onion: the block must start one, and contributes nothing to R.
		if b.Reveal != nil {
			return d, fmt.Errorf("%w: proposer %s reveals with no live onion", ErrBeacon, in.proposer)
		}
		if b.OnionTip == nil {
			return d, fmt.Errorf("%w: proposer %s has no live onion and carries no tip", ErrBeacon, in.proposer)
		}
		var gen uint32
		if in.hasOnion {
			gen = in.onion.Gen + 1
		}
		d.onion, d.writeOnion = OnionState{Gen: gen, Last: *b.OnionTip}, true
	case b.OnionTip != nil:
		return d, fmt.Errorf("%w: proposer %s re-tips a live onion", ErrBeacon, in.proposer)
	case in.proposer == in.designee:
		if b.Reveal == nil {
			return d, fmt.Errorf("%w: the round-0 designee %s proposes without its reveal", ErrBeacon, in.proposer)
		}
		if OnionStep(*b.Reveal) != in.onion.Last {
			return d, fmt.Errorf("%w: designee %s's reveal is not its onion's next preimage", ErrBeacon, in.proposer)
		}
		d.onion, d.writeOnion = OnionState{Gen: in.onion.Gen, Last: *b.Reveal, Used: in.onion.Used + 1}, true
		d.state.R = beaconMix(d.state.R, *b.Reveal)
		if _, gov := in.governing[in.proposer]; gov && d.state.Open {
			if i, found := slices.BinarySearchFunc(d.state.Revealers, in.proposer, func(a, t ports.NodeID) int { return bytes.Compare(a[:], t[:]) }); !found {
				d.state.Revealers = slices.Insert(d.state.Revealers, i, in.proposer)
			}
		}
		var got, total int64
		for _, w := range in.governing {
			total += w
		}
		for _, id := range d.state.Revealers {
			got += in.governing[id]
		}
		if d.state.Open && total > 0 && 3*got > total {
			d.closed, d.closedIdx = &BeaconDraw{R: d.state.R, Close: b.Height}, d.state.Draw
			d.state.Draw++
			d.state.DrawStart = b.Height + 1
			d.state.Revealers = nil
			d.state.Open = false // the next draw opens in a later window, if wanted
		}
	default:
		if b.Reveal != nil {
			return d, fmt.Errorf("%w: proposer %s is not the round-0 designee and may not reveal", ErrBeacon, in.proposer)
		}
	}
	// Prune the oldest closed draw once nothing can reference it: a Commit referencing it was
	// made before it closed, so its prove window ended by Close + stackProveWindow.
	if in.hasFloor && in.floor.Close+stackProveWindow < b.Height {
		d.pruned, d.prunedIdx = true, in.state.DrawFloor
		d.state.DrawFloor++
	}
	return d, nil
}

// beaconActive reports whether the beacon governs a block at height h: an objective chain with
// stacked bonds active.
func (c *Chain) beaconActive(h uint64) bool { return c.objective() && c.stackedActive(h) }

// BeaconActiveAt is beaconActive, for the node.
func (c *Chain) BeaconActiveAt(h uint64) bool { return c.beaconActive(h) }

// beaconGoverning is the governing set at height h with its beacon weights: the frozen epoch set
// in a mature epoch, the anchors (one each) before the hand-off, otherwise the qualified bonded
// set. Slashed identities never count. It is also the designee set: exactly who may propose at h.
func (c *Chain) beaconGoverning(h uint64) map[ports.NodeID]int64 {
	out := map[ports.NodeID]int64{}
	for id, w := range c.beaconGoverningBase(h) {
		if !c.slashed[id] {
			out[id] = w
		}
	}
	return out
}

// beaconGoverningBase is beaconGoverning before the slashed filter.
func (c *Chain) beaconGoverningBase(h uint64) map[ports.NodeID]int64 {
	switch {
	case c.epochsEnabled() && c.matureEpoch:
		return c.effectiveEpochSet(h)
	case len(c.cfg.Anchors) > 0 && !c.handedOff():
		out := make(map[ports.NodeID]int64, len(c.cfg.Anchors))
		for id := range c.cfg.Anchors {
			out[id] = 1
		}
		return out
	}
	// After the hand-off without epochs, the qualified set governs, COUNTED (countedWeights) as every
	// post-hand-off quorum and tally is: the designee draw and the draw threshold are both weighted,
	// so the anchors count for under a third here too. The frozen set above is stored counted. With
	// no anchors, counting changes nothing.
	return c.countedWeights(c.qualified)
}

// DesignatedProposer is the designee of (h, round) on a beacon network: the governing set ranked
// by H(R ‖ h ‖ id), round r taking the r-th. It reads committed state only, so every replica
// agrees. The bool is false when no identity governs.
func (c *Chain) DesignatedProposer(h, round uint64) (ports.NodeID, bool) {
	order := designeeOrder(c.beacon.R, h, c.beaconGoverning(h))
	if len(order) == 0 {
		return ports.NodeID{}, false
	}
	return order[round%uint64(len(order))], true
}

// DesigneeOrder is the whole designee rotation of height h on a beacon network: the governing set
// ranked by H(R ‖ h ‖ id), round r's designee at index r mod len.
func (c *Chain) DesigneeOrder(h uint64) []ports.NodeID {
	return designeeOrder(c.beacon.R, h, c.beaconGoverning(h))
}

// beaconInputsFor gathers beaconNext's inputs for b from this chain's parent state.
func (c *Chain) beaconInputsFor(b *Block) beaconInputs {
	gov := c.beaconGoverning(b.Height)
	in := beaconInputs{state: c.beacon, proposer: b.ProposerID(), governing: gov}
	if order := designeeOrder(c.beacon.R, b.Height, gov); len(order) > 0 {
		in.designee = order[0]
	}
	in.onion, in.hasOnion = c.onion[in.proposer]
	in.floor, in.hasFloor = c.beaconDraw[c.beacon.DrawFloor]
	in.window = drawWindow(c.cfg)
	return in
}

// drawWindow is T for a configuration: its DrawWindowSeconds, or the default.
func drawWindow(cfg Config) uint64 {
	if cfg.DrawWindowSeconds == 0 {
		return DefaultDrawWindowSeconds
	}
	return cfg.DrawWindowSeconds
}

// emptyOfWork reports whether b carries no work at all, beacon fields aside.
func emptyOfWork(b *Block) bool {
	return len(b.Entries) == 0 && len(b.Revocations) == 0 && len(b.Unrevocations) == 0 && len(b.BondRegs) == 0 &&
		len(b.Slashes) == 0 && len(b.IssuerKeys) == 0 && len(b.PublishKeys) == 0 && b.Advisory == nil && len(b.BondInits) == 0
}

// emptyBlockRefused is the non-empty rule: a block must carry work. While the beacon is active and
// a draw is open (or opens in b), moving the beacon IS the work, so a block with nothing else is
// admitted, at most B per window: the round-0 designee's carries its reveal, and any later
// round's carries nothing but lets the height pass a designee that never proposes. A draw opens
// at most once per window, so however many identities commit, the work-free blocks a window adds
// are at most B (SEQUENTIAL-WORK.md, "Archive DoS").
func emptyBlockRefused(b *Block, beaconActive bool, in beaconInputs) bool {
	if !emptyOfWork(b) {
		return false
	}
	if !beaconActive {
		return true
	}
	d, err := beaconNext(in, b)
	return err != nil || !d.workFreeOK
}

// emptyBlock is emptyBlockRefused against this chain's parent state.
func (c *Chain) emptyBlock(b *Block) bool {
	active := c.beaconActive(b.Height)
	if !active || !emptyOfWork(b) {
		return emptyOfWork(b)
	}
	return emptyBlockRefused(b, true, c.beaconInputsFor(b))
}

// validateBeacon checks b's beacon fields: none before the beacon is active, else beaconNext.
func (c *Chain) validateBeacon(b *Block) error {
	if !c.beaconActive(b.Height) {
		if b.Reveal != nil || b.OnionTip != nil || b.Timestamp != 0 {
			return fmt.Errorf("%w: beacon fields at height %d, before the beacon is active", ErrBeacon, b.Height)
		}
		return nil
	}
	_, err := beaconNext(c.beaconInputsFor(b), b)
	return err
}

// applyBeacon writes a validated block's beacon change. in must be taken from the parent state,
// before apply mutates anything the governing set or the designee depend on.
func (c *Chain) applyBeacon(in beaconInputs, b *Block) {
	d, err := beaconNext(in, b)
	if err != nil {
		return // validated before apply; unreachable for a committed block
	}
	c.beacon = d.state
	if d.writeOnion {
		c.onion[in.proposer] = d.onion
	}
	if d.closed != nil {
		c.beaconDraw[d.closedIdx] = *d.closed
	}
	if d.pruned {
		delete(c.beaconDraw, d.prunedIdx)
	}
}

// EmptyBlockRefused reports whether b would be refused as empty at the head: the proposer's
// pre-check, the same rule validation applies.
func (c *Chain) EmptyBlockRefused(b *Block) bool { return c.emptyBlock(b) }

// BeaconAwaiting reports whether the beacon is active at h and a committed layer is waiting for
// its challenge draw.
func (c *Chain) BeaconAwaiting(h uint64) bool { return c.beaconActive(h) && c.beacon.Awaiting() }

// BeaconTimestamp is the Timestamp a proposer stamps on the block at the head: its clock, or the
// parent's time when its clock lags (a timestamp may never decrease). Zero before the beacon.
func (c *Chain) BeaconTimestamp(h, now uint64) uint64 {
	if !c.beaconActive(h) {
		return 0
	}
	return max(now, c.beacon.LastTimestamp)
}

// BeaconWorkFreeAt reports whether a work-free block at h stamped BeaconTimestamp(h, now) would be
// admitted: a draw is open with budget left, or a wanted draw opens at that time. The node's
// proposer reads it to decide whether moving the beacon is work.
func (c *Chain) BeaconWorkFreeAt(h, now uint64) bool {
	if !c.beaconActive(h) || !c.beacon.wanted() {
		return false
	}
	st := c.beacon.clone()
	if beaconClock(&st, &Block{Height: h, Timestamp: c.BeaconTimestamp(h, now)}, drawWindow(c.cfg)) != nil {
		return false
	}
	return st.Open && st.WorkFree < beaconWorkFreeCap(len(c.beaconGoverning(h)))
}

// NextDrawOpensAt is the earliest Timestamp at which a wanted, unopened draw can open: the next
// window boundary. ok is false when no draw is waiting to open.
func (c *Chain) NextDrawOpensAt() (uint64, bool) {
	if c.beacon.Open || !c.beacon.wanted() {
		return 0, false
	}
	return c.beacon.Window * drawWindow(c.cfg), true
}

// AwaitingInit is one committed layer waiting for its challenge draw: its identity and bond size.
// Anchor is true when the identity is a launch anchor while the anchors govern the beacon (before
// the hand-off, and before a mature epoch set takes over): genesis vouches for it, as the bond
// audit vouches for anyone else.
type AwaitingInit struct {
	ID     ports.NodeID
	Size   int64
	Anchor bool
}

// AwaitingInits lists the committed layers still waiting for their challenge draw, in ID order:
// the node's proposer policy reads it to decide whether moving the beacon is work it should do.
func (c *Chain) AwaitingInits() []AwaitingInit {
	anchorsGovern := !(c.epochsEnabled() && c.matureEpoch) && len(c.cfg.Anchors) > 0 && !c.handedOff()
	var out []AwaitingInit
	for id, rec := range c.bondInit {
		if !rec.Proved && !rec.Done() && rec.ChalDraw >= c.beacon.Draw {
			out = append(out, AwaitingInit{ID: id, Size: rec.Size, Anchor: anchorsGovern && c.cfg.Anchors[id]})
		}
	}
	slices.SortFunc(out, func(a, b AwaitingInit) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	return out
}

// BeaconState returns the committed beacon state, and OnionOf a proposer's onion.
func (c *Chain) BeaconState() BeaconState { return c.beacon.clone() }

// OnionOf returns id's committed onion.
func (c *Chain) OnionOf(id ports.NodeID) (OnionState, bool) {
	o, ok := c.onion[id]
	return o, ok
}

// DrawOf returns a closed draw.
func (c *Chain) DrawOf(ms uint64) (BeaconDraw, bool) {
	m, ok := c.beaconDraw[ms]
	return m, ok
}
