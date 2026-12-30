// Package chain is the registry as an append-only block chain,
// maintained by the daemons themselves — the M12 replacement for the
// "single honest instance". The consensus is deliberately NOT
// proof-of-work: blocks commit by reputation-weighted quorum.
//
// - A block is proposed by a node whose reputation clears
// MinProposerRep, and commits only with attestations (hybrid
// signatures over the block hash) from at least Quorum DISTINCT
// validators, each clearing MinAttesterRep, none of them the
// proposer. No single node's say-so writes a block.
// - Reputation is earned the M7/M9 way: passed storage audits and
// bytes served (see credit.Reputation). A fresh identity starts at
// zero and cannot propose or attest; and because NodeID is the hash
// of the signing key (M10), reputation cannot be transplanted.
// - Blocks carry registry entries only — root, manifest chunk
// pointers, size. Manifests stay chunked and sealed off-chain, so
// the chain stays small and content-blind.
//
// Every validator holds a full replica and validates everything: a
// block is accepted exactly when its hashes, signatures, reputations,
// quorum, and entries all check out against the local replica. Honest
// scope note: this is a quorum chain for a network with an honest
// validator majority, not a fork-choice consensus for adversarial
// partitions — there is no chain reorganization in v1; first valid
// block at a height wins.
package chain

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/core/advisory"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/core/translog"
	"github.com/nerolabs/silt/ports"
)

// Config sets the consensus thresholds. Zero MinRep values make a
// permissive chain (useful for small trusted deployments and demos);
// the sim exercises the strict settings.
type Config struct {
	MinProposerRep int64
	MinAttesterRep int64
	Quorum         int // attestations required (a FLOOR; see ByzantineQuorum), excluding the proposer
	// ByzantineQuorum sizes the required quorum at the Byzantine threshold: in
	// OBJECTIVE mode a commit's support set (the proposer plus its attesters)
	// is raised to a supermajority n−f of the qualified bonded set of size N (f =
	// ⌊/3⌋), so any two support sets intersect in ≥ f+1 ≥ 1 honest validator —
	// the classic quorum-intersection safety, which a FIXED Quorum loses as the set
	// grows (a fixed 3 among 30 validators no longer guarantees two quorums share an
	// honest node). With it on, the attestation requirement is DERIVED from the chain
	// and Config.Quorum is NOT a validity term: bftThreshold(N) = N−f−1 in the launch
	// window / epochs off, and 0 in a mature epoch, where the >⅔ frozen-weight rule
	// is the bar. Config.Quorum survives as the proposer-side GATHER target
	// (proposeBlockAt gathers max(Quorum, derived)). This is not a strict raise: with
	// Quorum above bftThreshold(N) the VALIDITY bar goes down (3 → 2 at four
	// anchors), which is the point — every replica computes the same bar, so a
	// -quorum skew can no longer strand a node. Defaulted on for an untrusted
	// objective validator; off (explicit opt-out, or legacy/trusted) keeps
	// Config.Quorum as the count floor. See RequiredQuorum. No effect in legacy
	// (reputation) mode, where the qualified set size is a local, divergent view.
	ByzantineQuorum bool
	// Launch-window "training wheels" (risk 15): while the network is immature —
	// its NAKAMOTO COEFFICIENT over non-anchor bonded weight is below
	// MatureValidators — a commit ALSO needs AnchorQuorum attestations from Anchors
	// (a declared seed set), so a Sybil quorum can't capture a young network before
	// it decentralizes. The wheels shed on measured decentralization, never on a date,
	// through a one-way latch (applyMaturityLatchAt): a later drop does not bring them
	// back. Anchors are plural and require a threshold, so no single anchor is
	// load-bearing. They gate publication on the young network, visibly on chain, and
	// can never do so after the hand-off. Empty Anchors / zero AnchorQuorum =
	// no training wheels (the default; trusted/sim deployments).
	Anchors      map[ports.NodeID]bool
	AnchorQuorum int
	// MatureValidators is the required NAKAMOTO COEFFICIENT: the
	// minimum number of DISTINCT non-anchor bonds whose combined bonded weight must
	// EXCEED the Byzantine fraction (⌊total/3⌋) of the non-anchor bonded set before
	// the training wheels shed. This is cost-to-corrupt over bond-distinct operators,
	// not a head-count: a network whose weight is dominated by one big bond Nakamoto
	// 1) is NOT mature no matter how many satellite keys an operator adds, so one
	// operator cannot cheaply trip the wheels off. 0 = no threshold (always mature;
	// the default). (Residual, documented: a determined operator that splits its
	// stake into many EQUAL bonds still inflates the coefficient — the on-chain limit
	// is that stake concentration is invisible — but it pays the full cost-to-corrupt
	// and ByzantineQuorum still bounds it to ≤ ⅓ of weight for safety.)
	MatureValidators int
	// MatureBondedBytes is the total committed bonded storage the network must also hold
	// before it counts as mature (0 = no floor). The Nakamoto coefficient above measures how
	// SPREAD the bonded weight is; it cannot tell one operator with many keys from many
	// operators, so a lone operator who bonds enough small plots can satisfy it. The floor
	// prices that: tripping the one-way latch, and then holding the two-thirds of weight a
	// commit needs, costs more than two-thirds of this much sealed, re-proved storage.
	MatureBondedBytes int64
	// MatureWindowBlocks is how many consecutive blocks the network must stay mature before the
	// one-way latch trips (0 or 1 = at once). A coefficient and a floor met for one block can be
	// met with storage held for one block; the window makes the shed cost storage held and
	// re-proved across this many blocks, and any block that falls below either bar restarts it.
	MatureWindowBlocks uint64
	// OperatorMargin is M, the conservative keys-per-operator inflation factor the
	// C2 concentration metric (C2Metric / Mature) discounts the bond-distinct
	// Nakamoto coefficient by: since on-chain data carries no operator label, one
	// operator may split its stake across up to ~M keys, so the true operator count
	// is bounded k* ≥ k̂/M and the maturity shed demands k̂ ≥ MatureValidators × M
	// distinct bonds. HEURISTIC by theorem (Kwon): only as tight as M is
	// honest. 0/unset = 1 (no discount — legacy/sim/single-operator default,
	// behavior unchanged); a real untrusted deployment sets it > 1 in genesis.
	OperatorMargin int
	// AllowPublisher permits an entry to carry a durable Publisher NodeID.
	// It is FALSE by default because a Publisher→root record is permanent
	// on an append-only chain — the M0 privacy corner silently surrendered
	// in the historical record. The unlinkable path (a
	// blind-signed publish token, or no identity at all) is the default;
	// only an explicitly trusted deployment opts back into Publisher
	// entries. Genesis is exempt (it seeds via AppendGenesis, and its
	// proposer is public by design).
	AllowPublisher bool
	// MinBond turns on OBJECTIVE fork-choice. When > 0 (and a
	// bond verifier is wired, SetBondVerifier), proposer/attester eligibility,
	// and the quorum count are all decided by ON-CHAIN
	// bond registrations (Block.BondRegs) — a quantity every replica recomputes
	// identically from the blocks — instead of the local, per-node reputation
	// view. That is what stops two honest replicas with different audited sets
	// from computing different winners and forking permanently. A validator
	// qualifies iff its committed bonded size ≥ MinBond. Zero (default) keeps the
	// legacy reputation-gated path unchanged, so existing deployments and the
	// permissive/sim configs are unaffected.
	MinBond int64
	// MinBondBytes is the OBJECTIVE anti-release floor, mirroring the
	// node-side floor the credit ledger already enforces (core/node MinBondBytes,
	// bondaudit): a bond below it earns NO objective standing, because a plot that
	// small can be released and re-plotted inside a challenge window, so its
	// one-time proof does not evidence sustained held space. Distinct from MinBond
	// (the admission size): a deployment can admit at MinBond yet still deny
	// fork-choice standing to sub-floor bonds. Zero (default) = no floor.
	MinBondBytes int64
	// BondTTLBlocks is the OBJECTIVE re-challenge cadence: a bonded
	// validator's standing LAPSES this many blocks after the block that carried
	// its latest registration, unless it renews with a FRESH space-time proof
	// (a new BondReg, bound to a recent parent nonce). This enforces the "time"
	// half of proof-of-space-TIME on the objective path — a validator that
	// registers once and then RELEASES its plot cannot answer the fresh challenge
	// to renew, so its vote decays to nothing instead of persisting forever off a
	// single one-time proof. Decay is a deterministic function of block height, so
	// every replica expires standing in lockstep. Zero (default) = no expiry.
	BondTTLBlocks uint64
	// BondRegHeadWindow is how many recent committed heads a bond registration
	// stays valid over (factor ii of the MATURING drain wall): a reg is signed over
	// BondRegNonce(prev), and a strict single-head rule makes it go STALE the instant
	// the head advances — so over a real WAN, where a proposer proposes on head-advance
	// before the resubmission arrives, the drain starves (blocks commit empty below the
	// byte cap; maturity never reaches bar-2 in-window). Accepting a reg over the
	// last K committed head nonces removes the staleness while keeping freshness bounded.
	// K is a C1 security parameter — a reg's space-time proof must still evidence RECENT
	// possession — and is safe because (1) it must be ≪ BondTTLBlocks (which already
	// time-boxes standing to a fresh proof) and (2) continuous bond-audit re-challenges
	// possession with a fresh nonce, catching a release-and-replay within one audit.
	// 0 = the DefaultBondRegHeadWindow. Set 1 to restore the strict single-head rule.
	// The exact bound vs the anti-release/reseal window is research-gated.
	BondRegHeadWindow int
	// Archive makes this node the ARCHIVAL tier (`-archive`):
	// it RETAINS every block's heavy space-time bond proof to genesis instead of
	// shedding it below the rolling retention horizon, so it can serve deep
	// history to a node that fell behind the swarm's prune horizon (the
	// ErrNeedCheckpoint / true-loss case an archive is the answer to).
	//
	// It is a RETENTION choice ONLY — never a validity one. An archival node
	// validates by exactly the same rules as a pruning node (trustFloor and the
	// retention horizon are untouched), so it can never accept a block a pruning
	// peer would reject, and the tiers cannot fork against each other.
	//
	// Costs O(all history) resident heavy payload, which is exactly what
	// build-immutable #8 forbids on the 1 vCPU / 2 GB box — the tier model
	// exists so the edge node does NOT carry this. Off by default.
	Archive bool

	// ArchiveProofHeavyWindow is how many recent committed blocks an ARCHIVAL node
	// keeps heavy bond possession proofs for. It retains every block to genesis
	// either way; this bounds only the multi-megabyte proofs inside them.
	//
	// Retaining those forever is what decides how many parties can afford to hold
	// full history, and therefore how decentralized the deep past is. A validator
	// republishes a possession proof every few minutes to keep its standing, so the
	// stored proof volume grows with the NUMBER OF INDEPENDENT OPERATORS — the very
	// quantity decentralization is measured by, making a more decentralized network
	// one that fewer parties can archive.
	//
	// Shedding them past a window is sound because a possession proof justifies a
	// seating decision at the height it appears, and that decision is already
	// committed under a hash-covered state root. A witnessable block's preimage
	// folds the proof's digest rather than the proof, so a shed body still
	// reproduces its own hash and the history stays verifiable — what is given up
	// is re-running a years-old possession challenge, not the ability to check what
	// the chain committed.
	//
	// 0 = DefaultArchiveProofHeavyWindow. Retention is local policy: it moves no
	// consensus rule and leaves trustFloor untouched.
	ArchiveProofHeavyWindow uint64
	// EpochBlocks freezes the MATURE-phase validator set per epoch: when > 0 in
	// objective mode, the post-handoff finality quorum (validatorSetSize /
	// RequiredQuorum), attester/proposer qualification, and the attester weight
	// quorum are read from a SNAPSHOT of the committed bonded set taken at the last
	// epoch-boundary block (height % EpochBlocks == 0), never recomputed live from
	// the churning bonded map. Finality is quorum-INTERSECTION safety — two
	// super-quorums are only guaranteed to share an honest validator when both are
	// taken over the SAME set — so bonds that join, renew, or TTL-expire integrate
	// only at the next rotation; the sole live mid-epoch disqualification is a
	// proven slash (shrink-only: N stays frozen, so it can only raise the effective
	// bar). The boundary block is itself super-quorum-final under the §3 gate, so
	// every rotation happens at a finalized checkpoint — and the young→mature
	// handoff (Condition B) is simply the FIRST mature rotation: the anchors keep
	// governing after the everMature latch trips mid-epoch, shedding at the next
	// boundary, so the change in what quorum weight MEANS is rooted at an immutable
	// base and can never reach back across it. Consensus-critical: every validator
	// in a swarm must run the same value (like MinBond/Anchors — genesis config
	// discipline). Keep it well below BondTTLBlocks: a frozen epoch extends a
	// mid-epoch-lapsed bond's vote by at most EpochBlocks. 0 (default) = no epochs:
	// the mature phase recomputes live (pre-Condition-A behavior; safe only for
	// trusted/sim deployments — the daemon defaults it ON for untrusted objective
	// validators).
	EpochBlocks uint64
	// RegGateActivationHeight is the PRE-LATCH activation override for the
	// reg-inclusion rate bound (the R-rule): when > 0, the rule is enforced
	// on every block of height > this, with no readiness signalling — the
	// trusted launch-anchor set coordinates its upgrade and declares the
	// boundary as genesis config, exactly like EpochBlocks/WSCheckpoint. 0
	// (default) = post-latch behavior: the rule activates only when
	// rule-aware bonded WEIGHT over a frozen epoch crosses the >⅔ finality
	// super-quorum (see rotateEpoch), which never fires without epochs.
	// Consensus-critical genesis config, same discipline as MinBond/Anchors.
	RegGateActivationHeight uint64
	// WSCheckpoint is a WEAK-SUBJECTIVITY checkpoint: a recent trusted block
	// (height + hash) this replica refuses to reorg AT OR BEFORE, regardless of fork
	// weight. silt is weakly subjective — a node syncing from genesis (or long
	// offline) cannot distinguish the real matured chain from a forged long-range one
	// on chain data alone (Buterin WS; Gaži–Kiayias–Russell stake-bleeding) — so the
	// one-way maturity latch is only safe if a fresh node is ALSO pinned to a recent
	// trusted state out-of-band. Every production PoS chain does exactly this
	// (Ethereum checkpoint-sync, Cosmos ADR-044 unbonding, Casper finality); Bitcoin
	// removed its hardcoded checkpoints once cheaper protections existed. A reorg that
	// rewrites history at/before the checkpoint is rejected as a long-range attack.
	// The trusting window (how recent the checkpoint must be) is the weak-subjectivity
	// period, bounded by BondTTLBlocks + slashing depth (the eviction/unbonding
	// analogue). Zero Height = no checkpoint (genesis-trusting; safe only at launch,
	// on a trusted swarm, or before the network has matured).
	WSCheckpoint WSCheckpoint
	// WSPeriodBlocks overrides WeakSubjectivityBlocks, how far past its trusted anchor a node may
	// sync (0 = the default, 30 days of blocks). A node's own safety policy, not consensus: tests
	// shrink it so a period fits in a fixture.
	WSPeriodBlocks uint64
	// LivenessRecoveryHeight is the fix (3) OPERATOR-DIRECTED liveness-floor
	// escape: an epoch-boundary height at which mature-epoch validation re-bases
	// proposer/attester qualification and the >⅔ weight quorum against the LIVE
	// qualified bonded set instead of the frozen epochSet — ONE boundary, then
	// the rotation the recovered block performs governs as normal. It exists for
	// a genuine loss of > ⅓ of the frozen epoch's weight that does NOT return
	// (members whose bonds TTL-lapsed and stayed gone): that state is outside
	// the BFT liveness model, the boundary stalls by design (safety-first), and
	// no automatic rule can make progress safe there — automatic re-basing was
	// refuted (fix (2), modelcheck_rebasing_test.go: excluding
	// possibly-honest lapsed weight raises the Byzantine fraction and reopens
	// I1). So the trust moves to a HUMAN: the operator confirms out-of-band that
	// the loss is a real outage, not a partition or an attack, and every honest
	// operator sets the SAME height — the weak-subjectivity trust class,
	// identical to agreeing on a WSCheckpoint, and the accepted residual (a
	// wrongly-invoked recovery can fork, exactly the fix (2) counterexample).
	// Consensus-critical coordination config, same discipline as WSCheckpoint /
	// RegGateActivationHeight. 0 (default) = off: a bled boundary stalls, which
	// is the correct behavior. A non-boundary value never fires.
	LivenessRecoveryHeight uint64
	// Era3ActivationHeight is the PRE-LATCH activation override for the era-3
	// committed-state-root format (the v4 mint-flip + the v4-required boundary
	// rule): when > 0, era-3 is active on every block of height >= this, with no
	// readiness signalling — a trusted launch-anchor set coordinates its upgrade
	// and declares the boundary as genesis config, exactly like
	// RegGateActivationHeight, mirroring the pre-latch override. 0 (default) = post-latch behavior: era-3 activates only when
	// era-3-aware bonded WEIGHT over a frozen epoch crosses the >⅔ finality
	// super-quorum (see rotateEpoch, the regVersion >= BlockVersionStateRoot
	// tally), which never fires without epochs. Consensus-critical genesis config,
	// same discipline as MinBond/Anchors/RegGateActivationHeight.
	//
	// NOTE the >= (not >) boundary: era-3 is a MINT/FORMAT boundary, so H_era3 is
	// itself the first v4 height ("at/above H_era3, a block MUST be v4"), unlike
	// the R-rule's height > H_act (where the boundary block is the last
	// old-rules block). Monotonic height-gated activation keyed on finalized
	// history either way (2c deliberation).
	Era3ActivationHeight uint64
	// Era4ActivationHeight is the PRE-LATCH activation override for the era-4 (v5)
	// witnessable-transitions format (the v5 mint-flip + the v5-required boundary rule):
	// when > 0, era-4 is active on every block of height >= this, with no readiness
	// signalling — a trusted launch-anchor set coordinates its upgrade and declares the
	// boundary as genesis config, exactly like Era3ActivationHeight. 0 (default) =
	// post-latch behavior: era-4 activates only when era-4-aware bonded WEIGHT over a
	// frozen epoch crosses the >⅔ finality super-quorum (see rotateEpoch, the
	// regVersion >= BlockVersionWitnessable tally), which never fires without epochs.
	// Consensus-critical genesis config, same discipline as Era3ActivationHeight.
	//
	// >= boundary (like era-3): era-4 is a MINT/FORMAT boundary, so H_era4 is itself the
	// First v5 height.
	//
	// LAYERING CONSTRAINT (enforced in New): a v5 block commits a SUPERSET of the v4
	// leaves, so era-4 cannot activate below the era-3 boundary. When both overrides are
	// set, Era4ActivationHeight MUST be >= Era3ActivationHeight, or a v5 block would be
	// minted below H_era3 — an ill-formed block. A misconfigured launch fails loudly at
	// New rather than minting one. TODO: the mainnet activation height is a
	// consensus value the human sets before mainnet — no default is picked here.
	Era4ActivationHeight uint64
	// StackedActivationHeight is the height from which bonds are stacked plots (format v6;
	// bondinit.go): BondInits are valid, and a BondReg must register its identity's completed
	// stacked root with a possession proof. 0 = never. Genesis-committed (ConsensusParams key 23,
	// omitempty so every genesis that does not set it keeps its encoding and chain id).
	StackedActivationHeight uint64
	// DrawWindowSeconds is T, the init-challenge draw window: a draw opens at most once per window,
	// in the first block whose Timestamp crosses a window boundary, and a window admits at most
	// B = max(64, 2n) work-free blocks (beacon.go). It bounds the blocks the beacon can add to the
	// archive whatever the number of initializing identities. 0 = DefaultDrawWindowSeconds.
	// Genesis-committed (ConsensusParams key 29, omitempty).
	DrawWindowSeconds uint64
	// TokenIssuers, when set, closes publishing: only these identities' signatures count toward a
	// publish token, or toward a curated takedown's fee token, whatever the bonded set. Unset, any
	// qualified validator may sign (the rule every network had before). It lets a network open
	// bonding and consensus to anyone while one operator alone publishes: without it, a stranger
	// who bonds becomes qualified, signs tokens for itself and puts its own entries in the blocks it
	// proposes. Membership needs no live bond, so publishing survives the hand-off and the launch
	// anchors shedding. Genesis-committed (ConsensusParams key 25, omitempty).
	TokenIssuers []ports.NodeID
	// TokenIssuerKeys pins each token issuer's publish (blind-signing) public key, as
	// blindtoken.MarshalPub bytes, so a strict closed-publishing network checks every token
	// signature from its genesis, never from a key a node fetched from a peer: the same block is
	// then valid on every node or on none. Genesis-committed (ConsensusParams key 28, omitempty).
	TokenIssuerKeys map[ports.NodeID][]byte
	// MaxBonded, when set, is the most non-anchor identities that may hold a bond at once. Once the
	// set is full, a newcomer seats only with a bond strictly larger than the smallest sitting one,
	// which it evicts (seatCapped). Anchors never count and are never evicted. It bounds the
	// validator set a stranger can grow, and with it every all-to-all cost. 0 = no cap.
	// Genesis-committed (ConsensusParams key 26, omitempty).
	MaxBonded int
	// TokenQuorum is how many token signatures every publish entry carries (0: no token required)
	// and, on a closed-publishing network, how many issuer endorsements. It is committed in the
	// genesis so every node's validity reads the same number; a node's own -require-tokens is no
	// validity input. Genesis-committed (ConsensusParams key 31, omitempty).
	TokenQuorum int
	// PublishKeyRotationBlocks is how many blocks must pass between two publish-key registrations
	// by one validator on a strict open network (PublishKeyReg); PublishKeyOverlapBlocks is how
	// long a replaced key still counts for token signatures. 0 = the defaults (1,882 blocks, about
	// a day; one epoch, or 64 blocks with epochs off). Genesis-committed (ConsensusParams keys 32
	// and 33, omitempty): a release-changeable consensus number would be a silent fork.
	PublishKeyRotationBlocks uint64
	PublishKeyOverlapBlocks  uint64
	// SoleProposer is a trusted network's one validator. Off objective, when it is set, a block
	// proposed by anyone else is invalid on every replica (proposerQualifiedAt): a trusted network
	// needs no attestation and has no finality gate, so without it any key that reaches a node
	// could propose a block, or a taller fork, and have it accepted. The zero ID means no sole
	// proposer. Genesis-committed (ConsensusParams key 34, omitempty).
	SoleProposer ports.NodeID
	// EntryBytesCap is a strict network's ceiling on one block's publish entries: the sum of their
	// canonical encodings (EntryBytes). It is what bounds the archive's entry history, since nothing
	// else does short of the block cap; the proposer's own budget is a local choice a Byzantine
	// proposer ignores. 0 = DefaultEntryBytesCap. The daemon commits the value on every strict
	// genesis, so a network never depends on this build's default. Genesis-committed
	// (ConsensusParams key 30, omitempty).
	EntryBytesCap int
	// StrictPayloads, when set, makes every field a stranger can fill verified structure with a cap
	// (strictpayloads.go): slash evidence in the compact vote form against a qualified culprit,
	// canonical attestation lists, empty unverified fields, strict proof encodings, and a block-size
	// ceiling. A network whose genesis predates it keeps validating its own history unchanged; every
	// new genesis sets it, and the daemon refuses open bonding without it. Genesis-committed
	// (ConsensusParams key 27, omitempty).
	StrictPayloads bool
	// NetworkName is this network's CANONICAL TEXT NAME, committed into the genesis block.
	//
	// WHY IT IS COMMITTED AND NOT A FLAG. The owner's requirement is that a node report its
	// network by BOTH a cryptographic identifier and a canonical text name. A name read from
	// local config reports a BELIEF — the operator reads their own input back, which is the
	// vacuity eradeclared.go already ruled against for the declared era. Committing it means
	// the name a node prints came from the chain it is actually serving.
	//
	// IT REACHES NO VALIDITY VERDICT, and that is deliberate. Nothing in the validation path
	// reads it, and the divergence gate MEASURES that rather than asserting it: zero
	// divergence in all five regimes. It is the FIRST member of ConsensusParams that is not a
	// canon-rule-8 bind, and the membership doctrine was amended with a second CLOSED category
	// to admit it — see ConsensusParams' doc and configDecls' classNetworkIdentity.
	//
	// COLLISIONS ARE NOT PREVENTABLE AND ARE NOT MEANT TO BE. Two networks may pick the same
	// name; they cannot pick the same genesis hash. THE HASH IS THE IDENTITY, THE NAME IS A
	// LABEL — so the name is NEVER displayed without the tag. (*Chain).NetworkIdentity is the
	// only accessor, and it always renders both; there is deliberately no accessor that
	// returns the bare name.
	//
	// THE EMPTY STRING IS A MEANING, not an absence: an unnamed network. ConsensusParams
	// carries no omitempty on any field, and NetworkIdentity narrates the zero rather than
	// rendering a blank.
	NetworkName string

	// Maintainers and MaintainerThreshold are who may declare a version-floor advisory
	// (core/advisory): hybrid public keys, and how many of them must sign. Genesis commits both,
	// so every node honours the same signers. A threshold below 2 — or no keys — accepts no
	// advisory at all: no single key may declare a floor (TENETS R4).
	Maintainers         [][]byte
	MaintainerThreshold int
}

// WSCheckpoint is a recent trusted (height, hash) a replica will not reorg before.
// See Config.WSCheckpoint.
type WSCheckpoint struct {
	Height uint64
	Hash   ports.Hash
}

func DefaultConfig() Config {
	return Config{MinProposerRep: 100, MinAttesterRep: 100, Quorum: 3}
}

// BlockVersion is the schema/rule era a block is minted under. It is
// committed by Hash and checked at decode, so a block from one era can
// never be silently mis-validated under another era's rules — the
// hard-fork guard the chain needs BEFORE any change to what a block hash
// commits to or how a block validates (real-bond commitments, mandatory
// tokens;, prerequisite for/). Additive field changes stay
// version-compatible via the keyasint tags (the Token addition proved
// this); a version bump is reserved for a change that would otherwise be a
// silent flag-day.
//
// v2 = BlockVersionRounds: consensus signatures become
// two-phase and (height, round, phase)-scoped — Atts hold the PRECOMMIT quorum
// at CommitRound, PrepareQC holds the prepare quorum that justified it, and
// both sign the domain-separated v2 payload instead of the bare hash. A v1
// block keeps validating under v1 rules (era-gated in ValidateCommit /
// VerifyEquivocation), so committed history is never re-interpreted.
// BlockVersion (what the node MINTS) flipped to BlockVersionRounds once the
// propose path gathered two-phase — the flip promised
// by the era-2 change, landed as its own behavior-neutral follow-up: the
// propose path already stamped BlockVersionRounds explicitly, so production
// minting is unchanged; only hand-built test blocks tracked this const.
const BlockVersion = BlockVersionRounds

// BlockVersionRounds is the two-phase-rounds rule era.
const BlockVersionRounds = 2

// BlockVersionRegGate is the reg-inclusion-rate-bound rule era. NOTE the
// deliberate deviation from packaging the rule as a new block tag: blocks are
// NOT minted with this tag (BlockVersion stays BlockVersionRounds), because
// versionSupported on every pre-gate binary is an EXACT set — a v3-tagged
// block is rejected outright at decode, which is a hard fork, not a soft fork.
// The R-rule needs no schema change to enforce (it only REJECTS payloads), so
// enforcement keys on HEIGHT relative to the chain-derived activation boundary
// (regGateActive applies the rule to every block of height > H_act), and this constant's job
// is the READINESS threshold: a bond reg signalling Version ≥ BlockVersionRegGate
// counts its validator's frozen-epoch weight as rule-aware. This binary ACCEPTS
// v3-tagged blocks (validated under the ≥-rounds rules), so a future era that
// genuinely diverges the schema can flip minting without stranding it.
const BlockVersionRegGate = 3

// BlockVersionStateRoot is the era-3 committed-state-root rule era (the keystone).
// An era-3 block commits two attester-signed roots — StateRoot (an SMT over the 18
// committedSet validity fields, the original 16 plus the two era-3 activation scalars
// era3LockedIn/era3Height) and LogRoot (the RFC-6962 revocation-log MTH) — so
// every validating node that accepts the block can check the state it commits to.
//
// era-3 is a HARD fork, NOT a soft fork: it adds a schema and, in step 2b, a validity
// predicate a pre-era-3 binary cannot evaluate. So era-3 MINTS a NEW version (4, not 3)
// and versionSupported is extended to <= 4 in the SAME release that adds the root
// fields — otherwise a pre-era-3 binary, which already decode-accepts v3 (v <=
// BlockVersionRegGate), would accept an era-3 block and never check its roots: a forged
// root would ride through unvalidated. Minting 3 is refuted for exactly that
// silent-mis-validation reason.
//
// Build order: step 2a (THIS) adds the fields, folds them into
// Hash so attesters sign them, and widens versionSupported so a v4 block DECODES and is
// accepted. It does NOT flip minting (BlockVersion stays BlockVersionRounds) and does
// NOT add the root-matches-recomputed-state validity predicate — that is 2b. Minting v4
// is 2c, height-gated on a regVersion >= 4 supermajority, sequenced AFTER 2b so no v4
// block is ever minted before its predicate exists.
const BlockVersionStateRoot = 4

// BlockVersionWitnessable is the era-4 rule era: the two whole-map apply scans
// (TTL-expiry and epoch rotation) become O(payload)-witnessable by committing two
// new accelerator keyspaces — a due-height bucket index (TTL) and a materialized
// `qualified` set with a frozen `epochStart` marker (rotation) — under the state
// root as v5-only leaves.
//
// Build order, PREDICATE-FIRST: 4a (THIS) mints this constant and defines
// the three new field tags, but does NOT lift versionSupported to <= 5, does NOT add
// the maintenance maps, and does NOT emit any new leaf — so 4a is INERT on the live
// v4 chain (no v4 block's committed root changes). 4b adds the maintenance spine and
// commits the new leaves as v5-only. 4c adds the v5 validity predicate on every
// disk-write path AND widens versionSupported to <= 5 in the SAME release (so the
// decode ceiling and the predicate ship atomically — no interim decode-without-check
// window). 4d height-gates activation and flips minting to v5.
const BlockVersionWitnessable = 5

// RegCap is the era-4 (v5) per-block TOTAL BondReg count validity ceiling: a v5 block is
// INVALID if the number of registrations it carries, counted AFTER canonicalBondRegs
// (same-id fold), exceeds RegCap — fresh AND renewal together, no distinction. Every
// replica enforces it on receipt (validateBondRegs → ValidateProposal), so no block
// exceeding it can commit, so no TTL due-bucket (tagDueBucket) can exceed RegCap entries.
// That bounds the era-4 TTL-firing witness read-set to a registry-INDEPENDENT constant —
// the O(registry) wall era-4 exists to remove. Counting the TOTAL (not fresh-only) is
// load-bearing: both fresh and renewal write bondRegHeight[id]=h at the same apply site
// (chain.go, "reset the TTL clock") and land in the same due-bucket, and rate-limits
// renewals per-IDENTITY not per-block, so O(registry) distinct ids can each renew once in
// one block. A fresh-only cap leaves that renewal term unbounded (Research REFUTED
// fresh-only three times).
//
// VALUE N = 256 is the derived total-count rule: it clears the honest ceiling at the lowest permitted k (18 at k=1) with 14×
// margin, sits far below the witness-fit ceiling 16,384, and its worst-case valid block
// (~363 MiB of 256 real space-time regs) is bounded by real Sybil seal cost, not a free DoS
// surface (each reg needs a distinct sealed MinBond plot).
//
// RE-DERIVATION GATE: N = f(B, k, Samples, BlockSize, MinBond, proof scheme) — the
// determinants of the minimum valid reg size. (A seventh, BondVDFDelay, left with the VDF: the
// answer lost its VDF output and proof and gained one 32-byte seed label, so the minimum valid reg
// only shrank, and a count cap needs no re-derivation for that.) Any change to any one re-derives N
// at the NEXT BlockVersion mint (the value is a frozen v5-format constant until then, like
// SProofMax). (succinct proofs) is the sharpest single determinant — it shrinks the
// min reg ~1000× and raises the honest ceiling above 256, forcing a re-mint — but it is NOT
// the only one.
const RegCap = 256

// carrierCap is the largest number of precommits a block's LastCommit carrier can legitimately
// hold, derived from the chain's own committed configuration rather than chosen as a constant.
//
// THE DERIVATION. A carrier holds at most one precommit per qualified validator — validateCarrier
// refuses a duplicate id — and the qualified set is bounded by two rules that already ship: RegCap
// caps registrations per block after the same-id fold, and the TTL sweep evicts any id whose latest
// registration is older than BondTTLBlocks. So a bonded id must have registered inside the last ttl
// blocks, each admitting at most RegCap distinct ids, and `qualified` is filtered from `bonded`:
//
//	|qualified| <= |bonded| <= RegCap * (BondTTLBlocks + 1)
//
// which is the ceiling returned here. Nothing about it is a new security parameter: it is the
// membership bound restated as a count, so a change to either rule moves it automatically instead of
// leaving a literal behind. membership_bound_v5_test.go drives the bound itself.
//
// ZERO MEANS UNCAPPED, and that is the honest reading rather than a gap. With BondTTLBlocks == 0
// nothing is ever evicted, the qualified set grows with the chain, and there is no ceiling to
// derive. That configuration is the trusted or demo posture — the TTL defaults ON for an untrusted
// objective swarm, which is the posture the cost rule is for — so the cap binds exactly where the
// threat it answers exists. BondTTLBlocks is consensus-critical and genesis-bound, so every replica
// derives the same ceiling from the same committed value.
func carrierCap(cfg Config) int {
	if cfg.BondTTLBlocks == 0 {
		return 0
	}
	// Clamp rather than overflow: an operator may commit an enormous cadence, and a wrapped
	// ceiling would refuse honest carriers instead of hostile ones.
	const clamp = 1 << 22
	if cfg.BondTTLBlocks > clamp/uint64(RegCap) {
		return clamp
	}
	return RegCap * int(cfg.BondTTLBlocks+1)
}

// SlashesBytesCap is the per-block ceiling on the canonically-encoded BYTES of the Slashes field, enforced
// on every write path in EVERY era. It is DUAL-FACE — calling it "not a security parameter"
// is wrong as stated: on I5's honest-never-slashed axis it is an immutable-#8 RESOURCE
// CEILING expressed as a validity rule — raising it never admits a forged slash (CheckEquivocation is the
// only thing that convicts) and lowering it never convicts an honest validator; on I5's COMPLETENESS axis
// it is the evidence size above which a double-signer keeps its seat (below). NOT RegCap's class. Invariant
// the value ASPIRES to (unsatisfiable as stated — see THE FIXED POINT below): SlashesBytesCap ≥ 2 ×
// (configured honest block) + overhead — 16 MiB against ~4.2 MiB. It is needed because
// F2-EVIDENCE-RECOMPUTE makes FULL bodies the only admissible evidence and Prune never recurses into
// Slashes, so every admitted proof pins two full block bodies — BondReg.Answer included — permanently
// resident on every node, in the one slot pruning cannot reach. A BYTE ceiling, not a count: one proof
// spans ~1 KB (header-only pair) to hundreds of MB (two reg-laden blocks), so a count bounds nothing. The
// proposer packs pendingSlashes under this cap and carries the rest; a proof that ALONE exceeds the cap is
// never queued or embedded (core/node/chainrole.go), because it can never commit and embedding it would
// doom every later proposal.
//
// The second face: the value is ALSO the size above which a double-signer's evidence
// cannot be committed — an equivocator who signs two over-cap blocks keeps its on-chain
// seat, and the local ledger penalty is consensus-INERT in objective mode (no
// qualification or weight site reads the ledger). A ≥⅓ coalition can make every pair
// over-cap with ~6 of its own valid renewals per block at zero marginal cost, so for fat
// coalitions accountable safety degrades to plain safety: attribution survives (the
// over-cap WARN), eviction is lost. NO admissible value closes this face — silt's
// evidence is the whole signed body — so the number is not what it turns on; only the
// v5 two-level block hash (header + digests, fixed-size evidence) removes it, and that is
// not yet built. The class pre-existed at the 132 MiB transport frame; this constant
// lowers it to 16 MiB.
//
// PROVISIONAL VALUE, held on immutable-#8 grounds. The worst case is MEASURED:
// TestSlashesBytesCapWorstCaseCost reports, at the shipped defaults: 5 reg-laden
// proofs of 3.00 MiB each fill the cap (15,733,931 B on the wire), 15.0 MiB resident
// after decode, validateSlashes in single-to-tens of milliseconds.
//
// AND THAT TEST IS A DERIVATION WITNESS, NOT A DERIVATION GATE. Its own doc says so —
// it is a measurement harness, not a gate. All four figures go through t.Logf
// and are asserted by nothing; its only t.Fatal calls are preconditions (the double-sign
// must be provable; an at-cap field must validate). So it CANNOT go RED on figure drift.
// The wall time is the plainest demonstration: 11.5 ms when first recorded, 37.8 ms on a
// throttled 2-core box re-running it — same green. Do not read its pass as protection of
// the numbers above; if a change moves them, re-run it by name and re-derive the value.
// It runs unshortened in the required CI job only because it would otherwise execute
// nowhere at all — that buys EXECUTION of
// its preconditions, not a bound on its figures.
// Derivation from shipped bounds, not taste: an honest block is at most the CONFIGURED
// per-block budgets defaults 2 MiB of BondRegs + 64 KiB of entries, cmd/silt/daemon.go
// -max-bondreg-bytes-per-block / -max-entry-bytes-per-block) plus a small header, so one
// legitimate evidence pair is ≤ ~4.2 MiB; 16 MiB admits three such fat proofs, or
// ~18,000 header-only proofs, per block, and is 1/8 of the 128 MiB transport frame
// (adapters/tcpnet) that already bounds a block non-uniformly. A larger legitimate
// backlog drains over successive blocks (liveness, not safety).
//
// THE CONFIGURATION ROUTE IS CLOSED — AND THE INVARIANT ABOVE IS NOT SATISFIABLE.
// The value stays 16 MiB; what goes is the route by which local config could move it.
//
// What was wrong. The invariant three paragraphs up read "2 × (DEFAULT honest block)", and
// nothing held the RUNNING configuration to it. The two budgets are PROPOSER-SIDE ONLY —
// every non-test read is core/node/chainrole.go (foldPendingBondRegs) and
// core/node/entrypool.go (foldPendingEntries) — and their help documented "0 = unbounded",
// so an operator could raise its own budget past ~7.9 MiB and make its OWN equivocation
// unprovable: the pair exceeds this cap, the cap rejects it before CheckEquivocation runs,
// and the double-signer keeps its seat. That is the class — a consensus quantity that
// is a function of LOCAL CONFIG rather than of the chain. It is closed by
// core/node.CheckSlashEvidenceHeadroom, which cmd/silt refuses to start on.
//
// THE FIXED POINT — and this is why that close is NECESSARY BUT NOT SUFFICIENT. Equivocation
// carries two FULL Blocks (equivocation.go), and a Block carries its own Slashes field
// (below), bounded only by this cap. So "cap ≥ 2 × body + overhead" with "body ⊇ Slashes ≤
// cap" has NO positive solution, for any cap. Measured at the SHIPPED defaults, with no
// coalition and no misconfiguration: a block committing two ordinary 4.14 MiB proofs is
// VALID (8.28 MiB of Slashes under a 16 MiB cap), and a LEGITIMATE proof about that block is
// 17,373,935 B — 596 KB over cap. The equivocator keeps its seat.
//
// So this constant has a THIRD face beside the two above: the NESTED-EVIDENCE face. Unlike
// the coalition face it needs no coalition, and unlike the configuration route it needs no
// misconfiguration — it is reachable on the honest path at shipped defaults. Like the other
// two it routes to the v5 two-level block hash (d-3, fixed-size evidence), which is the only
// close any of the three has. Whether a validity rule bounding the ENCODED BLOCK BODY could
// close it instead — binding PEERS, which no start-up check can — is RESEARCH-GATED and open;
// nothing in the config route-close improved that answer, and this comment does not claim it.
const SlashesBytesCap = 16 << 20

// Consensus signature phases.
// PhaseLegacy (0) is the era-1 bare-hash signature — what a pre-rounds
// Attestation decodes as; never minted in era 2.
//
// era-4 adds PhasePrepareV5 (3) / PhasePrecommitV5 (4): the SAME two steps, signed under
// the era-4 preimage (consensusSigBytesV5 — chain id and height added). They are WIRE
// phases, never watermark phases: see AttPhase and T-STEP-VS-FORM below.
//
// THE ORDERING IS A SAFETY CONSTRAINT, NOT A STYLE CHOICE. core/node.slotCompare orders a
// validator's durable anti-double-sign watermark by comparing the phase byte NUMERICALLY,
// so prepare < precommit is what stops a validator taking the prepare slot AFTER the
// precommit slot within one height. Assigning PhasePrecommitV5 below PhasePrepareV5 would
// invert that within era 4. Pinned by TestPhaseConstantOrderingIsMonotone, not by
// this comment.
const (
	PhaseLegacy      uint8 = 0
	PhasePrepare     uint8 = 1
	PhasePrecommit   uint8 = 2
	PhasePrepareV5   uint8 = 3
	PhasePrecommitV5 uint8 = 4
)

// AttPhase maps a canonical consensus STEP (PhasePrepare / PhasePrecommit) to the WIRE phase
// constant a block of version `version` carries. It is the ONE place the era→form mapping
// lives, so the producer (AttestAt) and every phase-exactness check (collectQuorumSigs,
// requireProposerPrepare and their v5 twins) cannot drift — the share-the-arithmetic
// lesson applied to the constant instead of to the preimage.
//
// T-STEP-VS-FORM. The DURABLE watermark
// (ports.SignMark.Phase, fsynced before any signature is released) records the STEP and is
// never passed through here; only the attestation on the wire records the ERA-FORM. Keeping
// the watermark's alphabet frozen at {0,1,2} is what makes SignMark's on-disk encoding
// byte-identical across the era-4 upgrade: a mark written (H, r, PhasePrecommit=2) and read
// back by a v5 binary probing with 3 would compare 3 > 2, NOT block, and the node would sign
// a different block at a height it had already precommitted — a self-manufactured double-sign
// produced by the upgrade itself (the crash variant, driven RED by
// TestUpgradeMustNotReinterpretTheDurableSignMark).
//
// PhaseLegacy and any unknown step pass through unchanged: era 1 has no v5 form.
func AttPhase(version uint64, step uint8) uint8 {
	if version < BlockVersionWitnessable {
		return step
	}
	switch step {
	case PhasePrepare:
		return PhasePrepareV5
	case PhasePrecommit:
		return PhasePrecommitV5
	default:
		return step
	}
}

// isCarrierPrecommit reports whether `phase` is a PRECOMMIT in EITHER era form.
//
// DUAL-FORM BY NECESSITY, capability-neutral by proof. validateCarrier verifies the PARENT's
// precommits while holding only the CHILD, so it cannot read the parent's Version — the
// container it can see is the wrong object to key on (T-ERA-DISPATCH). Under P1 parent
// binding b.Prev names a unique committed parent with exactly one Version, so accepting both
// forms admits exactly the honest set plus, at most, an off-form signature by a Byzantine
// attester; that grants nothing, because seating is idempotent, screened by
// attesterQualified, and counts toward NO quorum (collectQuorumSigs is fatal on a phase
// mismatch). That off-form seat is a disclosed residual, held in tension.
//
// ONE PREDICATE, TWO CALLERS: validateCarrier (the validity rule) and HeadCarrier (the
// producer filter). If the two disagreed, an honest proposer would mint a carrier its own
// replica refuses — the boundary wedge this whole change exists to close.
func isCarrierPrecommit(phase uint8) bool {
	return phase == PhasePrecommit || phase == PhasePrecommitV5
}

// Block is one link of the registry chain.
type Block struct {
	Height      uint64        `cbor:"1,keyasint"`
	Prev        ports.Hash    `cbor:"2,keyasint"`
	Entries     []ports.Entry `cbor:"3,keyasint"`
	Proposer    []byte        `cbor:"4,keyasint"` // hybrid public key
	ProposerSig []byte        `cbor:"5,keyasint,omitempty"`
	Atts        []Attestation `cbor:"6,keyasint,omitempty"`
	// Revocations are append-only takedown records: opaque roots that a
	// SUBSCRIBING node no-ops on (honoring is per-operator — see
	// node.SetHonorChainRevocations / ReplicaRegistry.HonorRevocations — not a
	// global switch). Each named root must already be committed on this chain
	// (ValidateProposal enforces existence), so a quorum cannot revoke content
	// it never published. Deletion is impossible on an immutable chain, so a
	// takedown is an ADDITION — a tombstone — that replicates and is
	// tamper-evident like any other block.
	Revocations []ports.Hash `cbor:"7,keyasint,omitempty"`
	// Version is the block's rule era (see BlockVersion). Committed by Hash
	// and required at decode; every minted block sets it.
	Version uint64 `cbor:"8,keyasint"`
	// Unrevocations reverse a prior takedown: each names a currently-revoked
	// root and clears it on commit (apply). This is the governance undo the
	// tenets require — takedown must not be a one-way, permanent asymmetry —
	// and, like a revocation, it is quorum-gated and replicated.
	Unrevocations []ports.Hash `cbor:"9,keyasint,omitempty"`
	// BondRegs are on-chain PoST-bond registrations that make fork-choice
	// OBJECTIVE: each records a validator's bonded size with a
	// fresh space-time proof any replica re-verifies, so "who is a qualified
	// validator, and how heavy is their attestation" is a function of the chain,
	// not of the local reputation view. Only meaningful when Config.MinBond > 0;
	// omitempty keeps this additive (a block with no registrations hashes exactly
	// as before, so no BlockVersion bump). Committed by Hash so attesters sign
	// over them.
	BondRegs []BondReg `cbor:"10,keyasint,omitempty"`
	// Slashes are on-chain equivocation records: a self-verifying
	// proof that a validator double-signed. On commit, the culprit is EVICTED from
	// the objective bonded set (its `c.bonded` weight → 0) and permanently barred
	// from re-earning it — so a proven double-sign costs standing in objective
	// mode, not only in the reputation ledger the objective set never reads.
	// Committed by Hash (attesters sign over them); omitempty keeps it additive.
	Slashes []Equivocation `cbor:"11,keyasint,omitempty"`
	// CommitRound is the round this block committed at. The
	// round is NOT part of the value's identity — the SAME block re-proposed at
	// a higher round after a view-change must hash identically (Tendermint
	// separates the vote's (h, r, block-id) from the block for exactly this) —
	// so CommitRound and the certificates below are set on the COMMITTED copy,
	// after Hash-identity has done its work, and are excluded from Hash (see
	// Hash). 0 for era-1 blocks and for round-0 commits.
	CommitRound uint64 `cbor:"12,keyasint,omitempty"`
	// PrepareQC is the prepare-phase quorum certificate that justified the
	// precommit phase: the quorum of PhasePrepare attestations at
	// (Height, CommitRound). ValidateCommit (era 2) requires it at the SAME
	// thresholds as the commit itself — ⌊A/2⌋+1 anchors in launch, >⅔ frozen
	// epoch weight in mature — because the POL threshold IS the commit
	// threshold. Excluded from Hash like Atts.
	PrepareQC []Attestation `cbor:"13,keyasint,omitempty"`
	// Pruned, when set, is the block's pre-prune Hash. A payload-selectively pruned block (heavy BondReg.Answer
	// proofs dropped below the retention horizon — the H2 OOM fix) can no longer recompute its own hash because
	// Hash commits BondRegs, so it carries the hash it had when full. EXCLUDED from Hash (like the QCs): a full
	// block never sets it and hashes exactly as before (no BlockVersion bump, additive). Hash returns it for a
	// pruned block. The value is trusted ONLY when authenticated by chain Prev-linkage to the node's own trusted
	// anchor, and a pruned block is accepted ONLY strictly below that finalized anchor (the Q2 gate in Reconcile)
	// — never on this field alone. See retention.go.
	Pruned ports.Hash `cbor:"14,keyasint,omitempty"`

	// StateRoot and LogRoot are the era-3 committed roots (the keystone). StateRoot
	// is the SMT over the 18 committedSet validity fields (StateRoot); LogRoot is
	// the RFC-6962 MTH over the revocation transparency log (LogRoot =
	// RevocationLogRoot). BOTH are folded into Hash below — unlike the QCs and
	// CommitRound, attesters SIGN them, so a forged root cannot ride a valid
	// signature. This is the Ethereum stateRoot/receiptsRoot shape: two committed
	// roots of two kinds (an order-invariant authenticated map + an append-only
	// log), one signature covering both.
	//
	// COMPAT (step 2a — the load-bearing decision): these are POINTERS
	// so omitempty keeps the change INVISIBLE to era-2. An era-2 block leaves both
	// nil, and omitempty omits a nil pointer — the unsigned body is byte-identical to
	// pre-2a and Hash is unchanged (committed history is never re-interpreted,
	// chain.go). A plain ports.Hash ([32]byte) would NOT work: omitempty never
	// omits a fixed-size ARRAY (it is never "empty"), so a zero [32]byte would be
	// emitted as 32 zero bytes and change every era-2 hash. The byte-identity oracle
	// caught exactly that; the pointer is the fix that keeps the fixed-32-byte type
	// AND omits cleanly. An era-3 block sets both to the non-zero committed roots
	// (empty-state SMT / sha256("") log — fixed non-zero constants), so they are
	// emitted and signed. nil means unambiguously absent; a set pointer means
	// present-with-this-value. 2a adds NO predicate that rejects a v4 block with a nil
	// root — that belongs to 2b.
	StateRoot *ports.Hash `cbor:"15,keyasint,omitempty"`
	LogRoot   *ports.Hash `cbor:"16,keyasint,omitempty"`

	// IssuerKeys are per-epoch demand-issuer key commitments: each binds one
	// validator's RSA blind-signing public key for one epoch to its committed
	// identity, so a redeemer can resolve key_E against consensus-attested state
	// rather than one peer's say-so — the anti-fingerprinting binding is MANDATORY,
	// see issuerkey.go. Committed by Hash so
	// attesters sign over them; omitempty keeps this ADDITIVE (a block with no
	// registrations hashes exactly as before, the same discipline BondRegs and
	// Slashes ship). VALID ONLY IN A v5 BLOCK — the era-3 leaf set does not commit
	// this keyspace, so a v4 block carrying one is rejected (validateIssuerKeys).
	IssuerKeys []IssuerKeyReg `cbor:"17,keyasint,omitempty"`
	// PublishKeys are publish-token issuer keys registered on chain, on a strict network that pins
	// none in its genesis (publishkey.go). v5 only. cbor key 28 (27 is Track B's).
	PublishKeys []PublishKeyReg `cbor:"28,keyasint,omitempty"`

	// LastCommit republishes the PARENT block's precommit attestations. It is the era-4
	// (v5) ATTESTATION CARRIER and it
	// is the ONLY input to the v5 validatorsSeen transition — see carrier.go for the
	// defect it closes and applyCarrier for the rule.
	//
	// FOLDED INTO Hash (unlike Atts/PrepareQC/CommitRound, which are certificate slots
	// a replica may legitimately hold differently). That is the whole point: the
	// proposer holds these bytes BEFORE it populates and signs its committed roots, so
	// the root it signs is the root the block commits.
	//
	// ADDITIVE + omitempty: a nil carrier is omitted from the canonical encoding, so every
	// block that does not carry one — every era-2 and era-3 block, and every v5 block at
	// height 1 — hashes BYTE-IDENTICALLY to pre-carrier code (pinned by
	// TestCarrierHashDriftGuard). cbor key 18, not 17: 17 is the IssuerKeys
	// field above (merged to main before this carrier), so the two additive open-era fields
	// never collide on the wire.
	LastCommit []Attestation `cbor:"18,keyasint,omitempty"`
	// SlashesDigest is sha256(canonical(Slashes)) — the second application of the
	// two-level idiom, after AnswerDigest. The v5 preimage folds THIS instead of
	// Slashes.
	//
	// WHY A DIGEST AND NOT A RECURSIVELY REDUCED COPY. Prune never recurses into Slashes
	// (see Prune's comment), so a reduced `Slashes'` buys nothing for self-covering, and it
	// costs a per-hash deep copy of up to SlashesBytesCap. It also adds a concept where a
	// digest removes one: a reduced copy is a genuinely complex object; a digest is a hash.
	//
	// WHAT IT BUYS BEYOND SIMPLICITY: it is the only form that keeps nested evidence bodies
	// PRUNABLE later without an era. Folding Slashes verbatim would commit the outer block's hash
	// to every byte of every embedded evidence body, permanently — and that 16 MiB unprunable
	// slot is the surface measured being weaponised. Settled corner: Ethereum's
	// BeaconBlockHeader committing its body by a single body_root.
	//
	// COVERAGE ON v5 IS TRANSITIVE, AND THAT IS DELIBERATE. Mutating Slashes does not move a v5
	// block's hash; it makes the block INVALID, because validity requires
	// SlashesDigest == sha256(canonical(Slashes)) whenever Slashes is present. Same shape as
	// AnswerDigest. The era-aware half of TestHashLiteralPinRuntimePair encodes exactly this.
	//
	// KEY 19 — allocated here after verifying 1.18 were taken. The genesis-config family
	// bind also wanted key 19 for `Params *ConsensusParams`; that field takes key 20.
	SlashesDigest *ports.Hash `cbor:"19,keyasint,omitempty"`
	// Params is the CONSENSUS-CRITICAL GENESIS CONFIG, committed on the GENESIS BLOCK ONLY so the
	// genesis hash covers it. See ConsensusParams for why this exists and why the alternatives were
	// refuted. A node configured differently computes a different genesis hash and cannot join —
	// Reconcile refuses the fork with ErrForeignGenesis before any validity question arises.
	//
	// KEY 20, allocated after verifying 1.19 were taken. SlashesDigest wanted key 19 too and
	// landed first.
	//
	// POINTER, per the same rule as the block digests: cbor's omitempty never omits a struct value,
	// so a non-pointer field would emit an empty map into EVERY block body and move every committed
	// hash. Nil here means "this genesis predates the bind", which keeps ~250 existing
	// AppendGenesis fixtures byte-identical. That paramless path SURVIVING is a disclosed residual,
	// not an oversight: only the daemon refuses to launch a new untrusted network without it.
	Params *ConsensusParams `cbor:"20,keyasint,omitempty"`
	// Advisory is a threshold-signed version-floor advisory (versionfloor.go), at most one per
	// block. Witnessable blocks only; nil on every block that carries none, so omitempty keeps
	// their encoding and hash unchanged.
	Advisory *advisory.Signed `cbor:"21,keyasint,omitempty"`
	// TakedownAuths carries each takedown's curator authority (curator.go): on a witnessable block
	// the i-th entry authorizes the i-th takedown, every revocation then every un-revocation. Nil
	// on every block with no takedown, so omitempty keeps their encoding and hash unchanged.
	TakedownAuths []TakedownAuth `cbor:"22,keyasint,omitempty"`
	// BondInits carries stacked-plot initialization steps (bondinit.go). Nil on every block
	// without one, so omitempty keeps their encoding and hash unchanged.
	BondInits []BondInit `cbor:"23,keyasint,omitempty"`
	// Reveal and OnionTip are the proposer's part of the init-challenge beacon (beacon.go). On a
	// beacon network the round-0 designee of the height carries Reveal, the next preimage of its
	// committed hash onion; a proposer with no live onion carries OnionTip, its new onion's tip,
	// instead; every other block carries neither. Both are signed with the block.
	Reveal   *ports.Hash `cbor:"24,keyasint,omitempty"`
	OnionTip *ports.Hash `cbor:"25,keyasint,omitempty"`
	// LastCommitSigsDigest is the carrier's signatures committed by digest, and it is SET ONLY ON
	// THE SHED FORM: a v5 block whose LastCommit entries have had their signatures removed for
	// storage keeps their signer IDs, rounds and phases and this digest, and so still hashes
	// exactly as it did whole (carrierPreimage). On a whole block it is nil, and the preimage
	// derives the same digest from the signatures themselves, so a producer never sets it and a
	// live block that carries it is refused (validateCarrier). Key 26: 24 and 25 are allocated
	// to the stacked-bond reveal fields.
	LastCommitSigsDigest *ports.Hash `cbor:"26,keyasint,omitempty"`
	// Timestamp is the proposer's clock, in Unix seconds, on a beacon network; zero before the
	// beacon is active. Validity reads it for ONE purpose: opening init-challenge draws at window
	// boundaries (beacon.go beaconClock), and checks only that it never decreases. Honest attesters
	// refuse a timestamp more than a skew ahead of their own clock (node policy), and a proposer
	// whose clock lags copies its parent's.
	Timestamp uint64 `cbor:"27,keyasint,omitempty"`

	// hashMemo caches Hash. A block's hashed content is immutable once minted
	// (Sign computes the hash it signs) or decoded, but Hash re-marshaled the
	// whole body — BondRegs' space-time proofs included — and re-hashed it on
	// EVERY call. blockByHash recomputes per scan step and
	// recentBondRegNonces does up to K=8 such lookups per validated block, so
	// a deep-chain Reconcile paid O(depth × K × scan) full-body hashes on the
	// node thread: the 16–86 s ChainReply stalls that saturated the event
	// loop, stretched the sweep timers, and starved the two-phase gather in
	// the field run. Unexported: never on the wire (cbor skips
	// it), zero on decode, travels with value copies. Sign invalidates it
	// (the one place hashed content mutates after a possible Hash call);
	// everything else constructs before hashing.
	hashMemo    ports.Hash
	hashMemoSet bool
}

// Attestation is a validator's consensus signature over a block, naming its signer one of two
// ways (attester keys by id):
//
//   - INLINE: PubKey is the signer's whole key, self-certifying (its hash is the NodeID).
//   - SIGNER: PubKey is empty and Signer is the NodeID, resolved against the frozen key set of the
//     epoch the block is validated in (Chain.epochKey at the parent). v5 phases only.
//
// The form is not the signer's choice. A v5 attestation in a block names its signer by id IF AND
// ONLY IF that id is in the frozen key set the block is validated against (attKeyCanonical), so
// no attestation has two valid encodings: a Signer the set does not hold and an inline key the set
// does hold are both refused. A vote on the wire, outside any block, is always inline.
//
// Era 1 (Round=0, Phase=PhaseLegacy): Sig is over the bare block hash.
// Era 2: Sig is over the domain-separated payload
// consensusSigBytes(phase, round, hash) — so a prepare can never be replayed
// as a precommit, and a signature at one round can never complete a quorum at
// another (the delayed-quorum schedule S1). Round/Phase are cbor-additive:
// a legacy attestation decodes as (0, PhaseLegacy) and hashes identically.
type Attestation struct {
	PubKey []byte        `cbor:"1,keyasint"`
	Sig    []byte        `cbor:"2,keyasint"`
	Round  uint64        `cbor:"3,keyasint,omitempty"`
	Phase  uint8         `cbor:"4,keyasint,omitempty"`
	Signer *ports.NodeID `cbor:"5,keyasint,omitempty"`
}

// BondReg registers (or renews) a validator's on-chain PoST bond for objective
// fork-choice (F6). Validator is the hybrid public key; Root/Size are the bond
// commitment; Answer is a CBOR-encoded bond space-time answer for the fresh
// nonce derived from the block's parent (BondRegNonce), so it cannot be replayed
// to another height or fork; Sig is the validator's signature binding the claim
// to its identity. A non-genesis registration is accepted only if Sig verifies
// and the injected bond verifier accepts (Root, Size, nonce, Answer) — i.e. the
// validator PROVED it holds the bond NOW. Genesis registrations are declared
// (like the genesis block itself), seeding the launch validator set.
type BondReg struct {
	Validator []byte     `cbor:"1,keyasint"`
	Root      ports.Hash `cbor:"2,keyasint"`
	Size      int64      `cbor:"3,keyasint"`
	Answer    []byte     `cbor:"4,keyasint,omitempty"`
	Sig       []byte     `cbor:"5,keyasint,omitempty"`
	// Domain is the validator's committed failure-domain label (the address axis): a
	// self-declared AS/rack/geo hash — the same domainID gossiped for DHT diversity,
	// now COMMITTED in the bond so the concentration metric can count
	// address-diverse participants deterministically (C2Metric NakamotoDomains).
	// Signed (see signingBytes) so it binds to the validator. 0 = unset (treated as
	// independent — behavior identical to pre-A-axis chains). HONESTLY WEAK, and
	// self-asserted: a declared domain is gossiped and trusted VERBATIM (core/node
	// learns peerDomains straight off the wire with NO /24 cross-check) — it is NOT
	// transport-verified against the peer's observed address. So it PRICES a single-
	// /24 split (equal-domain bonds aggregate into one group) but a splitter that
	// simply DECLARES distinct domains gets distinct groups for free; it does not
	// CLOSE the honest-whale residue (Kwon). The composition does
	// not rely on any cross-check: the shed gates on min(NakamotoOperators,
	// NakamotoDomains), so free domains can only LOWER the min, never trip the wheels
	// off early (verified against a colluding-validator adversary).
	Domain uint64 `cbor:"6,keyasint,omitempty"`
	// Version is the readiness signal the activation tallies in rotateEpoch count. It is a
	// property of the binary, set by NewBondReg, and NOT the highest era the software
	// validates: every shipped binary signals BlockVersionRegGate (3), including those that
	// validate v4 and v5, because era-3 and era-4 activate at their genesis heights and never
	// needed a higher signal. A release that brings a new era signals that era's version here,
	// so only binaries of that release count toward its tally. It rides the bond reg (not the attestation)
	// because a reg is hash-covered (Block.Hash commits BondRegs; Atts are NOT
	// committed and are strippable by any re-serving peer), validator-signed
	// (signingBytes, conditionally — the Domain idiom), renewed every ≤ TTL/2,
	// and held by every frozen-epoch member by definition — so rule-aware WEIGHT
	// is countable identically by every replica from committed history alone.
	// 0 (absent — a pre-gate binary's reg) reads as NOT rule-aware, the safe
	// default. Kept by Prune (a light field, like Domain).
	Version uint8 `cbor:"7,keyasint,omitempty"`
	// AnswerDigest is sha256(Answer) — the two-level block hash. It exists so a v5 block's
	// preimage can commit to the heavy space-time proof WITHOUT carrying it, which is what lets
	// a PRUNED v5 block recompute its own hash from what it retains. That is the whole purchase:
	// `Pruned` — a DECLARED identity nothing recomputes — is retired for v5, and the retained
	// body (LastCommit / StateRoot / Entries / Revocations / Slashes) becomes self-covering
	// instead of covered by nothing. See Block.Hash's comment for the defect this closes. The
	// reason to buy structure here rather than a proof: a proof that a property holds today is
	// not a structure that makes violating it impossible.
	//
	// IT IS A POINTER, AND THAT IS LOAD-BEARING — NOT A STYLE CHOICE. A bare `ports.Hash`
	// does not work: cbor's omitempty NEVER omits
	// a fixed-size ARRAY, so a zero [32]byte is emitted as 32 zero bytes. bodyHash folds
	// BondRegs with NO version branch for v2/v4, so a bare array here would have changed the
	// hash of EVERY v2 and v4 block carrying a bond registration — breaking the
	// frozen-format immutable on LIVE history, before era-4 ever activates. A nil pointer
	// omits cleanly and pre-v5 bytes are unchanged. This is exactly the era-3 step-2a fix
	// already proven here for StateRoot/LogRoot. Gate:
	// TestCarrierHashDriftGuard's WITH-a-bond-reg cases.
	AnswerDigest *ports.Hash `cbor:"8,keyasint,omitempty"`
}

// v5PreimageBondRegs projects registrations onto their v5 PREIMAGE form: the heavy Answer is
// replaced by the committed AnswerDigest. It is a per-registration SHALLOW copy — the reduced
// copy the freeze manifest specified for Slashes was refuted partly for costing a deep copy of up
// to SlashesBytesCap on every hash; this one copies a slice header per reg and nils it.
// Returns nil for nil so the omitempty bytes are unchanged for a reg-free block.
func v5PreimageBondRegs(in []BondReg) []BondReg {
	if in == nil {
		return nil
	}
	out := make([]BondReg, len(in))
	for i, r := range in {
		r.Answer = nil
		out[i] = r
	}
	return out
}

// answerDigestOf returns sha256(answer) for a non-nil answer, or the zero hash when the
// registration carries no heavy proof. Used to derive the committed digest and to check it.
func answerDigestOf(answer []byte) ports.Hash { return sha256.Sum256(answer) }

// AnswerDigestOf is answerDigestOf for callers outside this package. A node relaying a
// registration by digest needs the same function the validity rule uses, or the two
// could disagree about which bytes a digest commits — and the substitution is only
// sound while they cannot.
func AnswerDigestOf(answer []byte) ports.Hash { return answerDigestOf(answer) }

// ValidatorID is the NodeID (hash of the public key) that a registration bonds.
func (r BondReg) ValidatorID() ports.NodeID { return sha256.Sum256(r.Validator) }

// signingBytes is the message a validator signs to claim a registration: the
// root, size, and fresh nonce, domain-separated. Binding the nonce stops a
// signature made for one position being replayed at another.
func (r BondReg) signingBytes(nonce uint64) []byte {
	b := make([]byte, 0, 32+len(r.Root)+8+8)
	b = append(b, []byte("silt/chain/bondreg/v1")...)
	b = append(b, r.Root[:]...)
	var sz [16]byte
	binary.BigEndian.PutUint64(sz[:8], uint64(r.Size))
	binary.BigEndian.PutUint64(sz[8:], nonce)
	b = append(b, sz[:]...)
	// Bind the committed domain (A axis) — but ONLY when set, so a domain-0 bond
	// signs the exact pre-A-axis message and every existing/genesis signature still
	// verifies (backward-compatible; no BlockVersion bump needed).
	if r.Domain != 0 {
		var d [8]byte
		binary.BigEndian.PutUint64(d[:], r.Domain)
		b = append(b, []byte("silt/chain/bondreg/domain/v1")...)
		b = append(b, d[:]...)
	}
	// Bind the readiness signal the same conditional way: a version-less reg
	// signs the exact pre-gate message (existing signatures verify unchanged), and
	// a signalling reg's Version cannot be flipped without breaking Sig.
	if r.Version != 0 {
		b = append(b, []byte("silt/chain/bondreg/version/v1")...)
		b = append(b, r.Version)
	}
	return b
}

var encMode cbor.EncMode

// encModeBuf is encMode's buffer-reusing twin (identical CanonicalEncOptions,
// so identical bytes — asserted by TestHashPooledBufferIdentity). Hash marshals
// a block's FULL body to hash it; on the cold-sync Reconcile path that is one
// multi-MB transient per decoded block, and the resulting O(fork-bytes) garbage
// burst is what crossed the 2 GB box's envelope in the field. MarshalToBuffer
// into a pooled buffer keeps the churn at ~one resident buffer.
var encModeBuf cbor.UserBufferEncMode

var hashBufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func init() {
	var err error
	encMode, err = cbor.CanonicalEncOptions().EncMode()
	if err != nil {
		panic(err)
	}
	encModeBuf, err = cbor.CanonicalEncOptions().UserBufferEncMode()
	if err != nil {
		panic(err)
	}
}

// Hash covers everything except signatures: height, ancestry, entries,
// proposer, and both takedown and undo records. Signing the hash therefore
// signs the block's entire content and its place in history.
func (b *Block) Hash() ports.Hash {
	// A pruned block's heavy body (BondReg.Answer) is gone, so its hash cannot be
	// recomputed — it carries the pre-prune value. Authenticity is established by
	// chain Prev-linkage to the trusted anchor + the Q2 gate (Reconcile), never by
	// this field alone. That linkage is the ONLY thing that authenticates a Pruned
	// value: where an independent hash exists (the child's Prev, the anchor) a forged
	// Pruned fails it, but a block that arrives with NO independent hash — the two
	// evidence blocks inside Slashes[i] — has nothing binding Pruned to its body, so
	// "the sigs are over the real hash" holds only for the digest the ACCUSER chose.
	// The equivocation path therefore never reads this short-circuit: it recomputes
	// from the body (bodyHash) and refuses pruned evidence outright.
	//
	// THE PRUNED FIELD IS A LINKAGE TOKEN, NOT A CONTENT COMMITMENT — the complementary
	// statement for the body fields Prune keeps. The attack is not forging Pruned. It is
	// KEEPING Pruned and the real
	// signatures while mutating the body: Hash returns b.Pruned unchanged, so every
	// signature still verifies. Prune (below) drops only BondReg.Answer — it KEEPS
	// LastCommit, StateRoot, Entries, Revocations, Slashes and the light BondReg fields,
	// and none of them is covered by Hash once the block is pruned. That is a
	// pre-existing property of era-3 pruning, which exists for build-immutable #8; the
	// era-4 carrier is simply the first TRANSITION input to ride it.
	//
	// THE INVARIANT THAT ACTUALLY HOLDS: a pruned block's integrity rests on
	// (i) the recompute chain to the first NON-pruned descendant — whose signed StateRoot IS
	// hash-covered and is recomputed over the (possibly rewritten) ancestor state — and
	// (ii) trustFloor, below which alone a pruned block is trusted (Reconcile). CONSEQUENTLY:
	// NO CONSENSUS DECISION MAY DEPEND ON RE-READING THE BODY OF A PRUNED BLOCK.
	//
	// THE CARRIER IS NOT PROTECTED BY ITS SIGNATURES — this is the third time this comment
	// has shipped a false safety claim. validateCarrier accepts an entry iff it is a genuine PhasePrecommit signature over
	// b.Prev, with no round constraint and no qualification screen. b.Prev is the
	// PARENT's hash, and collectQuorumSigs verified the parent's own published Atts at
	// PhasePrecommit over exactly that hash — so EVERY entry of the parent's Atts is a
	// valid carrier entry for the child, byte for byte, on every replica's disk and
	// served by MsgGetChain. ADDING carrier entries to a pruned block is therefore
	// exactly as free as DROPPING them: harvest the parent's Atts, rewrite LastCommit and
	// StateRoot, and Hash returns b.Pruned unchanged, so every signature still verifies
	// and validateCarrier ACCEPTS. No key is needed. The DESCENDANT CATCH (i) is the ONLY
	// defence, and its consequence is not a rejection of the history: under Reload's
	// longest-valid-prefix contract a node fed a rewritten pruned ancestor accepts it,
	// applies the forged seating, and then refuses the first non-pruned descendant on its
	// hash-covered StateRoot — a SILENT HEAD TRUNCATION at that descendant, with the
	// forged seat live in the replayed state (validatorsSeen, the maturity input).
	// TestPrunedCarrierRewriteIsCaughtOnlyByTheDescendant (pruned_block_test.go)
	// drives both sides; the underlying property is OPEN — bounded, not eliminated.
	if b.IsPruned() && b.Version < BlockVersionWitnessable {
		return b.Pruned // pre-v5 only: a v5 body always proves its own hash, token or not
	}
	if b.hashMemoSet {
		return b.hashMemo
	}
	b.hashMemo = b.bodyHash()
	b.hashMemoSet = true
	return b.hashMemo
}

// bodyHash is the content digest recomputed from the block body, ALWAYS: it never
// short-circuits to Pruned and never reads or writes hashMemo. It is the one hash
// function the equivocation path uses (CheckEquivocation for verification and
// FindEquivocations for candidate selection), because
// an equivocation proof's blocks arrive with no independent hash: reading Pruned would
// let the accuser choose the signed message (the I5 cross-height forgery), and reading
// the memo would let an in-process value carry a digest over content it no longer
// holds. Hash memoizes exactly this value for a non-pruned block.
//
// StateRoot/LogRoot are folded in so attesters sign the era-3 committed roots. For an
// era-2 block both are zero and omitempty omits them, so the marshalled body — and thus
// the hash — is byte-identical to pre-2a (the compat property, see the field doc).
//
// LastCommit is folded in for the SAME reason one era up: the era-4 carrier is a TRANSITION
// input (it writes validatorsSeen), so it must be covered by the signature the attesters
// give — that coverage is the whole point of folding it in. A nil carrier is omitted by omitempty,
// so every pre-carrier block's hash bytes are unchanged. The literal below MUST name BOTH
// open-era additive fields (IssuerKeys, LastCommit): TestHashLiteralPinsEveryHashCoveredField
// (hash_literal_pin_test.go) is RED if either is dropped.
// ErrUnverifiableHash: a block marked pruned declares its hash rather than proving it.
var ErrUnverifiableHash = errors.New("chain: the block is marked pruned, so its hash is declared, not computed")

// VerifiedHash is the hash a block's own body computes, for a block that arrives with no
// independent hash to check it against (a genesis a peer served, a head a light client was
// served). Hash returns a pruned block's DECLARED Pruned value, which a server can set to anything;
// here a pruned block is refused instead. v5 blocks never set Pruned, so this refuses no honest v5
// block; an honest genesis is never pruned (PruneBelowHorizon keeps it whole).
func (b *Block) VerifiedHash() (ports.Hash, error) {
	if b.IsPruned() {
		return ports.Hash{}, ErrUnverifiableHash
	}
	return b.bodyHash(), nil
}

func (b *Block) bodyHash() ports.Hash {
	// The preimage is VERSION-DEPENDENT from era-4 on. Two literals, and the gate that
	// polices them judges EACH ONE separately (TestHashLiteralPinsEveryHashCoveredField): it used
	// to union them, which would have let a field folded here and dropped there read as covered
	// in both. Every non-excluded Block field must appear in BOTH literals.
	var unsigned Block
	if b.Version >= BlockVersionWitnessable {
		lc, lcDigest := carrierPreimage(b.LastCommit, b.LastCommitSigsDigest)
		// v5: the heavy payloads are committed by DIGEST, not by value. That is what lets a
		// PRUNED v5 block recompute its own hash from what it retains — the whole purchase.
		// Answer is replaced by AnswerDigest per registration; Slashes by the single
		// SlashesDigest. Both digests are the STORED fields, and validity requires each to equal
		// sha256 of its content — so coverage of Answer/Slashes on v5 is TRANSITIVE through that
		// rule, not direct. Mutating either makes the block INVALID rather than differently
		// hashed, which is the property the era-aware runtime pin encodes.
		unsigned = Block{Version: b.Version, Height: b.Height, Prev: b.Prev, Entries: b.Entries, Proposer: b.Proposer, Revocations: b.Revocations, Unrevocations: b.Unrevocations, BondRegs: v5PreimageBondRegs(b.BondRegs), Slashes: nil, SlashesDigest: b.SlashesDigest, Params: b.Params, StateRoot: b.StateRoot, LogRoot: b.LogRoot, IssuerKeys: b.IssuerKeys, LastCommit: lc, LastCommitSigsDigest: lcDigest, Advisory: b.Advisory, TakedownAuths: b.TakedownAuths, BondInits: v5PreimageBondInits(b.BondInits), Reveal: b.Reveal, OnionTip: b.OnionTip, Timestamp: b.Timestamp, PublishKeys: b.PublishKeys}
	} else {
		// pre-v5: BYTE-IDENTICAL to before the digests landed. AnswerDigest and SlashesDigest are POINTERS and
		// are nil on every pre-v5 block (validity refuses a pre-v5 block that carries either), so
		// omitempty omits them and no committed v2/v4 hash moves. That is the frozen-format
		// immutable, and TestCarrierHashDriftGuard's WITH-a-bond-reg cases are what hold it.
		unsigned = Block{Version: b.Version, Height: b.Height, Prev: b.Prev, Entries: b.Entries, Proposer: b.Proposer, Revocations: b.Revocations, Unrevocations: b.Unrevocations, BondRegs: b.BondRegs, Slashes: b.Slashes, SlashesDigest: b.SlashesDigest, Params: b.Params, StateRoot: b.StateRoot, LogRoot: b.LogRoot, IssuerKeys: b.IssuerKeys, LastCommit: b.LastCommit, LastCommitSigsDigest: b.LastCommitSigsDigest, Advisory: b.Advisory, TakedownAuths: b.TakedownAuths, BondInits: b.BondInits, Reveal: b.Reveal, OnionTip: b.OnionTip, Timestamp: b.Timestamp, PublishKeys: b.PublishKeys}
	}
	buf := hashBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if err := encModeBuf.MarshalToBuffer(&unsigned, buf); err != nil {
		panic(err) // canonical encoding of our own struct cannot fail
	}
	blockHashComputes.Add(1)
	h := sha256.Sum256(buf.Bytes())
	hashBufPool.Put(buf)
	return h
}

// blockHashComputes counts actual (non-memoized) Hash computations — the
// deterministic oracle for the hash-work bound (a wall-clock assertion
// would be flaky; the WORK count is what the memo bounds). Atomic only so a
// concurrent test cannot trip the race detector; the node loop is
// single-threaded.
var blockHashComputes atomic.Uint64

// IsPruned reports whether this block has been payload-selectively pruned — its heavy
// BondReg.Answer proofs dropped and its pre-prune Hash stored in Pruned.
func (b *Block) IsPruned() bool { return b.Pruned != (ports.Hash{}) }

// HeavyProofsShed reports whether this block COMMITTED space-time proofs it no longer CARRIES.
//
// ONE SIGNAL, ONE JOB (build-immutable #3). Before the digests landed, `Pruned` served two
// masters and nobody had to notice: it meant BOTH "this block's identity is declared, not
// recomputable" AND "this block's heavy bond proofs are gone, so bond verification cannot be
// re-run". Those are different facts, and the digests change only the first — a pruned v5 block
// reproduces its own hash, so it is not `IsPruned`. Retiring `Pruned` for v5 without splitting
// the signal would therefore silently stop the SECOND fact from firing, and the trust-floor
// refusal that rests on it (ErrPrunedAboveHorizon) would quietly stop protecting v5 blocks.
//
// That is the disqualifying widening the delta review named in advance:
// *identity != bond possession, trustFloor stays.* This predicate is the "bond possession" half.
//
// A registration has shed its proof when it carries no Answer but commits a digest of one. A
// registration that never had an Answer commits answerDigestOf(nil) and has shed nothing.
func (b *Block) HeavyProofsShed() bool {
	if b.IsPruned() {
		return true // pre-v5: the declared token is the only signal there is
	}
	empty := answerDigestOf(nil)
	for i := range b.BondRegs {
		r := &b.BondRegs[i]
		if r.Answer == nil && r.AnswerDigest != nil && *r.AnswerDigest != empty {
			return true
		}
	}
	for i := range b.BondInits {
		if e := &b.BondInits[i]; len(e.Proof) == 0 && e.ProofHash != (ports.Hash{}) {
			return true // a layer proof shed to its digest (bondinit.go)
		}
	}
	return false
}

// Prune returns a payload-selective pruned copy of a FULL block: the heavy space-time
// proofs (BondReg.Answer, ~120 KB each at the bond floor) are dropped and the pre-prune hash is stored, so
// the block still hash-links and still carries its consensus signatures while shedding
// what OOMs a small box (build-immutable #8). A pruned block is NOT equivocation
// evidence: its body no longer reproduces its hash, so CheckEquivocation refuses it — a
// double-sign whose evidence blocks have both been pruned is unslashable (held in
// tension; bounded to below the prune floor, where ErrPreFinalityReorg already forbids
// adoption). Note that Prune does NOT recurse into Slashes: evidence bodies embedded in
// a committed block stay resident forever, which is why SlashesBytesCap bounds that
// slot. The header, signatures, and the light BondReg fields the STATE paths read
// (Validator/Root/Size/Sig/Domain) are kept. Call ONLY on a finalized block strictly
// below the retention horizon — the caller enforces that gate. Idempotent.
func (b Block) Prune() Block {
	// Idempotence keys on BOND POSSESSION, not the declared token: a pruned v5 block sets
	// no `Pruned`, so IsPruned would say "not pruned" and this would re-run on every
	// call.
	if b.HeavyProofsShed() {
		return b
	}
	h := b.Hash() // over the FULL body, before dropping anything
	out := b
	if len(b.BondRegs) > 0 {
		out.BondRegs = make([]BondReg, len(b.BondRegs))
		for i, r := range b.BondRegs {
			r.Answer = nil // drop the heavy proof; keep the light fields (AnswerDigest included)
			out.BondRegs[i] = r
		}
	}
	if len(b.BondInits) > 0 {
		out.BondInits = make([]BondInit, len(b.BondInits))
		for i, e := range b.BondInits {
			if len(e.Proof) > 0 { // shed a layer proof to its digest, which the preimage folds
				e.ProofHash = sha256.Sum256(e.Proof)
				e.Proof = nil
			}
			out.BondInits[i] = e
		}
	}
	if b.Version >= BlockVersionWitnessable {
		// THIS IS THE PURCHASE. A v5 block's preimage already folds AnswerDigest in place
		// of Answer, and AnswerDigest survives the prune above, so the pruned body STILL
		// reproduces its own hash. `Pruned` is therefore not set, and is retired for v5.
		//
		// What that buys, stated as the defect it closes: on pre-v5, Hash
		// short-circuits to the declared b.Pruned, so once a block is pruned NONE of
		// its retained body — LastCommit, StateRoot, Entries, Revocations, Slashes —
		// is hash-covered, and an attacker who KEEPS Pruned and the real signatures
		// while mutating the body passes every signature check. See Block.Hash's
		// comment, which records that this safety claim has shipped false three
		// times. Here the retained body is self-covering, so the violation is
		// impossible rather than merely absent.
		//
		// Gate: this gate asserts out.Hash == h with no Pruned set, and that
		// mutating the pruned body moves the hash — the two halves of
		// "self-covering".
		return out
	}
	out.Pruned = h
	return out
}

// hasHeavyBondProof reports whether any of the block's bond registrations still carries
// its heavy space-time Answer (the payload the retention prune sheds) — so an
// entry-only or already-pruned block is skipped rather than needlessly marked pruned.
// CarriesHeavyProofs reports whether b still carries a heavy bond proof that a
// prune would shed.
func (b *Block) CarriesHeavyProofs() bool { return b.hasHeavyBondProof() }

func (b *Block) hasHeavyBondProof() bool {
	for i := range b.BondRegs {
		if b.BondRegs[i].Answer != nil {
			return true
		}
	}
	for i := range b.BondInits {
		if len(b.BondInits[i].Proof) > 0 {
			return true
		}
	}
	return false
}

// ProposerID is the proposer's NodeID: the hash of its key (M10).
func (b *Block) ProposerID() ports.NodeID { return sha256.Sum256(b.Proposer) }

// AttesterID is the signer's NodeID: the Signer it names, or the hash of its inline key.
func (a Attestation) AttesterID() ports.NodeID {
	if a.Signer != nil && len(a.PubKey) == 0 {
		return *a.Signer
	}
	return sha256.Sum256(a.PubKey)
}

// Sign fills in the proposer key and signature. Setting Proposer mutates
// hashed content, so the memo is invalidated first — Sign must never sign a
// stale hash.
func Sign(b *Block, priv *hybridsig.PrivateKey) {
	b.Proposer = append([]byte(nil), priv.Public()...)
	b.hashMemoSet = false
	h := b.Hash()
	b.ProposerSig = priv.Sign(BlockSigDomain, h[:])
}

// Attest produces a validator's era-1 (legacy, bare-hash) attestation for b.
// Era-2 consensus uses AttestAt with an explicit round and phase.
func Attest(b *Block, priv *hybridsig.PrivateKey) Attestation {
	h := b.Hash()
	return Attestation{
		PubKey: append([]byte(nil), priv.Public()...),
		Sig:    priv.Sign(VoteSigDomain, h[:]),
	}
}

// consensusSigBytes is the era-2 signed payload: domain tag ‖ phase ‖ round ‖
// block hash. The phase byte means a prepare can never be replayed as a
// precommit; the round means a signature at one round can never complete a
// quorum at another (schedule S1); the height rides inside the hash. The
// domain tag keeps these signatures disjoint from every other signature an
// identity key ever makes.
//
// FROZEN. Every committed era-1/era-2/era-3 signature was made over these bytes, and committed
// history is never re-interpreted, so this function and its domain constant may never change.
// era-4 adds consensusSigBytesV5 BESIDE it; it does not edit this one.
func consensusSigBytes(phase uint8, round uint64, h ports.Hash) []byte {
	buf := make([]byte, 0, len(consensusSigDomain)+1+8+len(h))
	buf = append(buf, consensusSigDomain...)
	buf = append(buf, phase)
	var r [8]byte
	binary.LittleEndian.PutUint64(r[:], round)
	buf = append(buf, r[:]...)
	buf = append(buf, h[:]...)
	return buf
}

const consensusSigDomain = "silt/consensus/v2\x00"

// consensusSigDomainV5 is the era-4 consensus-signature domain tag. The SAME LENGTH as the
// era-2 tag, so the two layouts stay field-aligned; different BYTES, so a v5-form signature can
// never be read as a v2 one even if the two preimages were ever to reach the same length.
const consensusSigDomainV5 = "silt/consensus/v5\x00"

// consensusSigPreimageV5Len is the exact width of every consensusSigBytesV5 output.
// Load-bearing for the junk-leaf re-pricing, so it is MEASURED, never quoted from a derivation
// (silt-derive-then-drive): TestMeasureThePreimageAndTheEvidenceMaterial prints and pins it.
const consensusSigPreimageV5Len = len(consensusSigDomainV5) + len(ports.Hash{}) + 1 + 8 + 8 + len(ports.Hash{})

// consensusSigBytesV5 is the ERA-4 signed payload:
//
//	offset 0 18 "silt/consensus/v5\x00" domain tag
//	offset 18 32 chainID the genesis block's Hash — NETWORK IDENTITY
//	offset 50 1 phase PhasePrepareV5 | PhasePrecommitV5
//	offset 51 8 height little-endian THE FIELD — what this change buys
//	offset 59 8 round little-endian
//	offset 67 32 h the attested block hash
//
// WHY HEIGHT. The era-2 preimage binds (round, phase) and lets the height ride "inside the
// hash". That indirection is exactly what Block.Pruned severed: the accuser supplied the height
// from OUTSIDE the signed message, so two genuine signatures at two DIFFERENT heights could be
// re-labelled as one double-sign and evict an honest validator (I5 — CheckEquivocation's
// comment says the height check "is sound only because the signed message is a digest OVER the
// declared Height"). This is the SECOND occurrence of the watermark defect — the same (height,
// round, step) schema family, the same dropped field, and the dropped field is again the thing
// that broke rule 6. With the height declared INSIDE the message the forgery has no expression:
// at most one of the two signatures verifies at one declared height. Driven by
// TestDeclaredHeightMustBindTheSignature.
//
// WHY THE CHAIN ID, AND WHY A DOMAIN TAG IS NOT ONE. consensusSigDomain separates message KINDS,
// not NETWORKS — it is the same constant on every silt network that has ever existed, and the
// genesis moved on 2026-09-07, so two exist. Without this field, one identity key honestly
// precommitting at the same (h, r) on two networks yields a VALID equivocation proof on EITHER:
// validateSlashes performs no chain-membership check and apply evicts permanently. CometBFT's
// CanonicalVote carries ChainID; Ethereum's compute_fork_data_root names the purpose verbatim
// ("to avoid collisions across forks/chains"). Driven by
// TestCrossChainHonestSignaturesAreNotEvidence.
//
// NO LENGTH PREFIX, AND THE STANDING CONSTRAINT THAT COMES WITH IT. CometBFT length-delimits its
// sign-bytes because protobuf is variable-length and self-describing. This is a concatenation of
// FIXED-WIDTH fields, so the map (chainID, phase, height, round, h) → bytes is injective by
// construction and no field-boundary confusion is possible. EVERY FIELD EVER ADDED TO THIS
// PREIMAGE MUST BE FIXED-WIDTH, or the layout needs a length prefix from that day forward.
//
// A ZERO chainID IS NOT A CHAIN. verifyAtt refuses the v5 forms outright under a zero chain id
// rather than verifying under "network zero", so a forgotten or un-populated scope is a
// refusal, never an acceptance — the same discipline that makes NoWitness the zero of
// Availability and makes the zero Budget stall (stateview_v5.go).
func consensusSigBytesV5(chainID ports.Hash, phase uint8, height, round uint64, h ports.Hash) []byte {
	buf := make([]byte, 0, consensusSigPreimageV5Len)
	buf = append(buf, consensusSigDomainV5...)
	buf = append(buf, chainID[:]...)
	buf = append(buf, phase)
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], height)
	buf = append(buf, n[:]...)
	binary.LittleEndian.PutUint64(n[:], round)
	buf = append(buf, n[:]...)
	buf = append(buf, h[:]...)
	return buf
}

// attScope is the era-4 binding one consensus signature is verified under: WHICH NETWORK and
// WHICH HEIGHT.
//
// It is a struct and not two positional arguments because ChainID and the attested block hash
// are both ports.Hash. Across nine call sites a positional swap of two identically-typed
// 32-byte values is a silent wrong-verdict with no compiler complaint — the family. Named
// fields make the swap impossible instead of making it a gate's job.
//
// Both fields are IGNORED by the era-1 and era-2 arms of verifyAtt, whose preimages do not carry
// them. They are load-bearing only for PhasePrepareV5 / PhasePrecommitV5.
type attScope struct {
	// ChainID is the genesis block's Hash — the VERIFIER'S OWN, never a field of the
	// block under judgement and never a driver's parameter.
	ChainID ports.Hash
	// Height is the height of the block being ATTESTED. It is READ from that block wherever it
	// is in scope, and DERIVED as b.Height-1 at the one site that holds only the child
	// (validateCarrier, which verifies over b.Prev) — sound under P1 parent binding and a strict
	// NARROWING there, because a mis-declared height makes genuine entries fail and can never
	// make a forged one pass.
	Height uint64
}

// AttestAt produces a validator's phase/round-scoped consensus signature for b, in the FORM
// b's own era demands.
//
// `step` is the CANONICAL step (PhasePrepare / PhasePrecommit); AttPhase maps it to the wire
// phase for b.Version. A caller therefore never picks an era form, and the durable watermark it
// records alongside this call stays on the frozen {0,1,2} alphabet (T-STEP-VS-FORM).
//
// THE PRODUCER KEYS ON b.Version; THE VERIFIER KEYS ON a.Phase (T-ERA-DISPATCH). The producer
// holds the block it is signing, so that version is available and authoritative. A verifier
// often does not — validateCarrier verifies the PARENT's precommits while holding only the child
// — so the era must be recoverable from the object that CARRIES the signature. Keying a verifier
// on the CONTAINING block's version is a permanent liveness wedge at exactly the first v5
// height, driven RED by TestEra4BoundaryCarrierIsNotAWedge.
//
// chainID is ignored for a sub-v5 block. For a v5 block it must be the signer's own chain id;
// signing under the zero hash mints a signature no verifier will accept.
func AttestAt(b *Block, priv *hybridsig.PrivateKey, round uint64, step uint8, chainID ports.Hash) Attestation {
	phase := AttPhase(b.Version, step)
	h := b.Hash()
	msg := consensusSigBytes(phase, round, h)
	if phase == PhasePrepareV5 || phase == PhasePrecommitV5 {
		msg = consensusSigBytesV5(chainID, phase, b.Height, round, h)
	}
	return Attestation{
		PubKey: append([]byte(nil), priv.Public()...),
		Sig:    priv.Sign(VoteSigDomain, msg),
		Round:  round,
		Phase:  phase,
	}
}

// verifyAtt verifies one attestation against h under ITS OWN declared era — the ONE dispatcher,
// extended, never a parallel path:
//
//	PhaseLegacy the era-1 bare hash, round 0 only
//	PhasePrepare, PhasePrecommit the era-2 payload at the declared (round, phase)
//	PhasePrepareV5, PhasePrecommitV5 the era-4 payload, additionally binding s.ChainID and
//	 s.Height
//
// The caller enforces WHICH phase/round it will accept — this only answers "is the signature
// genuine for what it claims to be".
//
// s is the VERIFIER'S OWN scope, never the block author's. A zero s.ChainID refuses every v5
// form outright: an un-populated scope must be a refusal, not a verification against network
// zero.
func verifyAtt(a Attestation, s attScope, h ports.Hash) bool {
	// A pre-v5 phase may carry its era's bare Ed25519 form (legacyEd); a v5 phase is hybrid only.
	ed := legacyPhase(a.Phase) && legacyEd(0, a.PubKey, a.Sig)
	if !ed && len(a.PubKey) != hybridsig.PublicKeySize {
		return false
	}
	switch a.Phase {
	case PhaseLegacy:
		if ed {
			return a.Round == 0 && ed25519.Verify(a.PubKey, h[:], a.Sig)
		}
		return a.Round == 0 && hybridsig.Verify(a.PubKey, VoteSigDomain, h[:], a.Sig)
	case PhasePrepare, PhasePrecommit:
		if ed {
			return ed25519.Verify(a.PubKey, consensusSigBytes(a.Phase, a.Round, h), a.Sig)
		}
		return hybridsig.Verify(a.PubKey, VoteSigDomain, consensusSigBytes(a.Phase, a.Round, h), a.Sig)
	case PhasePrepareV5, PhasePrecommitV5:
		if s.ChainID == (ports.Hash{}) {
			return false // a zero chain id is not a chain
		}
		return hybridsig.Verify(a.PubKey, VoteSigDomain, consensusSigBytesV5(s.ChainID, a.Phase, s.Height, a.Round, h), a.Sig)
	default:
		return false
	}
}

func Encode(b *Block) []byte {
	raw, err := encMode.Marshal(b)
	if err != nil {
		panic(err)
	}
	return raw
}

// versionSupported: v1 (legacy single-phase), v2, v3, v4 (era-3 committed state root), and
// v5 (era-4 witnessable transitions) all decode; each validates under ITS OWN era's rules
// (era-gated in ValidateCommit / VerifyEquivocation) — committed history is never
// re-interpreted. The ceiling is BlockVersionWitnessable: a v5 block is accepted at decode
// AND, in the SAME release (PREDICATE-FIRST), is subject to the era-4
// validity rules — the v5 committed-root predicate (validateEra3Roots recomputes via
// StateRootForVersion(5)) and the RegCap per-block BondReg count cap (validateBondRegs).
// Widening the decode ceiling atomically with the predicate closes the era-3 interim window
// (a version decode-accepted before its validity rule existed). A version BEYOND 5 is
// refused loudly with ErrBlockVersion — the hard-fork guard: a block from a not-yet-known
// era is never silently mis-validated.
func versionSupported(v uint64) bool { return v >= 1 && v <= BlockVersionWitnessable }

// DecodeIngress decodes a block a PEER handed this node, refusing one marked pruned. A pruned
// block's Hash is declared, not computed (Block.Hash), so a proposal, lock, commit or bundle
// request carrying one could pair a real hash with a body of the sender's choosing. Nothing honest
// is refused: v5 blocks never set Pruned, and shed blocks travel only on the sync path, where the
// trust floor judges them (ErrPrunedAboveHorizon). Decode stays the store's reader, since a node's own
// pruned blocks are trusted by linkage.
func DecodeIngress(raw []byte) (*Block, error) {
	b, err := Decode(raw)
	if err != nil {
		return nil, err
	}
	if b.IsPruned() {
		return nil, fmt.Errorf("chain: decode block at height %d: %w", b.Height, ErrUnverifiableHash)
	}
	return b, nil
}

func Decode(raw []byte) (*Block, error) {
	var b Block
	if err := cbor.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("chain: decode block: %w", err)
	}
	if !versionSupported(b.Version) {
		return nil, &VersionError{Index: -1, Height: b.Height, Got: b.Version}
	}
	return &b, nil
}

// VersionError is a block whose format version this build does not validate. It
// matches ErrBlockVersion under errors.Is, and errors.As recovers the version and
// the height the block claims, so a node can say what it refused and why. The
// height is the sender's claim: a format this build cannot read is a format whose
// other fields it has no grounds to trust either.
type VersionError struct {
	Index  int    // position in a decoded batch, or -1 for a single block
	Height uint64 // the height the refused block claims
	Got    uint64 // its format version
}

func (e *VersionError) Error() string {
	if e.Index < 0 {
		return fmt.Sprintf("%v: got %d, want 1..%d", ErrBlockVersion, e.Got, BlockVersionWitnessable)
	}
	return fmt.Sprintf("%v: block %d got %d, want 1..%d", ErrBlockVersion, e.Index, e.Got, BlockVersionWitnessable)
}

func (e *VersionError) Unwrap() error { return ErrBlockVersion }

// Newer reports whether the block is from an era after this build's: the network
// has moved on and this binary must be upgraded by its operator. Otherwise the
// block predates the versioned formats.
func (e *VersionError) Newer() bool { return e.Got > BlockVersionWitnessable }

func EncodeBlocks(bs []Block) []byte {
	raw, err := encMode.Marshal(bs)
	if err != nil {
		panic(err)
	}
	return raw
}

// EncodeBlocksUpTo encodes the longest PREFIX of bs whose CBOR encoding fits within
// maxBytes, always at least ONE block (a lone oversized block still moves — never
// stall). It sizes blocks one at a time and stops early, so it never marshals more
// than the returned window — the point is to bound the chain-SERVE buffer (a node
// serving its whole chain into one buffer was the 144 MB `EncodeBlocks` OOM
// driver), NOT to marshal the full chain. A syncing peer requests successive
// windows (Height:0, then last+1, …) until it reaches the server's head; Reconcile
// validates the reassembled linkage, so a windowed fetch cannot corrupt the chain.
// maxBytes <= 0 means unbounded (the legacy whole-chain encode, for callers/tests
// that want it).
func EncodeBlocksUpTo(bs []Block, maxBytes int) []byte {
	if maxBytes <= 0 || len(bs) == 0 {
		return EncodeBlocks(bs)
	}
	total := 3 // approx CBOR array-header framing
	k := 0
	for k < len(bs) {
		one, err := encMode.Marshal(bs[k])
		if err != nil {
			panic(err)
		}
		if k > 0 && total+len(one) > maxBytes {
			break // adding this block would exceed the window; send [0,k)
		}
		total += len(one)
		k++
	}
	return EncodeBlocks(bs[:k])
}

func DecodeBlocks(raw []byte) ([]Block, error) {
	var bs []Block
	if err := cbor.Unmarshal(raw, &bs); err != nil {
		return nil, fmt.Errorf("chain: decode blocks: %w", err)
	}
	for i := range bs {
		if !versionSupported(bs[i].Version) {
			return nil, &VersionError{Index: i, Height: bs[i].Height, Got: bs[i].Version}
		}
	}
	return bs, nil
}

var (
	ErrLowReputation      = errors.New("chain: reputation below threshold")
	ErrNoQuorum           = errors.New("chain: insufficient valid attestations")
	ErrNoQuorumWeight     = errors.New("chain: mature-epoch commit lacks the frozen-weight super-majority (>⅔ of epoch bonded weight)")
	ErrRegGate            = errors.New("chain: bond registration violates the active reg-inclusion rate bound (the R-rule — slashed identity, or re-registered within R of its last committed reg)")
	ErrBadSignature       = errors.New("chain: bad signature")
	ErrWrongParent        = errors.New("chain: block does not extend the local head")
	ErrDupRoot            = errors.New("chain: root already registered")
	ErrUseConsensus       = errors.New("chain: replica is read-only; entries are committed via consensus")
	ErrAnchorRequired     = errors.New("chain: immature network requires anchor attestations (training wheels)")
	ErrDeMatureQuorum     = errors.New("chain: de-matured network requires a real-bond super-quorum (≥⅔ of live bonded weight)")
	ErrPreCheckpointReorg = errors.New("chain: fork rewrites history at or before the weak-subjectivity checkpoint (long-range reorg refused)")
	ErrPreFinalityReorg   = errors.New("chain: fork would revert a finalized (super-quorum-committed) objective block (BFT finality gate — reorg refused; prefer stall to reorg, D-1,  §3)")
	ErrTokenRequired      = errors.New("chain: entry has no publish token (required)")
	ErrTokenSpent         = errors.New("chain: publish token serial already spent (double-spend)")
	ErrBlockVersion       = errors.New("chain: unsupported block version")
	ErrRegCapExceeded     = errors.New("chain: era-4 (v5) block exceeds RegCap — too many BondRegs (per-block TOTAL count, fresh + renewal, after same-id fold; bounds the TTL due-bucket witness read-set)")
	ErrProposerPrepare    = errors.New("chain: era-2 commit lacks the proposer's round-scoped prepare (the authorship vote that makes a double-proposal attributable — /I5)")
	ErrPublisherEntry     = errors.New("chain: entry carries a durable Publisher (records permanent linkage; publish unlinkably or run an explicitly trusted deployment)")
	ErrEmptyFork          = errors.New("chain: cannot reconcile an empty fork")
	ErrNoGenesis          = errors.New("chain: local replica has no genesis to anchor a reconcile")
	ErrForeignGenesis     = errors.New("chain: fork does not share our genesis (refusing to swap chains)")
	// ErrRevokeUnknownRoot rejects a takedown that names a root the chain
	// has never committed. Without this a quorum could revoke a
	// competitor's unpublished hash, or a hash that never existed —
	// arbitrary censorship of content that isn't on the ledger. A
	// revocation must point at a real prior publication record.
	ErrRevokeUnknownRoot = errors.New("chain: revocation names a root never published on this chain")
	// ErrUnrevokeNotRevoked rejects an un-revoke of a root that is not
	// currently revoked — the reversibility record only clears a live takedown.
	ErrUnrevokeNotRevoked = errors.New("chain: un-revocation names a root that is not currently revoked")
	// ErrBadBondReg rejects an on-chain bond registration whose validator
	// signature or space-time proof does not verify (objective fork-choice, F6):
	// a forged registration cannot buy objective weight.
	ErrBadBondReg = errors.New("chain: invalid on-chain bond registration")

	// ErrSharedRootInBlock rejects a block that carries two bond registrations
	// from DISTINCT validator IDs on the SAME root (a CONSENSUS RULE).
	// apply's per-root dedup resolves such a collision by intra-block SLICE
	// ORDER (chain.go), so two honest replicas applying the
	// identical block in a different BondReg order commit a different
	// bonded/bondRootOwner state — an order-dependent commit the era-3 SMT
	// root cannot tolerate. The validity layer rejects the collision so it can
	// never commit. Runs UNCONDITIONALLY (not behind regGateActive); a
	// validator re-registering its OWN root (same ID) is NOT a collision
	// (renew/resize is legal, F1). Dedup is on (root × distinct-ID), never on
	// root alone.
	ErrSharedRootInBlock = errors.New("chain: block carries two bond registrations from distinct identities on the same root (order-dependent commit — refused)")

	// ErrPrunedAboveHorizon rejects a payload-pruned (Answer-less) block
	// presented at or above the node's OWN trust floor (max WS-checkpoint /
	// rolling retention horizon). A pruned block cannot have its space-time
	// proof re-verified, so trusting one at/above the finalized anchor would let
	// a peer strip Answer to skip verification and forge standing — a C1
	// (no-discount) break. Trusted only strictly below the floor, where finality
	// already makes the reg irreversible.
	ErrPrunedAboveHorizon = errors.New("chain: pruned block at/above the node's trust floor (would skip space-time verification — refused)")

	// ErrMalformedPruned rejects a block marked pruned (Pruned set) that still
	// carries a BondReg.Answer — a full block cannot smuggle a forged stored-hash
	// past the Q2 skip. The two are mutually exclusive by construction (Prune drops
	// every Answer); a hybrid is hand-crafted and refused (decode-invariant belt).
	ErrMalformedPruned = errors.New("chain: block is marked pruned but carries a BondReg.Answer (malformed)")
	// ErrPrunedEvidence rejects an equivocation proof whose evidence block is pruned
	// (F2-EVIDENCE-RECOMPUTE): a pruned body cannot reproduce its hash, so nothing
	// binds the declared Height to the signed message and the accuser could pick the
	// digest. Refused loudly and by name (S5) so a gate can tell "the rule fired"
	// from "the fixture was degenerate". Always wrapped under ErrBadSlash on the
	// write path.
	ErrPrunedEvidence = errors.New("chain: equivocation evidence block is pruned — its body cannot reproduce its hash, so it binds no height and is not evidence (F2-EVIDENCE-RECOMPUTE)")
	// ErrNotEquivocation is CheckEquivocation's generic refusal for the honest
	// exemptions (sequential heights, same block twice, mixed eras, no shared slot, no
	// verifying signature) — the cases VerifyEquivocation has always returned false for.
	ErrNotEquivocation = errors.New("chain: equivocation proof does not prove a double-sign")
	// ErrSlashesBytesCapExceeded rejects a block whose canonically-encoded Slashes
	// field exceeds SlashesBytesCap; an at-cap block is accepted.
	ErrSlashesBytesCapExceeded = errors.New("chain: block exceeds SlashesBytesCap — encoded Slashes bytes over the per-block ceiling (an immutable-#8 resource ceiling on the honest axis; the evidence-size completeness bound on the other)")
	// ErrBadSlash rejects an on-chain equivocation record that is not a valid,
	// self-verifying double-sign proof — so a forged slash cannot evict an honest
	// validator (F2; forged-slash griefing stays denied).
	ErrBadSlash = errors.New("chain: invalid equivocation slash proof")
	// ErrGenesisTakedown rejects a genesis block carrying revocation/un-revocation
	// records — a genesis has no prior history to check a takedown against, so
	// allowing one would be a pre-emptive takedown of never-published content (F3).
	ErrGenesisTakedown = errors.New("chain: genesis must not carry takedowns (pre-emptive revocation forbidden)")
)

// Chain is a validator's replica plus the rules for growing it.
type Chain struct {
	cfg     Config
	rep     func(ports.NodeID) int64
	blocks  blockVec
	byRoot  pmap[ports.Hash, ports.Entry]
	revoked map[ports.Hash]bool
	// revLog is the CT-style transparency log (core/translog): every honored
	// revocation and un-revocation is appended as an event, in commit order, so a
	// takedown can be PROVEN recorded (inclusion) and history can't be silently
	// rewritten (consistency). A pure, deterministic function of the committed
	// blocks — rebuilt identically on replay — so it needs no separate persistence.
	revLog *translog.Log
	// validatorsSeen is the set of distinct qualified attesters that have
	// ever committed a block — the monotonic decentralization signal the
	// training wheels shed on (see Mature).
	validatorsSeen map[ports.NodeID]bool
	// everMature is the ONE-WAY MATURITY LATCH: true once Mature has
	// held at ANY committed height. The launch anchors are load-bearing
	// only while this is FALSE, so once a network is first decentralized
	// the zero-bond anchors NEVER become load-bearing again — the one-way
	// ratchet immutable #3 promises. Like validatorsSeen/bonded it is a
	// pure, monotonic function of the committed block sequence (latched in
	// apply, re-derived on Reload, carried across a reorg by adopt), so
	// every replica agrees on it as a CONSENSUS fact. It is never reset.
	// The old code gated anchors on the LIVE Mature, which re-armed the
	// wheels whenever concentration rose — even from one honest whale
	// growing REAL bond — handing a zero-bond anchor permanent power, or
	// halting the chain if the anchors were gone. De-maturation liveness
	// AFTER the latch is carried by the real-bond super-quorum fallback
	// (RequiredQuorum), never by re-arming anchors. See.
	everMature bool
	// Publisher-privacy publish tokens (F1): when cfg.TokenQuorum > 0 every entry
	// must carry a PublishToken blind-signed by that many distinct qualified
	// validators (issuer keys from issuerKey), and spent records each serial so
	// it can be spent only once (double-spend rejected chain-wide).
	issuerKey func(ports.NodeID) *rsa.PublicKey
	spent     pmap[string, struct{}]
	// bonded is the OBJECTIVE validator set for fork-choice (F6): NodeID → the
	// bonded size from its latest on-chain BondReg. A pure function of the blocks,
	// so every replica computes it identically — which is the whole point.
	// Populated only when Config.MinBond > 0. verifyBond re-checks a registration's
	// space-time proof (injected so core/chain stays decoupled from core/bond).
	bonded     map[ports.NodeID]int64
	verifyBond func(pk []byte, root ports.Hash, size int64, nonce uint64, answer []byte) bool
	// verifyLayer and verifyPossession are the stacked-plot (v6) checks (SetStackedVerifiers).
	verifyLayer      func(pk []byte, size int64, layers int, attempt uint64, layer int, root, below, chal ports.Hash, k int, proof []byte) bool
	verifyPossession func(root ports.Hash, size int64, nonce uint64, answer []byte) bool
	// bondRootOwner enforces, in the OBJECTIVE set, the same per-root dedup
	// the credit ledger has (credit.rootOwner): a bond Root builds standing
	// for AT MOST ONE identity, so a colluding operator pointing N identities
	// at one shared plot earns one bond's standing, not N. The space-time
	// proof is not identity-bound, so without this a single plot's answer
	// would verify — and be credited — for every identity that copies it.
	bondRootOwner map[ports.Hash]ports.NodeID
	// bondRootProven records whether a root's current owner claimed it with a
	// VERIFIED space-time proof (a height>0 registration, gated by
	// validateBondRegs) rather than a mere DECLARED genesis registration
	// (applied without a proof). A proof of possession displaces a declaration,
	// so a malicious genesis cannot pre-squat an honest validator's real plot
	// root and, via the F1 first-owner dedup, lock the true holder out when it
	// later registers with a genuine proof. Once proven, a root
	// stays proven, so first-proven-owner still wins among real bonds (F1).
	bondRootProven map[ports.Hash]bool
	// bondRegHeight records the height of the block carrying each validator's
	// LATEST bond registration, so objective standing can expire on a cadence
	// (Config.BondTTLBlocks): a bond not renewed with a fresh proof
	// within the TTL window is pruned from `bonded`. Deterministic (a function of
	// block height), so every replica decays standing identically.
	bondRegHeight map[ports.NodeID]uint64
	// regVersion records the readiness signal from each validator's LATEST
	// bond registration (0 = a pre-gate binary, not rule-aware). Derived state,
	// a pure function of the blocks like bondRegHeight; expires with it.
	regVersion map[ports.NodeID]uint8
	// gateLockedIn/gateHeight are the activation state (post-latch path): at
	// the first mature epoch boundary where rule-aware frozen weight clears
	// the >⅔ super-quorum, the gate locks in ONE-WAY (monotonic —
	// un-tightening would itself be a hard fork; a later ready-weight
	// collapse stalls commits, it never forks) and enforcement begins at the
	// NEXT boundary: gateHeight = H_act, the R-rule applies to every block of
	// height > gateHeight. Derived deterministically from committed history
	// in rotateEpoch, so every replica — live or replaying — computes the
	// identical H_act; epoch boundaries are super-quorum-final, so H_act
	// cannot be reorged out from under enforcement.
	gateLockedIn bool
	gateHeight   uint64
	// era3LockedIn/era3Height are the era-3 (v4) committed-state-root activation
	// state, the gateLockedIn/gateHeight mechanism reused one readiness level up.
	// At the first mature epoch boundary where era-3-AWARE frozen weight
	// (regVersion >= BlockVersionStateRoot, == 4) clears the same >⅔
	// super-quorum, era-3 locks in ONE-WAY (monotonic — un-tightening would
	// itself be a hard fork; a later ready-weight collapse stalls, never
	// un-flips) and activation begins at the NEXT boundary: era3Height = H_era3,
	// and v4 is REQUIRED (mint + validity) for every block of height >=
	// era3Height. The >= (vs the >) is because era-3 is a MINT/FORMAT boundary:
	// H_era3 is itself the first v4 height. Derived deterministically from
	// committed history in rotateEpoch, so every replica — live or replaying —
	// computes the identical H_era3; epoch boundaries are super-quorum-final, so
	// H_era3 cannot be reorged out from under enforcement. A DISTINCT readiness
	// level from the gate (>= 3): a node signals 4 only when it can enforce the
	// R-rule AND validate committed roots — the two are different software
	// states, so one const cannot gate both.
	era3LockedIn bool
	era3Height   uint64
	// era4LockedIn/era4Height are the era-4 (v5) witnessable-transitions activation
	// state, the era-3 era3LockedIn/era3Height mechanism reused ONE readiness level up
	// (regVersion >= BlockVersionWitnessable, == 5). At the first mature epoch boundary
	// where era-4-AWARE frozen weight clears the same >⅔ super-quorum, era-4 locks in
	// ONE-WAY (monotonic — un-tightening would itself be a hard fork; a later ready-weight
	// collapse stalls, never un-flips) and activation begins at the NEXT boundary:
	// era4Height = H_era4, and v5 is REQUIRED (mint + validity) for every block of height
	// >= era4Height. The >= (a MINT/FORMAT boundary, like era-3) makes H_era4 itself the
	// First v5 height. Derived deterministically from committed history in rotateEpoch,
	// so every replica — live or replaying — computes the identical H_era4; epoch
	// boundaries are super-quorum-final, so H_era4 cannot be reorged out from under
	// enforcement.
	//
	// A DISTINCT readiness level from era-3 (>= 4): a node signals 5 only when it can mint
	// AND validate the v5 committed root (the maintenance-spine keyspaces). Because 5 > 4,
	// an era-4 signaller is necessarily an era-3 signaller, so the era-4 tally can never
	// lock in before the era-3 tally has the weight to — v5 ⊇ v4, and era-4 layers ON TOP
	// of era-3 (a v5 block commits a superset of the v4 leaves).
	//
	// COMMITTED as V5-ONLY leaves (tagEra4LockedIn/tagEra4Height in stateRootLeavesV5): a
	// v4 block cannot commit them without breaking the era-3 byte-identical freeze
	// (immutable), and it does not need to — before activation these scalars are at
	// their zero value, and era4Active first fires at era4Height, which is a v5 height. So
	// on every block where a non-zero era-4 scalar matters, the block is v5 and the scalar
	// is committed. This mirrors the 4b epochStart promotion (a v5-only scalar leaf). A
	// node that forged them would produce a mismatching v5 root and be rejected — the
	// activation state is itself committed-root-protected, exactly as in era-3.
	era4LockedIn bool
	era4Height   uint64
	// bondDomain records the committed A-axis failure-domain label from each
	// validator's LATEST bond registration (0 = unset). A pure function of the
	// committed blocks, so C2Metric can count address-diverse participants
	// deterministically (NakamotoDomains). See BondReg.Domain.
	bondDomain map[ports.NodeID]uint64
	// slashed is the set of validators evicted for a proven equivocation (F2). A
	// slashed id is disqualified and cannot re-earn bonded standing, so a proven
	// double-sign costs standing in the OBJECTIVE set, not only the rep ledger.
	slashed map[ports.NodeID]bool
	// epochSet is the FROZEN mature-phase validator set:
	// NodeID → bonded size, snapshotted from the committed bonded ledger at the
	// last epoch-boundary block (rotateEpoch). While a mature epoch is in force
	// (matureEpoch, EpochBlocks > 0), qualification, the finality quorum size N,
	// and the attester weight quorum all read THIS set — never the live-churning
	// `bonded` map — because quorum-intersection safety (what makes a §3
	// super-quorum FINAL) only holds when every quorum is taken over the same set.
	// nil during the launch phase (the fixed anchor set governs) and when epochs
	// are disabled. Like every other derived field it is a pure function of the
	// committed blocks: re-derived by apply on Reload/replay, carried by adopt.
	epochSet map[ports.NodeID]int64
	// qualified is the era-4 (v5) LIVE materialization of liveQualifiedSet:
	// every identity whose committed bond clears MinBond and is not slashed,
	// with its weight, maintained INCREMENTALLY at every bonded/slashed
	// mutation (the five sites in apply) rather than recomputed by a whole-map
	// scan. It is a BOUNDARY-COMPUTATION ACCELERATOR: at an epoch boundary
	// rotateEpoch copies it into the FROZEN epochSet (epochSet:= qualified)
	// instead of running the O(registry) liveQualifiedSet scan over bonded. It
	// MUTATES mid-epoch and is a DISTINCT keyspace from the frozen epochSet —
	// the two are semantically different objects (a live filter vs a frozen
	// snapshot) that MUST diverge mid-epoch (era-4). Committed under the state
	// root as a v5-ONLY leaf (tagQualified); on a v4 block it contributes
	// nothing so the era-3 root stays byte-identical. Redundant with
	// filter(bonded, slashed, MinBond) by construction — the drift guard
	// (TestQualifiedMaintenanceDriftGuard) is a HARD gate, not a comment.
	qualified map[ports.NodeID]int64
	// validatorKey is the LIVE key registry: each identity holding a bond, mapped to the hybrid
	// public key its registration carried. A BondReg that seats or renews writes it; the TTL lapse
	// and the cap eviction (evictBonded) delete it. Its lifetime is exactly bondRegHeight's, for a
	// hybrid-width key: a slash or a displacement strips bonded but leaves the reg height, so the
	// key stays until the bond lapses. NodeID = SHA-256(key), so a renewal rewrites the same value
	// and a new key is a new identity. Committed as v5-only leaves (tagValidatorKey) with a
	// membership root (tagValidatorKeyRoot). Nothing reads it but the boundary freeze below.
	validatorKey map[ports.NodeID][]byte
	// epochKey is the FROZEN key set: a copy of validatorKey taken at EVERY epoch boundary, before
	// and after maturity (rotateEpoch runs it ahead of its pre-maturity early return). An
	// attestation in the epoch can name its signer by NodeID and resolve the key here, so a member
	// whose bond lapses mid-epoch keeps its frozen key until the next boundary. Committed as
	// v5-only leaves (tagEpochKey) with a membership root (tagEpochKeyRoot).
	epochKey map[ports.NodeID][]byte
	// retiredEpochKey is the frozen key set the last boundary replaced. It is not committed and no
	// validity predicate reads it: it only supplies key bytes, so a proposer whose head is a
	// boundary block can carry a precommit by a signer the boundary dropped. That signer is named
	// by id in the head's own certificate, and must ride inline in the next block's carrier.
	retiredEpochKey map[ports.NodeID][]byte
	// bondInit is each identity's stacked-plot initialization record (bondinit.go): the layer
	// it has reached, its roots, and, once complete, the final root a v6 BondReg may register.
	// Committed under the state root (tagBondInit). Empty until stacked initialization is
	// active, so it contributes no leaf and no earlier root changes.
	bondInit map[ports.NodeID]BondInitRec
	// initDue, on a strict-payloads network, indexes every unfinished initialization record by the
	// height its cooldown ends (BondInitRec.reapHeight): the block at that height removes the
	// record (strictpayloads.go sweepInits), so a key that commits and never proves leaves no
	// state behind. Committed per occupied height (tagInitDue), like dueBucket.
	initDue map[uint64]map[ports.NodeID]struct{}
	// beacon, onion and draw are the init-challenge beacon's committed state (beacon.go):
	// the running value R and its open draw, each proposer's hash onion, and every closed
	// draw still inside the prove window. Committed under the state root (tagBeacon,
	// tagOnion, tagBeaconDraw); all empty until stacked initialization is active.
	beacon     BeaconState
	onion      map[ports.NodeID]OnionState
	beaconDraw map[uint64]BeaconDraw
	// dueBucket is the era-4 (v5) T-3 due-height index: for each due-height h, the
	// SET of bonded ids scheduled to expire at h (due height D(id) =
	// bondRegHeight[id] + BondTTLBlocks + 1). One in-memory bucket per occupied
	// height; a (re)registration inserts id into bucket D and, on a renew, removes
	// it from its previous bucket D_old; TTL expiry and slash delete the entry. It
	// turns the era-3 whole-map TTL sweep's completeness claim ("nothing else was
	// due at h") into a single next-bucket membership query. Committed under the
	// state root as a v5-ONLY leaf per occupied height (tagDueBucket), value =
	// RFC-6962 MTH over the CANONICAL (sorted-ascending / dedup / unpadded) id list
	// (era-4 design §4b). A DUAL SOURCE with bondRegHeight (era-3 had one), so the
	// dual-source drift guard is a HARD gate.
	dueBucket map[uint64]map[ports.NodeID]struct{}
	// epochStart is the height of the boundary block that began the current
	// epoch. era-4 (v5) COMMITS it under the state root (O-1, tagEpochStart, a
	// v5-only scalar leaf): the commitment is narrow — no quorum or validity
	// predicate reads it (its only reader is Regime), so committing it changes
	// no quorum decision, removes one uncommitted observable, and doubles as
	// the E-2 epoch pointer. On a v4 block it is not emitted, so the era-3 root
	// stays byte-identical.
	epochStart uint64
	// matureSince is one plus the height that began the current unbroken run of maturity
	// (Mature at every block since), or 0 while the network is not mature. It drives the
	// maturity window (Config.MatureWindowBlocks) and changes only when maturity begins or
	// lapses; after the latch it is no longer read. A v5-only scalar leaf (tagMatureSince).
	matureSince uint64
	// matureEpoch is the ONE-WAY handoff flag: set at the first
	// epoch rotation at-or-after the everMature latch trips, never cleared. The
	// latch (everMature) records the consensus FACT of maturity the moment it
	// holds; the HANDOFF — anchors shed, weight meaning flips to committed bond,
	// quorum re-sizes onto the bonded snapshot — waits for the next epoch
	// boundary, a block that is itself super-quorum-final under the §3 gate. That
	// roots the change in what quorum weight MEANS at an immutable base, so
	// the bond-weighted quorum can never reach back across the boundary (the
	// residual non-monotonicity Condition B exists to close). With epochs disabled
	// the handoff degenerates to the raw latch (pre-Condition-B behavior).
	matureEpoch bool
	// issuerKeyCommit is the consensus-attested per-epoch demand-issuer key
	// binding: epoch -> (issuer NodeID -> sha256 fingerprint of that epoch's
	// RSA blind-signing public key). It is what lets a redeemer resolve key_E
	// against state every honest node agrees on instead of against one peer's
	// say-so, which is what stops a Byzantine issuer serving a per-cohort key
	// and turning "which key verified you" into a fingerprint.
	//
	// APPEND-ONLY: a committed (epoch, issuer) is never overwritten, so key_E
	// cannot be re-pointed after the fact. Bounded: the retention band is a fixed
	// number of epochs around the head, pruned on every apply THAT CARRIES A
	// REGISTRATION (pruneIssuerKeyCommit, called only inside that branch). A
	// registration-free block is a no-op — pruning by HEIGHT deleted committed
	// leaves the floor box could neither see nor reproduce, which is the two-tier
	// split closed. Every ADD is in-band by validity, so pruning at each add
	// re-establishes at most 2W+1 buckets on every block that can grow the map:
	// the bound holds (build-immutable #8). The behavioural give: after the last
	// registration the band no longer drains to
	// empty, it persists. Committed as v5-ONLY leaves (tagIssuerKey), so a v4
	// block's root stays byte-identical to the frozen era-3 leaf set. INERT to
	// consensus — no validity predicate, quorum, fork-choice rule, or floor-box
	// recompute reads it. See issuerkey.go.
	issuerKeyCommit map[uint64]map[ports.NodeID]ports.Hash
	// publishKey / publishKeyPrev / publishKeyOwner are the committed publish-token issuer keys of
	// an open-publishing strict network (publishkey.go): each identity's current key (counting from
	// its height), the key it replaced (counting through its overlap), and the owner of each
	// committed key's hash. v5 leaves.
	publishKey      map[ports.NodeID]publishKeyEntry
	publishKeyPrev  map[ports.NodeID]publishKeyEntry
	publishKeyOwner map[ports.Hash]ports.NodeID
	// versionFloor is the version-floor advisory in force and the height that committed it, nil
	// until one is (versionfloor.go). Committed as the v5-only leaf tagVersionFloor, emitted only
	// when set, so no root of a chain without an advisory moves.
	versionFloor *versionFloorState
	// trustFloorOverride, when non-nil, pins the pruned-tolerance floor to the
	// RECEIVING node's own anchor during a Reconcile replay, so the throwaway
	// `tmp` replica trusts a payload-pruned block only strictly below the
	// RECEIVER's finalized/checkpoint anchor — never a height derived from the
	// (attacker- supplied) fork under replay. nil on a live chain, where
	// trustFloor computes from the node's own state. This is the C1 gate's
	// load-bearing edge: without it a peer could inflate the acceptance floor by
	// presenting a fork with a high finalized head.
	trustFloorOverride *uint64
	// archiveAnchor, when non-nil, is the RECEIVER's trusted anchor during a Reconcile replay:
	// the higher of its own finalized head and its weak-subjectivity checkpoint. A block in the
	// archive's shed form (its PrepareQC cut to the author's prepare) is accepted at or below it,
	// on the archive-replay path, and refused above it. Set only on the Reconcile scratch chain.
	archiveAnchor *uint64
	// rootCache keeps the v5 state tree between blocks so a block's root costs
	// its own changes, not a rebuild from every leaf (statetree.go). A cache:
	// nil only makes the next root a full rebuild.
	rootCache *stateTreeCache
	// openNodes opens a store for a new state tree's nodes; nil keeps them in
	// memory (SetStateNodeStore).
	openNodes func() (statehash.NodeStore, error)
}

// New starts an empty replica. rep is the local reputation view —
// validators judge proposals by what THEY have observed (audits run,
// serves seen), which is the sense in which trust here is earned, not
// declared.
func New(cfg Config, rep func(ports.NodeID) int64) *Chain {
	// LAYERING CONSTRAINT (era-4 4d): a v5 block commits a SUPERSET of the v4 leaves, so
	// H_era4 must be at or above H_era3 — a genesis-declared era-4 boundary below the
	// era-3 boundary would mint a v5 block on a chain that is not yet era-3-active, an
	// ill-formed block. This is a launch-config programmer error, so it fails loudly here
	// rather than producing an unminatable state at the boundary. Only checked when BOTH
	// pre-latch overrides are set; the post-latch tally cannot violate it (a regVersion>=5
	// signaller is necessarily a regVersion>=4 signaller, so era-4 never locks in before
	// era-3).
	if cfg.Era4ActivationHeight > 0 && cfg.Era3ActivationHeight > 0 &&
		cfg.Era4ActivationHeight < cfg.Era3ActivationHeight {
		panic(fmt.Sprintf("chain: Era4ActivationHeight (%d) must be >= Era3ActivationHeight (%d) "+
			"— a v5 block commits a superset of the v4 leaves, so era-4 cannot activate below the "+
			"era-3 boundary", cfg.Era4ActivationHeight, cfg.Era3ActivationHeight))
	}
	return &Chain{cfg: cfg, rep: rep,
		revoked:        make(map[ports.Hash]bool),
		revLog:         translog.New(),
		validatorsSeen: make(map[ports.NodeID]bool),
		bonded:         make(map[ports.NodeID]int64),
		bondRootOwner:  make(map[ports.Hash]ports.NodeID),
		bondRootProven: make(map[ports.Hash]bool),
		bondRegHeight:  make(map[ports.NodeID]uint64),
		regVersion:     make(map[ports.NodeID]uint8),
		bondDomain:     make(map[ports.NodeID]uint64),
		slashed:        make(map[ports.NodeID]bool),
		// era-4 (v5) maintenance spine: the live qualified accelerator and the
		// due-height index. Maintained incrementally by apply; committed as
		// v5-only leaves. Always initialised (never nil) so the maintenance
		// hooks and the dry-run clone operate on a real map even on a v4-only
		// chain.
		qualified:    make(map[ports.NodeID]int64),
		validatorKey: make(map[ports.NodeID][]byte),
		epochKey:     make(map[ports.NodeID][]byte),
		bondInit:     make(map[ports.NodeID]BondInitRec),
		initDue:      make(map[uint64]map[ports.NodeID]struct{}),
		dueBucket:    make(map[uint64]map[ports.NodeID]struct{}),
		onion:        make(map[ports.NodeID]OnionState),
		beaconDraw:   make(map[uint64]BeaconDraw),
		// Per-epoch demand-issuer key binding. Always initialised so apply
		// and the dry-run clone operate on a real map even on a chain that never
		// sees one.
		issuerKeyCommit: make(map[uint64]map[ports.NodeID]ports.Hash),
		publishKey:      map[ports.NodeID]publishKeyEntry{},
		publishKeyPrev:  map[ports.NodeID]publishKeyEntry{},
		publishKeyOwner: map[ports.Hash]ports.NodeID{}}
}

// SetBondVerifier wires the objective-fork-choice bond check (F6): given a
// registration's (pk, root, size, nonce, answer), it re-verifies the space-time
// proof (typically bond.VerifySpaceTime). pk is the
// registrant's hybrid public key (BondReg.Validator) — the labeling check (G2)
// recomputes labels from H(pk, n), so the plot is bound to this identity and
// size, not to an attacker-chosen root. Required for Config.MinBond > 0 to take
// effect; injected so core/chain does not depend on core/bond.
func (c *Chain) SetBondVerifier(f func(pk []byte, root ports.Hash, size int64, nonce uint64, answer []byte) bool) {
	c.verifyBond = f
}

// SetStateNodeStore makes the chain keep each state tree it builds in a store
// open returns, instead of in memory. The tree's nodes are most of a validator's
// memory that grows with every published file, so a node keeps them on disk;
// the tree's roots are the same wherever its nodes live. The chain closes a
// tree's store when it replaces or discards the tree. If open fails the tree
// is kept in memory, which changes cost and never a root.
func (c *Chain) SetStateNodeStore(open func() (statehash.NodeStore, error)) {
	c.openNodes = open
}

// objective reports whether fork-choice runs on on-chain bonds (F6) rather than
// the local reputation view. It needs both a positive MinBond and a wired
// verifier — without the verifier we could not re-check a registration, so we
// fall back to the legacy rep path rather than trust an unproven bond.
func (c *Chain) objective() bool { return c.cfg.MinBond > 0 && c.verifyBond != nil }

// epochsEnabled reports whether the mature phase runs on per-epoch validator-set
// snapshots. Objective-mode only: the legacy reputation path
// has no committed bonded set to snapshot.
func (c *Chain) epochsEnabled() bool { return c.cfg.EpochBlocks > 0 && c.objective() }

// handedOff reports whether the young→mature handoff has occurred — the moment
// the anchors shed and consensus (eligibility, quorum sizing, quorum weight)
// moves onto the committed bonded set. With epochs enabled this is the FIRST
// mature epoch rotation, which may
// trail the everMature latch by up to EpochBlocks; with epochs disabled it is the
// raw latch (the pre-Condition-B behavior, safe only for trusted/sim configs).
// One-way either way: matureEpoch is never cleared and everMature never
// resets, so the anchors can never re-arm.
// HandedOff reports whether the network has handed off from its launch anchors at this head.
func (c *Chain) HandedOff() bool { return c.handedOff() }

func (c *Chain) handedOff() bool {
	if c.epochsEnabled() {
		return c.matureEpoch
	}
	return c.everMature
}

// Objective reports whether this replica runs objective (on-chain bond)
// fork-choice (F6) rather than the local reputation view — so a proposer knows
// to attach its live bond registration.
func (c *Chain) Objective() bool { return c.objective() }

// launchAnchor reports whether id bootstraps the objective validator set: a declared
// training-wheels anchor, but ONLY while the network is immature. It breaks the
// objective-mode cold-start chicken-and-egg (you must be bonded on chain to
// propose/attest, but the first block that records bonds must itself be proposed and
// attested) by letting the declared launch set commit the early blocks — the same
// plural, threshold-gated set the training wheels already trust. It sheds
// MECHANICALLY at maturity (Mature), after which only real on-chain bonds qualify.
// Anchors are expected to register their OWN real bonds early (live
// self-registration), so this is a launch crutch, not a standing exemption. It grants
// ELIGIBILITY only. (The fixed bootstrap fork-choice weight it once carried, §1a, is
// retired with the weight term: fork-choice is height →
// head-hash among descendants of the finalized head, and the §1b height preference is
// the primary term, so a height-blind tiebreak can no longer drop committed blocks.)
func (c *Chain) launchAnchor(id ports.NodeID) bool {
	// Gated on the one-way handoff, not the live Mature: once the network
	// has handed off, anchors lose bond-free eligibility FOREVER. An
	// anchor that registered its own real bond stays a normal validator on
	// that real weight. With epochs enabled the handoff is the first mature
	// epoch ROTATION, so after the everMature latch trips mid-epoch the
	// anchors keep governing — deterministically, for at most EpochBlocks
	// more blocks — until the finalized boundary sheds them; without epochs
	// it is the raw latch.
	return c.launchAnchorGiven(id, c.handedOff())
}

// launchAnchorGiven is launchAnchor with the handoff predicate SUPPLIED rather than read from
// this replica's live latch fields. It is the ONE definition of the launch-anchor rule; the two
// callers differ only in where the handoff bool comes from (the
// non-fork rule, one function, never a second copy):
//
// - the LIVE node (launchAnchor above) supplies c.handedOff, its own applied state;
// - the trustless floor-box recompute supplies the handoff predicate computed from the
// COMMITTED pre-state scalars Resolved against prevStateRoot (matureEpoch with epochs
// enabled, everMature without) — because a box that replays no apply has no live latch
// to read, and reading one made its class-A screen diverge from what a full node accepts.
//
// It reads own-cfg ONLY (Anchors), never live state, so it is safe for the fold files to call.
func (c *Chain) launchAnchorGiven(id ports.NodeID, handedOff bool) bool {
	return len(c.cfg.Anchors) > 0 && c.cfg.Anchors[id] && !handedOff
}

// attesterQualified reports whether id may have its attestation counted toward
// quorum (and, if it has a real bond, weight), OUTSIDE any specific block's
// validation — the frozen-set rule, with no recovery awareness. Height-
// keyed validation paths use attesterQualifiedAt so the one directed recovery
// boundary consults the re-based set; every height-less probe (solicitation,
// token issuer quorum, the maturity metric) stays on the frozen rule.
func (c *Chain) attesterQualified(id ports.NodeID) bool {
	return c.attesterQualifiedAt(id, 0) // height 0 is genesis — never a recovery boundary
}

// attesterQualifiedAt is attesterQualified for the block at height h. Objective
// mode: membership in the epoch set GOVERNING h during a mature epoch,
// otherwise its committed bonded size clears MinBond OR it is a launch anchor
// bootstrapping an immature network. Legacy mode: the local reputation view.
func (c *Chain) attesterQualifiedAt(id ports.NodeID, h uint64) bool {
	if c.slashed[id] {
		return false // evicted for a proven equivocation (F2) — the ONE live mid-epoch disqualification
	}
	if c.objective() {
		if c.epochsEnabled() && c.matureEpoch {
			// Condition A: qualification is FROZEN for the epoch. A bond that
			// joins, renews, or TTL-expires mid-epoch integrates at the next
			// rotation — a live recompute here is exactly the churning-set
			// finalization unsoundness the snapshot exists to close. (A lapsed
			// member therefore keeps its vote for ≤ EpochBlocks: bounded,
			// deliberate — a protocol-forced mid-epoch disqualification would
			// shrink the attester supply below the frozen N and could stall the
			// chain before it ever reaches the boundary that rotates it out.)
			// The ONE exception is the operator-directed recovery boundary,
			// where the governing set is the live re-base — the attester filter
			// must draw from the SAME set the weight quorum sums, or the quorum
			// is sized over one set and filled from another (the trap).
			_, ok := c.effectiveEpochSet(h)[id]
			return ok
		}
		return c.bonded[id] >= c.cfg.MinBond || c.launchAnchor(id)
	}
	return c.rep(id) >= c.cfg.MinAttesterRep
}

// proposerQualified reports whether id may propose, outside any specific
// block's validation — the frozen-set rule (see attesterQualified).
func (c *Chain) proposerQualified(id ports.NodeID) bool {
	return c.proposerQualifiedAt(id, 0)
}

// proposerQualifiedAt is proposerQualified for the block at height h. Objective
// mode: membership in the epoch set governing h during a mature epoch
// (Condition A; the recovery boundary re-bases — same rule as attesters),
// otherwise a bonded validator or a launch anchor while the network is
// immature. Legacy mode uses MinProposerRep.
func (c *Chain) proposerQualifiedAt(id ports.NodeID, h uint64) bool {
	if c.slashed[id] {
		return false // evicted for a proven equivocation (F2)
	}
	if c.objective() {
		if c.epochsEnabled() && c.matureEpoch {
			_, ok := c.effectiveEpochSet(h)[id] // governing set for h, same rule as attesters
			return ok
		}
		// LAUNCH WINDOW — ANCHOR-ONLY PROPOSING. While the network is young,
		// ONLY anchors propose; a bonded sybil drains its standing via
		// MsgSubmitBondReg (submit-don't-propose), never by proposing. This
		// removes the sybil-proposed launch fork at its source — the
		// both-sybil-proposed 2-2 anchor split the intersecting-quorum
		// invariant (I1) must otherwise refuse — and composes with the derived
		// strict-anchor-majority gate in ValidateCommit. Post-handoff
		// (launchAnchor ⇒ false) this falls through to the bonded rule, so
		// a matured validator proposes on its real weight.
		if len(c.cfg.Anchors) > 0 && !c.handedOff() {
			return c.launchAnchor(id)
		}
		return c.bonded[id] >= c.cfg.MinBond || c.launchAnchor(id)
	}
	if c.foreignProposerID(id) {
		return false // a trusted network's genesis names its one validator (soleproposer.go)
	}
	return c.rep(id) >= c.cfg.MinProposerRep
}

// liveQualifiedSet is the CURRENT qualified committed bonded set — every
// identity whose committed bond clears MinBond and is not slashed, with its
// weight. It is the set a rotation freezes for the next epoch (rotateEpoch)
// and the set the recovery boundary re-bases against (effectiveEpochSet)
// — ONE computation, shared, so the recovered boundary's governing set is
// byte-identical to the snapshot its own commit then freezes. A pure function
// of committed state: every replica computes it identically.
func (c *Chain) liveQualifiedSet() map[ports.NodeID]int64 {
	set := make(map[ports.NodeID]int64, len(c.bonded))
	for id, sz := range c.bonded {
		if sz >= c.cfg.MinBond && !c.slashed[id] {
			set[id] = sz
		}
	}
	return set
}

// idQualifies is the SINGLE source of the qualified-membership predicate, shared by
// the incremental maintenance (qualifiedMaintain) and the recompute (liveQualifiedSet
// re-expressed over it in tests). era-4: qualified == filter(bonded, slashed, MinBond)
// is the whole equivalence claim, so the filter lives in one place. A bonded size that
// clears MinBond and is not slashed qualifies, with weight = the bonded size.
func (c *Chain) idQualifies(id ports.NodeID) (int64, bool) {
	sz, bonded := c.bonded[id]
	if bonded && sz >= c.cfg.MinBond && !c.slashed[id] {
		return sz, true
	}
	return 0, false
}

// qualifiedMaintain is the era-4 (v5) incremental hook: after a bonded/slashed
// mutation for id, bring qualified[id] into agreement with the current
// filter(bonded, slashed, MinBond). Called at each of the five apply mutation sites
// so the live qualified accelerator is always equal to what liveQualifiedSet would
// recompute — the invariant the drift guard enforces. Idempotent: it reads the
// post-mutation committed state and sets or deletes the one key.
func (c *Chain) qualifiedMaintain(id ports.NodeID) {
	if w, ok := c.idQualifies(id); ok {
		c.qualified[id] = w
	} else {
		delete(c.qualified, id)
	}
}

// dueBucketMoveOnReg is the era-4 (v5) T-3 hook for a (re)registration of id at
// regHeight. On a renew it removes id from its PREVIOUS due-height bucket (derived
// from the prior bondRegHeight[id]) and inserts it into the new due-height bucket
// D = regHeight + BondTTLBlocks + 1. It MUST run BEFORE bondRegHeight[id] is
// overwritten, so the old due-height is still derivable. A missed old-bucket delete
// on renew is the sharpest TTL equivalence hazard (design §4) — the dual-source
// drift guard reddens on it. With TTL disabled (BondTTLBlocks==0) the due height is
// undefined and no bucket is maintained, matching era-3 skipping the sweep.
func (c *Chain) dueBucketMoveOnReg(id ports.NodeID, regHeight uint64) {
	ttl := c.cfg.BondTTLBlocks
	if ttl == 0 {
		return
	}
	if oldReg, ok := c.bondRegHeight[id]; ok {
		c.dueBucketRemove(id, oldReg+ttl+1) // renew/resize: leave the previous bucket
	}
	c.dueBucketInsert(id, regHeight+ttl+1)
}

// dueBucketInsert adds id to the due-height bucket for height d (creating the bucket
// if absent). One bucket = the set of ids due to expire at d.
func (c *Chain) dueBucketInsert(id ports.NodeID, d uint64) {
	b := c.dueBucket[d]
	if b == nil {
		b = make(map[ports.NodeID]struct{})
		c.dueBucket[d] = b
	}
	b[id] = struct{}{}
}

// dueBucketRemove deletes id from the due-height bucket for height d, and removes the
// bucket entirely once empty (buckets self-clean; a processed height can never be due
// again because heights are monotone).
func (c *Chain) dueBucketRemove(id ports.NodeID, d uint64) {
	b := c.dueBucket[d]
	if b == nil {
		return
	}
	delete(b, id)
	if len(b) == 0 {
		delete(c.dueBucket, d)
	}
}

// BoundaryLivenessFloorLost reports whether the chain is in the wedge state at
// height h: a mature-epoch boundary whose frozen members still holding live
// qualified bonds carry at most ⅔ of the frozen weight — so NO coalition of
// live members can commit h, and the rotation that would shed the lapsed
// weight is gated behind the very quorum the lapse denies (the correct,
// safety-first stall). Exposed for OPERATOR VISIBILITY (S5 — never silently
// fail): the node logs this state and chain-status names it, so the operator
// knows a coordinated -liveness-recovery-height (the fix (3) escape) may be
// required. Diagnosis only — it changes no rule.
func (c *Chain) BoundaryLivenessFloorLost(h uint64) bool {
	if !c.objective() || !c.epochsEnabled() || !c.matureEpoch || h%c.cfg.EpochBlocks != 0 {
		return false
	}
	var total, live int64
	for id, w := range c.epochSet {
		total += w
		if !c.slashed[id] && c.bonded[id] >= c.cfg.MinBond {
			live += w
		}
	}
	return total > 0 && 3*live <= 2*total
}

// effectiveEpochSet is the validator set GOVERNING the block at height h in a
// mature epoch: the frozen epochSet everywhere, except the one operator-
// directed liveness-recovery boundary (Config.LivenessRecoveryHeight), where it
// is the live qualified bonded set. All three mature-epoch validation
// predicates — attester qualification, proposer qualification, and the >⅔
// weight quorum — consult THIS function, so the set a quorum is sized over and
// the set it is filled from can never differ (I1; the checklist: the arithmetic
// intersects because both coalitions of the h block are >⅔ of the SAME set).
// Boundary-only by construction: a non-boundary directive never fires, so a
// mid-epoch set change (the I3 churning-set unsoundness) is impossible. Off (0)
// by default — a bled boundary stalls, the safety-first behavior; see
// Config.LivenessRecoveryHeight for the trust model.
func (c *Chain) effectiveEpochSet(h uint64) map[ports.NodeID]int64 {
	if c.cfg.LivenessRecoveryHeight != 0 && h == c.cfg.LivenessRecoveryHeight &&
		c.epochsEnabled() && h%c.cfg.EpochBlocks == 0 {
		// The recovery re-base validates against the live set, counted like a frozen one
		// (countedWeights), so the anchors are capped exactly when an operator re-bases.
		if c.era4Active(h) {
			return c.countedWeights(c.liveQualifiedSet())
		}
		return c.liveQualifiedSet()
	}
	return c.epochSet
}

// GovernedEpochMembers lists, in ID order, the validators whose frozen weight decides a commit
// at height h while a mature epoch governs (the same condition SupportMeetsQuorum applies), and
// nil otherwise. A proposer must be able to ask all of them: the set is committed, so every
// replica derives it from the same blocks, whereas the peers a node has heard a bond from since
// it started is only what gossip has reached it with so far.
func (c *Chain) GovernedEpochMembers(h uint64) []ports.NodeID {
	if !(c.cfg.ByzantineQuorum && c.objective() && c.epochsEnabled() && c.matureEpoch) {
		return nil
	}
	set := c.effectiveEpochSet(h)
	out := make([]ports.NodeID, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}

// qualifiedCount is the number of distinct on-chain validators currently eligible
// to attest in objective mode: a committed bond ≥ MinBond, not slashed. It is the
// N the Byzantine quorum is sized against, recomputed identically by every replica
// from the chain (so RequiredQuorum never diverges). Anchors that also hold a real
// bond are counted; a pure training-wheels anchor with no bond is not (it is a
// bootstrap backstop, not part of the decentralized fault budget).
func (c *Chain) qualifiedCount() int {
	n := 0
	for id, sz := range c.bonded {
		if sz >= c.cfg.MinBond && !c.slashed[id] {
			n++
		}
	}
	return n
}

// ByzantineThreshold exposes bftThreshold for a caller OUTSIDE the package that must
// size something against the same arithmetic the commit path uses — today the daemon's
// derived -quorum gather target. It is the one export of
// this number: a caller that re-derives f = ⌊(n-1)/3⌋ locally is a duplicated consensus
// literal, and the two copies drift. It sizes a GATHER TARGET, never a validity term —
// validity reads RequiredQuorum, which is derived here and is not the operator's to set.
func ByzantineThreshold(n int) int { return bftThreshold(n) }

// bftThreshold is the number of NON-PROPOSER attestations a commit needs for
// Byzantine quorum-intersection safety over n validators. The tolerated fault
// count is f = ⌊(n-1)/3⌋, and the total support set (the proposer, always a
// qualified signer, PLUS its attesters) must be a supermajority of n−f. So the
// attestation count returned is (n−f)−1. Any two such support sets of size n−f
// intersect in 2(n−f)−n = n−2f ≥ f+1 validators (since n ≥ 3f+1), so — with ≤ f
// faulty — at least one HONEST validator is in both, which stops two conflicting
// blocks from each gathering a quorum (safety). n ≤ 0 → 0.
func bftThreshold(n int) int {
	if n <= 0 {
		return 0
	}
	f := (n - 1) / 3
	q := n - f - 1
	if q < 0 {
		return 0
	}
	return q
}

// RequiredQuorum is the number of distinct qualified non-proposer attestations a commit needs — the
// COUNT leg of requireQuorumStack (Q1). In objective mode with Byzantine sizing it is DERIVED from
// the chain, so every replica computes it identically; Config.Quorum is read only where there is no
// derived rule to defer to. Four regimes:
//
//		(a) objective && ByzantineQuorum, NOT a mature epoch (the launch window, or
//		 epochs off): bftThreshold(validatorSetSize) — the whole Byzantine bar.
//		 Config.Quorum no longer raises it. A local, unreplicated term inside a
//		 validity rule that objective mode promises is replica-identical never
//		 contributed intersection, only a higher bar — the sync-strand, and
//		 the permanently dead new-view round of a higher-floor designee. Corner,
//		 A = 1: bftThreshold(1) = 0, so a single-anchor launch commits on the
//		 proposer's own signature with ZERO attestations, and no count gate holds
//		 anything there — requiredLaunchAnchors = 1 is self-satisfied because
//		 countAnchorSupport credits the proposer-if-anchor, and
//		 finalityQuorumActive is true (0 >= 0). What holds is that the sole anchor
//		 is the only qualified proposer and never signs twice at a height:
//		 a one-anchor objective network is a single-trusted-operator chain (f = 0),
//		 full stop. Whether -anchors <single> stays a supported launch posture is
//		 an owner's call).
//		(b) objective && ByzantineQuorum && a mature epoch: 0. The Byzantine bar is
//		 the >⅔ FROZEN-WEIGHT rule (requireEpochWeightQuorum; research
//
//	 — Tendermint/Casper count stake, never
//
//		 heads. Head-counting the epoch set let every MinBond identity in the
//		 snapshot raise the bar one head (stall at 8×MinBond; one head past that,
//		 capture with zero honest attestation). A floor of 1 buys nothing either:
//		 the weight rule already implies ≥ 1 non-proposer head in every epoch
//		 where no single identity holds >⅔, and where one does, a floor of 1 is
//		 defeated for one MinBond identity already in the snapshot — exactly the
//		 per-head defence B2 refuted. Degenerate corner: with an EMPTY governing
//		 set the weight rule's total <= 0 branch also passes, so every quorum leg
//		 is a no-op — the block is still refused, because proposerQualifiedAt
//		 (ValidateProposal, before the quorum stack) admits nobody from an empty
//		 set: a stall, with safety there resting on the proposer filter alone.
//		(c) objective && !ByzantineQuorum (the explicit -byzantine-quorum=false
//		 trusted opt-out): Config.Quorum, unchanged. There is no derived rule to
//		 defer to, and raising it to bftThreshold would flip finalityQuorumActive
//		 and kill the trusted-weak-config escape of the §3 finality gate.
//		(d) !objective (legacy): Config.Quorum, unchanged.
//
// In every regime the value is ≤ the old max(Quorum, bftThreshold(N)): the change
// only ADDS accepts. Config.Quorum survives as the proposer-side gather target:
// gatherTwoPhase gathers max(caller floor, ConfigQuorum, RequiredQuorum) on every
// proposal path, so a uniform swarm's blocks carry the same attestation count as
// before this change (the local floor is a gather target, never a validity rule).
// Exposed so a proposer gathers what ValidateCommit will demand; validateStructural
// reads it too, so Reload accepts what ValidateCommit accepted. The v5 mirror is
// v5RequiredQuorum, pinned by.
func (c *Chain) RequiredQuorum() int {
	if !c.cfg.ByzantineQuorum || !c.objective() {
		return c.cfg.Quorum // (c) trusted opt-out, (d) legacy — no derived rule to defer to
	}
	if c.epochsEnabled() && c.matureEpoch {
		return 0 // (b) the >⅔ frozen-WEIGHT rule IS the Byzantine bar (B2)
	}
	return bftThreshold(c.validatorSetSize()) // (a)
}

// validatorSetSize is N, the set the Byzantine quorum is sized against. It must be
// STABLE across a ramp: sizing against the live `qualifiedCount` made RequiredQuorum
// shift block-to-block as bond registrations drained in, so no fork ever
// held a quorum of a consistent set (quorum-intersection safety needs a FIXED n) —
// the "0 of 2 gathered" stall. During the young window the set is the fixed anchor
// set (seeded at genesis — the sanctioned trust, immutable #3); after the handoff it
// is the per-epoch FROZEN bonded snapshot, falling back to the live qualifiedCount
// only when epochs are explicitly disabled (trusted/demo). A bootstrap 4-anchor
// network gets bftThreshold(4)=2, matching the "2 attestations" the field logs show.
// GoverningSetCap is a cheap UPPER bound on the number of distinct identities that
// can pass AttesterEligible at the working height on the OBJECTIVE path — anchors ∪
// bonded ∪ the frozen epoch set, counted without dedup. Legacy mode's
// reputation-qualified attesters are not counted, so this returns 0 there and EVERY
// caller must guard on objective.
//
// The two sentences this doc used to carry — "every round path gates on
// Objective" and "no round machinery runs there" — were FALSE, and the
// correction is load-bearing rather than cosmetic. (*Node).maybeAdvanceRound
// and (*Node).maybeCatchUpRound do gate on Objective; (*Node).gatherTwoPhase
// does NOT, and (*Node).proposeBlock stamps BlockVersionRounds
// unconditionally. The round-0 two-phase gather, and with it the
// ports.MsgPrepareQC arm, therefore runs in EVERY posture — so a caller that
// inherited the old premise would derive a 0-entry ceiling for a live,
// non-empty legacy certificate and halt the chain.
//
// A DoS bound for wire objects that carry one envelope per member (the
// round certificate), never a quorum term: a certificate with more envelopes
// than this is malformed by construction and is refused before any signature
// is examined.
func (c *Chain) GoverningSetCap() int {
	return len(c.cfg.Anchors) + len(c.bonded) + len(c.epochSet)
}

func (c *Chain) validatorSetSize() int {
	if c.objective() && !c.handedOff() && len(c.cfg.Anchors) > 0 {
		return len(c.cfg.Anchors)
	}
	if c.epochsEnabled() && c.matureEpoch {
		// Condition A: post-handoff, N is the FROZEN epoch snapshot — never
		// the live qualifiedCount, whose churn (joins, renewals, TTL expiry) would
		// let two conflicting commits each gather a "super-quorum" of two different
		// sets with no guaranteed honest intersection. N holds even as members are
		// slashed mid-epoch (shrink-only: a smaller live set against a frozen N can
		// only RAISE the effective bar, never weaken intersection).
		return len(c.epochSet)
	}
	return c.qualifiedCount()
}

// finalityQuorumActive reports whether the quorum rule currently in force gives
// genuine quorum-intersection — the precondition for the §3 finality gate. Two
// legs: the count rule at bftThreshold over the pinned set (launch window /
// epochs-off), or the mature-epoch >⅔ frozen-weight rule (B2), which intersects
// in weight instead of heads. A trusted weak config (low Quorum, no
// ByzantineQuorum) has neither, and keeps heaviest-chain reorg.
func (c *Chain) finalityQuorumActive() bool {
	if !c.objective() {
		return false
	}
	if c.cfg.ByzantineQuorum && c.epochsEnabled() && c.matureEpoch {
		return true // weight-counted super-majority (requireEpochWeightQuorum)
	}
	return c.RequiredQuorum() >= bftThreshold(c.validatorSetSize())
}

// requiredLaunchAnchors is the number of anchor signatures a commit needs during
// the launch window — the launch face of quorum-intersection (I1). In
// OBJECTIVE mode it is DERIVED: a STRICT ANCHOR MAJORITY ⌊A/2⌋+1 over the configured
// anchor set, independent of the AnchorQuorum knob. Deriving it is load-bearing: the
// field run left `-anchor-quorum` unset (default 0) so the gate went inert and a
// two-sybil-signature quorum forked the launch chain; config can no longer
// disable intersection. Two ⌊A/2⌋+1 anchor sets over A anchors share ≥1 anchor, which
// never signs twice at a height → at most one block per height finalizes. In
// LEGACY (non-objective) mode there is no finality gate, so this is the configured
// AnchorQuorum capture-prevention floor (unchanged legacy behavior). 0 = no gate
// (handed off, no anchors, or legacy with AnchorQuorum unset).
//
// Quorum-intersection checklist (consensus-invariants.md): (1) finalizes? yes — a
// passing commit is reorg-refused by the finality gate. (2) N/membership? N =
// len(Anchors); countAnchorSupport draws ONLY from Anchors — size-set == membership-
// set, the trap closed. (3) intersects? 2·(⌊A/2⌋+1) > A ∀A≥1 (⌈A/2⌉ is the even-A
// off-by-one that admitted the 2-2 split). (4) non-members excluded? sybils never
// count. (5) basis? anchors are the pinned, Sybil-resistant-equal launch set, so
// head-count is sound (weight is the mature phase's job). (6) phase boundary? gated on
// !handedOff; post-handoff the >⅔ frozen-weight rule takes over.
func (c *Chain) requiredLaunchAnchors() int {
	if len(c.cfg.Anchors) == 0 || c.handedOff() {
		return 0
	}
	if c.objective() {
		return len(c.cfg.Anchors)/2 + 1
	}
	return c.cfg.AnchorQuorum
}

// countAnchorSupport counts the anchors in a commit's support coalition: the distinct
// anchor attesters in `seen`, plus the proposer if it is an anchor (objective mode —
// the rule counts the proposer-if-anchor toward the intersecting set; legacy counts
// non-proposer anchors only, as it always has). Shared by ValidateCommit (validation)
// and SupportMeetsQuorum (the proposer's gather target) so the two cannot drift — a
// gather that stopped short of what validation demands is exactly the under-gather →
// self-Append-failure bug this centralization prevents.
func (c *Chain) countAnchorSupport(proposer ports.NodeID, seen map[ports.NodeID]bool) int {
	n := 0
	for id := range seen {
		if c.cfg.Anchors[id] {
			n++
		}
	}
	if c.objective() && c.cfg.Anchors[proposer] {
		n++
	}
	return n
}

// BondRegNonce is the fresh challenge a non-genesis bond registration must
// answer, derived from the parent hash the block extends — so a registration
// proves possession AT this position and cannot be replayed to another height
// or fork. A registrant (see NewBondReg) computes its space-time answer for this
// nonce; the chain re-derives it identically at validation.
//
// HONESTLY WEAK, by necessity: this nonce is deterministic and therefore PREDICTABLE
// — once `prev` commits, a validator knows the exact challenge for its next on-chain
// renewal, so the on-chain path alone does not bound
// release-and-recompute-just-in-time. It cannot be made unpredictable without a
// randomness beacon (M0 has none) and MUST stay a pure function of committed history
// so every replica re-derives it identically for objective verification. The coast
// it would otherwise permit is bounded ELSEWHERE: (1) the parallel LIVE peer-audit
// (core/node/bondaudit.go) issues an UNPREDICTABLE nonce (n.rid, peer-initiated) at
// random, and (2) that live audit now carries the BondMaxAnswerLatency
// reply-deadline (BREAK 1 / owned-residuals A5), so a prover that released and must
// recompute past the ~0.25 knee fails it. So the predictable on-chain nonce is a
// documented weakness held by the live-audit path, not a hole.
func BondRegNonce(prev ports.Hash) uint64 {
	h := sha256.Sum256(append([]byte("silt/chain/bondreg/nonce/v1"), prev[:]...))
	return binary.BigEndian.Uint64(h[:8])
}

// NewBondReg builds a signed registration for a validator's bond at the position
// following prev. answer is the CBOR-encoded space-time proof (bond.EncodeAnswer)
// for BondRegNonce(prev); the chain re-verifies it via the injected bond verifier
// (SetBondVerifier). The signature binds the (root, size, nonce) claim to the
// validator's key so a non-holder cannot register a bond it does not own.
func NewBondReg(signer *hybridsig.PrivateKey, root ports.Hash, size int64, answer []byte, prev ports.Hash, domain uint64) BondReg {
	r := BondReg{
		Validator: append([]byte(nil), signer.Public()...),
		Root:      root,
		Size:      size,
		Answer:    answer,
		Domain:    domain, // committed A-axis label (0 = unset); signed via signingBytes
		// The readiness signal is a property of the BINARY, not a choice:
		// software that mints regs through this constructor validates the gate
		// era's rules, so every reg it produces says so (signed via signingBytes).
		Version: BlockVersionRegGate,
	}
	r.Sig = signer.Sign(BondRegSigDomain, r.signingBytes(BondRegNonce(prev)))
	return r
}

// validateBondRegs verifies a non-genesis block's bond registrations: each must
// carry a validator signature over its (root, size, nonce) and a space-time
// proof the injected verifier accepts for the fresh per-position nonce. Only
// enforced in objective mode; a legacy chain ignores BondRegs entirely.
// DefaultArchiveProofHeavyWindow is the heavy-proof window an archival node keeps
// when Config.ArchiveProofHeavyWindow is 0. It is deep enough to serve a dispute
// over recent seatings and shallow enough that holding full history stays something
// a volunteer can do, which is what keeps the deep past plural.
const DefaultArchiveProofHeavyWindow = uint64(4096)

// DefaultBondRegHeadWindow is the K used when Config.BondRegHeadWindow is 0: a bond
// reg stays valid over the last 8 committed heads. Covers WAN propagation + one
// proposer rotation (the factor-ii staleness window) while remaining ≪ any real
// BondTTLBlocks and re-challenged continuously by bond-audit. See Config.BondRegHeadWindow.
const DefaultBondRegHeadWindow = 8

// recentBondRegNonces returns BondRegNonce for `prev` and up to K-1 committed heads
// before it (K = BondRegHeadWindow) — the window over which a bond reg is accepted
// (fix for factor ii). Deterministic: every replica walks the same committed block
// links, so the accepted-nonce set is identical everywhere.
func (c *Chain) recentBondRegNonces(prev ports.Hash) []uint64 {
	k := c.cfg.BondRegHeadWindow
	if k <= 0 {
		k = DefaultBondRegHeadWindow
	}
	nonces := make([]uint64, 0, k)
	cur := prev
	for len(nonces) < k {
		nonces = append(nonces, BondRegNonce(cur))
		blk, ok := c.blockByHash(cur)
		if !ok || blk.Height == 0 {
			break // genesis or not-yet-committed parent: the window ends here
		}
		cur = blk.Prev
	}
	return nonces
}

// blockByHash finds a committed block by its hash, through the history's index: a
// hash the chain does not hold costs one lookup, not a walk of the whole history.
func (c *Chain) blockByHash(h ports.Hash) (Block, bool) {
	i, ok := c.blocks.IndexOf(h)
	if !ok {
		return Block{}, false
	}
	return *c.blocks.At(i), true
}

// ReleaseBlocks drops from memory the committed blocks that archive holds and that
// this node will never change again: those below the height under which it sheds
// heavy proofs, already in their shed form. Reading one back, for a peer catching up
// or a lookup, fetches it from archive. The archive must hold this chain's own
// blocks; each is checked against the chain before its block is released. It
// returns how many blocks it released.
func (c *Chain) ReleaseBlocks(archive BlockArchive) (int, error) {
	floor := c.pruneFloor()
	if c.cfg.Archive {
		floor = c.archiveProofFloor()
	}
	if floor == 0 {
		return 0, nil
	}
	final := func(b *Block) bool {
		return b.Height < floor && (b.HeavyProofsShed() || !b.hasHeavyBondProof())
	}
	return c.blocks.release(int(floor), archive, final)
}

// validateBondRegWindow accepts a reg if it validates against ANY nonce in the
// recent-head window; on failure it returns the CURRENT-head error (the most
// informative for a genuinely-bad reg, not merely a stale one).
func (c *Chain) validateBondRegWindow(r BondReg, nonces []uint64, height uint64) error {
	var firstErr error
	for i, n := range nonces {
		err := c.validateBondReg(r, n, height)
		if err == nil {
			return nil
		}
		if i == 0 {
			firstErr = err
		}
	}
	return firstErr
}

func (c *Chain) validateBondRegs(b *Block) error {
	if !c.objective() {
		return nil
	}
	// Q2 pruned-tolerance gate (C1/M0 merge gate). A payload-pruned block has
	// its heavy BondReg.Answer dropped, so its space-time proof cannot be re-verified.
	// Trust it ONLY strictly below this node's OWN finalized/checkpoint anchor
	// (trustFloor) — where finality already makes the reg irreversible and
	// re-verification is neither possible nor needed. At/above the floor, trusting an
	// Answer-less block would let a peer skip the proof and forge standing (a
	// no-discount break), so REJECT. During a Reconcile replay trustFloor reflects the
	// RECEIVER's anchor (threaded via trustFloorOverride), never the attacker-supplied
	// fork's. A full block (Answer present) falls through to full verification at any
	// height, unchanged.
	//
	// BOND POSSESSION, not identity — the node-path twin of v5ValidateBondRegs's arm.
	// retires `Pruned` for v5, so IsPruned no longer detects a v5 block that shed its
	// proofs; HeavyProofsShed does. Keeping IsPruned here would let an Answer-less v5
	// block past the trust floor, which is a no-discount break and the disqualifying
	// widening an earlier review named: "identity != bond possession, trustFloor stays".
	if b.HeavyProofsShed() {
		if b.Height >= c.trustFloor() {
			// The floor VALUE is deliberately not rendered. Its v5 mirror (v5ValidateBondRegs) reads
			// the pruned-tolerance rule through StateView.PrunedTolerated, which answers the question
			// and never the scalar (D0 / H-4: a floor on that interface is a wrong-accept vector), so
			// the mirror structurally cannot know the number. The v4/v5 parity oracle requires the two
			// renderings to be IDENTICAL — the attribution contract, which already carries its
			// one permitted text departure (rootsRendered) — and a value on one side only is exactly
			// the drift it exists to catch.
			//
			// WHAT THIS COSTS THE OPERATOR, stated rather than glossed. An earlier draft of
			// this comment said the floor is "node-local and queryable". It is node-local;
			// it is NOT queryable. trustFloor is unexported and has no reader in cmd/,
			// core/node/, adapters/ or internal/, and chain-status prints the pruned block
			// COUNT, not the floor. So an operator who sees this refusal learns the height
			// of the offending block and not how far under their anchor it sits. Surfacing
			// it is not the one-line fix it looks like: chain-status never constructs a
			// Chain — it decodes chain.cbor directly, which is why it already takes the
			// epoch cadence as a FLAG — and trustFloor is max(RetentionHorizon,
			// WSCheckpoint.Height) with RetentionHorizon gated on finalityQuorumActive, a
			// predicate over committed state under the full consensus config. A queryable
			// floor is a real operator-surface change, not a print statement, and it is not
			// in this row's scope. Recorded here as a known gap rather than papered over by
			// a false clause.
			return fmt.Errorf("%w: pruned block at height %d", ErrPrunedAboveHorizon, b.Height)
		}
		// Below the anchor: skip the space-time re-verify. Belt
		// (decode-invariant): a pruned block must not also carry an Answer — a
		// full block cannot smuggle a forged stored-hash past the skip.
		// Structural + proposer/attester-sig checks still run elsewhere,
		// against the stored Hash.
		for _, r := range b.BondRegs {
			if r.Answer != nil {
				return fmt.Errorf("%w: validator %s", ErrMalformedPruned, r.ValidatorID())
			}
		}
		return nil
	}
	// era-4 (v5) RegCap validity rule. A v5 block is INVALID if its
	// per-block TOTAL BondReg count — fresh AND renewal, counted AFTER canonicalBondRegs so
	// a same-id renew/resize pair folds to one — exceeds RegCap. This bounds any single
	// block's due-bucket inflow to RegCap, which bounds the TTL-firing witness read-set to a
	// registry-independent constant (the O(registry) wall era-4 removes; see RegCap's doc).
	// v5-GATED: a v4 (era-3) or earlier block is never subject to the count cap — era-3 is
	// frozen, RegCap is a v5-only rule, so v4 stays byte- and behaviour-identical. Counted on
	// this full-block path (not the pruned early-return above): a pruned block's regs were
	// capped when it originally committed as a full block. Enforced here, on the commit path
	// (ValidateProposal → this), so every replica rejects an over-cap block on receipt.
	if b.Version >= BlockVersionWitnessable {
		if n := len(canonicalBondRegs(b.BondRegs)); n > RegCap {
			return fmt.Errorf("%w: %d BondRegs (cap %d)", ErrRegCapExceeded, n, RegCap)
		}
	}
	nonces := c.recentBondRegNonces(b.Prev)
	// R-rule (VALIDITY, active only past the gate — regGateActive): a bond
	// reg for identity X is a valid payload only if X is not slashed (R∞ — the
	// Defect-A commit path, closed structurally) and X's last committed reg
	// is ≥ R blocks old (first registrations are exempt: bondRegHeight unset).
	// This is what bounds reg-BLOCK volume — the Answer each committed reg carries
	// was the OOM driver; the proposer-side filter keeps honest
	// proposers clean, this makes a storm block INVALID so it cannot commit.
	// Validation runs against the PARENT state, so a block carrying two regs for
	// the same identity needs its own in-block check (seenReg) or a one-block
	// storm would slip the distance rule entirely.
	gate := c.regGateActive(b.Height)
	var seenReg map[ports.NodeID]bool
	if gate {
		seenReg = make(map[ports.NodeID]bool, len(b.BondRegs))
	}
	// PER-ROOT DEDUP (a CONSENSUS RULE): reject a block
	// carrying two registrations from DISTINCT identities on the SAME root. apply
	// would resolve such a collision by intra-block slice order
	// (chain.go), so two honest replicas applying the identical block in
	// a different BondReg order commit a different bonded/bondRootOwner state —
	// the order-dependent commit the era-3 SMT root cannot tolerate. Rejecting it
	// at validity means the divergent input never commits, so nothing
	// order-dependent is left to hash.
	//
	// UNCONDITIONAL, by caveat: seenRoot is NOT gate-gated (seenReg is). The
	// freeze seam must be closed in EVERY regime, including pre-gate genesis-
	// adjacent heights on this validated path. And it dedups on (root ×
	// DISTINCT-ID) only — a validator re-registering its OWN root (same ID:
	// renew/resize) is legal (F1) and stays admitted.
	seenRoot := make(map[ports.Hash]ports.NodeID, len(b.BondRegs))
	for _, r := range b.BondRegs {
		id := r.ValidatorID()
		if prev, ok := seenRoot[r.Root]; ok && prev != id {
			return fmt.Errorf("%w: root claimed by both %s and %s in one block", ErrSharedRootInBlock, prev, id)
		}
		seenRoot[r.Root] = id
		if gate {
			if c.slashed[id] {
				return fmt.Errorf("%w: validator %s is slashed", ErrRegGate, id)
			}
			if seenReg[id] {
				return fmt.Errorf("%w: validator %s registered twice in one block", ErrRegGate, id)
			}
			seenReg[id] = true
			if regH, ok := c.bondRegHeight[id]; ok && b.Height-regH < c.regMinInterval() && !c.restoresHeldStanding(id, r.Root) {
				return fmt.Errorf("%w: validator %s re-registered %d blocks after its last reg (R=%d)",
					ErrRegGate, id, b.Height-regH, c.regMinInterval())
			}
		}
		if err := c.validateBondRegWindow(r, nonces, b.Height); err != nil {
			return err
		}
	}
	return nil
}

// validateBondReg runs the per-registration objective checks for a given
// per-position nonce: a valid validator key, a signature over (root,size,nonce)
// binding the claim to that identity, a size clearing MinBond and the anti-
// release floor, and a space-time proof the injected verifier accepts. Shared by
// validateBondRegs (whole block) and ValidateBondReg (one peer-submitted renewal).
func (c *Chain) validateBondReg(r BondReg, nonce, height uint64) error {
	// A registration in a block below the witnessable era may carry that era's bare Ed25519
	// form (legacyEd); from v5 on it is hybrid only.
	v := c.MintVersion(height)
	if !keyWidthOK(v, r.Validator) {
		return fmt.Errorf("%w: bond registration has no valid validator key", ErrBadBondReg)
	}
	if legacyEd(v, r.Validator, r.Sig) {
		if !ed25519.Verify(r.Validator, r.signingBytes(nonce), r.Sig) {
			return fmt.Errorf("%w: validator %s signature", ErrBadBondReg, r.ValidatorID())
		}
	} else if !hybridsig.Verify(r.Validator, BondRegSigDomain, r.signingBytes(nonce), r.Sig) {
		return fmt.Errorf("%w: validator %s signature", ErrBadBondReg, r.ValidatorID())
	}
	if r.Size < c.cfg.MinBond {
		return fmt.Errorf("%w: validator %s size %d below MinBond %d", ErrBadBondReg, r.ValidatorID(), r.Size, c.cfg.MinBond)
	}
	if r.Size < c.cfg.MinBondBytes {
		return fmt.Errorf("%w: validator %s size %d below anti-release floor %d", ErrBadBondReg, r.ValidatorID(), r.Size, c.cfg.MinBondBytes)
	}
	if c.stackedActive(height) {
		return c.validateStackedBondReg(r, nonce)
	}
	if !c.verifyBond(r.Validator, r.Root, r.Size, nonce, r.Answer) {
		return fmt.Errorf("%w: validator %s space-time proof", ErrBadBondReg, r.ValidatorID())
	}
	return nil
}

// ValidateBondReg reports whether a single peer-submitted bond renewal would be
// accepted in a block extending the CURRENT head (H2 non-proposer renewal path).
// A proposer filters the renewals it received through this before including them,
// so one stale or forged submission can't poison the whole block; a receiver uses
// it to drop junk on arrival. False off the objective path (legacy ignores regs).
func (c *Chain) ValidateBondReg(r BondReg) bool {
	return c.ValidateBondRegErr(r) == nil
}

// ValidateBondRegErr is ValidateBondReg with the refusal REASON. A refused
// peer-submitted reg must be attributable from one field observation — the
// wedge hid for three billable runs partly because the receipt path
// dropped refusals silently (chainrole.go MsgSubmitBondReg), so the drop
// looked like discovery/egress from the outside. Never refuse silently (B5).
func (c *Chain) ValidateBondRegErr(r BondReg) error {
	if !c.objective() {
		return fmt.Errorf("bond reg refused: chain is not objective")
	}
	if c.cfg.StrictPayloads {
		if err := strictAnswer(&r); err != nil {
			return fmt.Errorf("%w: %v", ErrStrictPayload, err)
		}
	}
	head, next := c.Head()
	// pre-filter: refuse a submission the R-rule would refuse in the block
	// it would ride (height next). Without this an honest proposer includes it,
	// mints a block its OWN validity check rejects, and burns its proposer turn —
	// the gate must fail the reg at receipt, attributably, not the block at
	// commit. (Same reason the slashed filter lives proposer-side.)
	if c.regGateActive(next) {
		id := r.ValidatorID()
		if c.slashed[id] {
			return fmt.Errorf("%w: validator %s is slashed", ErrRegGate, id)
		}
		if regH, ok := c.bondRegHeight[id]; ok && next-regH < c.regMinInterval() {
			return fmt.Errorf("%w: validator %s re-registering %d blocks after its last reg (R=%d)",
				ErrRegGate, id, next-regH, c.regMinInterval())
		}
	}
	return c.validateBondRegWindow(r, c.recentBondRegNonces(head), next)
}

// validateSlashes verifies a block's on-chain equivocation records (F2): each
// must be a self-verifying double-sign proof — the culprit's own signatures over
// two DIFFERENT blocks at the SAME height, with both hashes RECOMPUTED from full
// bodies (never read from Pruned). A forged accusation fails CheckEquivocation,
// so an honest validator cannot be evicted (forged-slash griefing stays denied);
// the named reason rides under ErrBadSlash. The SlashesBytesCap ceiling is
// checked FIRST, before any signature work, so an over-size field costs the
// validator one encode, not a verification sweep. Enforced on every write path,
// every era.
func (c *Chain) validateSlashes(b *Block) error {
	if len(b.Slashes) == 0 {
		return nil
	}
	if n := SlashesEncodedSize(b.Slashes); n > SlashesBytesCap {
		return fmt.Errorf("%w: %d bytes (cap %d)", ErrSlashesBytesCapExceeded, n, SlashesBytesCap)
	}
	for i := range b.Slashes {
		e := &b.Slashes[i]
		if err := CheckEquivocation(e, c.ChainID(), c.EraFloor()); err != nil {
			return fmt.Errorf("%w: proof %d: %w", ErrBadSlash, i, err)
		}
		if !c.cfg.StrictPayloads {
			if e.Votes != nil {
				return fmt.Errorf("%w: proof %d: the compact vote form is valid only on a strict-payloads network", ErrBadSlash, i)
			}
			continue
		}
		if err := strictSlashForm(e); err != nil {
			return fmt.Errorf("%w: proof %d: %w", ErrBadSlash, i, err)
		}
		qualified := c.attesterQualified(e.CulpritID())
		if h, ok := e.evidenceHeight(); ok {
			qualified = c.attesterQualifiedAt(e.CulpritID(), h)
		}
		if !qualified {
			return fmt.Errorf("%w: proof %d: %w", ErrBadSlash, i, ErrStrictSlashCulprit)
		}
	}
	return nil
}

// SlashesEncodedSize is the canonical CBOR size of a Slashes field — the quantity
// SlashesBytesCap bounds. The proposer uses it to pack pendingSlashes under the cap.
func SlashesEncodedSize(s []Equivocation) int {
	if len(s) == 0 {
		return 0
	}
	raw, err := encMode.Marshal(s)
	if err != nil {
		panic(err) // canonical encoding of our own struct cannot fail
	}
	return len(raw)
}

// BondedSize reports the objective on-chain bonded size for id (0 if none).
// Exposed for observability and tests.
func (c *Chain) BondedSize(id ports.NodeID) int64 { return c.bonded[id] }

// BondQualified reports whether id holds a committed bond at or above the network's
// bond floor and has not been slashed: the party a slash can reach. A network with no
// bond floor qualifies nobody, because a bond of nothing is nothing to lose.
func (c *Chain) BondQualified(id ports.NodeID) bool {
	return c.cfg.MinBond > 0 && !c.slashed[id] && c.bonded[id] >= c.cfg.MinBond
}

// ProposerEligible reports whether id currently qualifies to propose — the same
// rule ValidateProposal applies. Read-only probe for the node layer, so a
// validator can decide whether a proposal is worth attempting (the
// bond-registration drain) without paying a doomed gather.
func (c *Chain) ProposerEligible(id ports.NodeID) bool { return c.proposerQualified(id) }

// EligibleProposers is the sorted set of validators currently qualified to
// propose, derived ONLY from committed chain state (the anchor set during the
// launch window, the bonded/epoch set after) — so every honest replica computes
// the SAME list. The drain uses it to designate a single proposer per
// height (ids[height % len]): without a deterministic designation two eligible
// proposers drain-race the same height, cross-attest each other's conflicting
// blocks on a small young network, and read each other's signatures as
// equivocation — two honest anchors slashing each other into a wedged chain
// (observed in the failing-first repro).
func (c *Chain) EligibleProposers() []ports.NodeID {
	seen := make(map[ports.NodeID]bool)
	var out []ports.NodeID
	add := func(id ports.NodeID) {
		if !seen[id] && c.proposerQualified(id) {
			seen[id] = true
			out = append(out, id)
		}
	}
	for id := range c.cfg.Anchors {
		add(id)
	}
	if c.epochsEnabled() && c.matureEpoch {
		for id := range c.epochSet {
			add(id)
		}
	} else {
		for id := range c.bonded {
			add(id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytesLess(out[i][:], out[j][:]) })
	return out
}

// AttesterEligible reports whether id's attestation would currently count
// toward quorum — the same rule ValidateCommit applies. Read-only probe for the
// node layer: a gather that solicits attestations from unqualified peers
// collects signatures that then don't count, failing its own commit — so the
// drain filters its attester set through this.
func (c *Chain) AttesterEligible(id ports.NodeID) bool { return c.attesterQualified(id) }

// AttesterEligibleAt is AttesterEligible for the block at height h — identical
// everywhere except the operator-directed recovery boundary, where the
// governing set is the live re-base (attesterQualifiedAt). The gather must
// SOLICIT from the same set validation will count: a live-but-unfrozen
// member's weight is in the recovery denominator, so a frozen-set solicitation
// filter could leave the assembling coalition short of the very bar it is
// measured against (the size-set/membership-set law, at the wire).
func (c *Chain) AttesterEligibleAt(id ports.NodeID, h uint64) bool {
	return c.attesterQualifiedAt(id, h)
}

// IsBonded reports whether id is a qualified bond-distinct identity in the COMMITTED
// on-chain bond ledger: its bonded size clears MinBond and it has not been slashed.
// This is the LIVE admission bar (what attesterQualified reads outside a mature
// epoch; within one, qualification is the epoch snapshot — Condition A),
// exposed so the demand bank's P3b bonded-fetcher credential prices fake demand onto
// exactly the Sybil-priced identity supply C2 measures. Always false in legacy mode
// (MinBond 0).
func (c *Chain) IsBonded(id ports.NodeID) bool {
	return c.cfg.MinBond > 0 && !c.slashed[id] && c.bonded[id] >= c.cfg.MinBond
}

// BondRenewalDue reports whether validator id should (re)register its bond in the
// NEXT proposed block. True if it holds no committed bond yet (first registration),
// or — when a TTL is set — its latest registration has passed the renewal point
// (halfway to expiry, leaving margin so a single dropped renewal cannot lapse
// standing). False once bonded and comfortably within the TTL.
//
// This gates F6 "proposing IS registering" (and the H2 non-proposer renewal): a
// bonded validator re-registering on EVERY proposal re-embeds its full space-time
// proof in every block for no gain — the LATEST registration already stands — which
// on a real cross-region network bloated every block past what attestation could
// carry in time and WEDGED the chain after the first bond. It also raised the
// participation floor (build-immutable #4) and the per-block bandwidth. Only
// the not-yet-bonded and the genuinely-due-for-renewal cases justify the proof.
func (c *Chain) BondRenewalDue(id ports.NodeID) bool {
	if !c.objective() {
		return false
	}
	if c.bonded[id] < c.cfg.MinBond {
		return true // not yet in the objective set (or lapsed) — register
	}
	if c.cfg.BondTTLBlocks == 0 {
		return false // no expiry configured — one registration stands
	}
	_, next := c.Head() // height of the block being proposed next
	// renewal PHASE-JITTER: validators
	// that all registered near genesis hit TTL/2 together, so 5–7 space-time proofs
	// land in ONE block every few heights — and each attester
	// verifies every proof on the gather's critical path before it will sign,
	// inflating the two-phase gather latency on the 1 vCPU box (the deep-drive
	// crawl; real networks spread naturally via organic join-times).
	//
	// Shift the renewal point onto a per-identity ABSOLUTE grid — period
	// TTL/2, phase = offset(id) — rounded to the NEAREST grid point within
	// ±TTL/4 of the plain TTL/2 due point. This spreads the genesis-aligned
	// fleet's FIRST renewal across [TTL/4, 3·TTL/4 (so ~1 reg lands per
	// block), while leaving the PERIOD exactly TTL/2 on every LATER cycle:
	// after a renewal bondRegHeight lands on the grid, so the next due point
	// is bondRegHeight + TTL/2 unchanged. That keeps re-registration frequency
	// (the bloat bound) AND the renewal margin (≥ TTL/4 to expiry) intact —
	// only the phase differs per identity. CLIENT-SIDE PACING ONLY:
	// BondRenewalDue gates the node's own drain/submit decision, never block
	// validation, so this changes WHEN an identity re-proves, never a
	// consensus rule; the TTL denomination and its couplings are untouched.
	// Small-TTL (< 4) falls back to the plain point.
	return next >= c.renewalDueHeight(id)
}

// renewalDueHeight computes the phase-jittered renewal point for id: the
// nearest per-identity grid point (period TTL/2, phase offset(id)) to the plain
// TTL/2 due point, clamped to respect the R-rule. Factored out of
// BondRenewalDue so the phase/clamp arithmetic is directly testable.
func (c *Chain) renewalDueHeight(id ports.NodeID) uint64 {
	period := c.cfg.BondTTLBlocks / 2
	due := c.bondRegHeight[id] + period
	if period >= 2 {
		phase := renewalPhaseOffset(id, period)
		r := (due + period - phase) % period // due's offset above the grid, in [0, period)
		if r <= period/2 {
			due -= r // round down to the nearest grid point
		} else {
			due += period - r // round up
		}
		// The nearest grid point can sit CLOSER to the last committed reg
		// than the R-rule allows (rounding reaches down to TTL/4, and R =
		// K+2 can exceed TTL/4 — 10 vs 8 at the field TTL=32), so the
		// renewal submitted there is refused every sweep ("re-registering
		// 9 blocks after its last reg") until the chain outruns R. Clamp
		// to the rate bound instead: at most ONE off-grid cycle (the next
		// due point re-rounds from the new reg height and re-aligns to
		// the grid), never a shortened steady-state period (an on-grid
		// reg's next due point is a full period away, which the R cap <
		// TTL/2 always clears), and — unlike jumping to the NEXT grid
		// point — never past the TTL at small TTLs (R < TTL/2 ≪ expiry).
		// Client-side pacing only, like the jitter itself: no consensus
		// rule changes.
		if min := c.bondRegHeight[id] + c.regMinInterval(); due < min {
			due = min
		}
	}
	return due
}

// renewalPhaseOffset is a deterministic per-identity offset in [0, window used
// to spread bond renewals across the TTL window. A pure function of the
// identity, so the pacing is stable and every replica agrees on any node's
// timing (it is not consensus-relevant, but determinism keeps it debuggable).
func renewalPhaseOffset(id ports.NodeID, window uint64) uint64 {
	if window == 0 {
		return 0
	}
	return binary.BigEndian.Uint64(id[:8]) % window
}

// IsSlashed reports whether id has been evicted for a proven equivocation (F2).
func (c *Chain) IsSlashed(id ports.NodeID) bool { return c.slashed[id] }

// CanonicalIssuers returns the objective issuer set for privacy-preserving token
// acquisition (M0 privacy D3 / F4 §2c): the on-chain bonded validators in a
// DETERMINISTIC order — bonded size descending, then NodeID ascending — so every
// publisher asks the SAME validators, and the subset it chose leaks nothing to a
// colluding issuer minority correlating who-asked-whom. Because it reads the
// on-chain bond (not the local reputation view), every replica computes the
// identical set — the same objectivity that heals fork-choice (F6). Returns at
// most max entries (all if max <= 0). Before the hand-off the launch anchors follow the bonded
// validators. Empty only off the objective path, or after the hand-off with nobody bonded: the
// caller then falls back to its own peer list, which is the pre-D3 behavior.
//
// The set is the one whose signatures a token is checked against (attesterQualified): during a
// mature epoch the members of the set frozen at the last boundary, ranked by their frozen weight,
// and otherwise the bonded validators. Ranking the live bonded set after the hand-off put a
// validator that bonded since the boundary first, and the chain refused every token it signed
// (field sheet 6dcb9644-49902: "0 of 2"). An idle chain commits no block, so no boundary rotated
// the set and the refusal held for the rest of the run.
func (c *Chain) CanonicalIssuers(max int) []ports.NodeID {
	if len(c.cfg.TokenIssuers) > 0 {
		// Publishing is closed: the genesis names the only signers a token may carry, so they are
		// the set every publisher asks, in their committed (sorted) order.
		out := append([]ports.NodeID(nil), c.cfg.TokenIssuers...)
		if max > 0 && len(out) > max {
			out = out[:max]
		}
		return out
	}
	type bonded struct {
		id   ports.NodeID
		size int64
	}
	src, floor := c.bonded, c.cfg.MinBond
	if c.objective() && c.epochsEnabled() && c.matureEpoch {
		// The governing set, as attesterQualified reads it: membership qualifies, so a member
		// whose bond lapsed mid-epoch keeps its place until the next rotation.
		src, floor = c.effectiveEpochSet(0), 0
	}
	list := make([]bonded, 0, len(src))
	for id, size := range src {
		if size >= floor && size > 0 && !c.slashed[id] {
			list = append(list, bonded{id, size})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].size != list[j].size {
			return list[i].size > list[j].size // heavier bond first
		}
		return bytesLess(list[i].id[:], list[j].id[:]) // deterministic tiebreak
	})
	out := make([]ports.NodeID, 0, len(list)+len(c.cfg.Anchors))
	listed := make(map[ports.NodeID]bool, len(list))
	for _, e := range list {
		out = append(out, e.id)
		listed[e.id] = true
	}
	// Before the hand-off a launch anchor signs tokens on its anchor standing (attesterQualified),
	// bonded or not, so it is listed too: after the bonded validators, in ID order. Without this
	// a new network's set is empty until its anchors' stacked bonds complete (a day or more at
	// the default draw window), and a publisher that names fewer peers than the token quorum
	// cannot publish. After the hand-off an anchor is listed only on its bond, as it signs.
	if c.objective() {
		for _, id := range SortedAnchors(c.cfg.Anchors) {
			if !listed[id] && c.launchAnchor(id) && !c.slashed[id] { // launchAnchor is false once handed off
				out = append(out, id)
			}
		}
	}
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out
}

// tokenSigners is the signer rule for publish and takedown fee tokens: membership in the genesis
// TokenIssuers when the network closes publishing, and otherwise qualified (the validator rule).
func (cfg Config) tokenSigners(qualified func(ports.NodeID) bool) func(ports.NodeID) bool {
	if len(cfg.TokenIssuers) == 0 {
		return qualified
	}
	return cfg.IsTokenIssuer
}

// TokenSignerMayCount reports whether a signature by id could count toward a token's quorum at the
// head: a genesis issuer on a closed-publishing network, otherwise a qualified attester (the
// tokenSigners rule the check applies). The node fetches an unknown signer's issuer key only for
// such an id, so a token naming arbitrary IDs cannot make it fetch keys for them.
func (c *Chain) TokenSignerMayCount(id ports.NodeID) bool {
	return c.cfg.tokenSigners(func(v ports.NodeID) bool { return c.attesterQualified(v) })(id)
}

// IsTokenIssuer reports whether id is one of the genesis TokenIssuers.
func (cfg Config) IsTokenIssuer(id ports.NodeID) bool {
	for _, x := range cfg.TokenIssuers {
		if x == id {
			return true
		}
	}
	return false
}

// PublishingClosed reports whether this network's genesis names its only token issuers.
func (c *Chain) PublishingClosed() bool { return len(c.cfg.TokenIssuers) > 0 }

// SetIssuerKeyFetch gives the chain the issuer public keys a token is checked against on a network
// that pins none in its genesis (a strict closed-publishing network checks only its pinned keys).
// How many signatures a token needs is not set here: it is the genesis-committed
// Config.TokenQuorum, so no node's local setting can change what its validity accepts.
func (c *Chain) SetIssuerKeyFetch(issuerKey func(ports.NodeID) *rsa.PublicKey) {
	c.issuerKey = issuerKey
}

// TokenQuorum is how many validator signatures a publish token must carry for an entry to be
// accepted on this chain, as its genesis commits (Config.TokenQuorum); 0 when tokens are not
// required. On a closed-publishing network it is also how many issuer endorsements an entry carries.
func (c *Chain) TokenQuorum() int { return c.cfg.TokenQuorum }

// Mature reports whether the network has decentralized enough for the launch-
// window anchors to no longer be required: its NAKAMOTO COEFFICIENT over the
// non-anchor bonded set is at least MatureValidators (H4 /). Unlike the old
// head-count of distinct validators — which one operator could trip by spinning up
// many minimum bonds, then capture consensus once the wheels shed — this is
// cost-to-corrupt over bond-distinct operators: a set whose weight is dominated by
// a few bonds has a LOW coefficient and stays immature no matter how many satellite
// keys are added. It reads the CURRENT bonded set — the LIVE metric. It does NOT
// gate the anchors: that is the one-way latch EverMature, so a later drop in
// decentralization can never re-arm the wheels. Mature vs EverMature diverge only
// in the de-maturation window, which the real-bond super-quorum handles. Legacy
// mode has no on-chain bonded set, so it falls back to the head count of distinct
// qualified validators seen.
func (c *Chain) Mature() bool {
	if c.cfg.MatureValidators <= 0 {
		return true
	}
	return c.matureNow()
}

// applyMaturityLatch advances the maturity window for block h and trips the one-way latch once
// the network has been mature at every block of a run at least MatureWindowBlocks long.
// matureSince records the run's first height plus one; a block that is not mature ends the run.
func (c *Chain) applyMaturityLatch(h uint64) { c.applyMaturityLatchAt(h, BlockVersionWitnessable) }

// applyMaturityLatchAt is applyMaturityLatch for a block of version v. From v5 on, the latch also
// requires a strict majority of the genesis anchors bonded (anchorMajorityIn): the hand-off must not
// fire into a set the founders' anchors are missing from. A block of an earlier era keeps its
// frozen rule.
func (c *Chain) applyMaturityLatchAt(h, v uint64) {
	if c.everMature {
		return
	}
	if !c.Mature() || (v >= BlockVersionWitnessable && !c.anchorMajorityIn(c.qualified)) {
		c.matureSince = 0
		return
	}
	if c.matureSince == 0 {
		c.matureSince = h + 1
	}
	if maturityRunComplete(c.matureSince, h, c.cfg.MatureWindowBlocks) {
		c.everMature = true
	}
}

// THE HAND-OFF NEEDS THE FOUNDERS' ANCHORS. A network
// hands off only once a strict majority of its genesis anchors, ⌊A/2⌋+1, hold a qualified bond (at or
// above MinBond, not slashed). With stacked bonds an anchor can take a day or more to bond; without
// this a network could freeze a set of strangers alone, and they could then leave a late anchor's
// steps out of every block. The latch requires it, and so does the freeze that hands off
// (rotateEpoch), since a bond can lapse between the two. Until the hand-off the founders' anchors
// decide what enters the chain; a network hands off when its founders let it, and silt makes that
// visible on chain. A network with no anchors has no such clause.
func (c *Chain) anchorMajorityIn(set map[ports.NodeID]int64) bool {
	ids := make(map[ports.NodeID]struct{}, len(set))
	for id := range set {
		ids[id] = struct{}{}
	}
	return anchorMajorityOf(c.cfg.Anchors, ids)
}

// anchorMajorityOf is the shared predicate: whether at least ⌊A/2⌋+1 of anchors are in set. The node
// passes its qualified map, the floor box its reconstructed post-qualified id-set.
func anchorMajorityOf(anchors map[ports.NodeID]bool, set map[ports.NodeID]struct{}) bool {
	if len(anchors) == 0 {
		return true
	}
	n := 0
	for id, isAnchor := range anchors {
		if _, ok := set[id]; isAnchor && ok {
			n++
		}
	}
	return n >= len(anchors)/2+1
}

// AnchorsBonded reports how many of the genesis anchors hold a qualified bond, and how many there
// are: the "hand-off held: n of A anchors bonded" line.
func (c *Chain) AnchorsBonded() (bonded, anchors int) {
	for id, isAnchor := range c.cfg.Anchors {
		if _, ok := c.qualified[id]; isAnchor && ok {
			bonded++
		}
	}
	return bonded, len(c.cfg.Anchors)
}

// maturityRunComplete reports whether a run of maturity that began at height since-1 has, at
// height h, lasted at least window blocks (h counted). A window of 0 or 1 completes at once.
func maturityRunComplete(since, h, window uint64) bool {
	if window <= 1 {
		return true
	}
	return h+2-since >= window
}

// EverMature reports the one-way maturity LATCH: whether the network has been
// mature at ANY committed height. This — not the live Mature — is what gates the
// launch anchors, so once a network first decentralizes the anchors never re-arm. A
// pure function of the committed blocks (see the everMature field).
func (c *Chain) EverMature() bool { return c.everMature }

// RegimeState is the derived consensus-regime snapshot a replica holds — the
// state whose live-vs-replay divergence wedged the field run's val-d.
// Exposed so the daemon can PRINT it at every restore and the next
// divergence names the map that failed to rebuild, instead of hiding behind
// a validation error. Diagnostic only; changes no rule.
type RegimeState struct {
	EverMature, MatureEpoch bool
	ValidatorsSeen, Bonded  int
	EpochStart              uint64
	EpochSetSize            int
}

func (c *Chain) Regime() RegimeState {
	return RegimeState{
		EverMature: c.everMature, MatureEpoch: c.matureEpoch,
		ValidatorsSeen: len(c.validatorsSeen), Bonded: len(c.bonded),
		EpochStart: c.epochStart, EpochSetSize: len(c.epochSet),
	}
}

// matureNow is the LIVE maturity metric over the CURRENT bonded set. Mature wraps
// it; the latch (everMature) is what gates anchors. The two diverge exactly in the
// de-maturation window (everMature && !matureNow): the network matured, then
// concentration/attrition dropped it back below the bar — handled by the real-bond
// super-quorum, never by re-arming anchors.
func (c *Chain) matureNow() bool {
	if !c.objective() {
		n := 0
		for id := range c.validatorsSeen {
			if !c.cfg.Anchors[id] {
				n++
			}
		}
		return n >= c.cfg.MatureValidators
	}
	// Objective maturity gates on the OPERATOR-discounted coefficient AND the
	// address-diverse coefficient (A axis, D-C2), whichever is smaller — so a stake
	// split across many keys must clear MatureValidators × M distinct bonds AND
	// MatureValidators distinct declared domains. At M=1 with no domains set this
	// is the plain bond-distinct coefficient (unchanged behavior). min only ever
	// RAISES the bar to shed, so it can never weaken an existing config.
	return c.MatureCoefficient() >= c.cfg.MatureValidators && c.C2Metric().TotalBondedBytes >= c.cfg.MatureBondedBytes
}

// MatureCoefficient is the operator-and-domain-distinct bonded-distinctness count over
// the COMMITTED ledger — min(NakamotoOperators, NakamotoDomains) from C2Metric — the
// exact quantity the maturity shed gates on (matureNow). It is the shipped H metric the
// CT-1 conditional theorem measures its honest-arrival count A(t) by (research
// C1-maturity-before-capture-CONDITIONAL-THEOREM-LIFT-2026-08-27, §2.1): the honest
// operator/domain-distinct arrival count at height t. Exposed so an observer can RECORD
// the arrival RATE λ_H = ΔA/Δheight for the floor-exit alarm the research owes WITHOUT
// a second, driftable definition of the distinctness metric — the shed and the λ_H floor
// must count the same thing or the floor parameterizes a different quantity than the
// theorem binds (T_mature ≤ M_req / λ_H). Pure read of committed state; changes no rule.
func (c *Chain) MatureCoefficient() int {
	m := c.C2Metric()
	k := m.NakamotoOperators
	if m.NakamotoDomains < k {
		k = m.NakamotoDomains
	}
	return k
}

// C2 is the concentration measurement behind the "no quiet capture" axis:
// cost-to-corrupt over bond-distinct participants, computed from the COMMITTED
// on-chain bond ledger (c.bonded) — never gossip, which kills the "lie about your
// size" skew half outright — plus the conservative operator-margin discount that
// stands in for the (impossible-on-chain) key→operator clustering, bounding the
// split half. It is ONE measurement, consumed by the maturity shed (Mature) and
// published for observability (chain-status); the private-lookup committee
// is the third intended consumer.
type C2 struct {
	// NakamotoBonds is the fewest bond-distinct participants whose combined
	// committed weight EXCEEDS the Byzantine fraction (⌊total/3⌋) of the
	// participating weight — the raw cost-to-corrupt coefficient over distinct
	// BONDS (k̂). Weight-aware: a set dominated by one bond yields 1 no matter how
	// many satellite keys are added, so one operator can't cheaply inflate it by size.
	NakamotoBonds int
	// NakamotoOperators is the CONSERVATIVE lower bound on distinct OPERATORS,
	// ⌊NakamotoBonds / M⌋ for operator margin M: since one operator may split a
	// stake across up to ~M keys and on-chain data carries no operator label, the
	// true operator count k* ≥ k̂/M. This is the number the shed actually gates on,
	// so a splitter must clear k·M distinct bonds — the split-half defense. At M=1
	// (default) it equals NakamotoBonds. HEURISTIC by theorem (Kwon): only as tight
	// as M is honest; M_est under adversarial NodeID placement is unquantified
	// (carry margin, D-C2 /).
	NakamotoOperators int
	// CostToCorruptBytes is the bonded weight an attacker must control to reach the
	// fault threshold: ⌊total/3⌋ + 1 (one byte past the Byzantine fraction).
	CostToCorruptBytes int64
	// TotalBondedBytes is the participating committed bonded weight the metric is over.
	TotalBondedBytes int64
	// Participants is the number of distinct qualified bonds counted.
	Participants int
	// Margin is the operator margin M the coefficient was discounted by (≥1).
	Margin int
	// NakamotoDomains is the Nakamoto coefficient over ADDRESS-DIVERSE groups (A axis,
	// D-C2): the fewest DISTINCT declared failure-domains whose combined weight exceeds
	// ⌊total/3⌋. Bonds sharing a declared domain aggregate into one group, so a stake
	// split across many keys in one domain does not inflate it — only distinct domains
	// do. With no domains set it equals NakamotoBonds (unchanged). The maturity shed
	// gates on min(NakamotoOperators, NakamotoDomains), so a splitter must clear BOTH
	// k·M distinct bonds AND k distinct domains. Weak signal: a domain is
	// SELF-ASSERTED (declared and gossiped, trusted verbatim — NOT transport-verified
	// against the observed /24), so it prices an equal-/24 split but a splitter that
	// declares distinct domains evades it — pricing, not proof.
	NakamotoDomains int
	// DistinctDomains is the number of address-diversity groups counted (distinct
	// non-zero declared domains + each unset-domain bond as its own group).
	DistinctDomains int
	// HHI is the Herfindahl–Hirschman concentration index over the participating
	// bonds: Σ(share²) ∈ [1/n, 1]. 1 = one bond holds everything; 1/n = perfectly
	// even. A high HHI is the **honest-whale** signal C2 cannot close on-chain (Kwon):
	// surfaced as an out-of-band observability veto — measurement that makes
	// concentration LOUD, never consensus enforcement (D-C2 / F-1 follow-up).
	HHI float64
	// Gini is the Gini coefficient of the bonded-weight distribution ∈ [0,1]:
	// 0 = perfectly even, →1 = one holder. A companion inequality signal to HHI.
	Gini float64
	// TopShare is the largest single bond's fraction of participating weight ∈ [0,1].
	// The most interpretable capture signal: a bond approaching ⅓ is one step from
	// the Byzantine capture fraction (⌊total/3⌋) — the honest-whale alarm threshold.
	TopShare float64
	// WeightUniformity is the evenness of the bonded-weight distribution: the
	// effective participant count (1/HHI, the order-2 Hill number) over the
	// actual count ∈ 0,1]. →1 = every bond identical (perfectly uniform); →1/n =
	// one bond dominates. It is the COUNT/ENTROPY companion the
	// weight-concentration signals (HHI, Gini, TopShare) are BLIND to: an
	// equal-bond SPLIT — one operator posting N identical min-bonds across N keys
	// — drives HHI→1/n, Gini→0, TopShare→1/n (all reading "maximally
	// decentralized") while WeightUniformity→1 with a LARGE Participants count.
	// That "many atoms, implausibly uniform" fingerprint is the naive splitter's
	// tell, invisible to the weight signals (colluding-validator).
	// NECESSARY-NOT-SUFFICIENT: healthy decentralization is also uniform, and a
	// splitter that VARIES its bond sizes evades it, so it does NOT close the
	// honest-whale/M_est residue — it is surfaced so an operator correlating with
	// OUT-OF-BAND address/timing diversity can tell an implausibly perfect split
	// from real decentralization. Observability, never enforcement.
	WeightUniformity float64
}

// C2Metric computes the concentration measurement over the participating,
// qualified, committed bonds — validators that have ATTESTED a committed block
// (validatorsSeen, so a malicious genesis cannot DECLARE a fake-decentralized set)
// AND still hold a live bond ≥ MinBond, minus anchors and slashed keys. It reads
// CURRENT bonds, so a lapsed (TTL) bond drops out and the coefficient can fall.
// That does not undo the maturity latch, which is one-way. Pure function of the
// committed chain state.
func (c *Chain) C2Metric() C2 {
	sizes := make([]int64, 0, len(c.validatorsSeen))
	domainWeight := make(map[uint64]int64) // A axis: non-zero domains aggregated
	var zeroDomainWeights []int64          // domain 0 (unset) → each its own group
	var total int64
	for id := range c.validatorsSeen {
		if c.cfg.Anchors[id] || c.slashed[id] {
			continue
		}
		if sz := c.bonded[id]; sz >= c.cfg.MinBond {
			sizes = append(sizes, sz)
			total += sz
			if d := c.bondDomain[id]; d != 0 {
				domainWeight[d] += sz // same declared domain → one group (no split inflation)
			} else {
				zeroDomainWeights = append(zeroDomainWeights, sz) // unset → independent
			}
		}
	}
	m := C2{TotalBondedBytes: total, Participants: len(sizes), Margin: c.operatorMargin()}
	if total == 0 {
		return m
	}
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] > sizes[j] }) // largest first
	threshold := total / 3
	m.CostToCorruptBytes = threshold + 1
	var cum int64
	m.NakamotoBonds = len(sizes) // all needed unless the loop finds fewer
	for i, sz := range sizes {
		cum += sz
		if cum > threshold {
			m.NakamotoBonds = i + 1
			break
		}
	}
	m.NakamotoOperators = m.NakamotoBonds / m.Margin // ⌊k̂/M⌋, conservative
	// A axis: NakamotoDomains is the Nakamoto coefficient over ADDRESS-DIVERSE
	// groups — bonds sharing a declared domain aggregate into one group, so splitting
	// a stake across many keys in ONE domain does NOT inflate the count; only distinct
	// declared domains do (the earned-per-network-position cost the flat margin M only
	// assumes). Domain 0 (unset) is independent, so a chain with no domains set yields
	// NakamotoDomains == NakamotoBonds — behavior identical to a pre-A-axis chain.
	groups := make([]int64, 0, len(domainWeight)+len(zeroDomainWeights))
	for _, w := range domainWeight {
		groups = append(groups, w)
	}
	groups = append(groups, zeroDomainWeights...)
	m.DistinctDomains = len(groups)
	sort.Slice(groups, func(i, j int) bool { return groups[i] > groups[j] })
	var gcum int64
	m.NakamotoDomains = len(groups)
	for i, w := range groups {
		gcum += w
		if gcum > threshold {
			m.NakamotoDomains = i + 1
			break
		}
	}
	// Concentration observability (D-C2 / F-1 follow-up): HHI, Gini, and the top
	// bond's share. C2 cannot CLOSE the honest-whale residue on-chain (Kwon), so this
	// is an out-of-band veto that makes a concentration event LOUD — measurement, not
	// enforcement. sizes is sorted largest-first; ftotal > 0 here.
	n := len(sizes)
	ftotal := float64(total)
	m.TopShare = float64(sizes[0]) / ftotal
	var hhi, giniNum float64
	for i, sz := range sizes {
		share := float64(sz) / ftotal
		hhi += share * share
		// Gini numerator for a DESCENDING-sorted distribution: Σ (n−1−2i)·xᵢ.
		giniNum += float64(n-1-2*i) * float64(sz)
	}
	m.HHI = hhi
	m.Gini = giniNum / (float64(n) * ftotal)
	// WeightUniformity = effective participants (1/HHI, order-2 Hill number) /
	// actual participants. Equal bonds → HHI=1/n → 1/HHI=n → uniformity=1 (the
	// equal-split fingerprint the weight signals read as "decentralized");
	// concentration pulls it toward 1/n. Companion count/entropy signal,
	// observability only.
	if hhi > 0 {
		m.WeightUniformity = (1.0 / hhi) / float64(n)
	}
	return m
}

// operatorMargin is M, the conservative keys-per-operator inflation factor the C2
// coefficient is discounted by. 0/unset resolves to 1 (no discount — the legacy /
// sim / single-operator default), so existing deployments are unaffected; a real
// untrusted deployment sets it > 1 in genesis to demand a splitter clear k·M bonds.
func (c *Chain) operatorMargin() int {
	if c.cfg.OperatorMargin < 1 {
		return 1
	}
	return c.cfg.OperatorMargin
}

// Revoked reports whether root has been taken down by a committed
// revocation record.
func (c *Chain) Revoked(root ports.Hash) bool { return c.revoked[root] }

// The takedown-transparency operations logged as CT events.
const (
	RevOp   byte = 'R' // a root was revoked (taken down)
	UnrevOp byte = 'U' // a prior revocation was reversed
)

// RevocationLeaf is the canonical transparency-log entry for one takedown event:
// H("silt/revlog/v1" ‖ op ‖ root ‖ height). Exported so an independent auditor can
// reconstruct the leaf from public block data and check an inclusion proof.
func RevocationLeaf(op byte, root ports.Hash, height uint64) ports.Hash {
	b := make([]byte, 0, 16+1+len(root)+8)
	b = append(b, []byte("silt/revlog/v1")...)
	b = append(b, op)
	b = append(b, root[:]...)
	for i := 0; i < 8; i++ {
		b = append(b, byte(height>>(8*(7-i))))
	}
	return ports.HashBytes(b)
}

// RevocationLogRoot is the current Merkle Tree Head over every honored
// revocation/un-revocation, in commit order — the log's tamper-evident commitment.
func (c *Chain) RevocationLogRoot() ports.Hash { return c.revLog.Root() }

// RevocationLogSize is the number of takedown events logged so far.
func (c *Chain) RevocationLogSize() int { return c.revLog.Size() }

// RevocationLogRootAt is the historical log root at a given event count — what a
// consistency proof is checked against.
func (c *Chain) RevocationLogRootAt(size int) (ports.Hash, error) { return c.revLog.RootAt(size) }

// RevocationInclusionProof proves takedown event `index` is in the log at `size`.
func (c *Chain) RevocationInclusionProof(index, size int) ([]ports.Hash, error) {
	return c.revLog.InclusionProof(index, size)
}

// RevocationConsistencyProof proves the log at size m is a prefix of size n — that
// no logged takedown was ever silently removed or reordered.
func (c *Chain) RevocationConsistencyProof(m, n int) ([]ports.Hash, error) {
	return c.revLog.ConsistencyProof(m, n)
}

// Head returns the current tip hash and the height the NEXT block must
// carry. An empty chain expects height 0 with a zero Prev.
func (c *Chain) Head() (ports.Hash, uint64) {
	if c.blocks.Len() == 0 {
		return ports.Hash{}, 0
	}
	last := c.blocks.Last()
	return last.Hash(), last.Height + 1
}

// ChainID is this chain's NETWORK IDENTITY: the height-0 block's Hash.
//
// It is the SAME quantity Reconcile already refuses a fork on (ErrForeignGenesis) and the
// freeze manifest classes as "NETWORK IDENTITY, and moving it is not an era, it is a new
// network" — this method only names it and puts it inside the era-4 signature preimage
// (consensusSigBytesV5), so a signature made on one silt network can never be evidence on
// another.
//
// The ZERO hash for a chain that holds no genesis. That is not a chain id and verifyAtt
// refuses every v5 form under it, so a caller that forgets to bind one gets a refusal rather
// than a verification against "network zero". Callers that need the distinction as a positive
// fact (the floor box at construction) check for the zero explicitly.
//
// Derived from committed history, so every replica — live, replaying or auditing — computes the
// identical value; blocks[0].Hash memoizes on the stored block, so this is O(1) after first
// call.
func (c *Chain) ChainID() ports.Hash {
	if c.blocks.Len() == 0 {
		return ports.Hash{}
	}
	return c.blocks.At(0).Hash()
}

// EpochBlocks returns the configured epoch length in blocks (0 = epochs disabled).
// Read-only getter of a config value; it changes no rule. The relay lane uses it
// to derive a sequential epoch index (head height / EpochBlocks) for epoch-tied
// seen-map eviction. See core/node/relayrole.go.
func (c *Chain) EpochBlocks() uint64 { return c.cfg.EpochBlocks }

// ConfigQuorum returns the operator's Config.Quorum — the proposer-side GATHER
// target, NOT a validity term in
// objective mode with Byzantine sizing (see RequiredQuorum). Read-only getter of
// a config value; it changes no rule. gatherTwoPhase reads it so every proposal
// path gathers max(ConfigQuorum, RequiredQuorum) whatever floor its caller passed.
func (c *Chain) ConfigQuorum() int { return c.cfg.Quorum }

// GatherFloor is the proposer's policy floor for the attestations it gathers on a block at height
// h, given floor = max(the caller's floor, Config.Quorum). It is node policy, never validity: the
// gather target is max(GatherFloor, RequiredQuorum), and RequiredQuorum is never capped.
//
//   - Non-objective, or -byzantine-quorum=false: floor, unchanged. RequiredQuorum is Config.Quorum
//     there, so the floor IS the validity bar.
//   - A mature epoch: 0. The bar is the more-than-two-thirds frozen-weight rule, and the gather
//     completes the moment it holds. The operator's -quorum used to floor it as well, which cost the
//     set its fault tolerance (with four members and -quorum 3 every member was needed) and, once
//     the set shrank below -quorum + 1 through lapses, slashes or evictions, stopped the chain for
//     good: a stopped chain commits no lapse and seats no new bond. The floor stayed on after the
//     hand-off only to keep binaries from before RequiredQuorum was derived (8 Sep 2026) in step,
//     and no network this release can join runs one.
//   - Objective, before the hand-off: min(floor, supply), supply being the attesters other than the
//     proposer that could sign at h. A floor above what the governing set can supply can never be
//     met.
func (c *Chain) GatherFloor(floor int, h uint64, proposer ports.NodeID) int {
	if !c.cfg.ByzantineQuorum || !c.objective() {
		return floor
	}
	if c.epochsEnabled() && c.matureEpoch {
		return 0
	}
	supply := 0
	counted := make(map[ports.NodeID]bool)
	consider := func(id ports.NodeID) {
		if id == proposer || counted[id] {
			return
		}
		counted[id] = true
		if c.attesterQualifiedAt(id, h) {
			supply++
		}
	}
	for id, isAnchor := range c.cfg.Anchors {
		if isAnchor {
			consider(id)
		}
	}
	for id := range c.bonded {
		consider(id)
	}
	for id := range c.epochSet {
		consider(id)
	}
	if floor > supply {
		return supply
	}
	return floor
}

func (c *Chain) Len() int { return c.blocks.Len() }

// BlockAt returns the committed block at height, which is below Len. A block
// released from memory is read back from the chain's archive.
func (c *Chain) BlockAt(height uint64) Block { return *c.blocks.At(int(height)) }

// CarriesHeavyProofsAt reports whether the block at height still carries a heavy
// bond proof. A released block never does, since only blocks without one are
// released, so the answer never reads the archive.
func (c *Chain) CarriesHeavyProofsAt(height uint64) bool {
	i := int(height)
	if i >= c.blocks.Len() || (c.blocks.Released(i) && i != 0) {
		return false // a released block is final and already shed; the genesis is the one exception, never shed
	}
	return c.blocks.At(i).hasHeavyBondProof()
}

// FinalizedHeight is the height this node treats as irreversibly final — the anchor a
// behind peer suffix-syncs FROM and the prune floor derives from. In OBJECTIVE
// mode every committed block is super-quorum-final (the same property the Reconcile
// finality gate rests on — launch: the pinned anchor majority IS the finality quorum;
// mature: the >⅔-frozen-weight commit quorum IS the finality quorum), so the finalized
// head is the committed tip, the last block. WITHOUT BFT finality (a trusted/demo config)
// there is no immutable anchor, so it returns 0 — sync then falls back to full-genesis
// (ok, ForFinalizedHeight callers request {Height:0}) and nothing prunes (pruneFloor is
// also 0). ok is false when there is no finalized anchor.
func (c *Chain) FinalizedHeight() (height uint64, ok bool) {
	if !c.finalityQuorumActive() || c.blocks.Len() == 0 {
		return 0, false
	}
	return uint64(c.blocks.Len() - 1), true
}

// Blocks returns the suffix of the chain starting at height from.
func (c *Chain) Blocks(from uint64) []Block {
	if from >= uint64(c.blocks.Len()) {
		return nil
	}
	return c.blocks.Slice(int(from))
}

// ValidateProposal checks everything an attester must believe before
// signing: ancestry, proposer signature and reputation, and that every
// entry is well-formed and new.
func (c *Chain) ValidateProposal(b *Block) error {
	// era-4 (v5) — THE ONE ACCEPT COMPOSITION, proposal entry (v5-ONLY: BOTH node entry
	// points dispatch, so the attester signs under the rule the committer accepts under).
	// The era-1/era-2 body below is BYTE-UNTOUCHED. Both non-Accept outcomes REFUSE:
	// IndeterminateTrustlessly is unreachable under liveView and is mapped to an error
	// anyway, so a bug in the live adapter costs a refusal, never an acceptance.
	if b.Version >= BlockVersionWitnessable {
		out, err := ValidateProposalV5(liveView{c}, b)
		if out == Accept {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("chain: v5 proposal composition returned %s with no reason", out)
		}
		return err
	}
	prev, height := c.Head()
	if b.Height != height || b.Prev != prev {
		return fmt.Errorf("%w: got height %d prev %s, want height %d prev %s",
			ErrWrongParent, b.Height, b.Prev, height, prev)
	}
	if !keyWidthOK(b.Version, b.Proposer) {
		return ErrBadSignature
	}
	h := b.Hash()
	if legacyEd(b.Version, b.Proposer, b.ProposerSig) {
		if !ed25519.Verify(b.Proposer, h[:], b.ProposerSig) {
			return fmt.Errorf("%w: proposer", ErrBadSignature)
		}
	} else if !hybridsig.Verify(b.Proposer, BlockSigDomain, h[:], b.ProposerSig) {
		return fmt.Errorf("%w: proposer", ErrBadSignature)
	}
	if !c.proposerQualifiedAt(b.ProposerID(), b.Height) {
		if c.objective() {
			// Name the ACTUAL disqualifying branch: the field run
			// stall printed "bonded 1048576, needs 1048576" —
			// equal-but-failing — because the real refusal was frozen-set
			// membership on a divergent-regime replica, and the
			// bonded/MinBond rendering sent the attribution down a false
			// trail. Mirror proposerQualifiedAt.
			id := b.ProposerID()
			if c.slashed[id] {
				return fmt.Errorf("%w: proposer %s is slashed (F2 eviction)", ErrLowReputation, id)
			}
			if c.epochsEnabled() && c.matureEpoch {
				return fmt.Errorf("%w: proposer %s not in the frozen epoch set governing height %d (mature epoch; bonded %d)",
					ErrLowReputation, id, b.Height, c.bonded[id])
			}
			if len(c.cfg.Anchors) > 0 && !c.handedOff() {
				return fmt.Errorf("%w: proposer %s is not a launch anchor (young network proposes anchor-only; bonded %d)",
					ErrLowReputation, id, c.bonded[id])
			}
			return fmt.Errorf("%w: proposer %s bonded %d, needs %d",
				ErrLowReputation, id, c.bonded[id], c.cfg.MinBond)
		}
		if c.foreignProposerID(b.ProposerID()) {
			return &ForeignProposerError{Proposer: b.ProposerID(), Height: b.Height}
		}
		return fmt.Errorf("%w: proposer %s has %d, needs %d",
			ErrLowReputation, b.ProposerID(), c.rep(b.ProposerID()), c.cfg.MinProposerRep)
	}
	if c.emptyBlock(b) {
		return errors.New("chain: empty block")
	}
	if err := strictPayload(c.cfg, c.ChainID(), b); err != nil {
		return err
	}
	if err := c.validateTakedowns(b); err != nil {
		return err
	}
	if err := c.validateBondRegs(b); err != nil {
		return err
	}
	if err := c.validateBondInits(b); err != nil {
		return err
	}
	if err := c.validateBeacon(b); err != nil {
		return err
	}
	if err := c.validateSlashes(b); err != nil {
		return err
	}
	if err := c.validateIssuerKeys(b); err != nil {
		return err
	}
	if err := c.validatePublishKeys(b); err != nil {
		return err
	}
	if err := c.validateVersionFloor(b); err != nil {
		return err
	}
	seen := make(map[ports.Hash]bool)
	seenSerial := make(map[string]bool)
	for _, e := range b.Entries {
		if seen[e.Root] {
			return fmt.Errorf("%w: %s", ErrDupRoot, e.Root)
		}
		if e.Token != nil && seenSerial[string(e.Token.Serial)] {
			return fmt.Errorf("%w: %x", ErrTokenSpent, e.Token.Serial)
		}
		if err := c.ValidateEntry(e); err != nil {
			return err
		}
		if e.Token != nil {
			seenSerial[string(e.Token.Serial)] = true
		}
		seen[e.Root] = true
	}
	// era-3 (v4) version-boundary rule (build step 2c). Checked before the roots
	// predicate so the failure names the version, not a missing root. Extracted into
	// validateEra3Version (era3validity.go) so the OWN-DISK Reload path
	// (appendStructural) runs the identical rule — see that function's doc.
	if err := c.validateEra3Version(b); err != nil {
		return err
	}
	// era-4 (v5) version-boundary rule (build step 4d), the mirror one era up: at/above
	// H_era4, v5 is REQUIRED. Checked here so the commit path (ValidateCommit calls
	// ValidateProposal first) and, via appendStructural, the own-disk Reload path both
	// enforce it. The roots predicate below (validateEra3Roots) already recomputes a v5
	// block's root via StateRootForVersion(5); this rule is what forbids a laggard from
	// committing a v4 block at a v5 height.
	if err := c.validateEra4Version(b); err != nil {
		return err
	}
	// digest consistency — the transitive half of the v5 preimage. Runs beside the two
	// version-boundary rules, on the same disk-write paths, for the same symmetry reason.
	if err := validateBlockDigests(b); err != nil {
		return err
	}
	// Genesis-config placement: only height 0 may commit consensus params.
	if err := validateParamsPlacement(b); err != nil {
		return err
	}
	// era-4 (v5) LastCommit carrier validity (O1). A pure block-local check (header +
	// signatures, no committed state), placed BEFORE the roots predicate so a bad carrier
	// fails naming itself rather than as an opaque root mismatch — the roots predicate would
	// fold the carrier's seating effect and report only "root != recompute". The own-disk
	// Reload path runs the identical rule in appendStructural; both disk-write paths are
	// pinned by TestEveryDiskWritePathRunsTheEra3RootCheck
	// (core/chain/reload_era3_boundary_test.go), which was extended to require
	// validateCarrier.
	if err := validateCarrier(b, c.ChainID(), carrierCap(c.cfg)); err != nil {
		return err
	}
	// era-3 (v4) committed-root predicate (build step 2b). A no-op for sub-v4 blocks
	// (era-2 rules unchanged); for a v4 block it rejects a nil root, or a StateRoot/
	// LogRoot that does not equal the post-apply recompute. Placed LAST so a v4 block
	// must first be a valid era-2 block, then additionally satisfy the roots — the
	// additive, strict-superset shape (no era-2 verdict changes). This is the ONE root
	// check site: ValidateCommit calls ValidateProposal first, so the commit path
	// carries it too. See era3validity.go and the 2b deliberation.
	return c.validateEra3Roots(b)
}

// ValidateEntry runs the per-entry checks against the CURRENT chain state —
// dup-root, manifest pointers, the refuse-to-surveil publisher rule, and the
// publish-token verify + chain-wide spent-serial check. Factored out of
// ValidateProposal's loop (byte-identical rules) so the entry mempool can
// validate one peer-submitted entry on arrival and re-validate at fold time —
// a single stale or forged submission never poisons a whole block, exactly the
// reg path's ValidateBondReg discipline. Intra-block dedup (two entries in ONE
// block sharing a root or a serial) stays in ValidateProposal, where the block
// exists.
func (c *Chain) ValidateEntry(e ports.Entry) error {
	if c.byRoot.Has(e.Root) {
		return fmt.Errorf("%w: %s", ErrDupRoot, e.Root)
	}
	if len(e.ManifestChunks) == 0 {
		return fmt.Errorf("chain: entry %s has no manifest pointers", e.Root)
	}
	// M0 privacy: a Publisher→root record is permanent on this
	// append-only chain, so the default refuses it. Publish carries no
	// durable identity — a blind-signed token, or nothing — unless the
	// deployment is explicitly trusted (AllowPublisher).
	if !c.cfg.AllowPublisher && e.Publisher != (ports.NodeID{}) {
		return fmt.Errorf("%w: entry %s", ErrPublisherEntry, e.Root)
	}
	if c.cfg.TokenQuorum > 0 {
		if e.Token == nil {
			return fmt.Errorf("%w: entry %s", ErrTokenRequired, e.Root)
		}
		// Cheap replay reject BEFORE the RSA work: a
		// committed token is public on the append-only chain, so an attacker can
		// pair a harvested valid token with a novel Root and flood — every
		// signature is genuine, so publishtoken.Verify would run all N modexps to
		// completion before a spent-check placed after it caught the replay. The
		// serial is an O(1) map lookup and the token is single-use, so a
		// replayed (already-spent) token must fail here, cheaply, not after N
		// verifies. A fresh (unspent) token still pays Verify — but a fresh
		// blind-signed token is issuance-limited, not a free flood amplifier.
		if c.spent.Has(string(e.Token.Serial)) {
			return fmt.Errorf("%w: %x", ErrTokenSpent, e.Token.Serial)
		}
		qualified := c.cfg.tokenSigners(func(v ports.NodeID) bool { return c.attesterQualified(v) })
		_, next := c.Head()
		if err := c.cfg.verifyToken(c.ChainID(), *e.Token, c.cfg.TokenQuorum, c.issuerKey, qualified, next, chainPublishKeys{c}); err != nil {
			return fmt.Errorf("chain: entry %s: %w", e.Root, err)
		}
	}
	// The endorsements, LAST: every other rule has passed when this one runs, which is what
	// ValidateEntryToEndorse relies on.
	return c.cfg.checkEndorsements(c.ChainID(), e, c.cfg.TokenQuorum)
}

// ValidateEntryToEndorse is what a token issuer checks before it endorses an entry: every entry rule
// but the endorsements, on the entry with its endorsements removed. An issuer endorses only an entry
// that would be valid but for the endorsements it is gathering. The endorsement rule runs last in
// ValidateEntry, so an endorsement refusal means every other rule passed.
func (c *Chain) ValidateEntryToEndorse(e ports.Entry) error {
	e.Endorsements = nil
	if err := c.ValidateEntry(e); err != nil && !errors.Is(err, ErrEndorsement) {
		return err
	}
	return nil
}

// validateTakedowns enforces the accountability tenet on a block's revocation
// and un-revocation records: a revocation may only name a root this chain has
// already committed (no censoring content that isn't on the ledger), and an
// un-revocation may only name a root that is currently revoked. Called from
// both the attester pre-check (ValidateProposal) and the commit path
// (validateStructural) so a malicious quorum cannot slip either past. Roots
// published within the SAME block are not yet committed, so same-block
// revoke-what-you-publish is (correctly) refused as nonsensical.
func (c *Chain) validateTakedowns(b *Block) error {
	if err := checkTakedownAuthority(b, c.ChainID()); err != nil {
		return err
	}
	serials := map[string]bool{}
	for _, e := range b.Entries {
		if e.Token != nil {
			serials[string(e.Token.Serial)] = true
		}
	}
	for _, t := range takedownOps(b) {
		switch t.Op {
		case RevOp:
			if !c.byRoot.Has(t.Root) {
				return fmt.Errorf("%w: %s", ErrRevokeUnknownRoot, t.Root)
			}
			if t.Auth != nil && c.revoked[t.Key] {
				return fmt.Errorf("%w: %s", ErrAlreadyListed, t.Root)
			}
		case UnrevOp:
			if !c.revoked[t.Key] {
				return fmt.Errorf("%w: %s", ErrUnrevokeNotRevoked, t.Root)
			}
		}
		if t.Auth != nil {
			// Each authority is single-use: a replayed signature, in this block or any before, is
			// refused, so nobody re-lists a root its curator lifted.
			k := string(t.spentKey())
			if c.spent.Has(k) || serials[k] {
				return fmt.Errorf("%w: takedown of %s (curator nonce %d)", ErrTakedownReplayed, t.Root, t.Auth.Nonce)
			}
			serials[k] = true
		}
		// The fee: a curated takedown on a network that requires publish tokens pays with one,
		// checked exactly as a publish's is — the cheap spent check first, then the signatures.
		if t.Auth == nil || c.cfg.TokenQuorum == 0 {
			continue
		}
		tok := t.Auth.Token
		if tok == nil {
			return fmt.Errorf("%w: takedown of %s", ErrTokenRequired, t.Root)
		}
		if c.spent.Has(string(tok.Serial)) || serials[string(tok.Serial)] {
			return fmt.Errorf("%w: %x", ErrTokenSpent, tok.Serial)
		}
		serials[string(tok.Serial)] = true
		qualified := c.cfg.tokenSigners(func(v ports.NodeID) bool { return c.attesterQualified(v) })
		if err := c.cfg.verifyToken(c.ChainID(), *tok, c.cfg.TokenQuorum, c.issuerKey, qualified, b.Height, chainPublishKeys{c}); err != nil {
			return fmt.Errorf("chain: takedown of %s: %w", t.Root, err)
		}
	}
	return nil
}

// ValidateTakedown checks one listing of root alone, as a block at height would carry it: the same
// rule validateTakedowns applies, for a proposer deciding what to put in its block. Where that
// block's era takes no curator authority, auth is ignored, as the proposer strips it.
func (c *Chain) ValidateTakedown(root ports.Hash, auth *TakedownAuth, height uint64) error {
	b := &Block{Version: c.MintVersion(height), Height: height, Revocations: []ports.Hash{root}}
	if auth != nil && curated(b) {
		b.TakedownAuths = []TakedownAuth{*auth}
	}
	return c.validateTakedowns(b)
}

// ValidateCommit checks a full block under ITS OWN rule era.
//
// Era 1 (legacy): a quorum of distinct, qualified, non-proposer bare-hash
// attestations, then the phase-independent quorum stack.
//
// Era 2: TWO quorums at the SAME (Height, CommitRound) — the
// PrepareQC (PhasePrepare) that justified precommitting, and Atts
// (PhasePrecommit), the commit certificate — EACH held to the full quorum
// stack (RequiredQuorum + anchor gate + epoch weight + de-mature), because the
// POL threshold IS the commit threshold: at most one value
// can gather a prepare-QC per round (two would share an honest signer), so a
// committed value was uniquely prepared, and any view-change quorum intersects
// its prepare quorum in ≥1 honest carrier. A signature at the wrong phase or
// round is REFUSED (never coerced) — that refusal is what excludes the S1
// delayed-quorum and S2 equivocate-then-misreport schedules.
func (c *Chain) ValidateCommit(b *Block) error {
	// era-4 (v5) — THE ONE ACCEPT COMPOSITION, commit entry (v5-ONLY). ValidateCommitV5 is
	// ValidateProposalV5 then C1.C5 over liveView; the era-1/era-2 legs below are
	// BYTE-UNTOUCHED. Both non-Accept outcomes REFUSE (see ValidateProposal).
	if b.Version >= BlockVersionWitnessable {
		out, err := ValidateCommitV5(liveView{c}, b)
		if out == Accept {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("chain: v5 accept composition returned %s with no reason", out)
		}
		return err
	}
	if err := c.ValidateProposal(b); err != nil {
		return err // the era-3 (v4) root predicate (step 2b) rides in here, via ValidateProposal
	}
	if b.Version >= BlockVersionRounds {
		if err := c.requireProposerPrepare(b); err != nil {
			return err
		}
		seenPrep, err := c.collectQuorumSigs(b, b.PrepareQC, PhasePrepare, b.CommitRound)
		if err != nil {
			return fmt.Errorf("prepare-QC: %w", err)
		}
		if err := c.requireQuorumStack(b, seenPrep); err != nil {
			return fmt.Errorf("prepare-QC: %w", err)
		}
		seen, err := c.collectQuorumSigs(b, b.Atts, PhasePrecommit, b.CommitRound)
		if err != nil {
			return err
		}
		return c.requireQuorumStack(b, seen)
	}
	// Era 1 (legacy): bare-hash attestations at implicit (r0, PhaseLegacy).
	seen, err := c.collectQuorumSigs(b, b.Atts, PhaseLegacy, 0)
	if err != nil {
		return err
	}
	return c.requireQuorumStack(b, seen)
}

// VerifyPrepareQC reports whether qc is a valid prepare-phase quorum
// certificate for b at round r — the POL the precommit and view-change rules
// lean on. Held to the same thresholds as a commit: the POL threshold IS the
// commit threshold, so POL-intersects-commit is the same theorem as
// commit-intersects-commit.
func (c *Chain) VerifyPrepareQC(b *Block, qc []Attestation, round uint64) error {
	seen, err := c.collectQuorumSigs(b, qc, PhasePrepare, round)
	if err != nil {
		return err
	}
	return c.requireQuorumStack(b, seen)
}

// requireProposerPrepare demands the era-2 analogue of the structural
// ProposerSig: a verifying prepare by the block's AUTHOR, at a round ≤ the
// commit round, inside PrepareQC. The bare-hash ProposerSig can never be
// round-attributed (the round is deliberately not in the hash, so re-proposal
// keeps identity — TestRoundNotInBlockIdentity), which is why era 2 excludes
// it from equivocation evidence; without THIS rule a double-proposer that
// withholds its own signatures forks the launch chain with zero slashable
// evidence (it counts toward both anchor quorums by authorship alone) — an
// accountability regression vs era 1 and a hole in I5's "every safety
// violation is attributable". Requiring the round-scoped self-prepare makes
// two proposals at one (h, r) two prepares at (h, r, prepare) over different
// hashes = the existing slash rule.
//
// Round ≤ CommitRound, not ==, is the liveness half: a locked value
// re-proposed at a higher round keeps its ORIGINAL author (possibly down —
// the reason the view changed); its original-round prepare still endorses the
// block (the hash excludes the round) and rides forward in the carried lock
// QC. Count-neutral by construction: collectQuorumSigs skips the author
// before its round-exactness check, so this signature is exempt from the
// per-phase round rule and adds nothing to any quorum count.
func (c *Chain) requireProposerPrepare(b *Block) error {
	h := b.Hash()
	s := attScope{ChainID: c.ChainID(), Height: b.Height}
	want := AttPhase(b.Version, PhasePrepare)
	for _, a := range b.PrepareQC {
		if a.Phase == want && a.Round <= b.CommitRound &&
			bytes.Equal(a.PubKey, b.Proposer) && verifyAtt(a, s, h) {
			return nil
		}
	}
	return ErrProposerPrepare
}

// collectQuorumSigs verifies one phase's signature set for b: every signature
// must be genuine, at EXACTLY the demanded (phase, round), from a distinct
// non-proposer identity; unqualified identities are ignored (not fatal), a bad
// or wrong-scope signature is fatal (a block carrying one is malformed —
// refusing it is what keeps cross-round/cross-phase replay out of quorums).
// The AUTHOR's own signature is skipped BEFORE the scope check — it counts
// toward no quorum (the proposer is counted by authorship: countAnchorSupport
// / requireEpochWeightQuorum) and may legitimately sit at a LOWER round than
// the certificate (a carried self-prepare — see requireProposerPrepare).
func (c *Chain) collectQuorumSigs(b *Block, sigs []Attestation, step uint8, round uint64) (map[ports.NodeID]bool, error) {
	h := b.Hash()
	s := attScope{ChainID: c.ChainID(), Height: b.Height}
	// The quorum demands the wire phase of THIS BLOCK'S era — exactly one form, never
	// both. Callers pass the canonical step; AttPhase is the one era→form mapping.
	phase := AttPhase(b.Version, step)
	seen := make(map[ports.NodeID]bool)
	for _, a := range sigs {
		if !keyWidthOK(b.Version, a.PubKey) {
			continue
		}
		id := a.AttesterID()
		if seen[id] || id == b.ProposerID() {
			continue // duplicates and self-attestation don't count
		}
		if a.Phase != phase || a.Round != round {
			return nil, fmt.Errorf("%w: attester %s signed (phase %d, round %d), this quorum demands (phase %d, round %d)",
				ErrBadSignature, id, a.Phase, a.Round, phase, round)
		}
		if !verifyAtt(a, s, h) {
			return nil, fmt.Errorf("%w: attester %s", ErrBadSignature, id)
		}
		if !c.attesterQualifiedAt(id, b.Height) {
			continue // unqualified signatures are ignored, not fatal
		}
		seen[id] = true
	}
	return seen, nil
}

// requireQuorumStack applies the phase-independent quorum requirements to one
// verified signer set: the count quorum, then the regime gates below (anchor
// majority / epoch weight / de-mature super-quorum). Shared by the era-1
// commit, the era-2 prepare-QC, and the era-2 precommit certificate, so the
// three can never drift (the share-the-arithmetic lesson).
func (c *Chain) requireQuorumStack(b *Block, seen map[ports.NodeID]bool) error {
	if req := c.RequiredQuorum(); len(seen) < req {
		return fmt.Errorf("%w: %d qualified, need %d", ErrNoQuorum, len(seen), req)
	}
	// Training wheels: until the network has HANDED OFF, the quorum must ALSO carry
	// anchor sign-off, so a Sybil quorum can't capture a young network before it has
	// decentralized. Gated on the one-way handoff (handedOff — with epochs, the first
	// mature rotation per Condition B; without, the everMature latch), NOT the live
	// Mature — so a later drop in decentralization (e.g. an honest whale concentrating
	// real bond) can never re-arm the anchors. The anchors therefore keep their
	// sign-off duty through the (≤ EpochBlocks) tail between the latch and the boundary
	// — coherent with launchAnchor keeping them eligible over the same window. Once
	// handed off, de-maturation liveness is the real-bond super-quorum
	// (requireDeMatureSuperQuorum), not this. Launch anchor gate: a strict anchor
	// majority, derived in objective mode so config can never disable intersection.
	// requiredLaunchAnchors + countAnchorSupport are shared with SupportMeetsQuorum, so
	// the proposer's gather stops on EXACTLY what this validation demands (no
	// under-gather → self-Append failure drift).
	if need := c.requiredLaunchAnchors(); need > 0 {
		if got := c.countAnchorSupport(b.ProposerID(), seen); got < need {
			return fmt.Errorf("%w: %d of required %d", ErrAnchorRequired, got, need)
		}
	}
	// Mature-epoch WEIGHT quorum: once the network has handed off, the
	// Byzantine super-majority is counted in FROZEN EPOCH BONDED WEIGHT,
	// never in heads. Membership admission is unfiltered (every qualified
	// bond becomes an epoch member at rotation), so a head-counted threshold
	// handed a MinBond-per-head cohort both a stall lever (ride the
	// snapshot, decline to attest — nothing slashable) and, one head past
	// bftThreshold, outright capture (a cheap-member majority committing
	// with zero honest attestation). Weight-counting prices both at what C1
	// says they must cost: >⅓ (stall) / >⅔ (capture) of the epoch's REAL
	// bonded weight.
	if c.cfg.ByzantineQuorum && c.objective() && c.epochsEnabled() && c.matureEpoch {
		if err := c.requireEpochWeightQuorum(b.ProposerID(), seen, b.Height); err != nil {
			return err
		}
	}
	// De-maturation super-quorum (ships WITH the latch): once matured, the
	// anchors never re-arm — but if live decentralization has since dropped below the
	// bar (everMature && !matureNow, e.g. an honest whale concentrated real bond or
	// small bonds lapsed), a commit instead needs a real-bond SUPER-MAJORITY: ≥⅔ of
	// the LIVE bonded weight, no anchor sign-off. This is the center-less replacement
	// for the retired anchor net — it keeps liveness for a genuinely-willing real
	// quorum (the HALT horn stays dead) and preserves accountable safety (any two ⅔
	// super-quorums share > ⅓ of the weight, so they intersect in honest bond). In
	// the normal mature-and-still-decentralized case this is a no-op.
	if c.everMature && c.objective() && !c.matureNow() {
		if err := c.requireDeMatureSuperQuorum(b, seen); err != nil {
			return err
		}
	}
	return nil
}

// requireEpochWeightQuorum is the mature-phase Byzantine super-majority, counted
// in weight (B2): the support coalition — proposer + the distinct qualified
// attesters `seen` — must carry STRICTLY MORE THAN ⅔ of the frozen epoch's total
// bonded weight (Σ epochSet). Any two such coalitions overlap in > ⅓ of the
// weight, so with < ⅓ of the WEIGHT Byzantine the overlap contains honest bond —
// the weighted analogue of bftThreshold's count intersection, and the settled
// pattern (Tendermint voting power, Casper FFG ⅔-of-stake; B8: adopt, don't
// invent). Non-members contribute zero (attesterQualified already gated
// membership), so a cheap-member cohort weighs exactly what it paid. A pure
// function of the frozen snapshot — every replica agrees within the epoch.
func (c *Chain) requireEpochWeightQuorum(proposer ports.NodeID, seen map[ports.NodeID]bool, h uint64) error {
	// The governing set for h: the frozen snapshot everywhere but the
	// recovery boundary (effectiveEpochSet) — the SAME set the attester
	// filter admits from, so sizing-set == membership-set (the law).
	set := c.effectiveEpochSet(h)
	var total int64
	for _, w := range set {
		total += w
	}
	if total <= 0 {
		return nil // no frozen weight to measure against (degenerate/trusted)
	}
	support := set[proposer]
	for id := range seen {
		support += set[id]
	}
	if 3*support <= 2*total {
		return fmt.Errorf("%w: coalition holds %d of %d bonded weight (need >%d)",
			ErrNoQuorumWeight, support, total, 2*total/3)
	}
	return nil
}

// RoundCatchupMet is the view-synchronizer's catch-up threshold, adopted from
// PBFT's responsive f+1 view-change: the smallest set of round-change senders
// that PROVES at least one honest member is ahead, so a straggler may safely
// jump to their round. Mature epoch:
// >⅓ of the frozen weight (one Byzantine third cannot fake it). Launch:
// f+1 of the anchor set (f = ⌊(A−1)/3⌋). Adversary-robust both ways: a lone
// Byzantine can neither DRAG honest nodes to a fabricated round (the
// threshold needs an honest member) nor stall progress (ingredient (a), the
// increasing round duration, guarantees advance regardless).
func (c *Chain) RoundCatchupMet(senders map[ports.NodeID]bool) bool {
	if !c.objective() {
		return false
	}
	if c.epochsEnabled() && c.matureEpoch {
		var total, support int64
		for _, w := range c.epochSet {
			total += w
		}
		if total <= 0 {
			return false
		}
		for id := range senders {
			support += c.epochSet[id]
		}
		return 3*support > total
	}
	a := len(c.cfg.Anchors)
	if a == 0 {
		return false
	}
	f := (a - 1) / 3
	n := 0
	for id := range senders {
		if c.cfg.Anchors[id] || c.bonded[id] >= c.cfg.MinBond {
			n++
		}
	}
	return n >= f+1
}

// SupportMeetsQuorum reports whether a commit at height h proposed by
// `proposer` and attested by `attesters` would clear ValidateCommit's quorum:
// the distinct qualified non-proposer count floor (RequiredQuorum) plus, in a
// mature epoch, the weight super-majority over the set governing h
// (requireEpochWeightQuorum — the frozen snapshot everywhere but the recovery
// boundary). Exposed so a proposer's gather loop can stop asking exactly when
// the coalition it holds would commit — under weight counting, "how many
// attestations" is no longer the question; "whose" is. h is the height of the
// block being gathered, so the gather and the validation judge the SAME
// governing set.
func (c *Chain) SupportMeetsQuorum(proposer ports.NodeID, attesters []ports.NodeID, h uint64) bool {
	seen := make(map[ports.NodeID]bool, len(attesters))
	for _, id := range attesters {
		if id == proposer || seen[id] || !c.attesterQualifiedAt(id, h) {
			continue
		}
		seen[id] = true
	}
	if len(seen) < c.RequiredQuorum() {
		return false
	}
	// The launch anchor gate: the coalition must carry the strict anchor
	// majority ValidateCommit will demand, so the gather stops on enough ANCHORS, not
	// merely enough heads — otherwise the proposer commits-attempts a count-quorum that
	// its own Append then rejects (ErrAnchorRequired).
	if need := c.requiredLaunchAnchors(); need > 0 && c.countAnchorSupport(proposer, seen) < need {
		return false
	}
	if c.cfg.ByzantineQuorum && c.objective() && c.epochsEnabled() && c.matureEpoch {
		return c.requireEpochWeightQuorum(proposer, seen, h) == nil
	}
	return true
}

// requireDeMatureSuperQuorum enforces the de-maturation rule: the committing
// coalition (proposer + the distinct qualified attesters `seen`) must control ≥⅔ of
// the live bonded weight. Only real committed bond counts (in the de-maturation
// window launchAnchor is false, so `seen` is bonded validators only). A pure function
// of the committed bonded set, so every replica agrees.
func (c *Chain) requireDeMatureSuperQuorum(b *Block, seen map[ports.NodeID]bool) error {
	// From v5 the live bonded weight is counted like a frozen set's (countedWeights): the network is
	// weakest here, so the anchors' cap holds here too.
	weights := c.bonded
	if b.Version >= BlockVersionWitnessable {
		weights = c.countedWeights(c.bonded)
	}
	var total int64
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return nil // no bonded weight to measure against (nothing to protect)
	}
	committed := weights[b.ProposerID()]
	for id := range seen {
		committed += weights[id]
	}
	need := (2*total + 2) / 3 // ⌈2·total/3⌉
	if committed < need {
		return fmt.Errorf("%w: coalition holds %d MiB of %d MiB bonded (need ≥%d MiB)",
			ErrDeMatureQuorum, committed>>20, total>>20, need>>20)
	}
	return nil
}

// Append validates and applies a committed block.
func (c *Chain) Append(b Block) error {
	// A block that may be in an archive's shed form (its PrepareQC is only the author's prepare)
	// goes to the archive-replay path or is refused; ValidateCommit itself is never loosened.
	if b.PrepareQCShed() {
		if err := c.admitArchived(&b); err != nil {
			return err
		}
		c.apply(b)
		return nil
	}
	if err := c.ValidateCommit(&b); err != nil {
		return err
	}
	c.apply(b)
	return nil
}

// Reload rebuilds this replica from THIS node's OWN persisted history — the
// genesis first, then each committed block — re-verifying every block's
// cryptographic integrity but NOT the live reputation gate (see
// appendStructural for why). It is how a restarted validator rejoins at its
// persisted height instead of being stranded at genesis by an empty reputation
// view (F1). Returns how many blocks were restored. A PEER's chain is a
// different trust class and still goes through Reconcile, which re-validates
// reputation in full — Reload is only ever fed our own disk.
func (c *Chain) Reload(blocks []Block) (int, error) {
	// guard: an objective-config replica MUST NOT replay history before
	// its bond verifier is wired. objective is MinBond>0 AND
	// verifyBond!=nil; replaying with a nil verifier silently demotes
	// every qualification check to the LEGACY rep-gated path (empty at
	// boot) — validatorsSeen rebuilds EMPTY, the everMature latch is
	// lost, and the restored validator refuses every mature-regime commit
	// forever (the field run restore wedge, proven by the
	// save/restore regime pairs). Refuse loudly instead.
	if len(blocks) > 0 && c.cfg.MinBond > 0 && c.verifyBond == nil {
		return 0, errors.New("chain: objective config (MinBond>0) replayed with NO bond verifier — wire SetBondVerifier before Reload, or the maturity latch is silently lost ")
	}
	for i, b := range blocks {
		var err error
		if i == 0 && b.Height == 0 {
			err = c.AppendGenesis(b)
		} else {
			err = c.appendStructural(b)
		}
		if err != nil {
			return i, err
		}
	}
	return len(blocks), nil
}

// appendStructural re-applies a block from our own persisted history, verifying
// ancestry, the proposer signature, and a quorum of distinct, verifying,
// non-proposer attester signatures — everything a corrupt disk could break —
// but deliberately NOT the reputation gate. Reputation is a live, local,
// time-varying view that is EMPTY at boot (bond audits have not run yet); it is
// not an integrity property of the block, and re-gating our own already-
// committed history on it would strand a restarted validator at genesis (F1).
// Because the proposer and attester signatures cover the whole block hash, any
// tampering, bit-rot, or truncation is still caught (B7 — persisted state is
// re-verified on load, not trusted). What we skip is re-litigating a policy
// decision — proposer/attester qualification, publish-token and Publisher
// policy — that the quorum already made when this node committed the block.
func (c *Chain) appendStructural(b Block) error {
	// Attester keys by id: a v5 block's attestations are checked against the canonical-form rule
	// over this replica's frozen key set (the block's parent) and resolved to inline form for the
	// signature checks below, exactly as the commit path's composition does. The block applied is
	// the one stored.
	sig := b
	if b.Version >= BlockVersionWitnessable {
		rb, out, err := resolveBlockAtts(&b, c.frozenLookup())
		if out != Accept {
			return err
		}
		sig = rb
	}
	if err := c.validateStructural(&sig); err != nil {
		return err
	}
	// era-3 (v4) version-boundary rule on the OWN-DISK reload path (build step 2c
	// symmetry). The commit path enforces ErrEra3VersionRequired via ValidateProposal;
	// this own-disk path did not call it, so a v2 block at/above H_era3 could be
	// persisted here. Not exploitable today (a valid quorum-signed v2 block cannot exist
	// at/above H_era3 — it committed via ValidateCommit, which rejects it), but the two
	// era-3 consensus-entry rules must be symmetric across write paths, exactly as the
	// root check below now is. A future unguarded disk-write path (fast-sync/import) is
	// precisely where the asymmetry could turn into a hole. This is a PURE HEADER CHECK
	// against era3Active (derived from PRIOR committed state, available BEFORE apply), so
	// it runs BEFORE c.apply(b): a rejected block is not left applied, preserving the
	// longest-valid-prefix contract (same discipline as the root check).
	if err := c.validateEra3Version(&b); err != nil {
		return err
	}
	// era-4 (v5) version-boundary rule on the OWN-DISK reload path — the same symmetry
	// the era-3 version check above has: both era boundaries are enforced on every
	// disk-write path (4d, mirroring 2c). A v4 block at/above H_era4 is rejected here
	// just as it is on the commit path. digest consistency on the OWN-DISK reload path,
	// mirroring the commit path above.
	if err := validateBlockDigests(&b); err != nil {
		return err
	}
	if err := validateParamsPlacement(&b); err != nil {
		return err
	}
	if err := c.validateEra4Version(&b); err != nil {
		return err
	}
	// era-4 (v5) LastCommit carrier validity on the OWN-DISK reload path — the same
	// symmetry the era-3/era-4 version checks above have (O1). The carrier is a
	// TRANSITION input, so a disk block carrying a forged or mis-versioned carrier must
	// be refused here exactly as on the commit path; the root check below would catch a
	// seating divergence, but it would name the root, not the cause. Pure block-local, so
	// it runs BEFORE apply and a rejected block is never left applied.
	if err := validateCarrier(&sig, c.ChainID(), carrierCap(c.cfg)); err != nil {
		return err
	}
	// era-3 (v4) committed-root re-validation on the OWN-DISK reload path (A-bare).
	//
	// validateStructural verifies the proposer/attester signatures, which cover the
	// block Hash (StateRoot/LogRoot included). But a signature covering a root proves
	// only that the signer committed to THAT byte string — it does NOT prove the root
	// equals the post-apply state. A v4 block whose StateRoot is wrong but is re-signed
	// with the proposer key passes every signature check here. Integrity ≠ root-
	// correctness. The commit paths (Append→ValidateCommit→ValidateProposal→
	// validateEra3Roots) enforce the equality; this own-disk path skipped it, so a
	// corrupt/tampered v4 disk block was accepted with an UNENFORCED root.
	//
	// The check runs BEFORE apply, on the same guarded dry-run clone the commit
	// path uses (validateEra3Roots → postApplyRoots), NOT after apply on live state. A
	// post-apply-then-reject would leave the bad block applied to the live chain — head
	// advanced, byRoot mutated — which breaks Reload's load-bearing "keep the longest
	// VALID prefix" contract (cmd/silt/daemon.go: a replay failure continues with the
	// prefix chain, so a partially-applied bad block would poison a running node). The
	// clone recompute yields the identical verdict at O(state)/block with no live
	// mutation on rejection. The named errors are shared with the commit path so
	// proposer, validator, and reload agree or all fail.
	if err := c.validateEra3Roots(&b); err != nil {
		return err
	}
	c.apply(b)
	return nil
}

func (c *Chain) validateStructural(b *Block) error {
	prev, height := c.Head()
	if b.Height != height || b.Prev != prev {
		return fmt.Errorf("%w: got height %d prev %s, want height %d prev %s",
			ErrWrongParent, b.Height, b.Prev, height, prev)
	}
	if !keyWidthOK(b.Version, b.Proposer) {
		return ErrBadSignature
	}
	h := b.Hash()
	if legacyEd(b.Version, b.Proposer, b.ProposerSig) {
		if !ed25519.Verify(b.Proposer, h[:], b.ProposerSig) {
			return fmt.Errorf("%w: proposer", ErrBadSignature)
		}
	} else if !hybridsig.Verify(b.Proposer, BlockSigDomain, h[:], b.ProposerSig) {
		return fmt.Errorf("%w: proposer", ErrBadSignature)
	}
	if c.emptyBlock(b) {
		return errors.New("chain: empty block")
	}
	if err := strictPayload(c.cfg, c.ChainID(), b); err != nil {
		return err
	}
	if err := c.validateTakedowns(b); err != nil {
		return err
	}
	if err := c.validateSlashes(b); err != nil {
		return err
	}
	if err := c.validateIssuerKeys(b); err != nil {
		return err
	}
	if err := c.validatePublishKeys(b); err != nil {
		return err
	}
	if err := c.validateVersionFloor(b); err != nil {
		return err
	}
	seen := make(map[ports.NodeID]bool)
	valid := 0
	for _, a := range b.Atts {
		if !keyWidthOK(b.Version, a.PubKey) {
			continue
		}
		id := a.AttesterID()
		if seen[id] || id == b.ProposerID() {
			continue // duplicates and self-attestation don't count
		}
		// Era-aware: era-2 attestations sign the domain-separated
		// consensusSigBytes(phase, round, hash), not the bare hash. This
		// path verified the bare hash only, so replay of ANY era-2 chain
		// failed at its first non-genesis block and the daemon silently
		// fell to genesis — masked by peer full-fetch until the retention
		// prune removed the mask (the field run val-d stranding).
		// verifyAtt is the same arithmetic the live commit path uses.
		if !verifyAtt(a, attScope{ChainID: c.ChainID(), Height: b.Height}, h) {
			return fmt.Errorf("%w: attester %s", ErrBadSignature, id)
		}
		seen[id] = true
		valid++
	}
	// The count leg is RequiredQuorum, the same predicate ValidateCommit
	// applied when this node committed the block — a bare cfg.Quorum here
	// was a second, local floor: a node whose -quorum exceeds the derived
	// bar accepted and persisted a peer block live, then refused its own
	// replay, and since a failed replay refuses to start the daemon. The
	// count leg drifting from the commit path is the shape at this function.
	// objective holds on replay because Reload refuses to run without the
	// bond verifier wired (the guard above), so the derived value equals the
	// one the commit path computed; in legacy mode this is cfg.Quorum
	// verbatim.
	if need := c.RequiredQuorum(); valid < need {
		return fmt.Errorf("%w: %d valid, need %d", ErrNoQuorum, valid, need)
	}
	return nil
}

// AppendGenesis seeds the height-0 founding block. Unlike every later
// block it needs NO quorum and NO proposer reputation — a genesis is
// accepted because it is identical on every node (declared, not agreed),
// exactly as Bitcoin's genesis has no predecessor to prove work against.
// It must be the first block, at height 0 with a zero parent, and its
// proposer signature must check out (so a corrupted genesis is caught).
func (c *Chain) AppendGenesis(b Block) error {
	if c.blocks.Len() != 0 {
		return fmt.Errorf("chain: genesis must be the first block")
	}
	if b.Height != 0 || b.Prev != (ports.Hash{}) {
		return fmt.Errorf("chain: malformed genesis (height %d, non-zero prev?)", b.Height)
	}
	if beaconFinalityRefused(c.cfg) {
		return fmt.Errorf("%w (stacked activation %d, MinBond %d)", ErrBeaconNeedsFinality, c.cfg.StackedActivationHeight, c.cfg.MinBond)
	}
	if singleLayerGenesis(b.Params) {
		return fmt.Errorf("%w (stacked activation %d, MinBond %d)", ErrSingleLayerBonds, b.Params.StackedActivationHeight, b.Params.MinBond)
	}
	if !keyWidthOK(b.Version, b.Proposer) {
		return ErrBadSignature
	}
	h := b.Hash()
	if legacyEd(b.Version, b.Proposer, b.ProposerSig) {
		if !ed25519.Verify(b.Proposer, h[:], b.ProposerSig) {
			return fmt.Errorf("%w: genesis proposer", ErrBadSignature)
		}
	} else if !hybridsig.Verify(b.Proposer, BlockSigDomain, h[:], b.ProposerSig) {
		return fmt.Errorf("%w: genesis proposer", ErrBadSignature)
	}
	if len(b.Entries) == 0 {
		return fmt.Errorf("chain: empty genesis")
	}
	// A genesis seeds entries (and declared launch bonds) — never takedowns.
	// AppendGenesis skips validateTakedowns (there is no prior history to check
	// a revocation against), so allowing Revocations here would let whoever
	// controls genesis PRE-EMPTIVELY revoke a never-published root, exactly
	// what immutable #5 forbids. Reject them outright; a takedown must go
	// through the governed normal path, where ErrRevokeUnknownRoot enforces
	// existence.
	if len(b.Revocations) > 0 || len(b.Unrevocations) > 0 {
		return ErrGenesisTakedown
	}
	// A genesis-declared demand-issuer key binding is admitted, but only under the
	// same rules the normal path enforces. See validateGenesisIssuerKeys for why
	// this door is open where the Revocations/Slashes doors are shut.
	if err := c.validateGenesisIssuerKeys(&b); err != nil {
		return err
	}
	if b.Advisory != nil {
		return ErrAdvisoryAtGenesis
	}
	// A genesis that commits an objective network with launch anchors and epochs off is refused:
	// it could hand off into a head-count quorum the anchors' cap cannot bound (HandOffNeedsEpochs).
	if b.Params != nil {
		if err := b.Params.HandOffNeedsEpochs(); err != nil {
			return err
		}
	}
	if len(b.PublishKeys) > 0 {
		return ErrGenesisPublishKeys
	}
	// The same door, for the STRONGER lever. AppendGenesis skips
	// validateSlashes, and apply unconditionally evicts every Slashes culprit
	// (slashed[id]=true, deleted from bonded, barred from re-earning, carried
	// through adopt). A genesis carrying an UNVERIFIED Slash would therefore
	// be a proof-free, pre-emptive, identity-level kill switch — a fortiori
	// what immutable #5 forbids. A slash is only meaningful against
	// equivocation WITHIN this chain's history, of which a genesis has none,
	// so genesis may never carry one. Reject outright; a slash must go through
	// the normal path, where validateSlashes → VerifyEquivocation gates it on
	// a real proof.
	if len(b.Slashes) > 0 {
		return ErrGenesisTakedown
	}
	// A genesis carrying a LastCommit carrier is refused BY RULE.
	// Height 0 has no parent to attest, and the carrier is the hash-covered v5
	// validatorsSeen input, so a declared genesis carrying one would be an authored,
	// signed pre-seating of the maturity metric. ONLY the hash-covered slot is refused
	// here. Atts (outside the Hash preimage) are FILTERED below, before apply: only the
	// entries whose signature verifies over the genesis hash are seated; the rest are
	// stripped, never refused. Production genesis carries no Atts at all (core/genesis
	// emits Entries only; anchors seat at height >= 1 through the founding drain).
	// Gates: TestGenesisLastCommitIsRefused; genesis_atts_seating_test.go G1–G10.
	if len(b.LastCommit) > 0 {
		return fmt.Errorf("%w: %d LastCommit entries", ErrGenesisLastCommit, len(b.LastCommit))
	}
	// NAMED PREMISE (residual R-G, era-3 freeze coupling): AppendGenesis does NOT
	// run validateBondRegs, so the seenRoot per-root distinct-ID dedup does NOT
	// cover genesis. Genesis apply IS order-dependent for two distinct-ID UNPROVEN
	// same-root regs (apply below, proven=false). This is safe ONLY because the
	// production genesis is a byte-identical shared constant carrying NO BondRegs
	// (genesis.Build → core/genesis/genesis.go, Entries only), so there is no
	// per-node slice order to diverge on. The era-3 SMT freeze's unconditional
	// order-independence claim leans on THIS premise, not on a guard. The premise
	// is pinned by TestGenesisSameRootApplyIsOrderDependent (this package) +
	// TestProductionGenesisCarriesNoBondRegs (core/genesis). Making genesis
	// order-independent BY REJECTION would be a consensus-rule change to genesis
	// validity. THE ATTS HALF: a genesis seats ONLY the
	// attestations whose signature verifies over its hash; the rest are STRIPPED,
	// never refused. Atts sit outside the Hash preimage, so a relaying peer can
	// append an unsigned stub that the proposer signature does not cover; before
	// this rule the stub was seated into validatorsSeen (a phantom seat from zero
	// key material, and an era-3 committed-root divergence on a fresh-sync victim),
	// and refusing it would let that same zero-cost stub wedge fork-adopt and
	// Reload. Production genesis carries no Atts at all (core/genesis emits Entries
	// only); the filter is extensionally the identity on every honest history and
	// costs |Atts| verifies once. The committed blocks[0].Atts is the verified
	// subset, so Save / serve / Reload are idempotent. "Strip all" (the earlier)
	// was REFUTED: it discarded a real signer's consent and forked the seating
	// predicate. The hash-covered carrier field (LastCommit) is authored content
	// and is refused above. Gates: genesis_atts_seating_test.go G1–G10.
	if len(b.Atts) > 0 {
		h := b.Hash()
		// THE GENESIS BEING APPENDED IS THE CHAIN ID — c.blocks is still empty here, so
		// c.ChainID would be the zero hash and every v5-form attestation would be filtered
		// out silently rather than judged. h IS blocks[0].Hash by construction at this
		// line, which makes the scope self-consistent: a genesis attestation is verified
		// against the network that genesis defines. (The production genesis is a v2 block
		// forever — core/genesis mints chain.BlockVersion — so this arm is reached by v2
		// phases in practice; it is written to be correct rather than to rely on that.)
		s := attScope{ChainID: h, Height: b.Height}
		verified := b.Atts[:0:0]
		for _, a := range b.Atts {
			if verifyAtt(a, s, h) {
				verified = append(verified, a)
			}
		}
		b.Atts = verified
	}
	c.apply(b)
	return nil
}

func (c *Chain) apply(b Block) {
	// The parent's proposer, captured BEFORE b is appended — it is the
	// one id the carrier fold excludes (the parent's proposer does not seat itself off its
	// own block). Absent only for the genesis, which carries no attestations by rule.
	parentProposer, _ := c.headProposerID()
	// The beacon's inputs (the governing set, the designee, the proposer's onion) are the parent
	// state's: captured before this block's registrations, slashes or rotation change them.
	var beaconIn *beaconInputs
	if c.beaconActive(b.Height) {
		in := c.beaconInputsFor(&b)
		beaconIn = &in
	}
	c.blocks.Append(b)
	for _, e := range b.Entries {
		had := c.byRoot.Has(e.Root)
		c.byRoot.Set(e.Root, indexedEntry(e))
		c.rootCache.noteGrown(spaceByRoot, e.Root[:], had, true)
		if e.Token != nil {
			had := c.spent.Has(string(e.Token.Serial))
			c.spent.Set(string(e.Token.Serial), struct{}{}) // serial is now spent chain-wide
			c.rootCache.noteGrown(spaceSpent, e.Token.Serial, had, true)
		}
	}
	// Takedowns, in log order: each sets or clears its listing (a curator's, keyed by
	// (curator, root), or an older era's bare root) and appends its leaf to the append-only
	// transparency log, which names the curator. Un-revocations delete rather than set false so
	// the map stays a clean set and adopt's pure-replay rebuild yields identical state.
	for _, t := range takedownOps(&b) {
		_, had := c.revoked[t.Key]
		if t.Op == RevOp {
			c.revoked[t.Key] = true
		} else {
			delete(c.revoked, t.Key)
		}
		c.rootCache.noteGrown(spaceRevoked, t.Key[:], had, t.Op == RevOp)
		c.revLog.Append(t.leaf(b.Height))
		if t.Auth != nil {
			// The authority is spent, so it cannot be replayed.
			k := t.spentKey()
			_, sh := c.spent.Get(string(k))
			c.spent.Set(string(k), struct{}{})
			c.rootCache.noteGrown(spaceSpent, k, sh, true)
		}
		if t.Auth != nil && t.Auth.Token != nil {
			// The fee's serial is spent chain-wide, like a publish token's.
			serial := t.Auth.Token.Serial
			_, sh := c.spent.Get(string(serial))
			c.spent.Set(string(serial), struct{}{})
			c.rootCache.noteGrown(spaceSpent, serial, sh, true)
		}
	}
	// Record on-chain bond registrations (objective validator set, F6). A
	// height>0 registration was already VERIFIED by validateBondRegs (real
	// space-time proof); a genesis (height 0) registration is merely DECLARED.
	// The latest registration wins, so a validator can renew or resize.
	// PER-ROOT DEDUP: a bond Root credits AT MOST ONE identity — the first to
	// claim it. A later registration on an already-claimed root by a DIFFERENT
	// identity earns nothing, so a colluding operator cannot back N Sybil
	// standings off one shared plot. The first owner may re-register (renew or
	// resize) its own root freely.
	// ---- era-4 (v5) ATTESTATION CARRIER FOLD (O1) — ORDER-PINNED FIRST ----
	// This runs BEFORE this block's bond registrations, TTL expiries and slashes, so the
	// qualification screen reads the CHILD'S PRE-STATE = the parent's committed post-state =
	// the floor box's prevStateRoot. Chain and box therefore screen against the same state by
	// construction. Pinned structurally by TestCarrierFoldPrecedesBondRegsInApply — moving it
	// below the bond loop screens a mid-apply state no committed root names (the sibling of
	// the rotate-LAST hazard). No-op for a sub-v5 block: see applyCarrier.
	c.applyCarrier(b, parentProposer)

	proven := b.Height > 0 // genesis regs are declared; height>0 went through validateBondRegs
	// CONSENSUS-RULE (canonicalize same-id intra-block regs
	// sameid-twoversion-intrablock-bondreg-contention 2026-08-28): a block may
	// carry more than one BondReg for the SAME validator id (a legal F1
	// renew/resize, or a Byzantine same-id-two-version block admissible pre-gate).
	// The old loop resolved these LAST-WRITER-WINS by slice position, so
	// regVersion/bondDomain/ bonded committed an order-dependent value → an
	// order-dependent history- independent SMT root (a latent fork; regVersion
	// also feeds the lock-in tally, so gateLockedIn/gateHeight inherited the
	// split). Fold to ONE canonical winner per id by a TOTAL ORDER that is a pure
	// function of content — largest Size, then Version, then Domain, then Sig —
	// and apply ALL of that winner's fields. The result is identical however the
	// proposer ordered the slice. Reject was refuted (it breaks the legal resize);
	// canonicalize is the fix. The winner is applied in a deterministic id order
	// so the ownership/displacement writes (bondRootOwner/bondRootProven) are
	// order-free too.
	// Stacked-plot initialization steps (bondinit.go). Validated against the parent state, so
	// a BondReg in this block never sees this block's steps.
	c.applyBondInits(b)
	if beaconIn != nil {
		c.applyBeacon(*beaconIn, &b) // after applyBondInits, which reads the parent's draws
	}
	seat := func(r BondReg, id ports.NodeID) {
		c.bondRootOwner[r.Root] = id
		if proven {
			c.bondRootProven[r.Root] = true
		}
		// era-4: move the id's due-height bucket BEFORE overwriting bondRegHeight,
		// so the OLD due-height (computed from the prior bondRegHeight) is removed on a
		// renew and the id is re-inserted at the NEW due-height. A missed old-bucket
		// delete is the sharpest TTL equivalence hazard (design §4).
		c.dueBucketMoveOnReg(id, b.Height)
		c.bonded[id] = r.Size
		c.bondRegHeight[id] = b.Height // reset the TTL clock on every (re)registration (G4)
		c.regVersion[id] = r.Version   // readiness signal; latest committed reg governs
		c.bondDomain[id] = r.Domain    // committed A-axis label (0 = unset); latest wins
		c.qualifiedMaintain(id)        // era-4 site 2: fresh/renew/resize may join or leave qualified
		c.recordValidatorKey(id, r.Validator)
	}
	// THE BONDED-SET CAP (MaxBonded). With a cap, a NEW non-anchor identity does not seat
	// in the loop: it is deferred, its root reserved so a later registration in this block
	// still sees it claimed, and every deferred candidate is seated afterwards in one
	// content-ordered pass (seatCapped). Seating them in slice order would let the proposer's
	// ordering decide which of two newcomers takes the last seat.
	var deferred []BondReg
	reserved := map[ports.Hash]ports.NodeID{}
	for _, r := range canonicalBondRegs(b.BondRegs) {
		if !keyWidthOK(b.Version, r.Validator) {
			continue
		}
		if r.Size < c.cfg.MinBondBytes {
			continue // below the objective anti-release floor → no standing
		}
		id := r.ValidatorID()
		if c.slashed[id] {
			continue // a slashed equivocator cannot re-earn bonded standing (F2)
		}
		if other, held := reserved[r.Root]; held && other != id {
			continue // a deferred newcomer in this block claimed the root first
		}
		if owner, claimed := c.bondRootOwner[r.Root]; claimed && owner != id {
			// PROOF BEATS DECLARATION: a verified registration displaces
			// an unproven genesis-DECLARED claim, so a malicious genesis cannot
			// pre-squat an honest validator's real root and lock the true holder out
			// via the dedup above. Any other collision (proven-vs-proven, or an
			// unproven challenger) earns nothing, preserving F1.
			if !(proven && !c.bondRootProven[r.Root]) {
				continue // shared root already backs another identity → no standing
			}
			delete(c.bonded, owner)    // strip the displaced squatter's unproven standing
			c.qualifiedMaintain(owner) // era-4 site 1: the displaced owner may leave qualified
		}
		if c.capDefers(id) {
			reserved[r.Root] = id
			deferred = append(deferred, r)
			continue
		}
		seat(r, id)
	}
	c.seatCapped(deferred, seat, b.Height)
	// Publish-key registrations, after the bonds they ride on and BEFORE the TTL sweep, so a
	// registrant whose bond lapses in this block leaves no key behind (publishkey.go).
	c.applyPublishKeys(b)
	// OBJECTIVE RE-CHALLENGE: standing lapses if not renewed with a
	// fresh proof within BondTTLBlocks. A validator that registers once and then
	// releases its plot cannot answer the fresh challenge to renew, so its vote
	// decays to nothing instead of persisting forever off a single one-time proof.
	// Height-driven, so every replica expires standing in lockstep.
	if ttl := c.cfg.BondTTLBlocks; ttl > 0 {
		for id, regH := range c.bondRegHeight {
			if b.Height-regH > ttl {
				c.dueBucketRemove(id, regH+ttl+1) // era-4: clear the expiring id's due-bucket
				delete(c.bonded, id)
				delete(c.bondRegHeight, id)
				delete(c.regVersion, id) // a lapsed bond's readiness signal lapses with it
				c.qualifiedMaintain(id)  // era-4 site 3: an expired bond leaves qualified
				// The live key lapses with the bond; a frozen copy holds to the next boundary.
				delete(c.validatorKey, id)
				c.dropPublishKeys(id) // its publish keys lapse with it

			}
		}
	}
	// Apply on-chain equivocation slashes (F2): evict the culprit from the
	// objective bonded set and bar it from re-earning standing. Verified already
	// (validateSlashes) on the write paths; genesis slashes are declared.
	for i := range b.Slashes {
		culprit := b.Slashes[i].CulpritID()
		c.slashed[culprit] = true    // era-4 site 4: slashed ⟹ never qualified
		delete(c.bonded, culprit)    // era-4 site 5: evict from bonded
		c.dropPublishKeys(culprit)   // a culprit's publish keys go with its standing
		c.qualifiedMaintain(culprit) // covers both 4 and 5: filter now excludes culprit
	}
	// commit this block's per-epoch demand-issuer key registrations
	// (first-write-wins, then prune the retention band). Placed AFTER slashes
	// so a culprit evicted in this same block cannot also land a fresh binding,
	// and BEFORE the attestation/maturity/rotation tail so the rotate-LAST
	// ordering invariant is untouched. Writes only the issuerKeyCommit
	// keyspace, which no validity predicate, quorum, or fork-choice rule reads
	// (issuerkey.go).
	c.applyIssuerKeys(b)
	// record this block's version-floor advisory as the one in force (versionfloor.go). Writes
	// only the versionFloor leaf, which only the advisory's own validity rule reads.
	c.applyVersionFloor(b)
	// Track distinct qualified validators for the maturity metric — a
	// monotonic, chain-internal, auditable measure of decentralization.
	//
	// FROZEN PRIOR-ERA RULE (O1). This loop is left BYTE-FOR-BYTE and is now
	// era-gated to sub-v5 blocks. It is the defect: b.Atts is NOT covered by Hash,
	// so the seating write it performs is a transition input a replica may
	// legitimately hold differently — the freeze + stall of converged verdict §2.3.
	// era-3 (v4) is frozen and carries the defect forever, retired unrun underO2. A
	// v5 block seats from the hash-covered LastCommit carrier instead (applyCarrier,
	// folded ABOVE the bond regs).
	if b.Version < BlockVersionWitnessable {
		for _, a := range b.Atts {
			id := a.AttesterID()
			if id != b.ProposerID() && c.attesterQualified(id) {
				c.validatorsSeen[id] = true
			}
		}
	}
	// Latch maturity: once the network is first mature, record it
	// permanently, so the launch anchors never re-arm. Checked AFTER this
	// block's bonds/slashes/TTL are applied, so it reflects the post-block
	// bonded set. Monotonic — only ever set, never cleared.
	c.applyMaturityLatchAt(b.Height, b.Version)
	// Epoch rotation, LAST — after this block's bonds, TTL
	// expiries, slashes, and the maturity latch — so a boundary block that also
	// trips maturity hands off in the same commit. The boundary block itself was
	// validated under the OUTGOING epoch's set/quorum; the new snapshot governs
	// from the next block. Under the §3 finality gate a committed boundary block
	// is super-quorum-final, so every rotation — including the young→mature
	// handoff, which is simply the first mature rotation — happens at a finalized
	// checkpoint. Deterministic (a function of height and committed state), so
	// every replica rotates in lockstep.
	if c.epochsEnabled() && b.Height%c.cfg.EpochBlocks == 0 {
		c.rotateEpoch(b.Height, b.Version)
	}
}

// canonicalBondRegs folds a block's BondRegs to at most one reg per validator id,
// choosing the SAME-ID winner by a TOTAL ORDER on content, and returns one reg per
// id in FIRST-APPEARANCE order. It is the ordering-canonicalization half of the SMR
// block-determinism requirement: same-id multi-reg is legitimate content (a
// renew/resize), so it is CANONICALIZED rather than rejected (the sibling rejected
// distinct-id same-root content, which has no legitimate form). See the
// CONSENSUS-RULE note in apply and the research
// sameid-twoversion-intrablock-bondreg-contention 2026-08-28.
//
// The winner rule is largest Size, then Version, then Domain, then Sig bytes — a
// strict total order that is a pure function of the reg's content, independent of
// slice position. "Largest size wins" makes a resize monotone: the intended larger
// registration takes regardless of which order the proposer listed the regs, which
// is the right renew/resize semantics (and keeps TestSameRootSameIDRenewAdmitted
// green — reg2's 2S wins in both orderings).
//
// SCOPE (deliberate(a1) + the residual R-G premise): this fold ONLY collapses SAME-ID
// multi-reg. It does NOT re-order distinct ids — the winners are emitted in the order
// their id first appears in the slice. Sorting the winners by id would ALSO make the
// DISTINCT-ID same-root case order-independent, which is a genuinely different rule:
// rejects that collision at height>0 validity, and at genesis it is the intentionally
// order-dependent residual R-G premise (TestGenesisSameRootApplyIsOrderDependent). Both
// are OUT of this the scope and research-gated; touching them silently would break a
// named premise. Preserving first-appearance order keeps the distinct-id ownership-branch
// behavior byte-for-byte identical to the pre-fold loop.
func canonicalBondRegs(regs []BondReg) []BondReg {
	if len(regs) <= 1 {
		return regs
	}
	winners := make(map[ports.NodeID]int, len(regs)) // id → index into out
	out := make([]BondReg, 0, len(regs))
	for _, r := range regs {
		if !keyWidthOK(0, r.Validator) {
			continue // malformed regs are dropped by apply's own guard; skip here too (either width: apply decides by era)
		}
		id := r.ValidatorID()
		if idx, seen := winners[id]; seen {
			if bondRegLess(out[idx], r) { // r beats the incumbent under the total order
				out[idx] = r // canonical winner replaces IN PLACE — first-appearance slot kept
			}
			continue
		}
		winners[id] = len(out)
		out = append(out, r)
	}
	return out
}

// capDefers reports whether a registration by id waits for the cap pass: the genesis caps the
// bonded set, id is not a launch anchor (anchors always seat and never count), and id holds no
// bond yet (a sitting member renews or resizes in place).
func (c *Chain) capDefers(id ports.NodeID) bool {
	_, sitting := c.bonded[id]
	return c.cfg.MaxBonded > 0 && !c.cfg.Anchors[id] && !sitting
}

// BondRegSeatable reports whether a registration of size by id would take a seat now: always,
// unless the genesis caps the bonded set, id is a newcomer, the non-anchor set is full and size
// does not outbid the smallest member. It is proposer and gossip POLICY, mirroring seatCapped:
// a block carrying a registration that cannot seat stays valid, so refusing one at submit and
// leaving it out of a proposal only keeps a flood of losing bonds off the wire.
func (c *Chain) BondRegSeatable(id ports.NodeID, size int64) bool {
	_, next := c.Head()
	leaving := c.lapsingAt(next)
	if !c.capDefers(id) || nonAnchorBonded(c.bonded, c.cfg.Anchors, leaving) < c.cfg.MaxBonded {
		return true
	}
	_, smallest, ok := capVictim(c.bonded, c.cfg.Anchors, leaving)
	return ok && size > smallest
}

// lapsingAt reports, for the block at height h, whether a member's bond lapses in that block's TTL
// sweep. The cap pass runs before the sweep, so without this a member about to lapse would still
// count as sitting, and a newcomer would evict a live member while the lapse left a seat empty.
// A member that registered in this block reads its fresh height and does not lapse.
func (c *Chain) lapsingAt(h uint64) func(ports.NodeID) bool {
	ttl := c.cfg.BondTTLBlocks
	return func(id ports.NodeID) bool {
		regH, ok := c.bondRegHeight[id]
		return ttl > 0 && ok && h-regH > ttl
	}
}

// capRank orders the cap pass's newcomers: the largest bond first, then the smaller id. It is a
// pure function of content, so the pass seats the same newcomers however the block lists them.
func capRank(a, b BondReg) bool {
	if a.Size != b.Size {
		return a.Size > b.Size
	}
	ia, ib := a.ValidatorID(), b.ValidatorID()
	return bytes.Compare(ia[:], ib[:]) < 0
}

// capVictim is the sitting non-anchor member a newcomer must outbid when the set is full: the
// smallest bond, and on a tie the larger id. ok is false when no non-anchor member sits.
func capVictim(bonded map[ports.NodeID]int64, anchors map[ports.NodeID]bool, leaving func(ports.NodeID) bool) (victim ports.NodeID, size int64, ok bool) {
	for id, sz := range bonded {
		if anchors[id] || leaving(id) {
			continue
		}
		if !ok || sz < size || (sz == size && bytes.Compare(id[:], victim[:]) > 0) {
			victim, size, ok = id, sz, true
		}
	}
	return victim, size, ok
}

// nonAnchorBonded counts the bonded identities the cap counts: not anchors, and not lapsing in
// the block being applied.
func nonAnchorBonded(bonded map[ports.NodeID]int64, anchors map[ports.NodeID]bool, leaving func(ports.NodeID) bool) int {
	n := 0
	for id := range bonded {
		if !anchors[id] && !leaving(id) {
			n++
		}
	}
	return n
}

// seatCapped is the cap pass. Each deferred newcomer, largest first, seats while the non-anchor
// set has room; once it is full, only by a STRICTLY larger bond than the smallest sitting member,
// which is evicted exactly as a TTL lapse removes a bond. A newcomer that cannot seat earns
// nothing, like a registration below the floor: the block stays valid, so a mixed set cannot fork
// on it.
func (c *Chain) seatCapped(deferred []BondReg, seat func(BondReg, ports.NodeID), height uint64) {
	if len(deferred) == 0 {
		return
	}
	leaving := c.lapsingAt(height)
	sort.Slice(deferred, func(i, j int) bool { return capRank(deferred[i], deferred[j]) })
	for _, r := range deferred {
		if nonAnchorBonded(c.bonded, c.cfg.Anchors, leaving) >= c.cfg.MaxBonded {
			victim, size, ok := capVictim(c.bonded, c.cfg.Anchors, leaving)
			if !ok || r.Size <= size {
				continue
			}
			c.evictBonded(victim)
		}
		seat(r, r.ValidatorID())
	}
}

// evictBonded removes id's bond the way a TTL lapse does: bonded, its reg height and version, its
// due-bucket entry, and its qualification. Root ownership and the declared domain stay, as on a
// lapse.
func (c *Chain) evictBonded(id ports.NodeID) {
	if regH, ok := c.bondRegHeight[id]; ok && c.cfg.BondTTLBlocks > 0 {
		c.dueBucketRemove(id, regH+c.cfg.BondTTLBlocks+1)
	}
	delete(c.bonded, id)
	delete(c.bondRegHeight, id)
	delete(c.validatorKey, id)
	c.dropPublishKeys(id)
	delete(c.regVersion, id)
	c.qualifiedMaintain(id)
}

// recordValidatorKey writes a seated registration's key into the live key registry. Only a
// hybrid-width key is recorded: a v5 attestation is hybrid, so a frozen Ed25519 key (a pre-v5
// genesis declaration) could never verify one, and the registry stays one fixed value width.
// The bytes are copied so the registry never aliases a block's payload.
func (c *Chain) recordValidatorKey(id ports.NodeID, pub []byte) {
	if len(pub) != hybridsig.PublicKeySize {
		return
	}
	c.validatorKey[id] = bytes.Clone(pub)
}

// freezeEpochKeys copies the live key registry into the frozen epoch key set. rotateEpoch runs it
// at every boundary, ahead of the pre-maturity early return, so the key set freezes whether or not
// a bonded epoch set governs yet: before the hand-off the anchors attest, and an anchor's bonded
// key freezes here like any other.
func (c *Chain) freezeEpochKeys() {
	c.retiredEpochKey = c.epochKey
	c.epochKey = cloneKeyMapID(c.validatorKey)
}

// cloneKeyMapID deep-copies an id-keyed key map, so a frozen or cloned copy never shares a value
// slice with the map it came from.
func cloneKeyMapID(m map[ports.NodeID][]byte) map[ports.NodeID][]byte {
	out := make(map[ports.NodeID][]byte, len(m))
	for id, k := range m {
		out[id] = bytes.Clone(k)
	}
	return out
}

// bondRegLess reports whether a ranks BELOW b under the canonical same-id winner
// order: largest Size, then Version, then Domain, then Sig bytes. All four keys are
// content, so the order is a pure function of the reg and does not depend on slice
// position. The last key (Sig) makes the order TOTAL — two regs identical in
// Size/Version/Domain still have a deterministic winner, so there is never a tie the
// slice order could break.
func bondRegLess(a, b BondReg) bool {
	if a.Size != b.Size {
		return a.Size < b.Size
	}
	if a.Version != b.Version {
		return a.Version < b.Version
	}
	if a.Domain != b.Domain {
		return a.Domain < b.Domain
	}
	return bytes.Compare(a.Sig, b.Sig) < 0
}

// rotateEpoch begins a new epoch at boundary height h. During the launch phase
// (pre-latch) there is nothing to snapshot — the fixed anchor set governs and
// bonds accrue live toward maturity. The first rotation at-or-after the
// everMature latch is the HANDOFF: matureEpoch sets one-way,
// and from then on every rotation freezes the qualified committed bonded set —
// membership and size — as the epoch's consensus set.
func (c *Chain) rotateEpoch(h, v uint64) {
	c.epochStart = h
	// The key freeze runs at EVERY boundary, before the pre-maturity return: the frozen key set
	// must exist while the anchors govern, not only after the hand-off. It runs rotate-LAST like
	// the set freeze, so it captures this block's post-apply registry.
	c.freezeEpochKeys()
	if !c.everMature {
		return
	}
	// The freeze source, read first so the hand-off can check it.
	// era-4 E-2: the boundary FREEZES the qualified committed bonded set into epochSet. The
	// freeze runs LAST (rotate-LAST, gated in apply), AFTER this block's bonds/TTL/slashes,
	// so it captures this block's POST-APPLY set — reading it before this block's
	// maintenance would freeze a STALE set (an I3 mid-epoch-churn divergence; the sharpest
	// ordering hazard, TestBoundaryCopyStaleCaptureOrderingAblation).
	//
	// The freeze SOURCE must equal the set that GOVERNED this boundary block's
	// validation (effectiveEpochSet), or the frozen set diverges from what the quorum
	// was sized over:
	// - Normal boundary: the block validated under the frozen epochSet, and the next
	// epoch freezes the live qualified accelerator. era-4 copies the MATERIALIZED
	// `qualified` map instead of re-running the O(registry) liveQualifiedSet scan
	// — the era-4 apply win. In production qualified == liveQualifiedSet by the
	// five-site maintenance invariant (the drift guard), so this is byte-identical
	// to era-3.
	// - recovery boundary: the block validated under liveQualifiedSet (the
	// re-base, effectiveEpochSet's recovery branch. The freeze MUST come from the
	// SAME recompute, or the frozen set would re-admit the lapsed weight the
	// operator recovered from (the Q5 coupling). At this one boundary the
	// materialized qualified and the recompute agree in production, but the
	// recovery re-base is defined against the recompute, so freeze from it
	// explicitly. A deep copy so the frozen epochSet never aliases the live
	// qualified map.
	var set map[ports.NodeID]int64
	if c.cfg.LivenessRecoveryHeight != 0 && h == c.cfg.LivenessRecoveryHeight {
		set = c.liveQualifiedSet() // recovery re-base: freeze the live recompute
	} else {
		set = cloneInt64MapID(c.qualified) // normal: freeze the materialized accelerator
	}
	// THE HAND-OFF FREEZE checks the anchors again: the latch is one-way, and a
	// bond can lapse between the latch and this boundary. If a strict majority of the genesis anchors
	// is not in the set this boundary would freeze, the hand-off waits for the next boundary and the
	// anchors keep governing. Only the first freeze; afterwards anchors are ordinary validators.
	if !c.matureEpoch && v >= BlockVersionWitnessable && !c.anchorMajorityIn(set) {
		return
	}
	// From v5 the frozen set holds COUNTED weight (countedWeights): the anchors under a third.
	// Every reader of the frozen weight, the tallies below included, then counts the same way.
	if v >= BlockVersionWitnessable {
		set = c.countedWeights(set)
	}
	c.matureEpoch = true
	c.epochSet = set

	// lock-in detection (post-latch path; the pre-latch genesis override
	// bypasses signalling entirely). At each boundary, tally the frozen
	// set's rule-aware WEIGHT — weight, never heads, for the same C1/C2
	// reason the commit quorum is weight-counted (requireEpochWeightQuorum):
	// a cheap-bond cohort must not be able to fake-signal an activation.
	// Lock in the first time it clears the SAME >⅔ super-quorum the finality
	// rule uses; enforce from the NEXT boundary (one finalized epoch of
	// notice; rule changes, like set changes, integrate only at rotations
	// —3/Q1.4). Byzantine signal-inflation is absorbed by the shared
	// threshold: with ≤ f falsely signalling, honest-enforcing weight still
	// exceeds what any storm coalition can gather. Monotonic by the guard.
	if !c.gateLockedIn && c.cfg.RegGateActivationHeight == 0 && c.cfg.EpochBlocks > 0 {
		var total, ready int64
		for id, w := range set {
			total += w
			if c.regVersion[id] >= BlockVersionRegGate {
				ready += w
			}
		}
		if total > 0 && 3*ready > 2*total {
			c.gateLockedIn = true
			c.gateHeight = h + c.cfg.EpochBlocks
		}
	}

	// era-3 (v4) activation lock-in — build step 2c, the tally reused one
	// readiness level up. Same frozen-set weight, same >⅔ super-quorum, same
	// one-epoch-of-notice and monotonic guard — the ONLY difference is the
	// readiness threshold: regVersion >= BlockVersionStateRoot (== 4), a
	// DISTINCT signal from the gate's >= 3, because a node signals 4 only when
	// it can enforce the R-rule AND validate committed roots. Byzantine
	// signal-inflation is absorbed by the shared threshold, identical to.
	// Separate from the gate tally above (a node may know the R-rule long
	// before it has the era-3 root software), so the two lock in independently.
	if !c.era3LockedIn && c.cfg.Era3ActivationHeight == 0 && c.cfg.EpochBlocks > 0 {
		var total, ready int64
		for id, w := range set {
			total += w
			if c.regVersion[id] >= BlockVersionStateRoot {
				ready += w
			}
		}
		if total > 0 && 3*ready > 2*total {
			c.era3LockedIn = true
			c.era3Height = h + c.cfg.EpochBlocks
		}
	}

	// era-4 (v5) activation lock-in — build step 4d, the era-3 tally reused one readiness
	// level up. Same frozen-set weight, same >⅔ super-quorum, same one-epoch-of-notice and
	// monotonic guard — the ONLY difference is the readiness threshold:
	// regVersion >= BlockVersionWitnessable (== 5), a DISTINCT signal from era-3's >= 4,
	// because a node signals 5 only when it can mint AND validate the v5 committed root (the
	// maintenance-spine keyspaces). Because 5 > 4, an era-4 signaller is necessarily an
	// era-3 signaller, so this tally can never lock in before the era-3 tally has the weight
	// to — v5 ⊇ v4, and era-4 layers ON TOP of era-3. Separate from the era-3 tally above (a
	// node may run era-3 root software long before the era-4 witnessable-transitions
	// software), so the two lock in independently.
	if !c.era4LockedIn && c.cfg.Era4ActivationHeight == 0 && c.cfg.EpochBlocks > 0 {
		var total, ready int64
		for id, w := range set {
			total += w
			if c.regVersion[id] >= BlockVersionWitnessable {
				ready += w
			}
		}
		if total > 0 && 3*ready > 2*total {
			c.era4LockedIn = true
			c.era4Height = h + c.cfg.EpochBlocks
		}
	}
}

// era3Active reports whether the era-3 (v4) committed-state-root format governs a
// block at height h: at/past the genesis-declared boundary (pre-latch override),
// or at/past the chain-derived H_era3 (post-latch lock-in). At-or-greater (unlike
// regGateActive's strictly-greater): era-3 is a MINT/FORMAT boundary, so H_era3 is
// itself the first v4 height ("at/above H_era3, a block MUST be v4"), whereas the
// boundary block is the last OLD-rules block. Derived from committed history,
// so every replica — live or replaying — agrees; epoch-final, so a reorg cannot
// move the boundary to un-enforce it.
func (c *Chain) era3Active(h uint64) bool {
	if c.cfg.Era3ActivationHeight > 0 {
		return h >= c.cfg.Era3ActivationHeight
	}
	return c.era3LockedIn && h >= c.era3Height
}

// era4Active reports whether the era-4 (v5) witnessable-transitions format governs a
// block at height h: at/past the genesis-declared boundary (pre-latch override), or
// at/past the chain-derived H_era4 (post-latch lock-in). At-or-greater, like era3Active:
// era-4 is a MINT/FORMAT boundary, so H_era4 is itself the first v5 height. Derived from
// committed history, so every replica — live or replaying — agrees; epoch-final, so a
// reorg cannot move the boundary to un-enforce it. era-4 layers on top
// of era-3 (a v5 block commits a superset of the v4 leaves); the New layering assertion
// and the strictly-higher readiness threshold (>= 5) keep H_era4 >= H_era3.
func (c *Chain) era4Active(h uint64) bool {
	if c.cfg.Era4ActivationHeight > 0 {
		return h >= c.cfg.Era4ActivationHeight
	}
	return c.era4LockedIn && h >= c.era4Height
}

// MintVersion is the BlockVersion a proposer should stamp for a NEW block at
// height h: BlockVersionWitnessable (v5) at/above the era-4 activation boundary,
// BlockVersionStateRoot (v4) at/above the era-3 boundary, BlockVersionRounds (v2)
// below both. The propose path (core/node) asks the chain, which owns the activation
// state, rather than re-deriving the boundary. Pure function of committed state — every
// honest proposer at the same head mints the identical version (I5). The eras are
// checked most-recent-first; era-4 activation implies era-3 activation (H_era4 >= H_era3,
// enforced in New + by the >= 5 readiness threshold), so a v5 height is always also a v4
// height.
func (c *Chain) MintVersion(h uint64) uint64 {
	if c.era4Active(h) {
		return BlockVersionWitnessable
	}
	if c.era3Active(h) {
		return BlockVersionStateRoot
	}
	return BlockVersionRounds
}

// EraFloor is this chain's era floor as the height-indexed supplier CheckEquivocation requires
// (M2) — MintVersion itself, not a second copy of the era -> version map. Evidence below the
// floor at its own height is not evidence here, because a sub-era-4 attestation binds no chain
// id and is therefore portable between silt networks.
//
// It is the supplier for the three sites that hold a *Chain: (*Chain).validateSlashes, and
// (*Node).slashEquivocators / (*Node).proposeBlock through (*Node).eraFloor. The fourth site,
// v5ValidateSlashes, holds a StateView and no *Chain by design, and derives the same floor with
// v5EraFloorAt; that the two derivations agree is DRIVEN by
// TestTheTwoEraFloorDerivationsAgree, not assumed from a doc claim.
func (c *Chain) EraFloor() EraFloor { return c.MintVersion }

// PopulateEra3Roots stamps b as a v4 block and attaches this chain's committed
// StateRoot/LogRoot over the POST-APPLY state of b — the roots a validator will
// recompute and check (validateEra3Roots). It is called by the propose path AFTER
// all apply-affecting content (BondRegs, entries, slashes) is folded into b, so the
// roots cover the block as it will actually commit.
//
// That sentence was FALSE before the LastCommit carrier — the attestation
// certificate is gathered AFTER this call, and the pre-carrier transition seated validatorsSeen from
// it, so these roots could never cover a certificate that seated a new attester. It stays false for a
// v4 block: era-3 is frozen and carries the defect, retired unrun O2. See PopulateEra4Roots for where
// it becomes true. The recompute uses the same dry-run apply (postApplyRoots) the 2b predicate uses,
// so the proposer's root and the validator's recompute come from one authoritative state-transition
// function. A no-op below the era-3 boundary: the propose path only calls this when MintVersion(h) ==
// BlockVersionStateRoot.
func (c *Chain) PopulateEra3Roots(b *Block) error {
	sr, lr, err := c.postApplyRoots(*b)
	if err != nil {
		return err
	}
	b.Version = BlockVersionStateRoot
	b.StateRoot = &sr
	b.LogRoot = &lr
	return nil
}

// PopulateEra4Roots stamps b as a v5 block and attaches this chain's committed
// StateRoot/LogRoot over the POST-APPLY state of b — the v5 root (the era-3 leaves PLUS
// the maintenance-spine keyspaces plus the era-4 activation scalars) a validator will
// recompute and check (validateEra3Roots, which recomputes via StateRootForVersion(5)).
// It sets b.Version = BlockVersionWitnessable BEFORE computing the roots so postApplyRoots
// selects the v5 leaf set (StateRootForVersion reads b.Version). Called by the propose
// path AFTER all apply-affecting content is folded into b — INCLUDING the LastCommit
// attestation carrier, which the propose path attaches immediately before this call — so the
// roots cover the block as it will actually commit. That sentence becomes TRUE for the first
// time here: the carrier is hash-covered and is the sole v5 validatorsSeen
// input, so unlike every prior era there is no post-signature transition input left.
// A no-op below the era-4 boundary: the propose path calls this
// only when MintVersion(h) == BlockVersionWitnessable.
func (c *Chain) PopulateEra4Roots(b *Block) error {
	b.Version = BlockVersionWitnessable // select the v5 leaf set for the recompute below
	// populate the two-level digests BEFORE anything hashes this block. A v5 preimage folds
	// AnswerDigest / SlashesDigest in place of the payloads, so an honest producer must
	// commit them here or validateBlockDigests refuses its own block. This is the ONE
	// proposer-side home — deliberately not inside Sign, because an adversary fixture that
	// forges a payload and re-signs must NOT have its forgery silently re-committed by the
	// signing step.
	setBlockDigests(b)
	sr, lr, err := c.postApplyRoots(*b)
	if err != nil {
		return err
	}
	b.StateRoot = &sr
	b.LogRoot = &lr
	return nil
}

// regGateActive reports whether the reg-inclusion rate bound governs a block at
// height h: past the genesis-declared boundary (pre-latch), or past the
// chain-derived H_act (post-latch lock-in). Strictly greater — the boundary
// block itself is the last old-rules block: "apply the R-rule to every block of
// height > H_act". Enforcement is HEIGHT-keyed, not version-tag-keyed, so an
// un-upgraded proposer's v2-tagged block cannot carry a storm reg past the
// gate; its honest (reg-clean) blocks stay valid, which is the bounded-liveness
// story (≤ ~1.5 rounds via the escape).
func (c *Chain) regGateActive(h uint64) bool {
	if c.cfg.RegGateActivationHeight > 0 {
		return h > c.cfg.RegGateActivationHeight
	}
	return c.gateLockedIn && h > c.gateHeight
}

// restoresHeldStanding reports whether a bond registration (id, root) merely
// RESTORES standing the identity already held — a current frozen-epoch member
// re-proving a Root it already owns — which is EXEMPT from the R interval. The R
// interval defends against a reg-FLOOD of fresh identities/plots (each carrying
// a space-time Answer, the OOM driver); a returning frozen-set member re-proving
// its OWN plot is not that — it can only restore weight the honest set already
// trusted for this epoch, never admit new weight, so it cannot cheapen capture
// (unlike shrinking the quorum denominator — the rejected fix (1)). This removes
// the non-recovery the h64 field wedge showed: a returning member was R-refused
// (`re-registering 1 block after its last reg, R=10`) and so could not re-bond
// to heal the stalled boundary. Narrow + deterministic: same OWNED root
// (bondRootOwner survives a lapse; F1's ownership record is never cleared) AND
// current frozen-epoch membership (≤ EpochBlocks old — the "within ~one
// epoch of its lapse"; a lapsed member keeps its frozen epochSet vote for the
// epoch, chain.go attesterQualified). Mature-epoch only, where the frozen set —
// hence "already held standing" — exists; launch-window R is unchanged.
func (c *Chain) restoresHeldStanding(id ports.NodeID, root ports.Hash) bool {
	if !(c.epochsEnabled() && c.matureEpoch) {
		return false
	}
	if c.bondRootOwner[root] != id {
		return false // not re-proving a root this identity already owns
	}
	if c.bonded[id] >= c.cfg.MinBond {
		// Still holds LIVE standing — a re-reg here is padding volume
		// (the storm), not a restore. The exemption is only for a member
		// whose standing has LAPSED (the "within ~one epoch of its
		// lapse"), so the storm/flood protection is untouched for bonded
		// members.
		return false
	}
	_, inEpoch := c.epochSet[id]
	return inEpoch // a lapsed member still seated in the current frozen epoch
}

// regMinInterval is R — the minimum block distance between one identity's
// committed bond registrations once the gate is active. Derived, never a
// literal: TTL/4 (an honest renewal is due at TTL/2 > R, so it is never
// blocked; the "single dropped renewal cannot lapse standing" margin holds:
// R < TTL/2 < TTL), floored at the head-freshness window K plus margin so
// re-tuning TTL down never pushes R below the window the reg is fresh over
// caveat. If a pathological config leaves TTL/2 ≤ R, honest-renewal
// liveness wins: cap at TTL/2 − 1.
func (c *Chain) regMinInterval() uint64 {
	k := uint64(c.cfg.BondRegHeadWindow)
	if k == 0 {
		k = DefaultBondRegHeadWindow
	}
	r := c.cfg.BondTTLBlocks / 4
	if r < k+2 {
		r = k + 2
	}
	if ttl := c.cfg.BondTTLBlocks; ttl > 0 && r >= ttl/2 {
		r = ttl/2 - 1
	}
	return r
}

// Reconcile heals a fork (D2): given a peer's full chain from genesis, it
// re-validates the whole thing in a throwaway replica and, iff that chain wins
// fork-choice over ours (heavier: strictly taller, ties broken by the lower head
// hash), ADOPTS it — rolling our replica back to the common genesis and forward
// onto the winning history. A diverged node therefore stops being forked forever
// (the old SyncChain just `break`ed). The fork must share OUR genesis, so a peer
// cannot swap the chain out from under us with a foreign history; and every
// block is fully re-validated, so a lying peer wastes our time but cannot feed
// us an invalid chain. Returns whether we adopted the fork.
func (c *Chain) Reconcile(fork []Block) (bool, error) {
	if len(fork) == 0 {
		return false, ErrEmptyFork
	}
	if c.blocks.Len() == 0 {
		return false, ErrNoGenesis
	}
	if fork[0].Height != 0 || fork[0].Hash() != c.blocks.At(0).Hash() {
		return false, ErrForeignGenesis // must branch from our own genesis
	}
	// Weak-subjectivity guard: refuse — regardless of weight — any fork that does
	// not contain the trusted checkpoint block, i.e. that rewrites finalized history at
	// or before it. This is the long-range-attack defense that makes the maturity latch
	// safe for a fresh/long-offline node. Cheap and positional (fork blocks are
	// contiguous from genesis, so index == height; the block hash covers the height, so
	// a match pins the exact checkpoint block). Checked before the replay so a
	// long-range fork is rejected without doing the work.
	if cp := c.cfg.WSCheckpoint; cp.Height > 0 {
		if uint64(len(fork)) <= cp.Height || fork[cp.Height].Hash() != cp.Hash {
			return false, ErrPreCheckpointReorg
		}
	}
	// §3 quorum-finality gate. In OBJECTIVE mode every committed block is
	// super-quorum-final: it met RequiredQuorum, which §2 sizes over the PINNED
	// validator set (the anchor set in the launch window). Quorum-intersection
	// therefore makes it irreversible — so refuse any fork that does not CONTAIN our
	// committed head, i.e. that would revert a finalized block. Fork-choice (heavier:
	// height → head-hash) then only ever adjudicates among DESCENDANTS of the
	// finalized head (the Tendermint/Gasper rule) — "reorg to height 0" is
	// structurally impossible. Finality is quorum-based, NEVER bare depth (a depth
	// cap lets two partitions finalize conflicting blocks — worse than a reorg).
	// Under a >⅓ partition a node simply STALLS (can't gather the super-quorum)
	// rather than reorg committed history; the storage plane keeps serving
	// throughout, so durability is unaffected. Fork blocks are contiguous from
	// genesis (index == height) and each hash chains its ancestry, so matching our
	// head hash at its index proves the fork extends our exact finalized history.
	// Legacy (subjective) mode keeps pure longest-chain reorg — it has no BFT
	// finality. (Launch-phase: finalized == committed head over the pinned anchor
	// set. The mature phase is sound with epochs enabled: Condition A freezes the
	// finality set per epoch — every quorum is taken over the same snapshot, so
	// super-quorums genuinely intersect — and Condition B roots the handoff at a
	// finalized boundary. With epochs explicitly disabled (trusted/demo), a
	// mature-phase conflict stalls both sides, which is)
	//
	// GATED ON A REAL SUPER-QUORUM. Finality is quorum-INTERSECTION safety, which only holds
	// when a commit takes ≥ bftThreshold of the validator set — so the gate applies only when
	// RequiredQuorum is a genuine super-quorum. A TRUSTED weak config (e.g. Quorum=1, no
	// ByzantineQuorum) has no quorum intersection: a single attester "commits," so a block is
	// NOT final and a lone equivocator can even split the honest set onto two committed forks.
	// Applying a finality gate there would freeze that split; instead such a config keeps
	// longest-chain reorg (and its equivocation slash heals by adopting the taller fork).
	// With ByzantineQuorum on (the untrusted/production default) RequiredQuorum is already
	// bftThreshold, so the gate always engages there. In a MATURE EPOCH the Byzantine bar
	// is the >⅔ frozen-WEIGHT rule (requireEpochWeightQuorum, B2) rather than a head
	// count — two >⅔-weight coalitions overlap in >⅓ weight, hence honest bond, so
	// weight-committed blocks are exactly as final and the gate engages there too
	// (finalityQuorumActive).
	if c.finalityQuorumActive() {
		if headIdx := c.blocks.Len() - 1; headIdx > 0 { // genesis divergence is already ErrForeignGenesis
			if len(fork) <= headIdx || fork[headIdx].Hash() != c.blocks.At(headIdx).Hash() {
				return false, ErrPreFinalityReorg
			}
		}
	}
	// Re-validate the candidate history end to end in a fresh replica.
	tmp := New(c.cfg, c.rep)
	tmp.issuerKey = c.issuerKey
	tmp.verifyBond = c.verifyBond // so the fork's bond registrations re-verify (F6)
	tmp.verifyLayer, tmp.verifyPossession = c.verifyLayer, c.verifyPossession
	tmp.openNodes = c.openNodes
	adopted := false
	defer func() {
		if !adopted {
			tmp.dropRootCache()
		}
	}()
	// Pin the pruned-tolerance floor to THIS node's own anchor: a
	// pruned block in the fork is trusted only strictly below the RECEIVER's finalized/
	// checkpoint anchor, never a height the fork's own (attacker-supplied) replayed state
	// could inflate. Snapshot so the floor cannot move mid-replay.
	floor := c.trustFloor()
	tmp.trustFloorOverride = &floor
	anchor := c.trustedAnchor()
	tmp.archiveAnchor = &anchor
	// OUR genesis, never the fork's. The check above compares hashes, and a served genesis marked
	// pruned DECLARES its hash: it could carry the network's identity over rules (anchors, params)
	// of the sender's choosing. Replaying from our own block makes the fork's genesis irrelevant
	// beyond that check.
	if err := tmp.AppendGenesis(*c.blocks.At(0)); err != nil {
		return false, err
	}
	for i := 1; i < len(fork); i++ {
		if err := tmp.Append(fork[i]); err != nil {
			return false, fmt.Errorf("reconcile: fork block %d (height %d): %w", i, fork[i].Height, err)
		}
	}
	// THE WEAK-SUBJECTIVITY PERIOD. A fork whose head lies more than the period past this node's
	// trusted anchor is refused before adoption, even though every block replayed: past the period,
	// keys that have left the bonded set can sign a long-range history as validly as the real one,
	// so a node must not follow it on chain data alone. It asks for a recent checkpoint instead. The
	// check runs after the replay, so a peer cannot trigger it with a fork it could not sign.
	if head := uint64(len(fork) - 1); head > anchor+c.wsPeriodBlocks() {
		return false, c.wsGap(head, anchor)
	}
	if !heavier(tmp, c) {
		return false, nil
	}
	c.adopt(tmp)
	adopted = true
	return true, nil
}

// heavier reports whether chain a should win fork-choice over b. It is a
// deterministic total order, height → head-hash (I5): the strictly TALLER chain
// wins; at equal height the lower head hash wins, so every honest node picks the
// same winner. Both terms are read from the signed block body (Height is inside
// Hash's unsigned struct; the head hash IS the body digest), so the order is a
// pure function of the committed chain and of nothing a replica holds privately —
// no certificate slot (Atts/PrepareQC/CommitRound), no replica-local state.
//
// A weight term is deliberately absent. Reconcile's finality gate
// admits only forks that CONTAIN the committed head, and on that set any pure,
// extension-monotone chain-weight function selects the same head as height; the
// retired term also verified attestations against the bare block hash and read live
// qualification and bond state (the oscillation mechanism), so it was both inert
// and unsafe to repair. The §1b height preference is now the PRIMARY term: a
// height-blind head-hash tiebreak can never again let a genesis fork displace
// committed blocks.
//
// Reads ONLY blocks[len-1].Height and blocks[len-1].Hash — pinned by an AST walk
// (TestHeavierReadsOnlyHeightAndHeadHash). Do not add a read here; a fork-choice
// input must be Hash-covered and shared by every replica.
func heavier(a, b *Chain) bool {
	ah, bh := a.blocks.Last().Height, b.blocks.Last().Height
	if ah != bh {
		return ah > bh
	}
	// Equal height ⇒ a deterministic head-hash tiebreak, so honest replicas still
	// converge on one of two genuinely-equivalent forks.
	ha, hb := a.blocks.Last().Hash(), b.blocks.Last().Hash()
	return bytesLess(ha[:], hb[:])
}

func bytesLess(a, b []byte) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// adopt replaces this replica's state with a reconciled fork's. Because all
// derived state (byRoot, spent, revoked, validatorsSeen) is a pure function of
// the blocks, swapping the whole precomputed set is the reorg — no fragile
// per-record undo.
func (c *Chain) adopt(t *Chain) {
	c.blocks = t.blocks
	c.byRoot = t.byRoot
	if c.rootCache != t.rootCache {
		c.dropRootCache()
	}
	c.rootCache = t.rootCache // t's tree describes t's state, which is now ours
	c.revoked = t.revoked
	c.revLog = t.revLog
	c.validatorsSeen = t.validatorsSeen
	c.spent = t.spent
	c.bonded = t.bonded
	c.bondRootOwner = t.bondRootOwner
	c.bondRootProven = t.bondRootProven
	c.bondRegHeight = t.bondRegHeight
	c.regVersion = t.regVersion
	c.gateLockedIn = t.gateLockedIn // activation is derived state too: the
	c.gateHeight = t.gateHeight     // replayed fork re-ran every rotation (Q2/I3)
	c.era3LockedIn = t.era3LockedIn // era-3 (v4) activation is derived the same way:
	c.era3Height = t.era3Height     // the replayed fork re-ran every rotation (Q5/I3)
	c.era4LockedIn = t.era4LockedIn // era-4 (v5) activation is derived the same way:
	c.era4Height = t.era4Height     // the replayed fork re-ran every rotation (4d)
	c.bondDomain = t.bondDomain
	c.bondInit = t.bondInit
	c.initDue = t.initDue
	c.beacon, c.onion, c.beaconDraw = t.beacon, t.onion, t.beaconDraw
	c.slashed = t.slashed
	c.everMature = t.everMature // the maturity latch is a function of the adopted history
	// The epoch machinery is derived state like everything above: the replayed
	// fork re-ran every rotation, so its snapshot/handoff ARE the adopted truth.
	c.epochSet = t.epochSet
	c.epochStart = t.epochStart
	c.matureSince = t.matureSince
	c.matureEpoch = t.matureEpoch
	// era-4 (v5) maintenance-spine maps are derived state like everything above:
	// the replayed fork re-ran every apply, so t's qualified/dueBucket ARE the
	// adopted truth. A forgotten swap here reddens
	// TestAdoptCopiesEveryCommittedField.
	c.qualified = t.qualified
	c.dueBucket = t.dueBucket
	// The live and frozen key sets are derived the same way: the replayed fork re-ran every
	// registration, lapse and boundary.
	c.validatorKey = t.validatorKey
	c.epochKey = t.epochKey
	c.retiredEpochKey = t.retiredEpochKey
	// The per-epoch issuer-key binding is derived state like everything above —
	// the replayed fork re-ran every applyIssuerKeys, so t's binding IS the
	// adopted truth. A forgotten swap here reddens
	// TestAdoptCopiesEveryCommittedField.
	c.issuerKeyCommit = t.issuerKeyCommit
	c.publishKey, c.publishKeyPrev, c.publishKeyOwner = t.publishKey, t.publishKeyPrev, t.publishKeyOwner
	// The advisory in force is derived state like everything above.
	c.versionFloor = t.versionFloor
}

// LookupRoot returns the committed entry for root, without its publish token.
// The index holds one entry per published file for the life of the chain, and a
// token, a quorum of blind signatures, is most of an entry's size; keeping it here
// would also keep every token in memory after its block is released. A token's
// serial is in the spent set, and the whole entry, token included, is in its block.
func (c *Chain) LookupRoot(root ports.Hash) (ports.Entry, bool) {
	return c.byRoot.Get(root)
}

// indexedEntry is e as the root index keeps it: without its token or its endorsements.
func indexedEntry(e ports.Entry) ports.Entry {
	e.Token = nil
	e.Endorsements = nil
	return e
}

// ReleasedBlocks is how many committed blocks the chain holds only in its archive.
func (c *Chain) ReleasedBlocks() int {
	if h := c.blocks.HotFrom(); h > bvWidth {
		return h - bvWidth
	}
	return 0
}

// EntryCount is the number of entries committed, without reading any block.
func (c *Chain) EntryCount() int { return c.byRoot.Len() }

func (c *Chain) AllEntries() []ports.Entry {
	var out []ports.Entry
	for i := 0; i < c.blocks.Len(); i++ {
		out = append(out, c.blocks.At(i).Entries...)
	}
	return out
}
