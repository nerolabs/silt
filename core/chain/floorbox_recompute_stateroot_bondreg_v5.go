package chain

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// era-4 (v5) trustless floor-box RECOMPUTE — CLASS B (bond registrations) — the THIRD delta-derivable changed-whole-set-digest class.
//
// research: floorbox-Rboundary-writeset-digest-reconstruction-
// (B: carries the residual — the displacement branch is
// a screen the delta MUST reproduce exactly; under/over-reproduction is FOLD-CAUGHT, so it is a
// liveness/derivation-correctness burden, never a wrong-accept.)
// Box STILL never-Accepts (R-scope). This reproduces validateEra3Roots' StateRoot equality
// root-only for a v5 block whose committed-state effect is entries/revocations (E/R) PLUS a set of
// on-chain bond registrations (B). It stalls loud on every other class.
//
// WHY B IS THE RICHEST DELTA. A single accepted reg (chain.go) touches up to EIGHT
// committed leaves for the registrant plus TWO for a displaced squatter, and moves the id's TTL
// due-bucket:
// - bondRootOwner||Root = EncodeID(id) (ADD fresh / CHANGE on displacement)
// - bondRootProven||Root = EncodeBool(true) (ADD, only if proven = height>0)
// - bonded||id = EncodeInt64(size) (ADD fresh / CHANGE renew)
// - bondRegHeight||id = EncodeUint64(height) (ADD / CHANGE)
// - regVersion||id = EncodeUint8(version) (ADD / CHANGE)
// - bondDomain||id = EncodeUint64(domain) (ADD / CHANGE)
// - qualified||id = EncodeInt64(size) (ADD/CHANGE iff size>=MinBond && !slashed)
// - dueBucket moves: DELETE id from old bucket (renew) + INSERT id into new bucket
// - DISPLACEMENT: delete(bonded,oldOwner) + qualifiedMaintain(oldOwner) — an id NOT in
// The payload, read from bondRootOwner[Root] Across the block it changes the bondedRoot /
// qualifiedRoot whole-set digests (iff membership changed — a pure same-id renew does NOT
// change either digest, since the id-set is unchanged).
//
// THE DELTA DERIVATION. The box reproduces apply's screens FROM ITS OWN CFG,
// never a witness scalar:
// 1. canonicalBondRegs(b.BondRegs) — the same-id last-writer canonicalization (chain.go),
// So the derived per-id winner is order-free and identical to apply.
// 2. per-reg screens: len==hybrid key size, Size>=MinBondBytes, !slashed[id] (from the anchored
// pre-slashed set, and the per-root displacement branch (proof-beats-declaration) read from
// the committed bondRootOwner/bondRootProven leaves (per-key witnesses).
// 3. the surviving winners drive the per-member write-set + the bonded/qualified/dueBucket deltas.
// A mis-reproduced screen under/over-produces the delta → wrong post-set → the FOLD CATCHES IT
// (postRoot != StateRoot ⇒ stall), never a wrong-accept.
//
// COST — HONEST (R-cost-wholeset, R-membership). NOT O(payload). Reconstructing bondedRoot/
// qualifiedRoot needs the WHOLE post-set id-list, so class B is O(payload) + O(|bonded|) +
// O(|qualified|) + O(|touched buckets|) ≈ O(registry) per touched digest. Rides R-membership.

// StateRootBondRegScreen carries, for ONE bond-reg root, the committed pre-state ownership the
// displacement branch reads: whether the root is already claimed, by whom, and whether that prior
// claim was PROVEN. It is UNTRUSTED — the box does not fold on these directly; it derives the delta
// from them, and any wrong derivation diverges the recomputed root (fold-caught). The box witnesses
// the bondRootOwner / bondRootProven leaves the same way it witnesses any changed leaf, so a forged
// screen either mismatches the committed pre-value (its own changed-leaf proof fails) or diverges
// the post-root.
type StateRootBondRegScreen struct {
	// Root is the reg's bond Root (b.BondRegs[i].Root).
	Root ports.Hash
	// PriorOwner is the committed bondRootOwner[Root] pre-state (zero if unclaimed).
	PriorOwner ports.NodeID
	// Claimed reports whether bondRootOwner[Root] is present pre-state.
	Claimed bool
	// PriorProven is the committed bondRootProven[Root] pre-state (false if unclaimed or unproven).
	PriorProven bool

	// WITNESS-SOUNDNESS ANCHORS (per-root proofs against prevStateRoot). The
	// displacement branch reads PriorOwner/Claimed/PriorProven to decide whether to strip a squatter's
	// standing; a forged read flips the decision (the ForgedPriorOwner/Claimed/PriorProven attacks). Each
	// is anchored the same way a fold-written leaf is — by a proof the box VERIFIES against prevStateRoot
	// before the read is trusted. A nil/forged proof yields NoWitness ⇒ stall (never a false read).
	//
	// OwnerProof anchors PriorOwner/Claimed: present-proof of bondRootOwner||root → EncodeID(PriorOwner)
	// (Claimed=true) OR non-membership proof (Claimed=false).
	OwnerProof statehash.Witness
	// ProvenProof anchors PriorProven: present-proof of bondRootProven||root → EncodeBool(true)
	// (PriorProven=true) OR non-membership proof (PriorProven=false — apply writes the proven leaf only
	// when true, so an unproven claimed root has no proven leaf). Read only when Claimed=true.
	ProvenProof statehash.Witness
}

// StateRootBucketWitness carries, for ONE affected TTL due-bucket, the claimed pre-state member
// id-list plus the inclusion proof of that bucket's committed MTH leaf against prevStateRoot, and
// (for a bucket that empties) the off-path delete siblings. It is UNTRUSTED: the box reconstructs
// dueBucketMTH(PreMembers) and requires it equals the committed bucket MTH (via the FoldOp
// OldValue, verified against prevStateRoot), so a short/padded pre-set stalls.
type StateRootBucketWitness struct {
	// DueHeight is the bucket key (dueBucket[DueHeight]). Key = Key(tagDueBucket, uint64BE(DueHeight)).
	DueHeight uint64
	// PreMembers is the CLAIMED pre-state member id-list of the bucket (empty if the bucket is absent
	// pre-state — a fresh insert into a new bucket, an ADD). The box requires
	// dueBucketMTH(PreMembers) == the committed bucket MTH (or the bucket is proven-absent).
	PreMembers []ports.NodeID
	// Proof is the inclusion (or non-membership) proof of the bucket leaf against prevStateRoot.
	Proof statehash.Witness
	// DeleteSiblings are the off-path siblings a bucket-emptying DELETE resolves (empty otherwise).
	DeleteSiblings []statehash.FoldSibling
}

// bondRegDelta is the fully-reproduced effect of one block's bond regs on the committed leaf set,
// derived by reproducing apply's canonicalization + screens + displacement + due-bucket moves.
// StateRootBondedSize is one non-anchor member's committed pre-state bond size, anchored by its
// bonded||id proof against prevStateRoot. UNTRUSTED until the proof resolves.
type StateRootBondedSize struct {
	ID    ports.NodeID
	Size  int64
	Proof statehash.Witness
}

type bondRegDelta struct {
	writes       []stateRootWrite          // per-member leaf writes (bonded/bondRegHeight/regVersion/bondDomain/owner/proven adds+changes, displaced deletes)
	bucketMoves  map[uint64]bucketMove     // due-height → the insert/delete on that bucket
	postBonded   map[ports.NodeID]struct{} // bonded id-set AFTER the block (for bondedRoot)
	postQual     map[ports.NodeID]struct{} // qualified id-set AFTER the block (for qualifiedRoot)
	qualWrites   map[ports.NodeID][]byte   // per-id qualified leaf write (value or nil=delete)
	regVerWrites map[ports.NodeID]uint8    // per-id regVersion||id write (in-block bond; fold-anchored via the class-B changed leaf)
	registered   map[ports.NodeID]struct{} // the ids whose registration survived the screens — the TTL clocks this block reset
	evicted      map[ports.NodeID]struct{} // the members the cap pass evicted; the TTL sweep must not expire them again
}

// bucketMove records the id-set inserts/deletes on one due-bucket this block.
type bucketMove struct {
	inserts map[ports.NodeID]struct{}
	deletes map[ports.NodeID]struct{}
}

// stateRootBondRegWriteSet reproduces apply's bond-reg loop (chain.go) LEAF EFFECT and
// returns the full delta. It reads the box's OWN cfg (MinBondBytes, BondTTLBlocks) for the screens
// — never a witness scalar. preBonded / preQualified / preSlashed are the anchored pre-state sets
// (from the digest witnesses); ownership is the per-root committed screen (bondRootOwner/Proven).
//
// The delta is the reproduction: canonicalize same-id regs, drop below-floor /
// malformed / slashed regs, resolve the per-root proof-beats-declaration displacement, then emit the
// surviving winners' per-member writes + the bonded/qualified/due-bucket membership changes. proven =
// b.Height > 0 (a height>0 reg went through validateBondRegs; genesis is declared).
func (c *Chain) stateRootBondRegWriteSet(
	prevStateRoot ports.Hash,
	b Block,
	preBonded, preQualified, preSlashed map[ports.NodeID]struct{},
	screens map[ports.Hash]StateRootBondRegScreen,
	preBondRegHeight map[ports.NodeID]uint64,
	sizes []StateRootBondedSize,
	lapsing map[ports.NodeID]struct{},
) (bondRegDelta, error) {
	ttl := c.cfg.BondTTLBlocks
	proven := b.Height > 0
	capped := c.cfg.MaxBonded > 0
	// THE CAP PASS'S INPUT. size tracks every non-anchor member's bond through the block, starting
	// from the anchored pre-state. Each supplied size is trusted only once its proof resolves
	// against prevStateRoot, and the list must name exactly the pre-state non-anchor members: an
	// omitted member would hide the true victim, an injected one would invent one. Read only when a
	// newcomer is deferred, so a capped network's renew-only block needs none.
	size := map[ports.NodeID]int64{}
	sizesAnchored := false
	anchorSizes := func() error {
		if sizesAnchored {
			return nil
		}
		want := 0
		for id := range preBonded {
			if !c.cfg.Anchors[id] {
				want++
			}
		}
		seen := map[ports.NodeID]bool{}
		for _, bs := range sizes {
			if _, member := preBonded[bs.ID]; !member || c.cfg.Anchors[bs.ID] || seen[bs.ID] {
				return fmt.Errorf("%w: bonded size for %x is not a distinct pre-state non-anchor member",
					ErrRecomputeStateRootDigest, bs.ID[:])
			}
			if !statehash.Resolve(prevStateRoot, statehash.Key(tagBonded, bs.ID[:]), statehash.EncodeInt64(bs.Size), bs.Proof).IsProvenPresent() {
				return fmt.Errorf("%w: bonded size for %x not proven against prevStateRoot",
					ErrRecomputeStateRootDigest, bs.ID[:])
			}
			seen[bs.ID] = true
			if _, overwritten := size[bs.ID]; !overwritten {
				size[bs.ID] = bs.Size
			}
		}
		if len(seen) != want {
			return fmt.Errorf("%w: bonded sizes name %d of the %d pre-state non-anchor members",
				ErrRecomputeStateRootDigest, len(seen), want)
		}
		sizesAnchored = true
		return nil
	}

	// Post-state sets start from the anchored pre-state; ownership tracks displacement in-block.
	postBonded := cloneIDSet(preBonded)
	postQual := cloneIDSet(preQualified)
	owner := map[ports.Hash]ports.NodeID{}
	claimed := map[ports.Hash]bool{}
	provenRoot := map[ports.Hash]bool{}
	// ANCHOR the per-root displacement inputs against prevStateRoot BEFORE reading them. The displacement branch (below) reads owner[root]/claimed[root]/provenRoot[root] to
	// decide whether to strip a squatter's standing. A forged PriorOwner/Claimed/PriorProven flips
	// that decision (the ForgedPriorOwner/Claimed/PriorProven attacks). Each is trusted only after
	// its proof Resolves against prevStateRoot; a nil/forged proof yields NoWitness ⇒ stall.
	for root, sc := range screens {
		ownerKey := statehash.Key(tagBondRootOwner, root[:])
		if sc.Claimed {
			// Claimed=true ⇒ bondRootOwner||root present at EncodeID(PriorOwner).
			ownerRes := statehash.Resolve(prevStateRoot, ownerKey, statehash.EncodeID(sc.PriorOwner), sc.OwnerProof)
			if !ownerRes.IsProvenPresent() {
				return bondRegDelta{}, fmt.Errorf("%w: bondReg root %x Claimed=true owner %x not proven present against prevStateRoot",
					ErrRecomputeStateRootDigest, root[:], sc.PriorOwner[:])
			}
			// PriorProven: true ⇒ bondRootProven||root present at EncodeBool(true); false ⇒ absent (apply
			// writes the proven leaf only when true, so an unproven claimed root has NO proven leaf).
			provenKey := statehash.Key(tagBondRootProven, root[:])
			if sc.PriorProven {
				if !statehash.Resolve(prevStateRoot, provenKey, statehash.EncodeBool(true), sc.ProvenProof).IsProvenPresent() {
					return bondRegDelta{}, fmt.Errorf("%w: bondReg root %x PriorProven=true not proven present against prevStateRoot",
						ErrRecomputeStateRootDigest, root[:])
				}
			} else {
				if !statehash.Resolve(prevStateRoot, provenKey, nil, sc.ProvenProof).IsProvenAbsent() {
					return bondRegDelta{}, fmt.Errorf("%w: bondReg root %x PriorProven=false not proven absent against prevStateRoot",
						ErrRecomputeStateRootDigest, root[:])
				}
			}
			owner[root] = sc.PriorOwner
			claimed[root] = true
			provenRoot[root] = sc.PriorProven
		} else {
			// Claimed=false ⇒ bondRootOwner||root ABSENT (an unclaimed root). A forged Claimed=false for a
			// truly-claimed root (the ForgedClaimed attack) fails the absence proof ⇒ stall.
			if !statehash.Resolve(prevStateRoot, ownerKey, nil, sc.OwnerProof).IsProvenAbsent() {
				return bondRegDelta{}, fmt.Errorf("%w: bondReg root %x Claimed=false owner not proven absent against prevStateRoot",
					ErrRecomputeStateRootDigest, root[:])
			}
		}
	}

	var writes []stateRootWrite
	qualWrites := map[ports.NodeID][]byte{}
	regVerWrites := map[ports.NodeID]uint8{}
	registered := map[ports.NodeID]struct{}{}
	bucketMoves := map[uint64]bucketMove{}
	touchBucket := func(d uint64) bucketMove { return touchBucketMove(bucketMoves, d) }
	// regHeight tracks each id's CURRENT bondRegHeight as the block progresses (pre-state + this
	// block's earlier winners), so a due-bucket move computes the OLD due-height correctly.
	regHeight := map[ports.NodeID]uint64{}
	regHeightKnown := map[ports.NodeID]bool{}
	for id, h := range preBondRegHeight {
		regHeight[id] = h
		regHeightKnown[id] = true
	}

	var deferred []BondReg
	reserved := map[ports.Hash]ports.NodeID{}
	evicted := map[ports.NodeID]struct{}{}
	seat := func(r BondReg, id ports.NodeID) {
		// bondRootOwner / bondRootProven writes.
		owner[r.Root] = id
		claimed[r.Root] = true
		writes = append(writes, stateRootWrite{key: statehash.Key(tagBondRootOwner, r.Root[:]), newValue: statehash.EncodeID(id)})
		if proven {
			provenRoot[r.Root] = true
			writes = append(writes, stateRootWrite{key: statehash.Key(tagBondRootProven, r.Root[:]), newValue: statehash.EncodeBool(true)})
		}
		// dueBucket move: remove from the OLD due-height (renew) and insert into the NEW one.
		if ttl > 0 {
			if oldReg, ok := regHeight[id]; ok && regHeightKnown[id] {
				touchBucket(oldReg + ttl + 1).deletes[id] = struct{}{}
			}
			touchBucket(b.Height + ttl + 1).inserts[id] = struct{}{}
		}
		// per-member value leaves.
		writes = append(writes,
			stateRootWrite{key: statehash.Key(tagBonded, id[:]), newValue: statehash.EncodeInt64(r.Size)},
			stateRootWrite{key: statehash.Key(tagBondRegHeight, id[:]), newValue: statehash.EncodeUint64(b.Height)},
			stateRootWrite{key: statehash.Key(tagRegVersion, id[:]), newValue: statehash.EncodeUint8(r.Version)},
			stateRootWrite{key: statehash.Key(tagBondDomain, id[:]), newValue: statehash.EncodeUint64(r.Domain)},
		)
		// Record the just-written regVersion so the
		// class-P freeze can cross-check an in-block bond's tally regVersion against this fold-anchored
		// value (the regVersion||id leaf is in `writes`, verified by the class-B fold), rather than the
		// PRE-state Resolve (which is absent for a fresh in-block bond and forces the id to count 0).
		regVerWrites[id] = r.Version
		registered[id] = struct{}{}
		regHeight[id] = b.Height
		regHeightKnown[id] = true
		postBonded[id] = struct{}{}
		if !c.cfg.Anchors[id] {
			size[id] = r.Size
		}
		// qualified: filter(bonded, slashed, MinBond) — the id just bonded at r.Size and is not
		// slashed (screened above), so it qualifies iff r.Size >= MinBond.
		if r.Size >= c.cfg.MinBond {
			postQual[id] = struct{}{}
			qualWrites[id] = statehash.EncodeInt64(r.Size)
			writes = append(writes, stateRootWrite{key: statehash.Key(tagQualified, id[:]), newValue: statehash.EncodeInt64(r.Size)})
		} else if _, wasQual := postQual[id]; wasQual {
			// A resize BELOW MinBond drops a previously-qualified id.
			delete(postQual, id)
			qualWrites[id] = nil
			writes = append(writes, stateRootWrite{key: statehash.Key(tagQualified, id[:]), newValue: nil})
		}
	}

	for _, r := range canonicalBondRegs(b.BondRegs) {
		if len(r.Validator) != hybridsig.PublicKeySize {
			continue // apply's malformed guard
		}
		if r.Size < c.cfg.MinBondBytes {
			continue // below the objective anti-release floor
		}
		id := r.ValidatorID()
		if _, isSlashed := preSlashed[id]; isSlashed {
			continue // a slashed equivocator cannot re-earn standing (F2)
		}
		if other, held := reserved[r.Root]; held && other != id {
			continue // apply: a deferred newcomer in this block claimed the root first
		}
		if o, isClaimed := owner[r.Root]; isClaimed && o != id {
			// PROOF BEATS DECLARATION : a verified reg displaces an unproven genesis claim.
			if !(proven && !provenRoot[r.Root]) {
				continue // shared root already backs another identity → no standing
			}
			// Displace the squatter: strip its bonded + qualified standing.
			delete(postBonded, o)
			writes = append(writes, stateRootWrite{key: statehash.Key(tagBonded, o[:]), newValue: nil})
			if _, wasQual := postQual[o]; wasQual {
				delete(postQual, o)
				writes = append(writes, stateRootWrite{key: statehash.Key(tagQualified, o[:]), newValue: nil})
				qualWrites[o] = nil
			}
		}
		if _, sitting := postBonded[id]; capped && !c.cfg.Anchors[id] && !sitting {
			reserved[r.Root] = id
			deferred = append(deferred, r)
			continue
		}
		seat(r, id)
	}

	// THE CAP PASS (apply's seatCapped): newcomers largest first; once the non-anchor set is full,
	// only a strictly larger bond seats, evicting the smallest member (the larger id on a tie)
	// exactly as a TTL lapse removes a bond.
	if len(deferred) > 0 {
		if err := anchorSizes(); err != nil {
			return bondRegDelta{}, err
		}
		sort.Slice(deferred, func(i, j int) bool { return capRank(deferred[i], deferred[j]) })
		for _, r := range deferred {
			members := 0
			var victim ports.NodeID
			var vsize int64
			found := false
			for id := range postBonded {
				if c.cfg.Anchors[id] {
					continue
				}
				if _, due := lapsing[id]; due {
					if _, renewed := registered[id]; !renewed {
						continue // apply's lapsingAt: this block's sweep removes it, so it holds no seat
					}
				}
				sz, known := size[id]
				if !known {
					return bondRegDelta{}, fmt.Errorf("%w: no anchored size for bonded member %x", ErrRecomputeStateRootDigest, id[:])
				}
				members++
				if !found || sz < vsize || (sz == vsize && bytes.Compare(id[:], victim[:]) > 0) {
					victim, vsize, found = id, sz, true
				}
			}
			if members >= c.cfg.MaxBonded {
				if !found || r.Size <= vsize {
					continue
				}
				// Evict: bonded, bondRegHeight, regVersion and qualified go, and the member leaves its
				// due-bucket; root ownership and the domain stay, as on a lapse.
				delete(postBonded, victim)
				delete(size, victim)
				evicted[victim] = struct{}{}
				writes = append(writes,
					stateRootWrite{key: statehash.Key(tagBonded, victim[:]), newValue: nil},
					stateRootWrite{key: statehash.Key(tagBondRegHeight, victim[:]), newValue: nil},
					stateRootWrite{key: statehash.Key(tagRegVersion, victim[:]), newValue: nil},
				)
				if ttl > 0 {
					if h, ok := regHeight[victim]; ok && regHeightKnown[victim] {
						touchBucket(h + ttl + 1).deletes[victim] = struct{}{}
					} else {
						return bondRegDelta{}, fmt.Errorf("%w: evicted member %x has no anchored reg height", ErrRecomputeStateRootDigest, victim[:])
					}
				}
				delete(regHeight, victim)
				delete(regHeightKnown, victim)
				if _, wasQual := postQual[victim]; wasQual {
					delete(postQual, victim)
					qualWrites[victim] = nil
					writes = append(writes, stateRootWrite{key: statehash.Key(tagQualified, victim[:]), newValue: nil})
				}
			}
			seat(r, r.ValidatorID())
		}
	}

	return bondRegDelta{
		writes:       writes,
		bucketMoves:  bucketMoves,
		postBonded:   postBonded,
		postQual:     postQual,
		qualWrites:   qualWrites,
		regVerWrites: regVerWrites,
		registered:   registered,
		evicted:      evicted,
	}, nil
}

// bondRegDelta derives class B's whole effect on the block's committed leaves: the per-member
// writes, the due-bucket moves, and the post-state bonded / qualified sets. It reads the box's own
// cfg for every screen, the per-root committed ownership for the displacement branch, and each
// registering id's prior bondRegHeight — taken from the supplied changed-leaf witnesses, whose
// OldValue the fold verifies against prevStateRoot, so a forged prior reg-height diverges the
// recomputed bucket MTH rather than moving a bond's clock.
//
// The pre-state sets are passed in already anchored: class B is one step of a composed transition
// (floorbox_recompute_stateroot_compose_v5.go), and the state it hands on is the state the TTL
// sweep and the slashes read.
func (c *Chain) bondRegDelta(
	prevStateRoot ports.Hash,
	b Block,
	w StateRootWitness,
	preBonded, preQualified, preSlashed map[ports.NodeID]struct{},
) (bondRegDelta, error) {
	// A renewing id's bondRegHeight||id leaf carries its pre-state due-clock; the box needs it to
	// derive the OLD due-bucket to vacate. An absent pre-state (a fresh registration) has no old
	// bucket and contributes nothing.
	preBondRegHeight := map[ports.NodeID]uint64{}
	for i := range w.ChangedLeaves {
		cl := &w.ChangedLeaves[i]
		id, ok := idFromTaggedKey(cl.Key, tagBondRegHeight)
		if !ok || len(cl.OldValue) != 8 {
			continue
		}
		preBondRegHeight[id] = binary.BigEndian.Uint64(cl.OldValue) // 8-byte BE (EncodeUint64)
	}
	screens := make(map[ports.Hash]StateRootBondRegScreen, len(w.BondRegScreens))
	for _, sc := range w.BondRegScreens {
		screens[sc.Root] = sc
	}
	// The members this block's TTL sweep removes: the due bucket at b.Height. Read before class T
	// anchors it, which is sound because class T always runs on the same bundle and stalls on a
	// short or padded list (and the scope gate stalls on an occupied bucket served with no sweep).
	lapsing := map[ports.NodeID]struct{}{}
	if w.TTLSweep != nil && w.TTLSweep.Height == b.Height {
		for _, id := range w.TTLSweep.Members {
			lapsing[id] = struct{}{}
		}
	}
	return c.stateRootBondRegWriteSet(prevStateRoot, b, preBonded, preQualified, preSlashed, screens, preBondRegHeight, w.BondedSizes, lapsing)
}

// idFromTaggedKey extracts the raw NodeID from a field-tagged leaf key if it carries the given tag.
func idFromTaggedKey(key []byte, tag string) (ports.NodeID, bool) {
	if len(key) != len(tag)+len(ports.NodeID{}) {
		return ports.NodeID{}, false
	}
	if string(key[:len(tag)]) != tag {
		return ports.NodeID{}, false
	}
	var id ports.NodeID
	copy(id[:], key[len(tag):])
	return id, true
}

// dueBucketMTHFromSet reconstructs a bucket's MTH leaf value from an id-SET.
func dueBucketMTHFromSet(set map[ports.NodeID]struct{}) []byte {
	return dueBucketMTH(set)
}

// idSetsEqual reports whether two id-sets have identical membership.
func idSetsEqual(a, b map[ports.NodeID]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if _, ok := b[id]; !ok {
			return false
		}
	}
	return true
}
