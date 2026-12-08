package chain

// STACKED-PLOT INITIALIZATION (bond format v6; third red team, R3-7).
//
// A v6 bond is a stacked plot (core/bond/stacked.go): L layers, only the last kept. Its labeling
// is proved once, layer by layer, before the identity may register the final root:
//
//	Commit(0, r0) … draw … Prove(0) … Commit(1, r1) … draw … Prove(1) … … Prove(L−1)
//
// Each layer's root is committed on chain BEFORE its challenge exists. Applying the Commit fixes
// the draw its challenge comes from: the first draw of the init-challenge beacon
// (beacon.go) that starts after it, which absorbs reveals from more than a third of the governing
// weight, so at least one honest reveal made after the root was committed. The challenge is that
// draw's closing value bound to (identity, layer, committed root). So the prover cannot know
// or steer the challenge, and drawing another costs a new initialization: a cooldown and, because
// the plot seed folds in the attempt (BondInitRec.Attempt), a full reseal (MFL Council, 5 Dec 2026;
// this replaced an RSA-2048 VDF that one factoring would have skipped for every bond).
// A missed step expires the initialization and puts the identity on a cooldown. Once the last layer is
// proved, the record is Done and its Root is the only root a v6 BondReg for that identity may
// register. Spec: deploy/redteam-2/R3-7-stacked-plot-design.md, "Chain protocol spec".
//
// The state transition is one pure function, bondInitNext, used by every validation path and by
// apply, so they cannot disagree.

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// Stacked-initialization parameters. Consensus constants: changing one re-derives the proof sizes
// and soundness in the design note and needs a new activation height.
const (
	// StackLayers is L, the number of layers of a v6 plot.
	StackLayers = 4
	// StackInitK is k, the targets opened per layer. An ε-inconsistent layer passes one challenge
	// with probability (1−ε)^k: at ε = 5%, 7.4e-8. The beacon lets an adversary choose among at
	// most 2^a challenges per attempt (a = its round-0 designee heights in the draw), and
	// every attempt costs a reseal and a cooldown, so k is sized as a cost: at a = 12, ε = 4% needs
	// about 115 attempts (a month per identity) and ε = 5% about 3,282 (two years). That is the
	// "about 4%" discount bound (deploy/pq/SEQUENTIAL-WORK.md §3.4, MFL Council, 5 Dec 2026).
	StackInitK = 320
)

// The initialization windows. Variables only so a test can shorten them; nothing else assigns them.
var (
	// stackProveWindow is W: the Prove must land within W blocks of the Commit. It is generous
	// because the prover must first run the challenge VDF (minutes) and a busy chain can make
	// many blocks meanwhile; on an idle chain no blocks pass at all.
	stackProveWindow uint64 = 14400
	// stackSealGrace is G: after a layer is proved, the next layer's Commit must land within this
	// many blocks (sealing one layer of a large plot takes minutes).
	stackSealGrace uint64 = 600
	// stackCooldown is C: after an initialization expires, the identity may not start another
	// for this many blocks. It bounds the challenges a cheater can draw.
	stackCooldown uint64 = 7200
)

// BondInit is one step of a validator's stacked-plot initialization. Exactly one of Commit
// (Root set, Proof empty) or Prove (Proof set) per entry.
type BondInit struct {
	Validator []byte     `cbor:"1,keyasint"`
	Size      int64      `cbor:"2,keyasint"`
	Layer     uint32     `cbor:"3,keyasint"`
	Root      ports.Hash `cbor:"4,keyasint,omitempty"` // Commit: the layer's root
	Proof     []byte     `cbor:"5,keyasint,omitempty"` // Prove: bond.LayerProof, CBOR
	Sig       []byte     `cbor:"6,keyasint,omitempty"` // over signingBytes
	ProofHash ports.Hash `cbor:"7,keyasint,omitempty"` // v5 hash preimage: Proof's digest (see v5PreimageBondInits)
	// Keys 8 and 9 are retired: they carried a challenge VDF's output and proof. Never reuse them.
	// RevealRoot, on a strict-payloads network, is a Prove's layer root. There a Commit's Root is
	// only StackRootCommitment(root, validator), so the one value a fresh key commits at no cost is
	// a hash it can steer only by grinding; the Prove reveals the root, which must open the
	// commitment and which the layer proof is checked against.
	RevealRoot ports.Hash `cbor:"10,keyasint,omitempty"`
}

// StackRootCommitment is what a strict network's Commit carries for a layer root.
func StackRootCommitment(root ports.Hash, validator []byte) ports.Hash {
	b := append([]byte("silt/chain/bondinit/root-commit/v1"), validator...)
	return sha256.Sum256(append(b, root[:]...))
}

// stackSizeUnit and stackSizeMax are a strict network's granularity and ceiling for a stacked
// bond's size, so the field carries about 20 free bits. Sealing needs memory of about twice the
// bond, so no plot near the ceiling can be sealed on real hardware; it only drops impossible
// commits.
const (
	stackSizeUnit = int64(1) << 20
	stackSizeMax  = int64(1) << 40
)

// IsProve reports whether the entry proves a layer rather than committing one.
func (e BondInit) IsProve() bool { return len(e.Proof) > 0 || e.ProofHash != (ports.Hash{}) }

// ValidatorID is the identity the entry is for.
func (e BondInit) ValidatorID() ports.NodeID { return sha256.Sum256(e.Validator) }

// signingBytes binds every field but the signature (the proof by its digest, so a shed proof
// still verifies its signature) and the chain id.
func (e BondInit) signingBytes(chainID ports.Hash) []byte {
	b := []byte("silt/chain/bondinit/v1")
	b = append(b, chainID[:]...)
	b = append(b, e.Validator...)
	b = binary.BigEndian.AppendUint64(b, uint64(e.Size))
	b = binary.BigEndian.AppendUint32(b, e.Layer)
	b = append(b, e.Root[:]...)
	ph := e.proofDigest()
	b = append(b, ph[:]...)
	if e.RevealRoot != (ports.Hash{}) {
		b = append(b, e.RevealRoot[:]...) // absent on a pre-strict network: its bytes are unchanged
	}
	return b
}

// proofDigest is the digest of the proof, or the carried digest of a shed one.
func (e BondInit) proofDigest() ports.Hash {
	if len(e.Proof) > 0 {
		return sha256.Sum256(e.Proof)
	}
	return e.ProofHash
}

// NewBondInitCommit builds a signed Commit for layer j's root.
func NewBondInitCommit(signer *hybridsig.PrivateKey, chainID ports.Hash, size int64, layer uint32, root ports.Hash) BondInit {
	e := BondInit{Validator: append([]byte(nil), signer.Public()...), Size: size, Layer: layer, Root: root}
	e.Sig = signer.Sign(BondInitSigDomain, e.signingBytes(chainID))
	return e
}

// NewBondInitProveRevealing builds a strict network's signed Prove: NewBondInitProve plus the
// layer root its Commit committed to.
func NewBondInitProveRevealing(signer *hybridsig.PrivateKey, chainID ports.Hash, size int64, layer uint32, root ports.Hash, proof []byte) BondInit {
	e := BondInit{Validator: append([]byte(nil), signer.Public()...), Size: size, Layer: layer, Proof: proof, RevealRoot: root}
	e.Sig = signer.Sign(BondInitSigDomain, e.signingBytes(chainID))
	return e
}

// NewBondInitProve builds a signed Prove for layer j: the layer proof for its draw's challenge.
func NewBondInitProve(signer *hybridsig.PrivateKey, chainID ports.Hash, size int64, layer uint32, proof []byte) BondInit {
	e := BondInit{Validator: append([]byte(nil), signer.Public()...), Size: size, Layer: layer, Proof: proof}
	e.Sig = signer.Sign(BondInitSigDomain, e.signingBytes(chainID))
	return e
}

// BondInitRec is one identity's initialization state (committed; SMT tag bondInit).
type BondInitRec struct {
	Size          int64      `cbor:"1,keyasint"`
	Layer         uint32     `cbor:"2,keyasint"`
	Root          ports.Hash `cbor:"3,keyasint"`
	Below         ports.Hash `cbor:"4,keyasint"`
	CommitHeight  uint64     `cbor:"5,keyasint"`
	Proved        bool       `cbor:"6,keyasint"`
	ProvedHeight  uint64     `cbor:"7,keyasint"`
	CooldownUntil uint64     `cbor:"8,keyasint"`
	// Final and FinalSize are the root and size of the last COMPLETED initialization: the only
	// root a v6 BondReg may register. A new initialization (re-plot, resize) leaves them in place
	// until it completes, so the identity keeps renewing its current bond meanwhile.
	Final     ports.Hash `cbor:"9,keyasint,omitempty"`
	FinalSize int64      `cbor:"10,keyasint,omitempty"`
	// Key 11 is retired: it carried the seed of a challenge VDF. Never reuse it.
	// Attempt counts this identity's initializations: 0 for its first Layer-0 Commit, one more on
	// every Layer-0 Commit after (MFL Council, 5 Dec 2026, Must 1). It is folded into the plot seed
	// (core/bond stackSeed) and known before sealing, so a plot sealed for one attempt is invalid
	// for the next: every retry of a failed initialization is a full reseal, which is what a fresh
	// challenge draw costs. Every later step of an initialization carries it unchanged.
	Attempt uint64 `cbor:"12,keyasint,omitempty"`
	// ChalDraw is fixed when the layer's Commit applies: the beacon draw the layer's challenge
	// comes from, the first that starts after the Commit (the open one at the parent, plus one).
	ChalDraw uint64 `cbor:"13,keyasint,omitempty"`
}

// NextAttempt is the attempt a new initialization by this identity is sealed for: 0 with no record,
// else one more than the record's. A prover reads it from committed state before sealing.
func NextAttempt(rec BondInitRec, exists bool) uint64 {
	if !exists {
		return 0
	}
	return rec.Attempt + 1
}

// Done reports whether every layer is proved: Root is then the final root a v6 BondReg binds.
func (r BondInitRec) Done() bool { return r.Proved && r.Layer == StackLayers-1 }

// deadline is the last height at which this record's next step may land; past it, an unfinished
// record is expired.
func (r BondInitRec) deadline() uint64 {
	if r.Proved {
		return r.ProvedHeight + stackSealGrace
	}
	return r.CommitHeight + stackProveWindow
}

// expiredAt reports whether an unfinished record has expired by height h, and the height its
// cooldown ends.
func (r BondInitRec) expiredAt(h uint64) (bool, uint64) {
	if r.Done() || h <= r.deadline() {
		return false, 0
	}
	return true, r.deadline() + stackCooldown
}

// Errors a BondInit is refused with.
var (
	ErrBondInit        = errors.New("chain: bond initialization refused")
	ErrBondInitTooSoon = errors.New("chain: bond initialization step before its challenge exists")
)

// BondInitClass says what a refused initialization step's own validator can do about it. It is
// node policy's reading of a refusal (which own step to carry, park or drop), never a validity
// rule: every refusal is a refusal whatever its class.
type BondInitClass int

const (
	// BondInitUnclassified is an error that carries no class (not a refusal of this kind).
	BondInitUnclassified BondInitClass = iota
	// BondInitTransient: the step may become valid as the chain moves (its draw has not closed, it
	// is in its own commit block, a cooldown is running, stacked bonds are not active yet).
	BondInitTransient
	// BondInitStale: the step no longer matches what the chain records, or its proof does not
	// answer its challenge; the validator re-derives it from the current record and its plot.
	BondInitStale
	// BondInitPermanent: no step of this shape can ever be valid (below the floor, malformed, a bad
	// signature, a slashed validator).
	BondInitPermanent
)

// bondInitRefusal is a refusal with its class. Its text and its Is chain are the wrapped error's.
type bondInitRefusal struct {
	class BondInitClass
	err   error
}

func (e *bondInitRefusal) Error() string { return e.err.Error() }
func (e *bondInitRefusal) Unwrap() error { return e.err }

func refusedAs(c BondInitClass, err error) error { return &bondInitRefusal{class: c, err: err} }

// BondInitRefusalClass reports the class of a refused initialization step, or BondInitUnclassified.
func BondInitRefusalClass(err error) BondInitClass {
	var r *bondInitRefusal
	if errors.As(err, &r) {
		return r.class
	}
	return BondInitUnclassified
}

// bondInitEnv is what bondInitNext needs from a chain or a floor-box state view.
type bondInitEnv struct {
	chainID      ports.Hash
	minBond      int64
	minBondBytes int64
	// verifyLayer checks a layer proof for its challenge (core/bond, injected), for the plot sealed
	// for the record's initialization attempt.
	verifyLayer LayerVerifier
	// beaconDraw is the parent state's open beacon draw: a Commit's challenge draw is the
	// next one. draw reads a closed draw of the parent state.
	beaconDraw uint64
	draw       func(ms uint64) (BeaconDraw, bool)
	// strict: the network's genesis sets StrictPayloads, so a Commit carries a root commitment and
	// a Prove reveals the root (RevealRoot), and a size is a whole number of stackSizeUnit.
	strict bool
	// shed: the step was already verified (at validation, by apply and the floor-box recompute,
	// which only transition) or its heavy proof was shed below the trust floor. The signature and
	// the layer proof are not re-checked; every ordering and state rule still is.
	shed bool
}

// bondInitNext validates one entry against the identity's record (exists=false: none) in a block
// at height h whose parent is prev, and returns the record after it. It is the ONLY definition of
// the transition.
func bondInitNext(env bondInitEnv, rec BondInitRec, exists bool, e BondInit, h uint64, prev ports.Hash) (BondInitRec, error) {
	if len(e.Validator) != hybridsig.PublicKeySize {
		return rec, refusedAs(BondInitPermanent, fmt.Errorf("%w: no valid validator key", ErrBondInit))
	}
	id := e.ValidatorID()
	if !env.shed && !hybridsig.Verify(e.Validator, BondInitSigDomain, e.signingBytes(env.chainID), e.Sig) {
		return rec, refusedAs(BondInitPermanent, fmt.Errorf("%w: validator %s signature", ErrBondInit, id))
	}
	if e.Layer >= StackLayers {
		return rec, refusedAs(BondInitPermanent, fmt.Errorf("%w: validator %s layer %d of %d", ErrBondInit, id, e.Layer, StackLayers))
	}
	if !e.IsProve() { // Commit
		if e.Layer == 0 {
			if exists && !rec.Done() {
				expired, until := rec.expiredAt(h)
				if !expired {
					return rec, refusedAs(BondInitStale, fmt.Errorf("%w: validator %s already initializing", ErrBondInit, id))
				}
				if h < until {
					return rec, refusedAs(BondInitTransient, fmt.Errorf("%w: validator %s in cooldown until %d", ErrBondInit, id, until))
				}
			}
			if e.Size < env.minBond || e.Size < env.minBondBytes {
				return rec, refusedAs(BondInitPermanent, fmt.Errorf("%w: validator %s size %d below the bond floor", ErrBondInit, id, e.Size))
			}
			if env.strict && (e.Size%stackSizeUnit != 0 || e.Size > stackSizeMax) {
				return rec, refusedAs(BondInitPermanent, fmt.Errorf("%w: validator %s size %d is not a whole number of MiB up to 1 TiB", ErrBondInit, id, e.Size))
			}
			return BondInitRec{Size: e.Size, Layer: 0, Root: e.Root, CommitHeight: h, Final: rec.Final, FinalSize: rec.FinalSize, ChalDraw: env.beaconDraw, Attempt: NextAttempt(rec, exists)}, nil
		}
		if !exists || rec.Layer != e.Layer-1 || !rec.Proved || rec.Size != e.Size || rec.Done() {
			return rec, refusedAs(BondInitStale, fmt.Errorf("%w: validator %s commit of layer %d out of order", ErrBondInit, id, e.Layer))
		}
		if expired, _ := rec.expiredAt(h); expired {
			return rec, refusedAs(BondInitStale, fmt.Errorf("%w: validator %s initialization expired", ErrBondInit, id))
		}
		return BondInitRec{Size: e.Size, Layer: e.Layer, Root: e.Root, Below: rec.Root, CommitHeight: h, Final: rec.Final, FinalSize: rec.FinalSize, ChalDraw: env.beaconDraw, Attempt: rec.Attempt}, nil
	}
	// Prove
	if !exists || rec.Layer != e.Layer || rec.Proved || rec.Size != e.Size {
		return rec, refusedAs(BondInitStale, fmt.Errorf("%w: validator %s proof of layer %d out of order", ErrBondInit, id, e.Layer))
	}
	if h <= rec.CommitHeight {
		return rec, refusedAs(BondInitTransient, fmt.Errorf("%w: validator %s layer %d proved in its own commit block", ErrBondInitTooSoon, id, e.Layer))
	}
	if expired, _ := rec.expiredAt(h); expired {
		return rec, refusedAs(BondInitStale, fmt.Errorf("%w: validator %s initialization expired", ErrBondInit, id))
	}
	// The layer root: on a strict network the Commit holds only its commitment, and the Prove
	// reveals it; elsewhere the Commit holds the root and a Prove reveals nothing.
	root := rec.Root
	if env.strict {
		if e.RevealRoot == (ports.Hash{}) || StackRootCommitment(e.RevealRoot, e.Validator) != rec.Root {
			return rec, refusedAs(BondInitStale, fmt.Errorf("%w: validator %s layer %d reveals no root matching its commitment", ErrBondInit, id, e.Layer))
		}
		root = e.RevealRoot
	} else if e.RevealRoot != (ports.Hash{}) {
		return rec, refusedAs(BondInitPermanent, fmt.Errorf("%w: validator %s reveals a root on a network that commits roots in the clear", ErrBondInit, id))
	}
	// The challenge draw must have closed in an earlier block. Its value binds what the Commit
	// fixed (the commitment on a strict network), so it was unknowable when the root was chosen.
	var ms BeaconDraw
	ok := false
	if env.draw != nil {
		ms, ok = env.draw(rec.ChalDraw)
	}
	if !ok {
		return rec, refusedAs(BondInitTransient, fmt.Errorf("%w: validator %s layer %d's challenge draw %d has not closed", ErrBondInitTooSoon, id, e.Layer, rec.ChalDraw))
	}
	if !env.shed {
		chal := InitChallenge(ms.R, id, rec.Attempt, e.Layer, rec.Root)
		if env.verifyLayer == nil || !env.verifyLayer(e.Validator, e.Size, StackLayers, rec.Attempt, int(e.Layer), root, rec.Below, chal, StackInitK, e.Proof) {
			return rec, refusedAs(BondInitStale, fmt.Errorf("%w: validator %s layer %d proof", ErrBondInit, id, e.Layer))
		}
	}
	next := rec
	next.Root = root
	next.Proved, next.ProvedHeight = true, h
	if next.Done() {
		next.Final, next.FinalSize = next.Root, next.Size
	}
	return next, nil
}

// v5PreimageBondInits is the hash preimage of a block's BondInits: each Prove's proof is replaced
// by its digest, so a block that later sheds its heavy proofs (below the trust floor) keeps its
// hash, as v5PreimageBondRegs does for a BondReg's Answer.
func v5PreimageBondInits(in []BondInit) []BondInit {
	if in == nil {
		return nil
	}
	out := make([]BondInit, len(in))
	for i, e := range in {
		if len(e.Proof) > 0 {
			e.ProofHash = sha256.Sum256(e.Proof)
		}
		e.Proof = nil
		out[i] = e
	}
	return out
}

// validateBondInitsInactive refuses any block carrying BondInits. Stacked-plot initialization is
// not active in this build: the entries are defined (and hashed) but not yet applied, committed
// to the state root, or witnessed for floor boxes. Refusing them on every validation path,
// before any state read, keeps a block that carries one from committing anywhere until that
// wiring and an activation height land together.
func validateBondInitsInactive(b *Block) error {
	if len(b.BondInits) > 0 {
		return refusedAs(BondInitTransient, fmt.Errorf("%w: stacked-plot initialization is not active", ErrBondInit))
	}
	return nil
}

// encodeBondInitRec is a record's committed leaf value: canonical CBOR, so every replica commits
// the same bytes.
func encodeBondInitRec(r BondInitRec) []byte {
	b, err := encModeBuf.Marshal(r)
	if err != nil {
		panic(err) // canonical encoding of our own value type cannot fail
	}
	return b
}

// stackedActive reports whether height h is at or past stacked-plot activation.
func (c *Chain) stackedActive(h uint64) bool {
	return stackedActiveAt(c.cfg.StackedActivationHeight, h)
}

// stackedActiveAt is the activation rule, shared by the chain and the floor-box views.
func stackedActiveAt(activation, h uint64) bool { return activation > 0 && h >= activation }

// LayerVerifier checks one stacked layer's initialization proof (core/bond.VerifyLayer, injected):
// the plot sealed for (pk, size, layers, attempt), layer's root and the root below, for chal.
type LayerVerifier func(pk []byte, size int64, layers int, attempt uint64, layer int, root, below, chal ports.Hash, k int, proof []byte) bool

// SetStackedVerifiers injects the stacked-plot checks (core/bond.VerifyLayer and
// core/bond.VerifyPossession, wrapped by the node), as SetBondVerifier does for v5.
func (c *Chain) SetStackedVerifiers(
	layer LayerVerifier,
	possession func(root ports.Hash, size int64, nonce uint64, answer []byte) bool,
) {
	c.verifyLayer, c.verifyPossession = layer, possession
}

// bondInitEnvAt is the validation environment for a block at height h extending this chain.
func (c *Chain) bondInitEnvAt(h uint64) bondInitEnv {
	return bondInitEnv{
		chainID:      c.ChainID(),
		minBond:      c.cfg.MinBond,
		minBondBytes: c.cfg.MinBondBytes,
		verifyLayer:  c.verifyLayer,
		beaconDraw:   c.beacon.NextDrawable(),
		draw:         c.DrawOf,
		strict:       c.cfg.StrictPayloads,
	}
}

// validateBondInits checks a block's BondInits against the parent state: none before activation,
// at most one per identity, each a valid step by bondInitNext.
func (c *Chain) validateBondInits(b *Block) error {
	if len(b.BondInits) == 0 {
		return nil
	}
	if !c.stackedActive(b.Height) {
		return validateBondInitsInactive(b)
	}
	env := c.bondInitEnvAt(b.Height)
	// A shed block (layer proofs pruned to their digests) is trusted only strictly below this
	// node's finalized anchor, exactly as a shed BondReg Answer is (validateBondRegs).
	if b.HeavyProofsShed() {
		if b.Height >= c.trustFloor() {
			return fmt.Errorf("%w: pruned block at height %d", ErrPrunedAboveHorizon, b.Height)
		}
		env.shed = true
	}
	seen := make(map[ports.NodeID]bool, len(b.BondInits))
	for _, e := range b.BondInits {
		id := e.ValidatorID()
		if seen[id] {
			return refusedAs(BondInitTransient, fmt.Errorf("%w: validator %s has two steps in one block", ErrBondInit, id))
		}
		seen[id] = true
		if c.slashed[id] {
			return refusedAs(BondInitPermanent, fmt.Errorf("%w: validator %s is slashed", ErrBondInit, id))
		}
		rec, ok := c.bondInit[id]
		if _, err := bondInitNext(env, rec, ok, e, b.Height, b.Prev); err != nil {
			return err
		}
	}
	return nil
}

// applyBondInits writes the records a validated block's BondInits produce, in identity order.
// The proofs were verified at validation, so apply does not re-run them.
func (c *Chain) applyBondInits(b Block) {
	if c.cfg.StrictPayloads {
		defer func() { c.sweepInits(b) }()
	}
	if len(b.BondInits) == 0 {
		return
	}
	// Verified at validation; apply only transitions, so it needs only its own bond floors.
	env := bondInitEnv{minBond: c.cfg.MinBond, minBondBytes: c.cfg.MinBondBytes, shed: true, strict: c.cfg.StrictPayloads,
		beaconDraw: c.beacon.NextDrawable(), draw: c.DrawOf}
	es := append([]BondInit(nil), b.BondInits...)
	slices.SortFunc(es, func(x, y BondInit) int {
		a, b := x.ValidatorID(), y.ValidatorID()
		return bytes.Compare(a[:], b[:])
	})
	for _, e := range es {
		id := e.ValidatorID()
		rec, ok := c.bondInit[id]
		if next, err := bondInitNext(env, rec, ok, e, b.Height, b.Prev); err == nil {
			c.bondInit[id] = next
			if c.cfg.StrictPayloads {
				c.reindexInit(id, rec, ok, next)
			}
		}
	}
}

// validateStackedBondReg is the v6 BondReg rule: the identity's initialization is complete, the
// reg names its final root and size, and the answer is a possession proof for the nonce.
func (c *Chain) validateStackedBondReg(r BondReg, nonce uint64) error {
	id := r.ValidatorID()
	rec, ok := c.bondInit[id]
	if !ok || rec.Final == (ports.Hash{}) || r.Root != rec.Final || r.Size != rec.FinalSize {
		return fmt.Errorf("%w: validator %s has no completed stacked plot at root %s", ErrBadBondReg, id, r.Root)
	}
	if c.verifyPossession == nil || !c.verifyPossession(r.Root, r.Size, nonce, r.Answer) {
		return fmt.Errorf("%w: validator %s possession proof", ErrBadBondReg, id)
	}
	return nil
}

// ValidateBondInitStep checks one initialization step as a block at height h on prev would carry
// it: the same transition validateBondInits applies, against this chain's committed records. A
// proposer holding a peer's submitted step re-checks it with this for the exact block it builds,
// so a step the chain has moved past (or a forged one) never enters a proposal.
func (c *Chain) ValidateBondInitStep(e BondInit, h uint64, prev ports.Hash) error {
	if !c.stackedActive(h) {
		return refusedAs(BondInitTransient, fmt.Errorf("%w: stacked bonds are not active at height %d", ErrBondInit, h))
	}
	id := e.ValidatorID()
	if c.slashed[id] {
		return refusedAs(BondInitPermanent, fmt.Errorf("%w: validator %s is slashed", ErrBondInit, id))
	}
	rec, ok := c.bondInit[id]
	_, err := bondInitNext(c.bondInitEnvAt(h), rec, ok, e, h, prev)
	return err
}

// stackedVerifiersWired reports whether both stacked (v6) verifiers are injected. A floor box on a
// stacked network refuses to start without them (NewBox, ErrBoxStackedUnwired).
func (c *Chain) stackedVerifiersWired() bool {
	return c.verifyLayer != nil && c.verifyPossession != nil
}

// BondInitStepInOrder reports whether e is the next step its validator's committed record admits
// at height h, without checking its signature or proof: a cheap test for pruning held steps the
// chain has moved past. ValidateBondInitStep is the full check.
func (c *Chain) BondInitStepInOrder(e BondInit, h uint64, prev ports.Hash) bool {
	if !c.stackedActive(h) || c.slashed[e.ValidatorID()] {
		return false
	}
	rec, ok := c.bondInit[e.ValidatorID()]
	env := c.bondInitEnvAt(h)
	env.shed = true
	_, err := bondInitNext(env, rec, ok, e, h, prev)
	return err == nil
}

// BondInitOf returns id's committed stacked-plot initialization record.
func (c *Chain) BondInitOf(id ports.NodeID) (BondInitRec, bool) {
	rec, ok := c.bondInit[id]
	return rec, ok
}

// StackedActiveAt reports whether a block at height h is under stacked-plot rules.
func (c *Chain) StackedActiveAt(h uint64) bool { return c.stackedActive(h) }

// Expired reports whether an unfinished record has expired by height h, and the height its
// cooldown ends (when a new initialization may start).
func (r BondInitRec) Expired(h uint64) (bool, uint64) { return r.expiredAt(h) }
