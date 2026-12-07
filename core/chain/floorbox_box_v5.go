package chain

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"reflect"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// era-4 (v5) THE BOX — the trustless floor box's own state and its one door onto the ONE accept
// composition (floor-box structure round 1A, main-only16).
//
// WHAT IS BOX-OWNED, AND WHY IT IS A TYPE. Four of the box-entry round's defeats (N2, N3, N6, N7)
// were a driver-supplied FIELD that removed a check was a recompute entry
// with no position of its own, so the carrier was verified over whatever b.Prev the block's author
// chose; this gate was the one class-A input read from the witness, anchored by "some key signed
// b.Prev", which a fresh keypair satisfies. Every one of those inputs is now a field of this
// struct, DERIVED at construction from things the box holds — its own config, its own parent block
// — and none is a parameter of Validate:
//
//	head HeadRef derived from the PARENT BLOCK the box holds (the view takes a block,
//	 never a bare hash); P1 binds b.Prev / b.Height to it before anything else
//	 reads the block, and the class-A fold takes the parent proposer from it.
//	budget Budget derived from BoxConfig.BudgetBytes; NewBox REFUSES an unset ceiling and
//	 there is no way to express ∞.
//	src WitnessSource the delivery seam; nil is a legal, never-Accepting box.
//
// WHAT WAS DELETED AT D0: BoxConfig.Recovery and the
// RecoveryDirective it carried. A recovery directive was a knob the recompute cannot honour, and a
// box that could be TOLD to proceed past an ambiguous boundary is not a cold auditor. The stall is
// unconditional now, so there is nothing left to configure.
//
// WHAT IS NOT HERE (1B, blocked on the box-entry round; build brief "Do NOT touch"): pin adoption
// (AdoptPin / PinAdoptionInput), the held height and lineage (N2/N3/N6/N7). This box holds ONE
// parent block, given at construction. Whether that parent is TRUSTED is the pin question, which
// this round does not take; what this round closes is that everything downstream of the parent is
// bound to it by the box, not by the driver.
//
// THE DOOR RETURNS THE COMPOSITION'S VERDICT. ValidateCommitV5 over provenView with genuine
// witnesses Accepts exactly the blocks the full node accepts over liveView and Rejects exactly the
// ones it refuses (TestFloorBoxAndFullNodeReturnTheSameVerdicts, over the production witness
// provider); where the box cannot see — no source, an unverifiable witness — it stalls and never
// accepts. That equivalence is what lets the verdict count, and the door used to withhold it: a
// one-line downgrade turned Accept into IndeterminateTrustlessly until it was demonstrated.
// What keeps the composition from being a SECOND door is that StateView is SEALED
// (stateview_v5.go): only liveView and provenView can drive ValidateCommitV5.
//
// A verdict is not participation. The box adopts nothing it judges and advances no head; an
// ACCEPTING box is anchored on an operator checkpoint (the daemon refuses -floor-box without
// -ws-checkpoint), because a box that accepted on a provider's reported head would inherit that
// provider's choice of history.

var (
	// ErrBoxLegacyMode is NewBox's refusal of a chain in the LEGACY (non-objective) regime, or
	// one whose bond verifier is not wired. A legacy box cannot reproduce any qualification
	// predicate from committed state: rep(id) is not a leaf. This is the S2 mode fence, at the
	// box entry (P-table row 0a: box-owned, node no-op), belt and braces with provenView.Rep
	// answering NoWitness.
	ErrBoxLegacyMode = errors.New("chain: floor box requires the OBJECTIVE regime (MinBond > 0 and a wired bond verifier); legacy rep(id) is not a committed leaf — refused")
	// ErrBoxParentUnsigned is NewBox's refusal of a parent block whose proposer signature does not
	// verify over its own hash. The head record is derived from the parent; a parent that is not
	// even self-consistent cannot anchor anything.
	// ErrBoxStackedUnwired is NewBox's refusal of a chain whose network activates stacked bonds
	// but whose stacked verifiers are not wired. Past activation every registration is checked by
	// possession and every initialization step by its layer proof; with no verifier the box would
	// refuse blocks every full node committed, which reads as a consensus divergence. It refuses to
	// start instead.
	ErrBoxStackedUnwired = errors.New("chain: floor box on a stacked-bond network needs the stacked verifiers wired (node.WireChainVerifiers) — refused")
	ErrBoxParentUnsigned = errors.New("chain: floor box parent block's proposer signature does not verify over its hash — refused")
	// ErrBoxParentPruned is NewBox's refusal of a PRUNED parent: its Hash is a stored token,
	// not a content digest (chain.go Hash), so a head record derived from it would bind b.Prev
	// to a hash the parent's body no longer reproduces.
	ErrBoxParentPruned = errors.New("chain: floor box parent block is pruned; its hash is a linkage token, not a commitment — refused")
	// ErrPrunedBlockUnreproducible is the door's STALL on a payload-pruned block. validateBondRegs'
	// pruned leg is keyed on the READER's own trust floor (Q2); a box deriving that verdict from a
	// floor the node does not share could accept where the node rejects. Placed at the door, not in
	// the composition, so the composition stays the node's rule.
	ErrPrunedBlockUnreproducible = errors.New("chain: floor box cannot reproduce the pruned-block leg (it is keyed on the reader's own trust floor) — stall")
	// ErrBoxNoChainID is NewBox's refusal of an unset BoxConfig.ChainID. The genesis hash is
	// the chain id the era-4 consensus preimage binds (consensusSigBytesV5); without it the box
	// has no network identity, and a box that judged era-4 signatures against the zero hash
	// would be auditing a network that does not exist. the anchor is given or the box is not
	// constructed.
	ErrBoxNoChainID = errors.New("chain: floor box has no chain id (BoxConfig.ChainID is unset), so it cannot bind era-4 consensus signatures to a network — refused")
)

// BoxConfig is the box's OWN operator configuration — set once at construction, never per block.
type BoxConfig struct {
	// BudgetBytes is the ceiling over frame + witness bytes for one block. It MUST be
	// positive: NewBox refuses 0 (unset) and there is no value that means "unlimited". The
	// number a deployment should use is not fixed here (the pony measurement is owed,
	// build-plan).
	BudgetBytes int
	// KeyCache, if set, holds the frozen-key reads this box proves, for the next box over a parent
	// in the same epoch to reuse (FrozenKeyCache says why a hit is sound). nil: no cache.
	KeyCache *FrozenKeyCache
	// ChainID is the box's NETWORK IDENTITY: the height-0 block's Hash of the chain it audits.
	// The era-4 consensus preimage binds it (consensusSigBytesV5), so the box needs it to
	// verify any v5 carrier entry or quorum signature. It MUST be non-zero: NewBox refuses the
	// zero hash and there is no value that means "any network".
	//
	// WHY IT IS CONFIG AND NOT DERIVED, STATED PLAINLY BECAUSE IT IS A QUESTION. The box
	// cannot derive it from anything it holds. The parent block does not carry the genesis
	// hash, and `ch` is the box's CONFIG-BEARING chain, not a state source — on the deployment
	// target it holds no blocks at all, so ch.ChainID would be the zero hash. Reading it from
	// `ch` is also the exact defect the fold-file pin denies by name ("blocks: applied-history
	// chain state — a cold box never has it"). So it belongs where the box's other trust
	// anchors already live: operator configuration, set ONCE at construction, never a parameter
	// of Validate and never a field of the block under judgement. A driver cannot choose it per
	// block.
	//
	// A review flagged this as a possible blocker and asked for it back if the box
	// could not derive it from an anchor it already holds. It cannot. This shape is the
	// builder's reading of "box-owned"; it is routed for confirmation, not settled here.
	ChainID ports.Hash
}

// Box is the trustless floor box: its config-bearing chain (never a state source), its derived
// head record, its derived budget, and its witness-delivery seam.
type Box struct {
	c      *Chain
	head   HeadRef
	budget Budget
	src    WitnessSource
	keys   *FrozenKeyCache
}

// NewBox constructs a box over `ch` (its own config + injected bond verifier; NOT a state source),
// bound to `parent` — the block the box holds as its head — with a ceiling derived from cfg and a
// witness-delivery source (nil = never-Accepting). It refuses a legacy/unwired chain, an unset
// budget, a pruned parent and a parent whose proposer signature does not verify.
func NewBox(ch *Chain, parent Block, cfg BoxConfig, src WitnessSource) (*Box, error) {
	if !ch.objective() {
		return nil, ErrBoxLegacyMode
	}
	if parent.Height == 0 && len(parent.PublishKeys) > 0 {
		return nil, ErrGenesisPublishKeys // a box anchored on a genesis takes none that carries them
	}
	if ch.cfg.StackedActivationHeight > 0 && !ch.stackedVerifiersWired() {
		return nil, ErrBoxStackedUnwired
	}
	bud, err := ByteBudget(cfg.BudgetBytes)
	if err != nil {
		return nil, fmt.Errorf("%w (BoxConfig.BudgetBytes is unset)", err)
	}
	// KEEP, RE-KEYED (d-3 research site 9: "widening if dropped — DO NOT"). The box
	// refuses a parent whose heavy proofs are gone. retires `Pruned` for v5, so IsPruned
	// would silently stop detecting a shed v5 parent and this refusal would go dead
	// exactly where it is still needed. HeavyProofsShed is the bond-possession signal;
	// IsPruned is the identity one, and only the identity fact changed.
	if parent.HeavyProofsShed() {
		return nil, ErrBoxParentPruned
	}
	if !keyWidthOK(parent.Version, parent.Proposer) {
		return nil, ErrBoxParentUnsigned
	}
	ph := parent.Hash()
	if legacyEd(parent.Version, parent.Proposer, parent.ProposerSig) {
		if !ed25519.Verify(parent.Proposer, ph[:], parent.ProposerSig) {
			return nil, ErrBoxParentUnsigned
		}
	} else if !hybridsig.Verify(parent.Proposer, BlockSigDomain, ph[:], parent.ProposerSig) {
		return nil, ErrBoxParentUnsigned
	}
	// The box's NETWORK IDENTITY, taken from its OWN config (see BoxConfig.ChainID) and
	// refused when absent rather than defaulted. A box that audited under the zero hash would
	// be verifying era-4 signatures against a network that does not exist; that is a MISSING
	// TRUST ANCHOR, so it is a construction refusal, not a per-block stall — the same shape
	// as the unset budget above.
	if cfg.ChainID == (ports.Hash{}) {
		return nil, ErrBoxNoChainID
	}
	return &Box{c: ch, head: headRefOf(parent, cfg.ChainID), budget: bud, src: src, keys: cfg.KeyCache}, nil
}

// headRefOf derives the box's head record from the parent block it holds and its own chain id —
// the SAME derivation liveView.Head applies to the node's own head block, so the two views
// cannot differ by a field.
func headRefOf(parent Block, chainID ports.Hash) HeadRef {
	h := HeadRef{Hash: parent.Hash(), NextHeight: parent.Height + 1, ProposerID: parent.ProposerID(), ChainID: chainID}
	if parent.StateRoot != nil {
		sr := *parent.StateRoot
		h.StateRoot = &sr
	}
	if parent.LogRoot != nil {
		lr := *parent.LogRoot
		h.LogRoot = &lr
	}
	return h
}

// Head returns the box's own head record.
func (s *Box) Head() HeadRef { return s.head }

// view builds the StateView the composition runs over. Every class-3 field is the box's own; every
// class-2 read Resolves against head.StateRoot through the source.
func (s *Box) view() provenView {
	return provenView{
		params:           liveView{s.c}.Params(),
		objective:        s.c.objective(),
		verifyBond:       s.c.verifyBond,
		verifyLayer:      s.c.verifyLayer,
		verifyPossession: s.c.verifyPossession,
		budget:           s.budget,
		head:             s.head,
		src:              s.src,
		keys:             s.keys,
	}
}

// Validate is THE DOOR: the ONE accept composition (ValidateCommitV5) over the box's proven view,
// with the P13a predicate wired to the witness recompute. Order, load-bearing:
//
// 1. the byte budget over FRAME + WITNESS, before any crypto and before any read;
// 2. the recovery decision, over the box's OWN head height (cold auditor: an UNCONDITIONAL
// loud stall — no directive, no opt-in, no fall-through, and no field of the block;
// 3. a pruned block stalls (ErrPrunedBlockUnreproducible);
// 4. ValidateCommitV5: P1 binds (b.Prev, b.Height) to the box's OWN head FIRST — so the carrier
// leg (P12) and the class-A fold (P13a) run over a parent the box chose, not the author;
// 5. the composition's verdict, returned as it is.
func (s *Box) Validate(b Block, w StateRootWitness) (FloorBoxOutcome, error) {
	if err := s.budget.Check(len(Encode(&b))+witnessBytes(w), "frame+witness"); err != nil {
		return IndeterminateTrustlessly, err
	}
	// The height this reads is the BOX'S OWN — head.NextHeight, derived from the parent block
	// the box holds — and never b.Height, which is the block author's self-declared field.
	//
	// It was b.Height, and that made the "unconditional" stall a proposer's choice in both
	// directions. A box at height 2 with the boundary at 100 emitted ErrRecoveryBoundaryStall for
	// any block that merely DECLARED Height=100 — and that error tells the operator the condition
	// is terminal until they re-anchor, whose contract (owned-residuals.md E2a clause 3) is to
	// treat an unreachable pin as a critical and irrecoverable failure. One integer from any
	// unauthenticated peer, ninety-eight blocks early, invoked it. In the other direction a box AT
	// the boundary, handed a block declaring Height+1, returned Reject/ErrWrongParent — the same
	// reason it gives ordinary stale traffic — so E2a's "the stall propagates to every descendant"
	// was true only by the accident that the box cannot advance its head, and a proposer that
	// simply never sent a boundary-height block suppressed the name the operator needs.
	//
	// Keyed on head.NextHeight, both directions close: the posture is a property of WHERE THE BOX
	// IS, so every block it is handed at that position gets the same terminal name, and no block
	// can move it there. This read precedes P1 — the budget, this decision and the pruned refusal
	// all run before the composition binds (b.Prev, b.Height) — which is exactly why it must not
	// read a block field: at this point in the door nothing about the block is bound to anything.
	if proceed, reason := s.c.recoveryBoundaryDecision(s.head.NextHeight); !proceed {
		return IndeterminateTrustlessly, reason
	}
	// KEEP, RE-KEYED (site 10, same research). The explicit warning there: if this stall
	// silently goes dead for v5, D0's ablation becomes vacuous — a green gate with no
	// demonstrated red. Re-keyed to bond possession for the same reason as
	// site 9.
	if b.HeavyProofsShed() {
		return IndeterminateTrustlessly, ErrPrunedBlockUnreproducible
	}
	v := s.view()
	head := s.head
	v.predicate = func(blk *Block) error {
		// CommittedRoots has already rejected a nil blk.StateRoot and stalled on a nil head root.
		return s.c.recomputeStateRootEntriesRevocations(*head.StateRoot, *blk.StateRoot, *blk, w, head.ProposerID, head.ChainID)
	}
	return ValidateCommitV5(v, &b)
}

// witnessBytes measures a witness bundle STRUCTURALLY — every byte slice, hash, id and scalar
// reachable through the carrier's exported fields, with statehash.Witness reporting its own proof
// bytes — so the budget charges the quantity the gate bounds (2.67 GiB of AttScreens at N = 2^20 for
// one no-op block) without re-encoding it. O(witness), allocation-free, and it cannot drift from
// the carrier types: a new field is measured the moment it is added.
func witnessBytes(w StateRootWitness) int { return measureBytes(reflect.ValueOf(w)) }

var witnessType = reflect.TypeOf(statehash.Witness{})

func measureBytes(v reflect.Value) int {
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface:
		if v.IsNil() {
			return 0
		}
		return measureBytes(v.Elem())
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return v.Len()
		}
		n := 0
		for i := 0; i < v.Len(); i++ {
			n += measureBytes(v.Index(i))
		}
		return n
	case reflect.Map:
		n := 0
		for it := v.MapRange(); it.Next(); {
			n += measureBytes(it.Key()) + measureBytes(it.Value())
		}
		return n
	case reflect.Struct:
		if v.Type() == witnessType {
			return v.Interface().(statehash.Witness).Bytes()
		}
		n := 0
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).PkgPath != "" {
				continue // unexported: not a carrier field
			}
			n += measureBytes(v.Field(i))
		}
		return n
	case reflect.String:
		return v.Len()
	case reflect.Bool, reflect.Int8, reflect.Uint8:
		return 1
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64, reflect.Float64:
		return 8
	case reflect.Int32, reflect.Uint32, reflect.Float32:
		return 4
	case reflect.Int16, reflect.Uint16:
		return 2
	}
	return 0 // func and chan values carry no bytes
}
