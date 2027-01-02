// Package node composes store + transport + clock + DHT into a peer.
// Behaviors: answer DHT queries, store pushed chunks, serve fetches,
// announce what it holds, and retrieve files from the swarm.
//
// Concurrency model: there is none, on purpose. All of a node's code
// runs inside single-threaded scheduler callbacks (transport handler or
// timer), so there are no locks and no goroutines; long operations are
// chains of callbacks. This is what keeps the sim deterministic — and a
// future real-network adapter just has to serialize its I/O onto one
// loop to inherit the same guarantee.
package node

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"slices"

	"github.com/nerolabs/silt/core/advisory"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/demand"
	"github.com/nerolabs/silt/core/denylist"
	"github.com/nerolabs/silt/core/dht"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/ports"
)

type Config struct {
	// PublishWorkCounters lets this node gossip its own ServedBytes / RepairsDone on the
	// two work fields. FALSE BY DEFAULT, AND THE ZERO VALUE IS THE SAFE
	// ONE ON PURPOSE: a caller that forgets this field withholds, it does not leak.
	//
	// It is the wire half of -privacy. The two gossiped integers are BIT-IDENTICAL to two of the three
	// quantities withholds from an HTTP reader — same account fields, same numbers —
	// and they go to a wider audience over a more public port: -ui is empty by
	// default, so a hobbyist daemon serves no HTTP surface at all and would still have
	// published these to every DHT peer. Worse, the 5 s snapshot is a SECURITY
	// parameter precisely because "the poll rate is the reader's choice, so that was
	// never a bound" — and a counter stamped on every reply hands the observer its own
	// rate back, voiding that bound for these two.
	//
	// So the flag that governs the reader governs the wire. cmd/silt sets this from
	// -privacy; every other caller (tests, sim) gets the withholding default.
	PublishWorkCounters bool
	// AdvertiseRelease, when non-zero, is the release this node stamps on its messages instead
	// of its build's (core/release.Number). It exists to drive a node that presents as an older
	// release against a version floor; an operator has no reason to set it.
	AdvertiseRelease uint32

	K              int            // Kademlia bucket size
	Alpha          int            // lookup parallelism
	RequestTimeout ports.Duration // per-attempt deadline; exceeded => this attempt failed
	// RequestRetries is how many times a timed-out RPC is RE-SENT (with exponential
	// backoff from RequestBackoff) before the peer is finally given up on — evicted
	// from the routing table and negative-cached. On a jittery/lossy link a single
	// slow or dropped packet must NOT tear a good peer out of everyone's table (that
	// keeps the mesh sparse and consensus from ever forming); a valuable connection
	// is worth retrying for over an unknown-duration impairment. 0 = no retry (evict
	// on the first miss) — the deterministic sim/tests keep that; the daemon enables
	// retries. Total wait to declare a peer dead ≈ (retries+1)·RequestTimeout + Σbackoff.
	RequestRetries int
	RequestBackoff ports.Duration // base backoff between RPC retries (doubles each attempt)
	// HolderDialTimeout is a TIGHTER per-attempt deadline for speculative holder-fetch
	// dials (MsgFetchChunk/MsgHasChunk), which are NOT retried (see requestAttempt). It
	// keeps a fetch from a dead holder cheap under churn even when the general
	// RequestTimeout is generous for jittery consensus. 0 = fall back to RequestTimeout.
	HolderDialTimeout ports.Duration
	// RequestSizeFloorBytesPerSec extends a request's per-attempt deadline for a
	// LARGE outbound payload. A block carrying validators' space-time bond
	// registrations (~120 KB each at the bond floor) must cross a real WAN and be re-verified before
	// the attester can reply — which a flat RTT-scale RequestTimeout cannot cover,
	// so a fresh quorum-2 genesis WEDGED cross-region while the identical block
	// committed on a single-zone quorum-1 SMOKE (the two-substrate immutable
	// earning its keep). A tight wall-clock TRANSPORT deadline is a category
	// error: transport deadlines must be generous, the security lives in the proof
	// not the clock, research. The deadline gains len(payload)/floor of transfer
	// time at this assumed worst-case WAN throughput (bounded so a pathological
	// block can't hang forever). 0 = off (flat RequestTimeout). Few-KB
	// steady-state blocks gain ~nothing; the structural close is a succinct proof.
	// Holder-fetch dials never extend.
	RequestSizeFloorBytesPerSec int64
	// MaxBondRegBytesPerBlock caps the total BYTES of bond registrations a proposer
	// embeds in ONE block. At a fresh multi-validator objective genesis,
	// every founding validator submits its space-time bond proof; embedding all of them
	// piles into one block whose size grows with the founding set, which the quorum
	// gather has to move and re-verify over a real WAN before the round churns. The
	// founding set are ANCHORS (chain.launchAnchor), so genesis commits SMALL
	// On anchor attestations at zero committed bond while the deferred registrations
	// drain over the next blocks (each validator still gains real bonded weight and
	// reaches MatureValidators). A BYTE budget (not a count) is the right lever
	// because the blocker is SIZE, not number: a full proof at the bond floor is ~120 KB,
	// so a 2 MiB budget carries ~17, and small steady-state renewals (fewer label
	// samples / smaller plots) pack more per block — so an attest-only validator's renewals are NOT
	// starved under a tight TTL (a count cap would lapse them; sim/bond_renewal
	// proves it). Default ~2 MiB keeps a block within the size proved gathers while
	// fitting one full proof or many small renewals. The proposer always embeds at
	// least ONE reg even if it alone exceeds the budget (never stall the queue on an
	// oversized proof). 0 = unbounded (legacy). This is the near-term unblock; the
	// structural close is a succinct + aggregated proof. Proposer-side policy only —
	// validity is unchanged (a block with N regs is valid), so mixed caps across
	// proposers are safe.
	MaxBondRegBytesPerBlock int64
	// MaxEntryBytesPerBlock caps the total BYTES of mempool ENTRIES a proposer
	// folds into one block — SEPARATE from the reg budget by design: bond regs can
	// fill the whole reg cap, so a shared budget would leave
	// the tens-of-bytes entry no room and the publish starvation would
	// reappear one layer down; and the dual — an entry flood must never crowd
	// out consensus-critical renewals. Independent budgets guarantee each
	// stream its slice; their SUM must stay WAN-gatherable. At least one entry
	// is always folded (never stall the queue). 0 = unbounded. Proposer-side
	// policy only — validity is unchanged. The value is an M1 tuning knob, not
	// a consensus rule.
	MaxEntryBytesPerBlock int64
	// Replication is how many closest nodes receive each chunk at
	// distribute/repair time. With erasure coding doing the heavy
	// lifting, even 1 is viable — parity across nodes replaces copies.
	Replication int
	// RepairInterval is how often a caretaker sweeps the files it cares
	// about; RepairSlack is how many missing shards a stripe may have
	// before repair kicks in (repair when missing > slack).
	RepairInterval ports.Duration
	RepairSlack    int
	// RepairEconomy is the S7 repair-bounty PARTICIPATION switch: opt-in, DEFAULT
	// OFF. When on, a verified repair pays the new holder of the rebuilt shard out
	// of the object's own escrow, priced by credit.RepairBounty(k, n, reachable,
	// shardBytes) — the witnessed delivery price of the repair's byte basis
	// (the basis itself is derived at credit.RepairBountyCoeffNum/Den
	// and is not restated here) scaled by the rarest-shard multiplier, with the
	// single division LAST — a protocol price, never an operator-set amount (an
	// operator-set base is a lottery, not a price, and undefines S7's
	// equilibrium). Off: repair still runs and escrows still fill via the serve
	// auto-skim, but no bounty disburses (the half-open state). The daemon flips
	// this from -economy.
	RepairEconomy bool
	// RepairQuorumTau is τ, the retrievability-confirmation threshold a single
	// caretaker-judge requires before releasing the bounty from its own ledger
	// (credit is per-node-local accounting: each judge settles independently, so
	// τ is that judge's own confirmation count, ≥1). Correctness is always
	// single-verifier-sufficient (a failed recompute self-attributes → slash),
	// so τ gates only the retrievability leg. Defaults to 1.
	RepairQuorumTau int
	// Domain is the operator's failure-domain label (AS / rack / geo /
	// operator). Placement spreads a file's columns across distinct
	// domains, so a whole domain failing costs a stripe as little as
	// possible. Empty = unset (each such node is its own unique domain).
	Domain string
	// Demand-responsive dispersion: a node that serves a chunk more than
	// HotThreshold times within a DemandInterval pushes FanoutReplicas
	// extra cache copies to other hosts (leased, so they expire after
	// LeaseTTL of not being read). Baseline Replication is the floor; heat
	// a temporary multiplier. HotThreshold 0 disables the whole mechanism.
	HotThreshold   int
	DemandInterval ports.Duration
	LeaseTTL       ports.Duration
	FanoutReplicas int
	// ReachabilityTimeout bounds a reachability check: how long to wait for
	// a helper's dial-back before concluding this node is behind NAT. It
	// spans a fresh outbound dial + handshake on the helper's side, so it is
	// deliberately looser than RequestTimeout.
	ReachabilityTimeout ports.Duration
	// FetchAttempts is how many times a chunk fetch re-sweeps its providers
	// when every provider failed *transiently* (a timeout or a relay-at-
	// capacity refusal, not a clean "don't have it"): the post-cap relay path
	// saturates under concurrent fan-out and its freed slots make a
	// backed-off retry succeed. FetchBackoff is the base delay, grown
	// linearly per attempt. FetchAttempts <= 1 disables the retry.
	FetchAttempts int
	FetchBackoff  ports.Duration
	// HolderCooldown is how long the fetch/repair loop skips a holder after a
	// dial to it timed out, so stale provider records to dead holders can't make
	// a churny swarm re-dial the same corpses at full RequestTimeout every
	// sweep. 0 disables the negative cache (every provider re-dialed).
	HolderCooldown ports.Duration
	// RefusedCooldown is how long a peer whose every path just failed (its port refused the
	// connection, say) is not dialled again: requests to it fail at once with ErrPeerUnreachable
	// instead of re-dialling a port that just said no. Any message from it ends the cooldown.
	// 0 disables it (the request still fails at once; the next one dials again).
	RefusedCooldown ports.Duration
	// BondAuditInterval is how often a validator challenges the storage
	// bonds of the validators it knows, and BondMaxAge is how long a bond
	// may go un-re-proven before its standing decays — so consensus
	// standing must be backed by *sustained* held storage (T1b).
	BondAuditInterval ports.Duration
	BondMaxAge        ports.Duration
	// ChainSyncInterval is how often a validator reconciles its chain replica
	// against the validators it knows (SyncChain) — so a restarted or briefly-
	// partitioned node catches up on blocks it missed and heals forks, instead
	// of being stranded at its pre-restart height (F1). Catch-up must RETRY,
	// not fire once at boot, because peer reputation is re-earned live by bond
	// audits and isn't ready the instant the daemon starts.
	ChainSyncInterval ports.Duration
	// ProposeDelay lets the designee propose that long after publish entries reach its
	// mempool, or after a commit leaves entries waiting, instead of only on the sync
	// sweep. On the sweep alone a block follows its work by up to ChainSyncInterval,
	// which capped the chain at one entry budget per interval. The delay batches the
	// entries that arrive close together into one block. 0 = sweep only.
	ProposeDelay ports.Duration
	// BootstrapRetryInterval is how often an ISOLATED node (empty routing table)
	// re-runs the Kademlia join against its original -bootstrap seeds. silt's
	// join is otherwise one-shot, so a node that started before its bootstrap
	// target was listening — or that later lost every peer to churn — would stay
	// isolated forever (empty table ⇒ no consensus, no discovery) until a manual
	// restart. 0 disables.
	BootstrapRetryInterval ports.Duration
	// BootstrapWellConnected is the routing-table size at/above which a node is
	// considered converged. Below it, the bootstrap-retry loop keeps doing a
	// Kademlia self-lookup (bucket refresh) each interval, so a SPARSE mesh left by
	// a simultaneous cold start converges enough for consensus quorum to form.
	// Recovering from an EMPTY table is necessary but not sufficient: a node
	// can re-bootstrap to just one or two peers and stall there. The seedless boot
	// validator is the worst case — it never re-bootstraps, so without this refresh
	// it stays stuck at the single entry an incoming dial gave it and can never
	// discover the rest of the validator set. 0 disables the sparse refresh
	// (empty-table recovery still runs).
	BootstrapWellConnected int
	// BondMaxAnswerLatency is the reply-deadline on a LIVE bond challenge — the
	// enforcing leg of the partial-storage-recompute residual. A prover that deleted ε of its plot recomputes
	// the dropped blocks on demand; recomputed bytes are content-identical to stored
	// ones, so no CONTENT check (verifyLabels) can catch it — enforcement is
	// necessarily the TIME leg. Past the ~0.25 work knee of the DRSample graph the
	// recompute is a large, sequential-depth-bearing cost (measured: ~free at ε≤0.10,
	// ~100ms at ε≈0.25, seconds beyond), so a reply arriving after this deadline
	// implies a materially-short prover and earns no standing. SOFT by nature
	// (wall-clock ⇒ fastest-evaluator-sensitive + network jitter), so it is
	// calibrated with a GENEROUS margin: it deters the rational SERIAL disk-saver
	// past the knee, not a well-resourced parallel farm (that case is
	// compute-repriced and owned). Only
	// meaningful on a real wall clock: 0 (default) = OFF, which the deterministic sim
	// and tests need (their tick clock has no wall meaning); the daemon sets a real
	// duration. Composes with BondTTL: on-chain weight lapses without live re-proof,
	// so this gate bounds even the objective weight over time.
	BondMaxAnswerLatency ports.Duration
	// MinBondBytes is the anti-release floor (M0 Sybil/F2): a bond smaller than
	// this earns NO standing, self or peer. The read-bound plot makes a
	// released prover recompute (memory-hard) before it can answer, but that
	// only bites if re-sealing the pledged size takes LONGER than the
	// anti-release COMPUTE window — a re-seal budget that is DELIBERATELY
	// DECOUPLED from the transport RequestTimeout (build-immutable #3/#4). At
	// the measured plot throughput (bond.PlotSealThroughput, ~270 MB/s) a ~2 s
	// compute window re-seals ~540 MiB, so a bond at or below that could be
	// released and recomputed just-in-time. Setting this floor above that
	// threshold (with margin) makes storing the plot the only viable strategy —
	// and because the window is compute, raising RequestTimeout for durability
	// never moves this floor, so hardening the network does not price out small
	// validators. Enforcement is the floor plus the bond-audit statistics over
	// history, NOT a single hard reply deadline (a full re-seal is a
	// multi-second cost, orders of magnitude above network jitter — immutable
	// #3). 0 = no floor (the deterministic sim uses small bonds); a real
	// deployment sets it — the daemon defaults it safely.
	MinBondBytes int64
	// BondLabelSamples is k, the number of labeling-consistency opens a bond
	// challenge carries and a verifier checks (M0 Sybil G2): each open
	// recomputes one block's label from its opened DRSample parents, catching a
	// prover that committed bytes it did not correctly plot for its (identity,
	// size). Against an ε-short prover the soundness error is ≤ (1-ε)^k. A
	// per-network EVOLVING knob: prover and verifier must agree, so a
	// deployment sets it uniformly. 0 resolves to
	// bond.DefaultLabelSamples (64) — the check is never disabled by leaving it
	// unset (safe-by-default; sims/tests inherit the full k).
	BondLabelSamples int
	// RequireSignedProviders makes this node reject provider records that are
	// not self-certifying (M0 H5 /): on announce it stores/re-serves only signed
	// records, and a fetch discards any provider record whose signature doesn't
	// verify — so a node holding the k-closest slots to a key cannot fabricate
	// provider records for identities that never announced. Off by default
	// (legacy/sim: unsigned records flow); the daemon defaults it ON for an
	// untrusted swarm. Requires the node's signing key (SetSigner) to produce
	// its own signed records.
	RequireSignedProviders bool
	// ProviderRecordTTL, when > 0, stamps signed provider records with an expiry
	// this far ahead of the clock, so a re-served record also proves FRESHNESS
	// (an eclipsing node can't replay an ancient claim forever). 0 (default) = no
	// expiry — used by the sim/tests, where the tick clock has no wall meaning;
	// the daemon sets a real duration.
	ProviderRecordTTL ports.Duration
	// DHTDomainCap is the failure-domain diversity cap for eclipse resistance
	// (M0 H5-B /): at most this many peers sharing one domain are kept per
	// routing bucket, AND provider records are announced to / resolved from a
	// set spread across domains — so an adversary that owns the NodeIDs closest
	// to a key but sits in a SINGLE domain (a ~$4 /24 key-surround) cannot
	// suppress discovery: the record still lands on, and is found via, honest
	// nodes in other domains. 0 (default) = off (legacy/sim; no diversity
	// constraint).
	DHTDomainCap int
}

func DefaultConfig() Config {
	return Config{
		K: 8, Alpha: 3,
		RequestTimeout:    500 * ports.Millisecond,
		RequestRetries:    0, // sim/tests: no RPC retry (evict on first miss); the daemon enables it
		RequestBackoff:    250 * ports.Millisecond,
		HolderDialTimeout: 0, // sim/tests: holder fetches use RequestTimeout; the daemon sets a tighter one
		// 256 KB/s — a pessimistic transcontinental lossy path. A block carrying the full
		// 2 MiB registration budget then gains ~8 s of transport headroom over the base
		// RequestTimeout, and one carrying a single ~120 KB registration ~0.5 s.
		RequestSizeFloorBytesPerSec: 262144,
		MaxBondRegBytesPerBlock:     2 << 20,                    // ~2 MiB/block stays gatherable; ~17 full ~120 KB proofs, or more small renewals
		MaxEntryBytesPerBlock:       chain.DefaultEntryBytesCap, // a strict network's entry ceiling: 3 endorsed or ~40 token-only entries a block; reg+entry sum stays WAN-gatherable
		Replication:                 3,
		RepairInterval:              60 * ports.Second,
		RepairSlack:                 2,
		RepairQuorumTau:             1, // per-node-local ledgers: each caretaker-judge confirms retrievability itself
		HotThreshold:                8,
		DemandInterval:              60 * ports.Second,
		LeaseTTL:                    180 * ports.Second,
		FanoutReplicas:              2,

		ReachabilityTimeout: 3 * ports.Second,
		FetchAttempts:       3,
		FetchBackoff:        200 * ports.Millisecond,
		HolderCooldown:      30 * ports.Second, // BASE negative-cache cooldown; doubles per consecutive exhaustion up to 16×
		RefusedCooldown:     5 * ports.Second,  // a refused peer is not re-dialled for this long

		BondAuditInterval:      60 * ports.Second,
		BondMaxAge:             300 * ports.Second, // ~5 audit intervals unproven → standing lapses
		ChainSyncInterval:      30 * ports.Second,  // catch-up retries so a restart rejoins once bond audits re-establish peer standing
		BootstrapRetryInterval: 15 * ports.Second,  // isolated-node self-heal: re-join while the table is empty
		BootstrapWellConnected: 8,                  // keep bucket-refreshing until a node knows ~this many peers (sparse cold-start convergence)
		BondLabelSamples:       64,                 // bond.DefaultLabelSamples: labeling-consistency opens per challenge (G2)
	}
}

var ErrTimeout = errors.New("node: request timed out")

// ErrPeerUnreachable is a request that never reached its peer: its port refused the connection on
// every address the transport tried. Unlike a timeout that is known at once, so it is not retried;
// a lookup moves on to its next peer.
var ErrPeerUnreachable = errors.New("node: peer unreachable")

// maxDeadHolders bounds the failed-holder negative cache: past this
// many entries a stamp sweeps out lapsed cooldowns before adding one, so
// ephemeral-identity churn can't grow the map without limit.
const maxDeadHolders = 4096

// corpse is one negative-cache entry.
type corpse struct {
	until ports.Time // cooldown deadline: skip speculative dials before this
	// streak counts consecutive exhaustions and drives the decaying
	// cooldown: each re-exhaustion doubles the cooldown, HolderCooldown <<
	// (streak-1), capped at corpseStreakCap shifts — 30s → 60 → 120 → 240 →
	// 480s at the default. Without the decay the cache only RATE-LIMITS the
	// re-dial: corpses re-enter lookups via other peers' FindNode replies
	// forever, and every cooldown lapse re-paid a full retry ladder
	// (measured: a 45s all-timeout sweep recurring every ~30s,
	// indefinitely, on a fully healed object). The cap sits under the
	// reprovide period (ProviderRecordTTL/2), and recovery is announced-in
	// anyway — any inbound message deletes the entry (proof of life),
	// so a recovered holder is never re-admitted slower than today.
	// Analogue: negative caching with backoff (RFC 2308; libp2p dial
	// backoff).
	streak uint8
	// epoch is the repair tick (Node.sweepEpoch) of the last exhaustion; see
	// corpseGated.
	epoch uint64
}

// corpseStreakCap caps the cooldown doubling at 4 shifts (16× the base).
const corpseStreakCap = 5

// corpseGated reports whether a peer should be skipped by a speculative dial
// right now: still inside its cooldown, or already proven dead by a full
// ladder during the CURRENT repair tick. Callers keep their own
// sole-candidate guards (anyLive) — the gate never decides "unreachable",
// only "don't pay for this corpse again yet".
func (n *Node) corpseGated(id ports.NodeID, now ports.Time) bool {
	c, ok := n.dead[id]
	return ok && (now < c.until || (n.sweepEpoch != 0 && c.epoch == n.sweepEpoch))
}

// maxPeerInfo bounds each peer-keyed GOSSIP cache — peerCaps (capacity estimate),
// peerBonds (bond-audit targets), peerDomains (H5-B diversity). They are written
// keyed by the sender of any non-ephemeral message, so a flood of distinct (sybil)
// NodeIDs would otherwise grow them without bound (a resident-memory DoS; the
// boundedness audit's flagged path). These are SOFT caches, not authority: an
// evicted peer's info is simply re-learned on its next gossip. Same sweep-past-
// threshold idiom as maxDeadHolders. Far above any real active-peer count, so it
// only ever engages under a sybil-ID flood.
const maxPeerInfo = 4096

// evictPeerInfoIfFull drops one arbitrary OTHER-peer entry from a peer-keyed
// gossip cache when it is full and `keep` would be a NEW key, so the map stays
// bounded (≤ maxPeerInfo) under a flood of distinct sybil NodeIDs. Skips `keep`
// so the peer we just heard from is never the one evicted. Soft-cache semantics:
// the dropped peer's info is re-learned on its next gossip. Generic over the
// value type (peerCaps/peerBonds/peerDomains carry different values).
func evictPeerInfoIfFull[V any](m map[ports.NodeID]V, keep ports.NodeID) {
	if _, ok := m[keep]; ok || len(m) < maxPeerInfo {
		return
	}
	for k := range m {
		if k != keep {
			delete(m, k)
			return
		}
	}
}

// Stats are per-node counters the sim reports on.
type Stats struct {
	// ServeRefusedRate and ServeRefusedDaily count replies the serve limits refused: pieces,
	// chain windows and witnesses. Rate counts the per-peer and per-address limits.
	ServeRefusedRate  int64
	ServeRefusedDaily int64
	// ServeReserveFailed counts daily-limited replies refused because the day's serve
	// reservation could not be saved (the ceiling fails closed rather than going uncounted).
	ServeReserveFailed int64
	// ShardsPlaced counts every placement a Distribute landed: a publish's progress, which a
	// client watches so a large upload is bounded by stalling, not by its size.
	ShardsPlaced int64
	// PiecesPulled counts every piece fetched from another node and kept: a download's progress.
	PiecesPulled int64
	// WorkingSetOverflow counts fetched pieces held in memory because the pledge was full
	// (workingset.go). A node that counts these is fetching with no room in its pledge.
	WorkingSetOverflow int
	QueriesSent        int // DHT + fetch requests issued
	Timeouts           int
	Undeliverable      int // requests failed at once: the transport found no path to their peer
	ChunksServed       int
	ChunksReceived     int // chunks pushed to us via StoreChunk
	BytesServed        int64
	Probes             int // shard availability checks (repair loop)
	Repairs            int // stripes repaired
	ShardsRebuilt      int // shards reconstructed and re-distributed
	RepairFailures     int // repair attempts that couldn't reconstruct (retried next sweep)
	Dispersals         int // stripes re-spread by the dispersion audit (over-concentrated in a domain)
	BlocksCommitted    int // chain blocks appended to the local replica
	// OtherValidatorBlocks counts blocks a trusted validator refused because another validator
	// proposed them (othervalidator.go).
	OtherValidatorBlocks int
	// H7 durability-bounty accounting (this node's own view; ledgers are
	// per-node-local). RepairClaims: claims this node emitted after placing a
	// rebuilt shard. BountiesReleased / FalseRepairSlashes: verdicts this node
	// settled as a caretaker-judge (paid the holder / slashed a false claimant).
	RepairClaims int
	// DrainProposalsArmed counts the times maybeProposeBondDrain passed its quiescence
	// and designation gates and ARMED a proposal (gate observable: a drain keyed on
	// queue length rather than on FOLDABLE work would arm here and fail the empty-block
	// check).
	DrainProposalsArmed int
	// ParityColumnLookups / ParityShardsPulled count NetGet's parity fallback: provider lookups
	// of parity columns (one per column consulted) and parity shards actually pulled. The
	// per-stripe deficit walk makes both proportional to the damage,
	// not the object; gates assert them.
	ParityColumnLookups int
	ParityShardsPulled  int
	// RangeHolderLookups counts the provider lookups ranged reads made: one per column while its
	// remembered holders answer, not one per read.
	RangeHolderLookups int
	// BountyBaseZero: repair releases whose bounty base was ZERO for
	// the object's geometry — below one credit of fetch, on whichever byte quantity
	// credit.RepairBountyBase prices — a bounty silently OFF, named loudly here and in
	// the journal instead.
	BountyBaseZero     int
	BountiesReleased   int
	FalseRepairSlashes int
	// ProxiedChallengesRefused counts storage challenges this node declined to
	// answer because their seed was bound to SOMEBODY ELSE's identity — the
	// signature of a data-less party forwarding an auditor's verbatim challenge
	// so a real holder computes its proof for it. A non-zero value is an
	// outsourcing attempt this node refused to be the oracle for, never a fault
	// of its own: an honest auditor always sends a self-bound seed, so the
	// honest path never increments this.
	ProxiedChallengesRefused int
	// ProposalsNeedingBodies counts proposals that arrived with their bond-registration
	// proofs relayed by DIGEST and could not be reconstructed from what this node
	// already held, so it had to ask for the bodies.
	//
	// IT SHOULD BE ZERO AND IT IS NOT AN ERROR COUNTER. A proposer sheds a proof only
	// for a peer it has a receipt from, so a miss means the receipt was true when it
	// was written and is not true now — an ack that crossed a restart, or a queue that
	// turned over. Non-zero is the signal that the evidence and the reality have
	// drifted, which is worth seeing before it becomes a stalled round rather than
	// after (S5).
	ProposalsNeedingBodies int
	// DigestRelayResends counts proposals this node had to re-send with the proofs
	// carried because the peer could not reconstruct the digest-relayed form. The
	// proposer-side twin of ProposalsNeedingBodies, and the same expectation: zero.
	DigestRelayResends int
	// THE RELAY'S COVERAGE, which is what the adverse-network liveness bound now rests
	// on. A gather leg — a proposal or a prepare-QC to one attester — either crosses by
	// DIGEST at ~1 KB or CARRIES the space-time proofs at ~120 KB each, and a link that
	// cannot move the carried form inside the per-attempt deadline cannot commit the
	// height at all. Coverage is Shed/(Shed+Carried).
	//
	// Legs with nothing to shed (a pre-witnessable block, a block carrying no
	// registration) are counted in NEITHER: they are not a coverage failure, and
	// putting them in the denominator would report a working relay as a broken one.
	GatherLegsShed    int
	GatherLegsCarried int
	// AND WHICH REGISTRATION WENT UNEVIDENCED, because the two cases are different
	// failures. OwnUnacked is this node's own registration: on a wire that delivers it is
	// zero. Where it is not, the peer usually HOLDS the bytes and this node does not know
	// it — measured on a link a quarter of the deadline's assumed floor, 860 of 876
	// submits arrived and were queued while 864 acknowledgements expired, so the gap is a
	// receipt rather than a delivery. PeerUnreported is a third party's: the peer is sent
	// every renewal, so it is usually the holder's report arriving after the proposal.
	// See carryReason.
	GatherLegsCarriedOwnUnacked     int
	GatherLegsCarriedPeerUnreported int
	// WHAT THE RECEIVING SIDE ACTUALLY TOOK, which is the other half of the
	// own-unevidenced story and the half that decides its remedy. BondRegSubmitsHeld
	// counts renewal submits this node queued: the peer is holding those bytes and
	// could be shed to. BondRegSubmitAcksLost counts this node's own submits whose
	// acknowledgement did not return inside the request deadline — the bytes may well
	// have crossed, but nothing recorded that they did, so the next sweep re-sends
	// the full proof and the proposal carries it.
	//
	// A congested link makes these two the SAME registration seen from both ends: the
	// receiver holds it, the sender does not know, and the difference is a receipt
	// rather than a byte. Reading a lost receipt as an undelivered proof is what
	// turns a bookkeeping gap into an apparent ceiling.
	BondRegSubmitsHeld    int
	BondRegSubmitAcksLost int
	// BondRegReceiptsUnsolicited counts receipts for this node's own registration that
	// were FIRST recorded from a MsgHaveBondReg rather than from the acknowledgement.
	// Both are sent at the same moment, so on a wire that delivers it is whichever
	// latency draw lands first; on one where the request expires, it is the lost
	// acknowledgements above, recovered.
	BondRegReceiptsUnsolicited int
	// AND THE OTHER CARRIER OF THE SAME EVIDENCE. A peer's held-registration
	// inventory rides its chain-sync head reply, so a probe that does not come back
	// carries no inventory either. ChainHeadProbesAnswered counts the replies that
	// did return; ChainHeadProbesLost counts the ones that did not. The probe request
	// is tiny, so its deadline gets no size extension — on a link with bulk already
	// queued ahead of the reply, it expires regardless of how small it is, and both
	// evidences for a registration go missing together.
	ChainHeadProbesAnswered int
	ChainHeadProbesLost     int
	// BountyDuplicatePosition counts release verdicts this judge refused to pay
	// because it had ALREADY paid a bounty for that (root, stripe, position). A
	// replayed claim used to draw the full bounty a second time out of the same
	// escrow, so this gauge is the drain that is no longer happening: any non-zero
	// value is a replay the dedup caught, direction D. It counts REFUSALS, not
	// payments — it never moves standing.
	BountyDuplicatePosition int
	// BountyNoPriorLoss counts release verdicts this judge refused to pay because
	// nothing showed the position was ever lost: a copy of a live shard repairs nothing.
	BountyNoPriorLoss int
	// ClaimantUnbonded counts repair claims refused because the claimant holds no
	// committed bond on this node's chain, so a false claim could cost it nothing.
	ClaimantUnbonded int
	// FalseRepairReports counts signed false repair claims this judge turned into
	// on-chain slash evidence and sent to the validators.
	FalseRepairReports int
	// RepairClaimsDeferred counts claims this judge refused for the claimant's window budget
	// and asked to be re-sent; RepairClaimsResent counts deferred claims this paramedic re-sent.
	RepairClaimsDeferred int
	// RepairClaimsJudged counts claims that passed the per-claimant budget and went on to be judged
	// (deferred ones count when their re-send is judged).
	RepairClaimsJudged int
	RepairClaimsResent int
	// FloorRefused counts consensus messages refused from nodes advertising a release below an
	// enforced version floor (versionfloor.go).
	FloorRefused int
	// detector A4: repair bounties this judge paid to ITSELF, count and
	// credits. claim.Holder is a field of an inbound, attacker-declared
	// MsgRepairClaim and nothing refuses a claim naming the judge as the holder,
	// so this is reachable, not a vacuous gate. An honest judge never pays
	// itself: ANY non-zero value is the A4 self-dealing shape (canary abort,
	// HARD).
	//
	// It lives on the NODE, not the ledger: the Ledger does not know its own node id,
	// and coupling the ledger to identity for a pure observability read would drag the
	// Invariant-A classification surface with it. The judge already holds both values.
	BountyPaidToSelf        int
	BountyCreditsPaidToSelf int64
	// dead-peer-envelope gauges (M1 baseline — the dial-storm is where trust
	// either stays cheap or floods the network). HolderDialsSkipped: full-timeout
	// holder dials AVOIDED because the target was in the dead-peer negative cache
	// (the "dials-per-fetch/repair stays bounded" gauge — an unbounded climb means a
	// leak reopened). DeadProviderRecordsPruned: stale provider records removed when
	// a holder was confirmed dead (the lifecycle gauge — records age out, not linger).
	HolderDialsSkipped        int
	DeadProviderRecordsPruned int
	// chain-sync cost gauges (M1 baseline). ChainSyncHeadMatches: sweeps where a
	// peer's head hash matched ours and the full-chain fetch + re-validate was ELIDED
	// (the steady-state win — this should dominate once the network converges).
	// ChainSyncFullFetches: sweeps that DID fetch a peer's whole chain (a real
	// difference: catch-up, reorg, or an old peer that can't answer the head probe).
	// The ratio full/(full+match) is the "chain bytes per sweep" cost signal: near 0
	// in agreement, spiking only on genuine divergence. An unbounded climb in
	// FullFetches while heads agree means the elision regressed.
	ChainSyncHeadMatches int
	ChainSyncFullFetches int
	// ChainSyncNeedCheckpoint: sweeps where a peer could not be synced from because this
	// node is behind the weak-subjectivity window and the peer pruned the gap.
	// A nonzero value means an operator must obtain a recent -ws-checkpoint out-of-band or
	// point at an archive node — surfaced, never silent (I4/S5).
	ChainSyncNeedCheckpoint int
	// ChainSyncForeignGenesis counts peers refused because their genesis is not ours. Since the
	// genesis hash commits the consensus-critical config, a non-zero count on a node that expected
	// to be on this network almost always means a divergent local flag, not a hostile peer.
	ChainSyncForeignGenesis int
	// ChainSyncWindows: non-empty MsgGetChain reply windows decoded during full
	// fetches. windows/full-fetch ≈ suffix bytes / maxChainReplyBytes; a
	// value equal to FullFetches means every fetch fit one window.
	ChainSyncWindows int
	// ForeignFormatBlocks: blocks peers sent in a format this build does not
	// validate, each refused. A count that keeps rising while the head holds still
	// is an un-upgraded node stalled at an era boundary; see ForeignFormat.
	ForeignFormatBlocks int
	// catch-up cost split. ChainSyncSuffixAppends: blocks adopted through the
	// extension fast path (validated once, via the normal Append commit path — the
	// O(delta) route). ChainSyncFullReconciles: slow-path Reconcile invocations,
	// each a full genesis replay of the reconstructed fork, re-verifying every reg
	// block on the event loop, so O(height). Steady-state catch-up must live
	// entirely in SuffixAppends; FullReconciles climbing during plain catch-up is
	// the regression signal.
	ChainSyncSuffixAppends  int
	ChainSyncFullReconciles int
}

type pending struct {
	cb     func(ports.Message, error)
	cancel func()
	to     ports.NodeID
	kind   ports.MsgKind // the request's kind, to match a dropped frame (onUndeliverable) to it
	// retry schedules the request's next attempt after its backoff and reports true, or reports
	// false when the ladder is spent. onUndeliverable uses it: a refused dial ends the attempt,
	// not the request.
	retry func() bool
	// What this exchange was sized against, kept so its outcome can be observed as a
	// rate. payload is the EFFECTIVE payload requestTimeoutFor used — which for a
	// windowed chain fetch is the anticipated reply, not the tiny request — so the
	// quantity sampled is the quantity the deadline was computed from.
	sent    ports.Time
	payload int64
	// replySized marks an exchange whose payload was the ANTICIPATED reply. Its
	// outcome is sampled against the reply that actually came back: an empty window
	// returning in a round trip did not carry the window it was sized for, and
	// sampling it as if it had would read as a fast path and release the backoff a
	// slow one needs.
	replySized bool
}

type Node struct {
	// otherValidator and onOtherValidator report another validator on a trusted network
	// (othervalidator.go).
	otherValidator   OtherValidator
	onOtherValidator func(OtherValidator)

	// onWeakSubjectivity is called once when a sync proves this node is more than the
	// weak-subjectivity period behind the network with nothing recent it trusts
	// (chain.ErrWeakSubjectivityGap). The daemon prints the remedy and exits; without it the node
	// logs the error and stops syncing.
	onWeakSubjectivity func(error)
	wsFatal            bool

	// floorBoxKeys is the frozen-key cache this node's floor boxes share across the blocks of an
	// epoch (chain.FrozenKeyCache); created on first audit.
	floorBoxKeys *chain.FrozenKeyCache
	// floorBoxKeyFetching is the token signers whose issuer keys the floor box is fetching now. It
	// is the box's own record, so the node's backoff (issuerKeyAsked) never delays the box.
	floorBoxKeyFetching map[ports.NodeID]bool
	// floorBoxKeyRechecked is when the floor box last re-asked each signer for its issuer key after
	// a signature failed under the cached one; floorBoxKeyRecheckEvery bounds it.
	floorBoxKeyRechecked map[ports.NodeID]ports.Time
	// floorBoxPending is the block the box could not judge yet for a missing issuer key, and when
	// that started; floorBoxIssuerKeyWait bounds it.
	floorBoxPending struct {
		hash  ports.Hash
		since ports.Time
	}

	cfg   Config
	id    ports.NodeID
	clock ports.Clock
	tr    ports.Transport
	store ports.ChunkStore
	table *dht.Table
	provs *dht.Providers

	// bootstrapSeeds are the original -bootstrap seed IDs, kept so an isolated
	// node (empty table) can re-run the Kademlia join instead of staying
	// stranded. bootstrapRetryRunning guards the self-rescheduling retry tick;
	// bootstrapRejoin, if set, fires when a retry recovers an empty table (so
	// the daemon can surface the self-heal to operators).
	bootstrapSeeds        []ports.NodeID
	bootstrapRetryRunning bool
	bootstrapRejoin       func(tableSize int)

	rid     uint64
	pending map[uint64]*pending
	Stats   Stats

	// reachable tracks peers that have answered one of our requests and
	// not since timed out — proof WE can dial THEM, not merely that they
	// reached us. Only these are persisted as warm-restart seeds, so a
	// restart re-seeds from live peers instead of reloading every dead
	// ephemeral identity we ever heard from.
	reachable map[ports.NodeID]ports.Time

	// dead is the negative cache of peers a dial just failed to reach: a
	// dialer skips a peer still in cooldown instead of eating another full
	// RequestTimeout (or a whole retry ladder) on it. Stale provider records to
	// dead holders otherwise let a churny swarm re-dial the same corpses every
	// repair sweep, starving the serial fetch loop on timeouts. Stamped
	// on any request timeout; consulted only in the fetch/repair/walk dial
	// paths so consensus re-probes are unaffected. Cooldown expiry lets a
	// recovered holder back in — and any inbound message clears the entry
	// immediately (proof of life). Each entry carries a streak-decayed
	// cooldown and the repair-tick epoch of its last exhaustion: see
	// corpse and corpseGated.
	dead map[ports.NodeID]corpse
	// refusedUntil holds peers whose every path just failed, until when they are not dialled
	// (RefusedCooldown). Bounded like dead: entries expire, and the map is swept past maxDeadHolders.
	refusedUntil map[ports.NodeID]ports.Time
	// expiredReqs remembers requests that ended by timeout, so a dial failure the transport
	// reports after that (onUndeliverable) is still matched to a request this node sent.
	// Bounded: cleared whenever it reaches maxDeadHolders entries.
	expiredReqs map[uint64]expiredReq

	// repairConfirm counts consecutive sweeps a stripe's repair condition
	// (missing > slack, or over-exposure) has held — the confirmation
	// gate: a repair fires only on the second consecutive observation, so a
	// single unconverged probe sample (a just-armed caretaker racing record
	// propagation) can't trigger false rebuilds. Cleared on a clean sweep.
	// Bounded by cared roots × stripes.
	repairConfirm map[stripeKey]int

	// bountyPaid records the (root, stripe, position) coordinates this judge has
	// already PAID a durability bounty for, so a replayed claim for the same
	// position draws nothing a second time. credit.Ledger keys its escrow on
	// ROOT ALONE and carries no per-position state — e.repairs is a counter, not
	// a set — so the record has to be created here; the ports.CreditLedger
	// signature is a published port and does not move for it, direction D.
	//
	// ⚠ WRITTEN ON PAID, NEVER ON JUDGED. A judged-but-unpaid position MUST stay
	// payable: an empty escrow, a BountyBaseZero geometry and a deferred re-judgment
	// all reach "judged" without paying, and a judged set would convert each into a
	// permanent loss of a legitimate bounty. Worse, it is a poisoning surface —
	// emitRepairClaim binds an EMPTY reply callback, so an attacker that claims a
	// position first could make the honest one-shot claim for it refusable forever.
	//
	// ⚠ KEYED BY POSITION, NEVER BY claim.ShardID. Two positions can carry
	// byte-identical shards (a zero-filled data chunk, or any duplicate content
	// under convergent mode) and content addressing collapses them to ONE id, so
	// an id key would let one payment permanently block a different, legitimate
	// position.
	//
	// Bounded by cared roots × stripes × n, and the cared set is operator-chosen —
	// n.care is appended only by (*Node).Care, which takes a link.CareHandle that no
	// message handler possesses — so an adversary cannot grow it.
	//
	// ⚠ EPHEMERAL, AND THE RESTART WINDOW REOPENS BY ITSELF. This set dies at
	// restart and so does the escrow it guards. That is NOT the same as safe. The
	// escrow REFILLS without anyone re-endowing anything: credit.Ledger's
	// RecordServeToObject skims into the object's escrow on EVERY serve, so
	// ordinary delivery traffic re-funds it while this set stays empty. The window
	// is shut for exactly as long as the escrow is empty and reopens with the FIRST
	// skim, at which point a restarted judge pays a position it already paid for.
	// It is inert today only because cfg.RepairEconomy is default OFF (the -economy
	// flag), which is a weaker reason than "it cannot happen" and stops holding the
	// day the flag flips (held in tension; correction 2026-09-12 — this comment
	// used to claim a restarted judge "denies rather than double-pays").
	bountyPaid map[bountyPosKey]bool

	// lossSeen records when this node's own repair sweep last found a cared position
	// unreachable: the judge's first evidence that a claimed repair replaced a real
	// loss (repairclaim.go priorLoss). Bounded at maxLossSeen entries, oldest first out.
	// following marks a non-voting chain replica (FollowChain).
	following bool

	// forgeRepairClaims is the adversary seam SetForgeRepairClaims sets.
	forgeRepairClaims bool

	// judgeBorrows counts the in-flight repair judgments holding each survivor shard this node
	// fetched only to judge (fetchSurvivors). Bounded by the shards of the stripes being judged.
	judgeBorrows map[ports.ChunkID]int

	// claimantBonded answers whether a repair claimant holds a committed bond a slash
	// can reach. It reads this node's chain (chainBondQualified); a node with no chain
	// can confirm nobody. A field so that judging fixtures can stand in for a chain.
	claimantBonded func(ports.NodeID) bool

	lossSeen      map[bountyPosKey]ports.Time
	lossSeenOrder []bountyPosKey

	// heldBy records, per cared position, every peer this node's sweeps have confirmed holding
	// its bytes, with when each was first and last confirmed — the judge's memory of who held a
	// position before a repair, against which a claim's "the position was lost" is checked
	// (repairclaim.go priorLoss). Bounded at maxLossSeen positions, oldest first out, and at
	// maxHoldersPerPos holders per position; a holder unconfirmed for heldByAge ages out.
	heldBy      map[bountyPosKey]map[ports.NodeID]holderSeen
	heldByOrder []bountyPosKey

	// sweepEpoch counts repair ticks. A corpse whose ladder exhausted during
	// the CURRENT tick is skipped for the tick's remainder regardless of its
	// cooldown: a sweep that runs longer than the cooldown must not
	// re-pay full-ladder discovery for the same corpse mid-sweep — the measured
	// cost was a 159s sweep (vs 2s healthy) spanning five cooldown lapses.
	// 0 = no tick has run (non-caretakers): epoch gating stays off.
	sweepEpoch uint64

	// staticPeers is the configured consensus/anchor tier (-persistent-peers): peers
	// whose address is CONFIGURED, not discovered, so they are NEVER evicted from
	// the routing table on a reachability timeout — a transient WAN miss is a retry
	// situation, not an eviction. This is what lets a fresh multi-region validator
	// set form proposer-initiated quorum at genesis (no chain yet ⇒ no discoverable
	// address registry): Layer 2/§8, Tendermint persistent_peers. Written once at
	// startup, read on the loop in requestAttempt.
	staticPeers map[ports.NodeID]bool

	// reachability probes (our AutoNAT): a check sends helpers a nonce and
	// waits for one to dial us back. reachProbes maps an outstanding nonce
	// to its callback; reachSeq mints nonces; reach is the last verdict.
	reachSeq    uint64
	reachProbes map[uint64]*reachProbe
	reach       Reachability
	// observedAddr is this node's public host:port as a relay reported it
	// (STUN-style) — the endpoint a peer aims a hole-punch at. "" until
	// a relay registration reports one.
	observedAddr string

	// caretaker state (repair loop)
	reg           ports.Registry
	care          []link.CareHandle
	repairRunning bool

	// ledger, when set, is credited for every chunk this node serves.
	ledger ports.CreditLedger
	// workRep is ledger's optional non-registering work-counter reader, resolved once
	// in SetLedger so the per-message gossip stamp does not type-assert.
	workRep workReporter
	// freeload makes the node a pure consumer: it refuses to store
	// pushed chunks and refuses to serve fetches, while still fetching
	// and using DHT routing. Exists so the economy scenario can watch
	// leeches go broke.
	freeload bool
	// proofsLoading is set from StartProofReload until proofMeta holds every stored proof.
	proofsLoading bool
	// proofsUnread are the pieces whose stored proof that load could not read. Which file each
	// belongs to is unknown, so a node that honours takedowns withholds them (denylist.go).
	proofsUnread map[ports.ChunkID]bool
	// ephemeral marks this node as a short-lived client (publish/fetch that
	// keeps nothing): its outgoing messages are stamped so peers don't route
	// to it. See ports.Message.Ephemeral.
	ephemeral bool
	// liar makes the node accept chunk placements, keep the PROOF, and
	// throw away the DATA — then claim to have the chunk when asked.
	// It can still answer a challenge with a valid Merkle proof (it
	// kept that), but it cannot compute the nonce tag, which is the
	// whole point of the tag. Exists so audits have someone to catch.
	liar bool
	// equivPlan holds the RESUMABLE double-sign state for the -equivocate
	// adversary drill (adversary.go). It pins the fork base ONCE and latches
	// each leg's placement, so a retry after a partial placement resumes the
	// un-placed legs instead of rebuilding at the (since-advanced) live head —
	// the wedge. Test-harness only; nil on an honest node.
	equivPlan *equivPlan
	// equivServedFork is the OBJECTIVE-mode equivocation primitive's crafted
	// GetChain response (adversary.go PlaceConflictingSigned): a losing fork the
	// Byzantine node SERVES so honest peers fetch it on sync and slash the
	// double-sign on detection (chainrole.go slashEquivocators), without ever
	// committing a fork (impossible under 3-of-4). nil on an honest node and on
	// the legacy commit-based -equivocate path. Test-harness only.
	equivServedFork []chain.Block
	// eclipser models a malicious node holding the NodeIDs closest to a key (a
	// key-surround): it DROPS provider announcements and returns NO provider
	// records, so a lookup that reaches only the surrounding NodeIDs finds nothing.
	// It still answers routing (FindNode), the way a real eclipser routes you
	// deeper into its own cluster. Adversary/test seam for H5-B (cf. SetLiar).
	eclipser bool
	// shrinkLiar makes the node hold only the FIRST block of each shard,
	// then answer a challenge reporting PorBlocks=1 and proving over that
	// single block — "tail-shard shrink" attack. The auditor must reject
	// it by demanding the shard's committed block count, not the prover's
	// self-report. Exists so the F4 regression exercises the real
	// answerChallenge → gradeAnswers path end to end.
	shrinkLiar bool
	// proofMeta holds the ALWAYS-RESIDENT small fields of each hosted
	// chunk's storage proof (Root, Column,.) — enough for existence checks,
	// the iterate-all sweeps, and re-announcing coded shards under the
	// right column key, without paging. The full proof (Merkle Path + PoR
	// tags, ~5.4 KB) lives in proofs, the durable backing, and is paged in
	// only to serve or audit — so resident proof RAM is O(hot), not O(total
	// held) (the daemon OOM fix). See proofbacking.go.
	proofMeta map[ports.ChunkID]proofMeta
	// proofs is the durable, full-proof backing (a restart re-announces coded
	// shards under the right key and still answers audits). Defaults to an in-core
	// in-memory store (sims/clients); a daemon injects a bounded, disk-backed store
	// (adapters/proofcache over adapters/diskproofs) via SetProofStore.
	proofs ports.ProofStore

	// capacity gossip: capRep is the store's reporter (nil if the store
	// is unbounded); peerCaps accumulates what peers report about
	// themselves, the raw material of the network capacity estimate.
	capRep   ports.CapacityReporter
	peerCaps map[ports.NodeID]capInfo

	// bond audit (T1b): bond is this node's own sealed storage bond
	// (nil = none advertised); peerBonds accumulates the bond roots/sizes
	// peers gossip, which a validator challenges to make consensus standing
	// cost real held storage. See bondaudit.go.
	bond *bond.Commitment
	// stacked / stackStores: this node's stacked (v6) plot and its layer store, when it bonds
	// with one (stackedbond.go). n.bond is then the plot's final layer.
	stacked            *bond.StackedPlot
	stackStores        bond.LayerStores
	stackedBoundLogged bool
	stackedStepArmed   bool
	// pendingBondInits: peers' verified initialization steps for this node's next proposals;
	// ownInitSubmit*: this node's own due step as submitted to peers (stackedsubmit.go).
	pendingBondInits []chain.BondInit
	// ownStepParkedAt is the head at which this node's own initialization step was refused for a
	// transient reason; the step is not built again until the head moves (ownStepHeld).
	ownStepParkedAt ports.Hash
	// ownStepSuppressed is the record-and-plot state (ownStepKey) under which this node's own step
	// ownStepSuppressedStep was refused as stale or permanent; that step is not built again until
	// the state changes (a different step derived from the same state is).
	ownStepSuppressed     string
	ownStepSuppressedStep struct {
		layer uint32
		prove bool
	}
	ownInitSubmitKey  string
	ownInitSubmitRaw  []byte
	ownInitSubmitAcks map[ports.NodeID]bool
	ownInitSubmitGen  uint64          // bumped per new step, so a pending retry of an old one stops
	peerStepArmed     bool            // a prompt proposal is armed for a queued peer step
	beaconArmed       bool            // a paced beacon-only proposal is armed (offerBeaconWork)
	drawBoundaryArmed bool            // a wake-up at the next draw-window boundary is armed (armDrawBoundary)
	onion             *onionChain     // this node's beacon onion, for the generation it last used
	stackReseal       *stackResealJob // a reseal for a new initialization attempt, sealing in the background
	peerBonds         map[ports.NodeID]bondInfo
	// evictionLogged latches the one-time "permanently evicted" warning: once
	// this node observes its own F2 slash on the committed chain it stops
	// submitting renewals forever, and the reason is logged once, not every
	// 30 s sweep.
	evictionLogged bool
	// ownBondReg is the bond registration this node last MINTED AND BROADCAST for
	// itself (SubmitBondRenewal), kept so the block this node proposes can commit
	// the SAME BYTES its peers were already handed rather than a freshly minted
	// equivalent.
	//
	// WHY KEEPING IT MATTERS, and it is not an optimization. A registration is a
	// deterministic function of its prev, so two mints over one prev are identical
	// — but the submit signs over the head at SWEEP time and the proposal is built
	// after the reconcile settles, on whatever head that leaves. Re-minting at
	// propose time therefore produced bytes NO attester held, while the bytes every
	// attester did hold sat in their queues unused. Reusing the submitted
	// registration is what makes a proposal's own registration reconstructable by
	// its receivers, which is the precondition for ever relaying it by digest
	// instead of by value (build-immutable #5: large payloads off the critical
	// path).
	//
	// It is only reused while the chain still accepts it — the registration head
	// window is bounded (chain.BondRegHeadWindow), so a stale one falls back to a
	// fresh mint and nothing is trusted for longer than the chain allows.
	ownBondReg *chain.BondReg
	// ownRegAcks names the peers that ACKNOWLEDGED the registration in ownBondReg.
	// It is the evidence — not the assumption — that a peer can reconstruct that
	// registration from its own queue, and it is what decides whether this node may
	// relay the proof to that peer by digest instead of by value.
	//
	// It is reset whenever ownBondReg changes, because an ack is about one specific
	// registration and carrying it forward would be a claim about bytes the peer was
	// never sent (B7: an unconfirmed delivery is a defect, not an optimization).
	ownRegAcks map[ports.NodeID]bool
	// ownRegDelivered latches the "every peer holds it, nobody has committed it"
	// state for the registration in ownBondReg, so the renewal sweep says that ONCE
	// rather than on every sweep. The distinction is the operator-visible half of
	// the storm: a renewal that is not delivered wants a retry, and one that is
	// delivered but uncommitted wants a proposer — the same log line for both hid
	// which of the two a stalled chain was actually in (S5). Cleared whenever
	// ownBondReg changes or anything is re-sent.
	ownRegDelivered bool
	// ownBondRegHead is the head ownBondReg was minted over. Keeping the broadcast
	// copy is sound only while that head STILL STANDS: the storm this bounds is a
	// chain whose head cannot move, and a head that has moved is a chain that is
	// committing — which is exactly when a renewal must track it or lapse.
	//
	// It is deliberately NOT ValidateBondReg alone. That accepts a reg over the last
	// BondRegHeadWindow heads, which is a bound on the NONCE's freshness, not on
	// whether committing it would still renew standing: with a TTL tighter than the
	// window, a registration stays window-valid well after the standing it defends
	// has already decayed, and a node holding one broadcasts nothing while it drops
	// out of the bonded set. sim.TestObjectiveBondRenewalSustainsAttestOnlyValidator
	// drives exactly that ordering and is what caught it.
	ownBondRegHead ports.Hash
	// peerHeldRegs is what each peer last REPORTED holding — the answer-digests of
	// the bond registrations in its own pending queue, carried on the chain-sync
	// head reply. It is the third and widest evidence the digest relay has: the
	// other two only ever cover a registration this node authored or the peer did,
	// which on a live chain is one attester out of n-1.
	//
	// Advisory, replaced wholesale on each report, and never authority — a receiver
	// still rebuilds only bytes matching the digest the proposer signed.
	peerHeldRegs map[ports.NodeID]map[ports.Hash]bool
	// peerBondRTT tracks each peer's recent bond-challenge reply latencies so the
	// C1 partial-storage timing signal is the windowed-MINIMUM (low quantile) of
	// the distribution, not a single wall-clock sample — build-immutable #3: a
	// slow reply is never a hard security trip, only its sustained floor is a soft,
	// disclosed deterrent. Persists across bond re-advertisement (peerBonds is
	// replaced wholesale). See bondaudit.go latWindow.
	peerBondRTT map[ports.NodeID]*latWindow
	// peerRate is each peer's observed transport rate floor, used ONLY to size a
	// request deadline (see peerrate.go). Kept apart from peerBondRTT deliberately:
	// one signal, one job.
	peerRate map[ports.NodeID]*peerPath
	// bondChallengeRate caps answers served per challenger per audit window —
	// the cheap gate in front of the costly AnswerSpaceTime so an unbounded
	// challenger can't pin the single goroutine. See bondaudit.go.
	bondChallengeRate map[ports.NodeID]*challengerRate
	// bondSubmitRate is the same gate for MsgSubmitBondReg: submits examined per
	// sender per ChainSyncInterval window, charged BEFORE decode+verify (the
	// CPU-DoS floor). See allowBondSubmit in bondaudit.go.
	bondSubmitRate map[ports.NodeID]*challengerRate
	// bondInitSubmitRate is the separate gate for MsgSubmitBondInit: a joiner's initialization
	// sends its steps in quick succession, and sharing the registration budget starved the
	// registration that follows it.
	bondInitSubmitRate map[ports.NodeID]*challengerRate
	roundCertRate      map[ports.NodeID]*challengerRate // MsgRoundCert per-sender window budget
	// porChallengeRate caps the PoR proofs computed per challenger per window —
	// answering reads the whole shard back and aggregates it on the single loop,
	// and MsgChallenge is unsigned. See allowPorChallenge for why a refusal is a
	// DROP and never a Found=false reply.
	porChallengeRate map[ports.NodeID]*challengerRate
	// repairClaimRate is the per-claimant window budget on repair claims judged
	// (repairClaimBurst, repairclaim.go).
	repairClaimRate map[ports.NodeID]*challengerRate
	// issuerKeySubmitRate is the per-sender budget for MsgSubmitIssuerKeyReg (see
	// allowIssuerKeySubmit): a refusal costs a map lookup, before decode or verify.
	issuerKeySubmitRate map[ports.NodeID]*challengerRate
	// entrySubmitRate is the SAME gate for MsgSubmitEntry:
	// entry submits examined per sender per ChainSyncInterval window, charged
	// BEFORE decode+ValidateEntry — which, under -require-tokens, runs an RSA
	// verify per token signature. Without it a single peer floods entry submits
	// and rides the per-message crypto onto the single consensus loop. See
	// allowEntrySubmit in bondaudit.go.
	entrySubmitRate map[ports.NodeID]*challengerRate
	// plotStore persists the bond plot so a restart reloads it instead of
	// re-plotting; nil = memory-only (re-plots each start).
	plotStore ports.PlotStore

	// tokenIssuer, when set, makes this validator blind-sign publish-token
	// requests (T3, persona 14 / F1) — the publisher-privacy issuance role.
	tokenIssuer *blindtoken.Issuer
	// issuer-key distribution: our own issuer pubkey (DER, served on
	// MsgGetIssuerKey) and a cache of peers' issuer keys (fetched), so tokens
	// can be blinded against and verified across the network.
	issuerKeyDER   []byte
	peerIssuerKeys map[ports.NodeID]*rsa.PublicKey
	// tokenIssuerKey is the private key behind tokenIssuer: on a network that commits publish keys
	// on chain, this validator signs its own registration's proof of possession with it.
	tokenIssuerKey *rsa.PrivateKey
	// ownPublishKeyReg caches this validator's signed registration of its current issuer key.
	ownPublishKeyReg *chain.PublishKeyReg
	// pendingPeerPublishKeys are publish-key registrations peers submitted for this node to carry
	// when it next proposes: one per registrant, latest wins, capped at maxMempool.
	pendingPeerPublishKeys map[ports.NodeID]chain.PublishKeyReg
	// learnedPublishKeys are the committed publish keys a chainless publisher learned with the
	// canonical issuer list two validators agreed on; nil when it learned none.
	learnedPublishKeys map[ports.NodeID][]byte
	// issuerKeyAsked is when IssuerKeyOrFetch last asked each issuer for its key, so a
	// validator meeting an unknown signer fetches its key once per backoff, not per check.
	issuerKeyAsked map[ports.NodeID]ports.Time
	// issuerKeyRefreshed is when each fetched issuer key was last re-asked after a signature failed
	// under it (refreshIssuerKey), so a validator that replaced its key is re-learned once per
	// issuerKeyRefreshEvery, and a forged signature cannot make this node ask on every check.
	issuerKeyRefreshed map[ports.NodeID]ports.Time
	// issuerKeyRefreshing is the validators whose issuer key is being re-asked now.
	issuerKeyRefreshing map[ports.NodeID]bool
	// writers, when set (-writers), says which peers connect from operator-listed addresses.
	writers ports.WriterOracle
	// serveLim bounds what non-writers are served (SetServeLimits, SetServeAddressRate).
	serveLim serveLimits
	// addrKeys says which address a peer connects from, for the per-address serve limit.
	addrKeys ports.PeerAddressKeyer
	// heldKeys indexes the placement keys this node holds a coded shard under (holdsKey).
	heldKeys    map[ports.Hash]bool
	heldKeysAt  ports.Time
	heldKeysLen int
	// manifests holds recently opened manifests for ranged reads (NetGetRange).
	manifests manifestCache
	// holders remembers the holders ranged reads found, per column.
	holders holderCache
	// Prepaid publish credits (M0 privacy D3 / F4). A token request may
	// carry a prepaid credit this issuer verifies and marks spent INSTEAD OF
	// charging the requester's durable identity — so the per-publish fee no
	// longer links the standing key to the publish. The fee was charged in
	// bulk at mint (a normal, charged token request blinded in the credit
	// domain). creditSpent is this issuer's online double-spend set. It is
	// DURABLE: creditStore is a second guardstore file (creditspent.log)
	// appended BEFORE the in-memory mark, restored by LoadCreditSpent at
	// boot; while a store is attached and creditLoaded is false every
	// credit-bearing request is refused. See tokenrole.go for the shape and
	// the (disclosed) liveness cap.
	creditSpent         map[string]bool
	creditFloor         uint64 // lowest credit epoch still accepted; durable, only rises
	creditStore         ports.PaidSerialStore
	creditGuardRefusals uint64 // refusals by guard state (full / store / unloaded)
	creditLoaded        bool
	// tokenIssued makes token ISSUANCE idempotent under transport retries: a
	// lost REPLY makes the requester re-present the SAME blinded serial
	// (requestAttempt re-sends msg.Data verbatim), and without dedup the
	// issuer would charge the fee twice — or, on the credit path, refuse the
	// retry outright as a credit double-spend. Keyed on the blinded-serial
	// hash (issuer-local, high-entropy, reveals nothing beyond what the
	// issuer already saw); entries expire after the transport retry window
	// (tokenDedupTTL) and the map is swept past a cap.
	tokenIssued map[string]tokenIssuedEntry

	// The witnessed-demand ledger (demandBank) a server banks delivery receipts
	// into, and the issuer public key it trusts to have signed the retrieval
	// tokens those receipts spend (demandIssuer). Nil until EnableDemandBank.
	// Demand is a NEUTRAL observable — never wired to consensus standing
	// (γ→1/N).
	demandBank *demand.Bank
	// demandIssuer is the NodeID of the issuer whose demand tokens this bank
	// accepts. the bank no longer holds ONE trusted RSA key — it holds a WINDOW
	// of per-epoch keys (peerDemandKeys[demandIssuer]), each one PINNED only
	// after its fingerprint matched the consensus-attested commitment. That is
	// what makes an off-commitment (targeted, per-cohort) key refusable by
	// construction.
	demandIssuer ports.NodeID
	// demandIssuers is the ISSUING side: this node's per-epoch demand blind-signing
	// keys, retained for the validity window. Empty unless SetDemandIssuerKey was
	// called. DISTINCT from tokenIssuer (the publish-token key), which must never
	// rotate — committed publish tokens are re-verified against it on replay.
	demandIssuers map[uint64]*blindtoken.Issuer
	// peerDemandKeys is the VERIFYING side: per-issuer pinned keysets. A key enters
	// only through pinDemandIssuerKey, i.e. only after resolving against the
	// committed E ↦ key_E binding. See demandkeys.go.
	peerDemandKeys map[ports.NodeID]*demand.Keyset
	// light, when set on a node with no chain, resolves issuer keys by light verification from
	// the network's genesis (lightresolve.go) instead of refusing.
	light *lightState
	// epochRecords are this node's epoch-handoff records by boundary height (epochrecords.go),
	// served to light clients; epochRecordStore keeps them across restarts.
	epochRecords     map[uint64][]byte
	epochRecordStore ports.EpochRecordStore
	// pendingIssuerKeys are signed key commitments staged for inclusion in this
	// node's next v5 proposal (drained in chainrole.go's propose path).
	pendingIssuerKeys []chain.IssuerKeyReg
	// pendingPeerIssuerKeys are key commitments PEERS submitted
	// (MsgSubmitIssuerKeyReg) that this node folds into the next v5 block it proposes —
	// the non-proposer path for the demand-issuer keyspace, the same shape as
	// pendingBondRegs for bond renewals. One slot per (issuer, epoch), latest wins,
	// capped at maxMempool. Queued only when admissible at arrival (bonded, in-window,
	// self-signed by the sender); DROPPED at fold if no longer admissible — never
	// deferred, a peer has no C2 self-wedge story and deferral would be unbounded
	// retention with no healing path.
	pendingPeerIssuerKeys []chain.IssuerKeyReg

	// PoD relay lane. relayAccept gates whether this
	// node accepts sender-funded PayWord chains (mirror of the demand-bank gate,
	// off by default). relaySeenEph and relaySeenRoot enforce the two M0 guards:
	// no ephemeral identity and no chain root is reused across sessions — reuse
	// would upgrade the relay from a per-session to a longitudinal observer, a
	// real Don't-#3 regression. See relayrole.go.
	// relaySeenEph and relaySeenRoot map each admitted ephemeral identity / chain
	// root to the EPOCH it was admitted in. Eviction is epoch-tied, not raw
	// FIFO: entries older than the retention window are swept lazily on
	// OpenRelaySession, bounding the maps to sessions-per-epoch × the window rather
	// than growing at the session rate forever. A raw FIFO evict of an old root
	// would be a guard-(ii) regression (a re-admitted root re-opens cross-session
	// linkage), so eviction is by epoch-TTL. See relayrole.go.
	relayAccept   bool
	relaySeenEph  map[ports.NodeID]uint64
	relaySeenRoot map[string]uint64
	// relayEvictionFloor is the MONOTONIC eviction floor: entries with an admit
	// epoch below it are evicted, and it never lowers on a reorg (epochStart is
	// reorg-swapped, so a backward epoch move must not un-evict — §4 reorg caveat).
	relayEvictionFloor uint64
	// relayEpochFn returns the current epoch for the relay-seen eviction. Production
	// reads it from the chain (height / EpochBlocks); tests override it.
	relayEpochFn func() uint64

	// relaySessions is the live paid-relay session table (Batch 2 transport), keyed
	// by the session handle the relay returns in MsgRelayOpenAck. Each entry holds a
	// live RelaySession (the verifier + authorizer bridge) between MsgRelayOpen and
	// close. relaySessionSeq assigns fresh handles. Touched only from the serialized
	// message-handler path (the transport delivers handlers one at a time); the
	// per-session authorizer state carries its own lock for the concurrent pump.
	relaySessions   map[uint64]*RelaySession
	relaySessionSeq uint64

	// The paid delivery session lane (deliverysession.go). deliveryAccept gates it
	// (EnableDeliverySessions, behind -accept-delivery-receipts with a set idle
	// window); deliverySessions is the live table keyed by handle,
	// deliveryByFetcher the one-session-per-fetcher index (C1); deliveryIdle the
	// reaper window on the node's clock (swept lazily on activity and by
	// SweepDeliverySessions).
	deliveryAccept     bool
	deliveryIdle       ports.Duration
	deliverySessions   map[uint64]*DeliverySession
	deliveryByFetcher  map[ports.NodeID]uint64
	deliverySessionSeq uint64

	// failure-domain gossip: domainID is this node's own domain hash
	// (0 = unset); peerDomains accumulates peers' domains from gossip, so
	// placement can spread columns across distinct domains.
	domainID    uint64
	peerDomains map[ports.NodeID]uint64
	// peerRelease is the release each peer last advertised (ports.Message.Release), bounded by
	// maxPeerInfo like the maps beside it. It is how a node reports how much of the validator set
	// is still below a version floor (VersionFloor).
	peerRelease map[ports.NodeID]uint32

	// Observed-address keying (address_class.go): the transport's classifier
	// the DHT reads, the configured cap, and the operator-typed -bootstrap seeds.
	classifier ports.PeerClassifier
	addrCap    addressCapConfig
	seedPeers  map[ports.NodeID]bool

	// demand-responsive dispersion: serveLoad counts recent serves per
	// chunk (decayed each demand tick); leases holds the expiry of each
	// cache copy we took on under load; demandRunning guards the tick loop,
	// which sleeps itself when there's nothing hot or leased to manage.
	serveLoad     map[ports.ChunkID]int
	leases        map[ports.ChunkID]ports.Time
	demandRunning bool

	// validator role (M12): the local chain replica and the signing key
	// (nil = not a validator).
	chain  *chain.Chain
	signer *hybridsig.PrivateKey
	// witnessProviders caches the SERVING side of the witness seam: one prover over the
	// committed leaf set, rebuilt only when the head moves. Serving a witness is otherwise
	// dominated by building that prover, which would let a stranger make this node redo the
	// work once per request. Single-entry, so the cache itself cannot be grown by a peer.
	witnessProviders chain.ProviderCache
	// workingWant and workOverflow hold the pieces an in-flight fetch wants and, when the pledge
	// is full, the ones held in memory instead (workingset.go).
	workingWant map[ports.ChunkID]int
	// workingPulled: pieces a fetch pulled into the scratch store because the node did not host
	// them. They are READ, not hosted: nothing that answers peers reads the scratch store.
	workingPulled map[ports.ChunkID]bool
	workOverflow  map[ports.ChunkID][]byte
	// scratch holds the working set's pulled pieces, apart from the hosted store (workingset.go).
	scratch ports.ChunkStore
	// declaredChainID is the REQUESTER-side network identity an operator declared on a node that
	// holds no chain (SetNetworkIdentity). It is read ONLY by RequesterChainID, never by chainID —
	// see core/node/networkidentity.go for why the two must not be collapsed.
	declaredChainID ports.Hash
	onCommit        func(chain.Block)
	// parkedProposals are prepare requests one height ahead, held until this node's
	// head moves (proposalpark.go). answeringParked marks their re-dispatch, so a
	// held request is never held twice.
	parkedProposals []parkedProposal
	answeringParked bool
	// proposeArmed is set while a ProposeDelay offer is scheduled (eagerpropose.go).
	proposeArmed bool
	onSlash      func(culprit ports.NodeID, height uint64)
	onReorg      func(dropped int, newHeight uint64)
	// blockedPeers simulates a NETWORK PARTITION: messages to/from these peers
	// are dropped, as if the link were down. Test-harness / field-drill control
	// (the daemon's -block-peers), used to exercise partition→heal over the
	// real wire; nil/empty in normal operation.
	blockedPeers map[ports.NodeID]bool
	// pendingSlashes are equivocation proofs this node detected (during Reconcile)
	// and has not yet recorded on-chain; proposeBlock drains them into Block.Slashes
	// so every replica evicts the culprit from the objective set in lockstep (F2).
	pendingSlashes []chain.Equivocation
	// pendingAdvisory is the highest-sequence version-floor advisory submitted to this node and
	// not yet recorded by the chain; floorNotedSeq, floorEnforceNoted and floorRefusedLogged keep
	// the operator warnings to once each (versionfloor.go).
	pendingAdvisory    *advisory.Signed
	floorNotedSeq      uint64
	floorEnforceNoted  bool
	floorRefusedLogged map[ports.NodeID]bool
	floorNotice        func(line string)
	// pendingBondRegs are fresh bond renewals PEERS submitted
	// (MsgSubmitBondReg) that this node will fold into the next block it
	// proposes — the NON-PROPOSER renewal path (H2 /). Without it a validator
	// renews its objective standing only when IT proposes, so with a bond TTL
	// on, an attest-only validator would never renew and would lapse, dropping
	// the quorum's weight. Keyed by validator id; the latest submission wins.
	pendingBondRegs []pendingBondReg
	// pendingEntries is the ENTRY MEMPOOL: publish entries PEERS submitted
	// (MsgSubmitEntry) that the next block this node proposes will fold in
	// — entries are block CONTENT the single (h,r) designee carries, never
	// a second proposal stream that can lose the r0 race (the mature-regime
	// starvation) or sit escape-less (the launch-face wedge; pendingEntries
	// also ARMS maybeAdvanceRound). Ordered FIFO by arrival and dedup'd by
	// root — a resubmission of a queued root is a no-op that keeps the
	// original position, so resubmitting cannot queue-jump.
	pendingEntries []pendingEntry
	// pendingTakedowns are this node's own listings waiting to commit (takedownpool.go).
	pendingTakedowns []pendingTakedown
	takedownWait     takedownWait
	// signMark is this validator's monotonic last-signed watermark: the
	// height and hash of the newest consensus signature it has released —
	// PROPOSAL or attestation alike, committed or not — so it NEVER signs a
	// second, different block at a signed height. An honest validator does
	// not equivocate, even if two competing proposals reach it before either
	// commits, and even if IT proposed one of them. When signMarkStore is
	// set (the daemon: adapters/markstore), the mark is made DURABLE before
	// each signature is released, so a crash/restart cannot wipe it and let
	// the node contradict a signature it already shipped (research Q1b —
	// permanent slashing is sound only with this). Nil store (sim / unit
	// tests) keeps the mark in-memory. See chainrole.go signAllowedAt /
	// recordSign.
	signMark      ports.SignMark
	signMarkSet   bool
	signMarkStore ports.SignMarkStore
	// slashedLocal latches the local-ledger slash per culprit: a
	// live fork is re-observed by EVERY reconcile sweep until it heals, and
	// re-detecting the same double-sign must not re-apply the ledger penalty or
	// re-log/re-fire the callback every ~2s (the field hot-loop). The on-chain
	// record keeps its own lifecycle (pendingSlashes requeues until committed).
	slashedLocal map[ports.NodeID]bool
	// slashQueued latches the ON-CHAIN queue per culprit, separately from
	// slashedLocal: set only when a proof is actually appended to
	// pendingSlashes, cleared if that proof is later dropped, so a culprit whose
	// first detected proof was over SlashesBytesCap (never queued) still gets a
	// later, small proof queued for on-chain eviction. slashOverCapLogged keeps
	// the over-cap WARN once per culprit (the Q4-i hot-loop discipline).
	slashQueued        map[ports.NodeID]bool
	slashOverCapLogged map[ports.NodeID]bool
	// chain-sync loop (F1): chainSyncSeed is the explicit attester set to
	// reconcile against (may be empty — every learned validator bond is also a
	// target), chainSyncOnCatchUp fires after a catch-up so the daemon persists,
	// and chainSyncRunning guards the self-rescheduling tick.
	chainSyncSeed      []ports.NodeID
	chainSyncOnCatchUp func(added int)
	chainSyncRunning   bool
	// bondDrainInFlight guards the reactive bond-registration drain — at
	// most one drain proposal in flight per sweep cadence; drainWaitSweeps
	// counts sweeps spent deferring to the designated drain proposer before the
	// liveness fallback lets this node take over (see maybeProposeBondDrain).
	bondDrainInFlight bool
	// drainSeq numbers drain proposals and drainHeight is the height the latest one proposed
	// (startDrain, releaseDrainAt).
	drainSeq, drainHeight uint64
	drainWaitSweeps       int
	// rounds is the per-height round/lock/view-change state (see
	// core/node/rounds.go). Lazily (re)created for the current working height
	// by roundsFor; carries the lock (highest witnessed prepare-QC) and the
	// collected round-change messages.
	rounds *heightRounds
	// denylist is the operator's local takedown list (nil = none). The
	// effective set also includes on-chain revocations, but ONLY if the
	// operator subscribed via SetHonorChainRevocations; see isDenied.
	denylist *denylist.Set
	// honorChainRevocations opts this operator in to enforcing the chain's
	// on-chain takedown records (default off — per-operator, not global; F5).
	honorChainRevocations bool
	// honorCurators are the takedown curators this operator follows (SetHonorCurators): a root
	// any of them lists on chain is dropped and refused here.
	honorCurators []ports.NodeID

	// lg narrates through the observability port; nil = off. The sim
	// leaves it nil, so determinism and benchmarks are untouched.
	lg ports.Logger

	// foreignFormat is the latest block refused for its format; see ForeignFormat.
	foreignFormat ForeignFormat

	// takedowns lists the on-chain takedowns honoured since start, each with its
	// receipt; takedownLogSeen is the revocation-log size already honoured, and
	// takedownReceiptSize the log size of the last receipt, the checkpoint the next
	// one extends.
	takedowns           []TakedownRecord
	takedownLogSeen     uint64
	takedownReceiptSize uint64
}

// capInfo is what one peer has gossiped about itself: its capacity pledge (M9) and,
// since, its two work counters. All four are SELF-REPORTED and advisory — the
// sample they feed estimates the crowd's shape for a dashboard, never a consensus,
// standing or disbursement decision.
type capInfo struct {
	used, total, served, repairs int64
	at                           ports.Time // when the peer last reported
}

// SetLedger wires credit accounting; nil disables it.
// SetLedger wires the credit ledger. It ALSO resolves the optional work-counter reader
// the capacity gossip stamps its two work fields from (workReporter): resolving it
// once here rather than type-asserting per outbound message keeps send's cost where it
// was. A ledger that does not implement it (a test double, a bare ports.CreditLedger)
// leaves workRep nil and this node gossips zeros — the honest reading of "I cannot see
// my own work counters", not a guess.
func (n *Node) SetLedger(l ports.CreditLedger) {
	n.ledger = l
	n.workRep, _ = l.(workReporter)
}

// ErrNoLedger is returned by the durability-funding API when the node has no
// credit ledger wired (SetLedger was never called).
var ErrNoLedger = errors.New("node: no credit ledger configured")

// FundDurability prepays object root's durability reserve from THIS node's own
// balance — a publisher or operator endowing a repair budget so the object
// outlives churn before it is popular enough to self-fund via the serve auto-skim.
// It is a pure balance move and never touches standing; it returns
// ErrInsufficientCredit if the node can't cover the amount, and ignores a
// non-positive amount (H7).
func (n *Node) FundDurability(root ports.Hash, amount int64) error {
	if n.ledger == nil {
		return ErrNoLedger
	}
	return n.ledger.FundEscrow(root, n.id, amount)
}

// DurabilityReserve is the credit currently available to pay repair bounties for
// object root — its remaining funded horizon. Observability; reading moves
// nothing. 0 when no ledger is wired or the object has no reserve.
func (n *Node) DurabilityReserve(root ports.Hash) int64 {
	if n.ledger == nil {
		return 0
	}
	return n.ledger.EscrowBalance(root)
}

// DurabilitySnapshot reports object root's durability accounting (reserve, lifetime
// funded/paid, repair count) — the raw material for the finite-but-renewable
// instruments (credit.CostPerRepair / Horizon / G). The zero snapshot when no
// ledger is wired. Observability; reading moves nothing.
func (n *Node) DurabilitySnapshot(root ports.Hash) ports.DurabilitySnapshot {
	if n.ledger == nil {
		return ports.DurabilitySnapshot{}
	}
	return n.ledger.DurabilitySnapshot(root)
}

// RootDurability pairs a cared object's root with its durability snapshot — the
// per-object row of the durability telemetry. Pure observability.
type RootDurability struct {
	Root     ports.Hash
	Snapshot ports.DurabilitySnapshot
}

// RepairBountyEnabled reports whether repair bounties actually PAY on this node —
// i.e. the S7 repair economy is switched on (cfg.RepairEconomy, the -economy flag).
// When false the serve auto-skim still fills object escrows, but a verified repair
// disburses nothing (repairclaim.go), so the loop is half-open. Observability.
func (n *Node) RepairBountyEnabled() bool { return n.cfg.RepairEconomy }

// DeliveryLaneOn reports whether this node ACCEPTS paid delivery sessions
// (-accept-delivery-receipts with a set idle window, EnableDeliverySessions). It is the
// disambiguator for receiptCoverage: with the lane off SettleDelivery is never called, so
// coverage is 0 BY CONFIGURATION while the node behaves perfectly — indistinguishable on
// the wire from total suppression, and the RC ships default-OFF. Same shape and same
// reason as RepairBountyEnabled above. Loop-owned; call it on the event loop.
func (n *Node) DeliveryLaneOn() bool { return n.deliveryAccept }

// CreditBalance reports THIS node's own credit balance — what serving has earned
// (RecordServe) that it could spend to FundDurability. 0 with no ledger. Standing
// is untouched by this number (Invariant A: credits never confer standing).
// Observability; reading moves nothing.
func (n *Node) CreditBalance() int64 {
	if n.ledger == nil {
		return 0
	}
	return n.ledger.Balance(n.id)
}

// FaucetStats is the faucet rate-limit telemetry read off this node's own ledger
// (credit.FaucetStats). Observability only; reading moves nothing. Zero-valued — and
// Configured false — with no ledger wired or a ledger that is not the concrete type.
func (n *Node) FaucetStats() credit.FaucetStats {
	if l, ok := n.ledger.(*credit.Ledger); ok && l != nil {
		return l.FaucetStats()
	}
	return credit.FaucetStats{}
}

// ServeMintStats is the serve-mint telemetry read off this node's own ledger
// (credit.ServeMintStats). Observability only; reading moves nothing. Zero-valued with
// no ledger wired or a ledger that is not the concrete type.
func (n *Node) ServeMintStats() credit.ServeMintStats {
	if l, ok := n.ledger.(*credit.Ledger); ok && l != nil {
		return l.ServeMintStats()
	}
	return credit.ServeMintStats{}
}

// DeliverySettlementStats reads the delivery-settlement telemetry (settlements,
// deposits released / pending / burned, guard entries restored at the last boot).
// Node-wide aggregates, no identity axis (Don't #3). Zero-valued without a ledger.
func (n *Node) DeliverySettlementStats() credit.DeliverySettlementStats {
	if l, ok := n.ledger.(*credit.Ledger); ok && l != nil {
		return l.DeliverySettlementStats()
	}
	return credit.DeliverySettlementStats{}
}

// EconomySelf snapshots THIS node's own local-exact economy accounting — the
// numbers the economy-observability SELF panels read:
// balance, lifetime served/fetched bytes, and repair-work (count + credits earned
// as a repairer). Every field is read from this node's own Ledger, so all of it is
// local-exact and none of it touches standing (Invariant A). Zero-valued with no
// ledger wired. Observability; reading moves nothing.
func (n *Node) EconomySelf() EconomySelf {
	if n.ledger == nil {
		return EconomySelf{}
	}
	es := EconomySelf{Balance: n.ledger.Balance(n.id)}
	// ServedBytes/FetchedBytes/RepairsDone/BountyEarned are observability readers on
	// *credit.Ledger, none of them on the ports.CreditLedger interface (the port is
	// deliberately the consensus-relevant surface. Reach them through an
	// optional interface so a node with a bare ports.CreditLedger (e.g. a test
	// double) still compiles and reports zero — the same optional-interface
	// pattern the bond auditor uses for RecordBondChallenge (credit.go).
	if r, ok := n.ledger.(interface {
		ServedBytes(ports.NodeID) int64
		FetchedBytes(ports.NodeID) int64
		RepairsDone(ports.NodeID) int64
		BountyEarned(ports.NodeID) int64
	}); ok {
		es.ServedBytes = r.ServedBytes(n.id)
		es.FetchedBytes = r.FetchedBytes(n.id)
		es.RepairsDone = r.RepairsDone(n.id)
		es.BountyEarned = r.BountyEarned(n.id)
	}
	// the node-wide wash SHAPE, through its own optional interface for the
	// same reason — it is not on the ports.CreditLedger consensus surface.
	if r, ok := n.ledger.(interface{ BountyToPriorFetcher() (int64, int64) }); ok {
		es.BountyToPriorFetcherPayments, es.BountyToPriorFetcherCredits = r.BountyToPriorFetcher()
	}
	return es
}

// EconomySelf is this node's own local-exact economy accounting (EconomySelf).
type EconomySelf struct {
	Balance      int64 // spendable credit balance (serve revenue + bounty revenue − spends)
	ServedBytes  int64 // lifetime bytes this node served (the serve-work signal)
	FetchedBytes int64 // lifetime bytes this node fetched (the wash-symmetry denominator)
	RepairsDone  int64 // shard-repairs this node was paid a bounty for (repair-work count)
	BountyEarned int64 // lifetime credits earned as a repairer (repair revenue, split from serve)
	// bounties this node released to a repairer that had already fetched
	// from it. A wash SHAPE, one-sided-informative, never a slashing input — see
	// credit.Ledger.BountyToPriorFetcher for the honest limit.
	BountyToPriorFetcherPayments int64
	BountyToPriorFetcherCredits  int64
}

// CaredDurability snapshots the durability accounting of every object this node
// caretakes (n.care) — the reserve that funds each one's repairs, what it has
// earned via the serve auto-skim, and what it has paid out. This is the
// built-but-previously-invisible S7 economy made observable ("wire
// credit.G/Horizon into live telemetry"): the raw snapshots the caller turns into
// funded-horizon / g. Empty with no ledger. Loop-owned (reads n.care); call it on
// the event loop. Observability; reading moves nothing.
func (n *Node) CaredDurability() []RootDurability {
	if n.ledger == nil {
		return nil
	}
	seen := make(map[ports.Hash]bool, len(n.care))
	out := make([]RootDurability, 0, len(n.care))
	for _, ch := range n.care {
		if seen[ch.Root] {
			continue
		}
		seen[ch.Root] = true
		out = append(out, RootDurability{Root: ch.Root, Snapshot: n.ledger.DurabilitySnapshot(ch.Root)})
	}
	return out
}

// SetLogger wires the observability port; nil disables it.
func (n *Node) SetLogger(lg ports.Logger) { n.lg = lg }

// logf narrates. Only rare events go through it (timeouts, repairs,
// verdicts) — nothing per-byte, so the varargs cost is irrelevant and a
// disabled logger stays effectively free.
func (n *Node) logf(lvl ports.LogLevel, event string, kv ...any) {
	ports.LogIf(n.lg, lvl, event, kv...)
}

// SetFreeload toggles leech behavior.
func (n *Node) SetFreeload(v bool) { n.freeload = v }

// SetEphemeral marks this node as a short-lived client so peers don't add
// it to their routing tables.
func (n *Node) SetEphemeral(v bool) { n.ephemeral = v }

// SetLiar toggles fake-storage behavior (see the liar field).
func (n *Node) SetLiar(v bool) { n.liar = v }

// SetForgeRepairClaims makes every repair claim this node emits name a shard id the
// object does not commit at the claimed leaf: a signed false claim. Adversary/test seam
// for the on-chain false-repair slash (cf. SetLiar).
func (n *Node) SetForgeRepairClaims(v bool) { n.forgeRepairClaims = v }

// SetEclipser toggles provider-record suppression (see the eclipser field) — the
// H5-B key-surround adversary that owns the NodeIDs closest to a key.
func (n *Node) SetEclipser(v bool) { n.eclipser = v }

// SetShrinkLiar toggles the F4 tail-shrink attack (see the shrinkLiar field):
// the node keeps one block per shard and under-reports its block count.
func (n *Node) SetShrinkLiar(v bool) { n.shrinkLiar = v }

// SetObservedAddr records this node's public host:port as a relay reported it
// ObservedAddr returns it ("" until known). A NATed node hands this to a
// peer as the endpoint to aim a hole-punch at.
func (n *Node) SetObservedAddr(a string) { n.observedAddr = a }

// AddStaticPeer marks id as a configured consensus/anchor peer (see -persistent-peers):
// it is NEVER evicted from the routing table on a reachability timeout — its address is
// configured, not discovered, so a transient WAN miss is a retry situation, not an
// eviction.
// Call at startup, before consensus runs.
func (n *Node) AddStaticPeer(id ports.NodeID) {
	if n.staticPeers == nil {
		n.staticPeers = make(map[ports.NodeID]bool)
	}
	n.staticPeers[id] = true
}

// IsStaticPeer reports whether id is a configured never-evicted consensus peer.
func (n *Node) IsStaticPeer(id ports.NodeID) bool { return n.staticPeers[id] }

// ObservedAddr is this node's relay-observed public endpoint ("" if unknown).
func (n *Node) ObservedAddr() string { return n.observedAddr }

// SetProofStore swaps in a durable proof backing; call before LoadProofs
// and bootstrap. A daemon passes a bounded, disk-backed store (proofcache over
// diskproofs) so resident proof RAM stays O(hot). Passing nil is a no-op — the
// node keeps its default in-memory backing (sims, ephemeral clients).
func (n *Node) SetProofStore(ps ports.ProofStore) {
	if ps != nil {
		n.proofs = ps
	}
}

// SetPlotStore attaches durable bond-plot persistence; call before
// EnableBond so a restart reloads the plot instead of re-plotting. nil keeps
// the plot memory-only (re-plotted each start; fine for sims/tests).
func (n *Node) SetPlotStore(ps ports.PlotStore) { n.plotStore = ps }

// LoadProofs repopulates the resident proof METADATA from the backing store, so
// a restarted node re-announces its held coded shards under the correct column
// key (AnnounceHeld reads proofMeta) instead of their bare ids — the difference
// between a disk full of content being discoverable or invisible. It reads
// one proof at a time (Keys+Get) to extract its metadata, so startup RAM stays
// O(hot), not O(total held) — the full proofs stay in the backing, paged later
// only to serve or audit. Call after New (and SetProofStore), before AnnounceHeld.
func (n *Node) LoadProofs() {
	keys, err := n.proofs.Keys()
	if err != nil {
		n.logf(ports.LogWarn, "proof reload failed", "err", err)
		return
	}
	// The scan is O(store) — a page-from-disk read per held proof — so on a large node
	// it runs for minutes. Log progress at the start and each quarter so a long scan
	// reads as "maturing N%", not a hung daemon (the operator otherwise can't tell the
	// difference from the outside). Only for a store big enough to notice.
	total := len(keys)
	progressEvery := 0
	if total >= 20000 {
		n.logf(ports.LogInfo, "reloading storage proofs (maturing)", "total", total)
		progressEvery = total / 4
	}
	loaded := 0
	for i, id := range keys {
		if progressEvery > 0 && i > 0 && i%progressEvery == 0 {
			n.logf(ports.LogInfo, "reloading storage proofs", "done", i, "total", total)
		}
		p, ok, gerr := n.proofs.Get(id)
		if gerr != nil {
			n.noteUnreadProof(id)
		}
		if gerr != nil || !ok {
			continue // an unreadable/absent proof just re-announces under its bare id
		}
		n.proofMeta[id] = metaOf(p)
		loaded++
	}
	if loaded > 0 {
		n.logf(ports.LogInfo, "reloaded storage proofs", "count", loaded)
	}
}

// proofReloadBatch bounds the proofs read per loop task in the lazy reload, so the
// scan never monopolizes the single event loop (B2: bounded work per task). Small
// enough to keep each batch well under the loop's slow-task threshold; the reschedule
// between batches lets inbound serving interleave.
const proofReloadBatch = 128

// StartProofReload rebuilds the resident proofMeta index from the backing store
// WITHOUT blocking startup — the async counterpart to LoadProofs, for the daemon
// path. LoadProofs reads the WHOLE store before returning; on a large catalog that
// stalled the daemon for minutes BEFORE it bound its relay/registry listeners (flixz
// F3: ~8m45s of registry/relay downtime on a 14 GB store, growing with store size).
// StartProofReload instead schedules the scan onto the event loop in bounded batches
// (clock.AfterFunc), so the daemon binds its listeners and begins serving immediately
// while proofMeta matures lazily in the background. Every proofMeta write stays on
// the loop, preserving its single-threaded invariant, and the full proofs page on
// demand so serving never waits for the scan. Call after New + SetProofStore,
// in place of LoadProofs, on a daemon path. A metadata sidecar (O(delta) cold start)
// is the tracked fast-follow that makes the background scan itself cheap.
//
// done (may be nil) fires ON THE LOOP once the index is fully resident. IT IS NOT AN
// OPTIONAL NICETY: anything that SWEEPS proofMeta exactly once is wrong until this
// fires, because it would sweep a map the scan has not filled yet. An announce that
// races the scan self-corrects on the next reprovide sweep, which is why the scan was
// safe to make async — but a ONE-SHOT sweep has no next sweep to correct it. The
// operator denylist purge is exactly that shape, and it silently purged nothing on
// every restart until it was moved behind this callback.
//
// If the stored proofs can't be listed, done fires then, so that nothing waiting on it is held up,
// and once more when a later try has filled the index.
func (n *Node) StartProofReload(done func()) { n.startProofReload(done, true) }

// proofRelistEvery is how long a load that could not list the stored proofs waits to try again.
const proofRelistEvery = 60 * ports.Second

func (n *Node) startProofReload(done func(), first bool) {
	n.proofsLoading = true
	n.proofsUnread = nil
	// Defer even Keys (a full store listing) off the startup path onto the
	// loop.
	n.clock.AfterFunc(0, func() {
		// A store with a metadata index returns every proof's metadata in one sequential read
		// (ports.ProofMetaIndex): no per-proof reads, so a restart costs seconds, not the
		// 75 minutes 140k random reads took on a disk-bound host.
		if mi, ok := n.proofs.(ports.ProofMetaIndex); ok {
			if metas, err := mi.Metas(); err == nil {
				for id, m := range metas {
					if m.Unreadable {
						n.noteUnreadProof(id)
						continue
					}
					n.proofMeta[id] = proofMeta{Root: m.Root, Index: m.Index, Total: m.Total, Column: m.Column}
				}
				n.proofsLoading = false
				n.logf(ports.LogInfo, "reloaded storage proofs (index)", "count", len(metas))
				if done != nil {
					done()
				}
				return
			} else if !errors.Is(err, ports.ErrNoMetaIndex) {
				n.logf(ports.LogWarn, "proof metadata index unreadable; reloading proof by proof", "err", err)
			}
		}
		keys, err := n.proofs.Keys()
		if err != nil {
			n.logf(ports.LogWarn, "proof reload failed", "err", err)
			if first && done != nil {
				done() // the index is as resident as it is for now; sweepers must still run
			}
			n.clock.AfterFunc(proofRelistEvery, func() { n.startProofReload(done, false) })
			return
		}
		n.reloadProofBatch(keys, 0, 0, done)
	})
}

// reloadProofBatch loads one bounded window of proofs into proofMeta on the loop,
// then reschedules itself for the next window until the store is drained. Runs only
// on the loop goroutine (scheduled via clock.AfterFunc), so the proofMeta writes need
// no synchronisation.
func (n *Node) reloadProofBatch(keys []ports.ChunkID, from, loaded int, done func()) {
	end := from + proofReloadBatch
	if end > len(keys) {
		end = len(keys)
	}
	for _, id := range keys[from:end] {
		p, ok, gerr := n.proofs.Get(id)
		if gerr != nil {
			n.noteUnreadProof(id)
		}
		if gerr != nil || !ok {
			continue // an unreadable/absent proof just re-announces under its bare id
		}
		n.proofMeta[id] = metaOf(p)
		loaded++
	}
	if end < len(keys) {
		n.clock.AfterFunc(0, func() { n.reloadProofBatch(keys, end, loaded, done) })
		return
	}
	n.proofsLoading = false
	if loaded > 0 {
		n.logf(ports.LogInfo, "reloaded storage proofs (lazy)", "count", loaded)
	}
	// Record what the slow path learned, so the next restart takes the fast one.
	if mi, ok := n.proofs.(ports.ProofMetaIndex); ok {
		metas := make(map[ports.ChunkID]ports.ProofMeta, len(n.proofMeta))
		for id, m := range n.proofMeta {
			metas[id] = ports.ProofMeta{Root: m.Root, Index: m.Index, Total: m.Total, Column: m.Column}
		}
		if err := mi.WriteMetaIndex(metas); err != nil {
			n.logf(ports.LogWarn, "writing the proof metadata index failed", "err", err)
		}
	}
	if done != nil {
		done()
	}
}

// dropHosted removes a chunk this node hosts, keeping the resident metadata and
// the backing proof store in sync so a delete never leaves an orphan proof behind.
func (n *Node) dropHosted(id ports.ChunkID) {
	n.store.Delete(bg(), id)
	delete(n.proofMeta, id)
	n.proofs.Delete(id)
}

// hostShardLocally stores a shard on THIS node and records the provider + proof —
// making the node a real, audit-answerable holder — mirroring the MsgStoreChunk
// success path. It exists for the (a-domain-fresh) repair self-hold: when the
// economy is on and the paramedic's own failure domain is unused by the stripe, it
// keeps the shard it rebuilt (funding the reconstruction cost/RAM it bore) instead
// of pushing it to a stranger, WITHOUT reducing diversity. Returns false (hosting
// nothing) if the bytes don't hash to id or the proof won't verify — never host what
// a later audit can't defend (B3/B7).
func (n *Node) hostShardLocally(id ports.ChunkID, data []byte, proof *ports.StorageProof) bool {
	c := ports.Chunk{ID: id, Data: data}
	if !c.Verify() {
		return false
	}
	// Store-time acceptance holds no independent root (see storageProofSelfConsistent):
	// this refuses a malformed proof, and the AUDIT is what binds the shard to an object.
	if proof != nil && !storageProofSelfConsistent(*proof, id) {
		return false
	}
	if err := n.store.Put(bg(), c); err != nil {
		n.logf(ports.LogWarn, "self-host put failed", "chunk", id, "err", err)
		return false
	}
	key := ports.Hash(id)
	if proof != nil {
		key = placementKey(proof.Root, id, proof.Column)
	}
	n.provs.Add(n.providerRecord(key)) // we are now a provider under the column key
	if proof != nil {
		n.proofMeta[id] = metaOf(*proof)
		if err := n.proofs.Put(id, *proof); err != nil {
			n.logf(ports.LogWarn, "self-host proof persist failed", "chunk", id, "err", err)
		}
	}
	return true
}

func New(id ports.NodeID, cfg Config, clock ports.Clock, tr ports.Transport, store ports.ChunkStore) *Node {
	n := &Node{
		cfg:                    cfg,
		id:                     id,
		clock:                  clock,
		tr:                     tr,
		store:                  store,
		table:                  dht.NewTable(id, cfg.K),
		provs:                  dht.NewProviders(),
		pending:                make(map[uint64]*pending),
		reachable:              make(map[ports.NodeID]ports.Time),
		dead:                   make(map[ports.NodeID]corpse),
		refusedUntil:           make(map[ports.NodeID]ports.Time),
		expiredReqs:            make(map[uint64]expiredReq),
		repairConfirm:          make(map[stripeKey]int),
		bountyPaid:             make(map[bountyPosKey]bool),
		lossSeen:               make(map[bountyPosKey]ports.Time),
		heldBy:                 make(map[bountyPosKey]map[ports.NodeID]holderSeen),
		judgeBorrows:           make(map[ports.ChunkID]int),
		staticPeers:            make(map[ports.NodeID]bool),
		reachProbes:            make(map[uint64]*reachProbe),
		proofMeta:              make(map[ports.ChunkID]proofMeta),
		proofs:                 newMemProofs(), // default in-mem backing; daemon injects the bounded disk-backed store
		peerDomains:            make(map[ports.NodeID]uint64),
		peerRelease:            make(map[ports.NodeID]uint32),
		peerBonds:              make(map[ports.NodeID]bondInfo),
		peerBondRTT:            make(map[ports.NodeID]*latWindow),
		peerRate:               make(map[ports.NodeID]*peerPath),
		bondChallengeRate:      make(map[ports.NodeID]*challengerRate),
		bondSubmitRate:         make(map[ports.NodeID]*challengerRate),
		bondInitSubmitRate:     make(map[ports.NodeID]*challengerRate),
		roundCertRate:          make(map[ports.NodeID]*challengerRate),
		porChallengeRate:       make(map[ports.NodeID]*challengerRate),
		repairClaimRate:        make(map[ports.NodeID]*challengerRate),
		entrySubmitRate:        make(map[ports.NodeID]*challengerRate),
		issuerKeySubmitRate:    make(map[ports.NodeID]*challengerRate),
		slashedLocal:           make(map[ports.NodeID]bool),
		slashQueued:            make(map[ports.NodeID]bool),
		slashOverCapLogged:     make(map[ports.NodeID]bool),
		peerIssuerKeys:         make(map[ports.NodeID]*rsa.PublicKey),
		pendingPeerPublishKeys: make(map[ports.NodeID]chain.PublishKeyReg),
		issuerKeyAsked:         make(map[ports.NodeID]ports.Time),
		issuerKeyRefreshed:     make(map[ports.NodeID]ports.Time),
		peerDemandKeys:         make(map[ports.NodeID]*demand.Keyset), // pinned per-epoch demand keysets
		creditSpent:            make(map[string]bool),
		tokenIssued:            make(map[string]tokenIssuedEntry),
		serveLoad:              make(map[ports.ChunkID]int),
		leases:                 make(map[ports.ChunkID]ports.Time),
	}
	if cfg.Domain != "" {
		n.domainID = domainHash(cfg.Domain)
	}
	if cfg.DHTDomainCap > 0 {
		// Cap same-domain peers per routing bucket (H5-B): an adversary can't fill
		// the buckets near a key with one-domain Sybils, so honest diverse peers
		// remain routable.
		n.table.SetDiversity(n.domainOf, cfg.DHTDomainCap)
	}
	if rep, ok := store.(ports.CapacityReporter); ok {
		n.capRep = rep
		n.peerCaps = make(map[ports.NodeID]capInfo)
	} else {
		n.peerCaps = make(map[ports.NodeID]capInfo)
	}
	n.claimantBonded = n.chainBondQualified
	tr.SetHandler(n.handle)
	if r, ok := tr.(ports.UndeliverableReporter); ok {
		r.SetOnUndeliverable(n.onUndeliverable)
	}
	return n
}

// SetBondReader replaces where this node reads committed bonds from when it judges a
// repair claimant. The default is its own chain replica; a simulation that runs
// without a chain supplies the bonds its scenario assumes.
func (n *Node) SetBondReader(bonded func(ports.NodeID) bool) { n.claimantBonded = bonded }

// chainBondQualified reads id's committed bond from this node's replica. Without a
// replica it confirms nobody.
func (n *Node) chainBondQualified(id ports.NodeID) bool {
	return n.chain != nil && n.chain.BondQualified(id)
}

// send stamps outgoing messages with our current capacity pledge — the
// gossip that lets every node estimate the network's total storage.
func (n *Node) send(to ports.NodeID, msg ports.Message) error {
	if n.blockedPeers[to] {
		return errPartitioned // simulated partition: the link to this peer is down
	}
	if n.capRep != nil {
		msg.CapUsed, msg.CapTotal = n.capRep.Capacity()
		// The work counters ride WITH the capacity pledge, never
		// without it. A receiver files them under CapTotal > 0 (handle), and the
		// tier band that classifies the sample is derived from CapTotal, so a work
		// figure arriving with no pledge could not be classified and would be
		// dropped anyway. Same gossip, one condition.
		//
		// AND ONLY WHEN THE OPERATOR PUBLISHES THEM. With the compiled default
		// -privacy=on this leaves both at 0, and because both wire fields are omitempty
		// A zero emits NO CBOR key at all — the frame is byte-identical to a
		// pre-work-counter node's. See Config.PublishWorkCounters.
		if n.cfg.PublishWorkCounters {
			msg.ServedBytes, msg.RepairsDone = n.selfWork()
		}
	}
	msg.Domain = n.domainID
	msg.Release = n.release()
	msg.Ephemeral = n.ephemeral
	if n.bond != nil {
		msg.BondRoot, msg.BondSize = n.bond.Root, n.bond.Size
	}
	return n.tr.Send(to, msg)
}

func (n *Node) ID() ports.NodeID        { return n.id }
func (n *Node) Table() *dht.Table       { return n.table }
func (n *Node) Store() ports.ChunkStore { return n.store }

// ReachablePeers reports the peers we've had a successful round-trip with
// and haven't since timed out — the set worth persisting as warm-restart
// seeds, as opposed to every address we've ever observed. See the
// reachable field.
func (n *Node) ReachablePeers() map[ports.NodeID]bool {
	out := make(map[ports.NodeID]bool, len(n.reachable))
	for id := range n.reachable {
		out[id] = true
	}
	return out
}

// bg is the context for local store calls. The event loop has no
// cancellation semantics, so a background context is honest.
func bg() context.Context { return context.Background() }

// lookupEntry resolves a registry entry, answering from this node's own committed
// chain replica when it has one. On a validator the chain IS the registry —
// chainhost.Lookup performs exactly this read — and the core paths that run on
// the event loop (Care, NetGet, the repair/audit sweeps, repair-claim
// verification) must never reach a committed entry through a blocking adapter
// that marshals back onto the same loop: that reentrant post-and-wait wedged the
// daemon's single thread for the whole chainhost timeout after every UI publish
// (the concurrent-publish 502; mechanism record:). Chainless nodes (clients,
// plain daemons) fall through to the registry port unchanged.
func (n *Node) lookupEntry(reg ports.Registry, root ports.Hash) (ports.Entry, bool, error) {
	if n.chain != nil {
		e, ok := n.chain.LookupRoot(root)
		return e, ok, nil
	}
	return reg.Lookup(bg(), root)
}

// lookupEntryAsync is lookupEntry for the loop-driven sweeps: the
// remaining face of the concurrent-publish 502 class. On a validator the chain
// answers locally; on a CHAINLESS node a network registry's Lookup is a
// blocking HTTP round-trip, and the five core sweeps that called it inline
// (Care, repairRoot, netGet, Audit, repair-claim judging, ColumnHolders) held
// the node's single thread for up to the HTTP timeout per call — bounded, no
// deadlock, but every RTT stalled the loop (B2). A registry that implements
// ports.AsyncRegistry (httpregistry) runs the round-trip off-loop; the sync
// fallback covers the in-memory registries, whose Lookup is nanoseconds.
// done is ALWAYS posted through the loop, never run on the caller's stack —
// including the error path — per the contract.
func (n *Node) lookupEntryAsync(reg ports.Registry, root ports.Hash, done func(ports.Entry, bool, error)) {
	if n.chain != nil {
		e, ok := n.chain.LookupRoot(root)
		n.clock.AfterFunc(0, func() { done(e, ok, nil) })
		return
	}
	if ar, isAsync := reg.(ports.AsyncRegistry); isAsync {
		ar.LookupAsync(bg(), root, func(e ports.Entry, ok bool, err error) {
			// Called from the adapter's goroutine: AfterFunc marshals onto the
			// loop (walltime posts; sim enqueues), restoring the single-threaded
			// worldview before done touches node state.
			n.clock.AfterFunc(0, func() { done(e, ok, err) })
		})
		return
	}
	e, ok, err := reg.Lookup(bg(), root)
	n.clock.AfterFunc(0, func() { done(e, ok, err) })
}

// request sends msg expecting a reply; cb fires exactly once, with
// ErrTimeout if none arrives in time. Timeouts also evict the peer from
// the routing table — a Kademlia table must only hold live peers.
func (n *Node) request(to ports.NodeID, msg ports.Message, cb func(ports.Message, error)) {
	n.requestAttempt(to, msg, 0, cb)
}

// requestAttempt sends one try of an RPC. On timeout it RE-SENDS with exponential
// backoff up to RequestRetries times — a jittery/lossy link must not evict a good
// peer on the first slow or dropped packet — and only gives the peer up (evict +
// negative-cache) once the retries are exhausted.
// requestTimeoutFor picks the per-attempt TRANSPORT deadline for msg:
// - a speculative holder-fetch dial (MsgFetchChunk/MsgHasChunk) gets the TIGHTER
// HolderDialTimeout (fail fast on a dead holder under churn, no size extension);
// - a lean consensus/mesh RPC gets the base RequestTimeout;
// - a LARGE outbound payload (a block carrying validators' space-time bond
// registrations, ~120 KB each at the bond floor) gets a size-extended deadline: it must cross a real
// WAN and be re-verified before the attester can reply, which a flat RTT-scale
// deadline cannot cover — a tight fixed transport deadline is the category error
// that wedged quorum-2 genesis cross-region while the identical block committed on a
// single-zone quorum-1 SMOKE. The extension is
// len(payload)/sizeFloorFor(to) of transfer time, capped at 30 s so a
// pathological block can't hang the round. Few-KB steady-state blocks gain ~nothing.
// See; the structural close is a succinct proof.
//
// THE RATE IS THE PEER'S, NOT A CONSTANT. RequestSizeFloorBytesPerSec is the floor
// this starts from and never goes above; where a peer's own path has been observed
// SLOWER than it, the extension is computed against what was observed (peerrate.go).
// A constant is exactly what build-immutable #5 forbids here, and the failure it
// produces is not a slow request but an unachievable one — on a link a quarter of the
// constant, a large payload's reply is declared lost while its bytes are still on the
// wire, so the exchange can never succeed however many times it is retried.
//
// It also returns the EFFECTIVE payload the deadline was sized from, so the exchange's
// outcome can be sampled back into the estimate against the same quantity.
func (n *Node) requestTimeoutFor(to ports.NodeID, msg ports.Message) (ports.Duration, int64) {
	if msg.Kind == ports.MsgFetchChunk || msg.Kind == ports.MsgHasChunk {
		// A speculative holder dial is not size-extended at all, so it has no rate to
		// observe: a sample from it would be measuring the dial policy, not the link.
		if n.cfg.HolderDialTimeout > 0 && n.cfg.HolderDialTimeout < n.cfg.RequestTimeout {
			return n.cfg.HolderDialTimeout, 0
		}
		return n.cfg.RequestTimeout, 0
	}
	timeout := n.cfg.RequestTimeout
	payload := int64(0)
	if n.cfg.RequestSizeFloorBytesPerSec > 0 {
		// Size-extend for the larger direction of the exchange. Outbound
		// payload: the case (a bond-reg block must cross the wire
		// before the attester can reply). ANTICIPATED REPLY: a windowed
		// chain fetch sends a tiny MsgGetChain{Height} but asks for up to
		// maxChainReplyBytes back — without this the reply is bounded by
		// the base RequestTimeout (2 s at daemon defaults), which no window
		// near the floor can meet, and the slow-but-honest WAN peers
		// pagination exists for stall. The window and this deadline derive
		// from the same two symbols, so they cannot drift.
		payload = int64(len(msg.Data))
		limit := requestSizeExtensionCap
		if msg.Kind == ports.MsgGetChain {
			w := msg.MaxReplyBytes
			if w <= 0 {
				w = int64(n.maxChainReplyBytes())
			}
			payload = max(payload, w)
			// A window is never smaller than one block, so the deadline must carry
			// the largest block a peer can serve whatever window was asked for.
			// Otherwise a node one proof-carrying block behind, on a path too slow
			// to move that block inside the cap, can never fetch it.
			if u := n.syncUnitBytes(); u > 0 {
				payload = max(payload, u)
				limit = max(limit, n.syncExtensionCap(u))
			}
		}
		extra := ports.Duration(payload * int64(ports.Second) / n.sizeFloorFor(to))
		if extra > limit {
			extra = limit
		}
		timeout += extra
	}
	return timeout, payload
}

// requestSizeExtensionCap bounds the payload-scaled deadline extension: a
// pathological payload cannot hang a round past this, and the chain-serve
// window is derived FROM it (maxChainReplyBytes), so the two cannot drift.
const requestSizeExtensionCap = 30 * ports.Second

// chainWindowFor is the reply window to ask `to` for: what its path carries in half
// the extension cap at the rate its deadline is sized against. For a peer with no
// history this is maxChainReplyBytes; for one whose path has shown slower, the window
// shrinks with it, so the reply still fits the deadline instead of outgrowing it.
func (n *Node) chainWindowFor(to ports.NodeID) int64 {
	if n.cfg.RequestSizeFloorBytesPerSec <= 0 {
		return 0
	}
	return n.sizeFloorFor(to) * int64(requestSizeExtensionCap/ports.Second) / 2
}

// syncUnitBytes is the largest single block this node expects a peer to serve: one
// carrying a bond registration's proof, measured by this node's own registration,
// which every validator builds with the same parameters. Zero when it holds none.
func (n *Node) syncUnitBytes() int64 {
	if n.ownBondReg == nil {
		return 0
	}
	return int64(len(n.ownBondReg.Answer))
}

// syncExtensionCap bounds a chain-fetch deadline: the time one block of unit bytes
// takes at the slowest rate this node will assume for a path without a measurement
// of it (the configured floor at its deepest loss backoff), and never less than the
// ordinary cap. A chain fetch runs between consensus rounds rather than inside one,
// so a longer wait delays a catch-up sweep and holds up no round.
func (n *Node) syncExtensionCap(unit int64) ports.Duration {
	slowest := max(n.cfg.RequestSizeFloorBytesPerSec>>maxRateBackoffShifts, 1)
	return max(requestSizeExtensionCap, ports.Duration(unit*int64(ports.Second)/slowest))
}

// maxChainReplyBytes is the byte budget for one MsgGetChain reply window — the
// chain-serve bound (a node marshaling its whole bond-reg-laden chain into
// one buffer was the measured 144 MB serve-side OOM driver). DERIVED, never a
// literal: the reply must cross the wire inside the
// deadline the requester arms, so window = floor × extension-cap × ½ — the ½
// margin leaves the base deadline for RTT and decode. 3.75 MiB at daemon
// defaults (256 KiB/s × 30 s / 2). If either symbol changes, the window tracks.
// 0 (no floor configured) = the unbounded legacy whole-suffix encode.
func (n *Node) maxChainReplyBytes() int {
	if n.cfg.RequestSizeFloorBytesPerSec <= 0 {
		return 0
	}
	return int(n.cfg.RequestSizeFloorBytesPerSec) * int(requestSizeExtensionCap/ports.Second) / 2
}

func (n *Node) requestAttempt(to ports.NodeID, msg ports.Message, attempt int, cb func(ports.Message, error)) {
	n.rid++
	rid := n.rid
	msg.RID = rid
	// A HOLDER-FETCH dial (MsgFetchChunk/MsgHasChunk) is speculative — stored content
	// lives on arbitrary holders that are OFTEN gone under churn — so it fails FAST on a
	// tighter deadline and does NOT retry the same holder (the fetch loop already retries
	// at a higher level via FetchAttempts and skips known-dead holders via the
	// negative cache).
	// A too-generous timeout + retry here just deepens the dead-holder dial-storm.
	// MESH/CONSENSUS RPCs get the full RequestTimeout + retries, to ride out jitter
	// without tearing a live peer out of the mesh.
	holderFetch := msg.Kind == ports.MsgFetchChunk || msg.Kind == ports.MsgHasChunk
	// The discovery plane: the RPC kinds the dead-peer negative cache serves.
	// Only these may be failed fast mid-ladder by a corpse verdict from a
	// PARALLEL ladder — every other kind keeps its full retry patience,
	// so a discovery-plane "dead" can never shorten a bond audit's or a
	// consensus RPC's wait (#3: one signal, one job).
	discovery := msg.Kind == ports.MsgFindNode || msg.Kind == ports.MsgGetProviders || msg.Kind == ports.MsgAddProvider
	timeout, payload := n.requestTimeoutFor(to, msg)
	if until, ok := n.refusedUntil[to]; ok {
		if n.clock.Now() < until {
			// Every path to this peer failed moments ago: fail now rather than re-dial a port that
			// just refused. The cooldown is short and any message from the peer ends it.
			n.Stats.Undeliverable++
			n.clock.AfterFunc(0, func() { cb(ports.Message{}, fmt.Errorf("%w (to %s, cooling down)", ErrPeerUnreachable, to)) })
			return
		}
		delete(n.refusedUntil, to)
	}
	p := &pending{cb: cb, to: to, kind: msg.Kind, sent: n.clock.Now(), payload: payload, replySized: msg.Kind == ports.MsgGetChain}
	p.retry = func() bool {
		if holderFetch || attempt >= n.cfg.RequestRetries || (discovery && n.corpseGated(to, n.clock.Now())) {
			return false
		}
		n.clock.AfterFunc(n.cfg.RequestBackoff<<attempt, func() { n.requestAttempt(to, msg, attempt+1, cb) })
		return true
	}
	p.cancel = n.clock.AfterFunc(timeout, func() {
		delete(n.pending, rid)
		n.rememberExpired(rid, to, msg.Kind)
		n.Stats.Timeouts++
		// WHAT THE EXPIRY PROVED, before deciding what to do about it: this peer's
		// path did not carry `payload` inside `timeout`. That is the only sample a
		// failing link ever offers — the exchanges large enough to measure it are the
		// ones that stop completing — so the retry below, and every later attempt, is
		// sized against it (peerrate.go).
		n.observeRequestTimeout(to, payload)
		if !holderFetch && attempt < n.cfg.RequestRetries {
			// A concurrent phase (the sweep's 32-wide probe fan-out)
			// launches many walks before the first ladder to a corpse
			// exhausts; without this check every in-flight ladder still
			// rides its full retry schedule into the same corpse — the
			// measured residual wall. The peer is already stamped and
			// evicted by whichever ladder finished first; this one just
			// ends, without re-stamping.
			if discovery && n.corpseGated(to, n.clock.Now()) {
				n.logf(ports.LogDebug, "request abandoned: peer negative-cached mid-ladder", "to", to, "kind", msg.Kind)
				cb(ports.Message{}, fmt.Errorf("%w (to %s)", ErrTimeout, to))
				return
			}
			// Transient miss — retry the SAME peer after a decaying backoff instead
			// of tearing it out of the table. Backoff doubles each attempt.
			backoff := n.cfg.RequestBackoff << attempt
			n.logf(ports.LogDebug, "request retry", "to", to, "kind", msg.Kind, "attempt", attempt+1)
			n.clock.AfterFunc(backoff, func() { n.requestAttempt(to, msg, attempt+1, cb) })
			return
		}
		// Retries exhausted. A timeout on a BOND AUDIT (MsgBondChallenge) means the
		// peer was slow to PROVE its bond, NOT that it is unreachable: the prover
		// does real space-time work and returns a large proof that packet loss hits
		// hardest, so under an adverse network these time out in droves. Evicting
		// such a peer from the routing table (and negative-caching it) conflates
		// "slow to prove standing" with "gone", tears the mesh apart, and starves
		// consensus of the very standing it was trying to establish — the durability
		// collapse reproduced by integration/flakynet. So on a bond-challenge
		// timeout, leave routing untouched: the bond audit simply grants no standing
		// this round and retries next interval. Genuine reachability failures (DHT
		// lookups, fetches) still evict + negative-cache as before.
		//
		// A CONFIGURED static peer (-persistent-peers: the validator/anchor consensus
		// tier) is likewise never evicted: its address is configured, not discovered,
		// so a transient WAN unreachability is a retry situation, not an eviction —
		// evicting it would let a proposer lose an attester mid-formation and stall
		// quorum.
		if msg.Kind != ports.MsgBondChallenge && !n.staticPeers[to] {
			n.table.Remove(to)
			delete(n.reachable, to) // no longer proven reachable
			// Negative-cache the corpse so the fetch/repair loop skips it for a
			// cooldown instead of re-eating a full RequestTimeout on the same dead
			// holder every sweep. A reply later (n.reachable set in handle)
			// doesn't clear this, but cooldown expiry re-admits a recovered holder.
			if n.cfg.HolderCooldown > 0 {
				now := n.clock.Now()
				// Keep the map from growing without bound under ephemeral-identity
				// churn: once it's large, drop entries whose cooldown already
				// lapsed (they'd be re-admitted on next dial anyway). Cheap because
				// it only sweeps past a threshold, not on every timeout. An entry
				// exhausted this very tick is kept: its epoch gate is still live.
				if len(n.dead) >= maxDeadHolders {
					for id, c := range n.dead {
						if now >= c.until && (n.sweepEpoch == 0 || c.epoch != n.sweepEpoch) {
							delete(n.dead, id)
						}
					}
				}
				// A ladder that exhausts on an ALREADY-gated corpse is a parallel
				// discovery of the same death (a concurrent phase launches many
				// walks before the first verdict lands), not a new round: keep
				// the entry, refresh its epoch, and leave the streak alone —
				// the streak counts distinct discovery rounds so the decaying
				// cooldown (30s → 60 → … → capped) reflects how long the peer
				// has STAYED dead, not how wide the fan-out was.
				if prev, gated := n.dead[to]; gated && (now < prev.until || (n.sweepEpoch != 0 && prev.epoch == n.sweepEpoch)) {
					prev.epoch = n.sweepEpoch
					n.dead[to] = prev
				} else {
					streak := prev.streak
					if streak < corpseStreakCap {
						streak++
					}
					n.dead[to] = corpse{
						until:  now.Add(n.cfg.HolderCooldown << (streak - 1)),
						streak: streak,
						epoch:  n.sweepEpoch,
					}
				}
			}
			// The corpse is confirmed unreachable (retries exhausted) and just left
			// the routing table — so prune it from the provider-record candidate set
			// too, for every key where a LIVE alternative exists. This is the
			// dial-storm floor fix: without it, the negative cache only RATE-LIMITS
			// the re-dial (one full RequestTimeout per HolderCooldown, forever),
			// because the stale record is never removed. A SOLE holder's record is
			// KEPT (RemoveIfNotSole) so its content stays discoverable and
			// re-probeable; a recovered holder re-announces (reprovide) to
			// rejoin the set, and its inbound message clears its corpse entry (proof
			// of life, above).
			if pruned := n.provs.RemoveIfNotSole(to); pruned > 0 {
				n.Stats.DeadProviderRecordsPruned += pruned
			}
		}
		n.logf(ports.LogDebug, "request timeout", "to", to, "kind", msg.Kind, "attempts", attempt+1)
		cb(ports.Message{}, fmt.Errorf("%w (to %s)", ErrTimeout, to))
	})
	n.pending[rid] = p
	n.Stats.QueriesSent++
	if err := n.send(to, msg); err != nil {
		p.cancel()
		delete(n.pending, rid)
		// Defer the failure through the loop: a synchronous send
		// error otherwise runs cb on the caller's stack, and every per-item
		// continuation chain that crosses request — probe try-chains, announce
		// send-chains, walk steps — becomes O(items)-deep inline recursion the
		// moment a transport rejects all sends. Same contract as the walk
		// terminal trampoline: a request callback NEVER fires on the stack
		// that issued it.
		n.clock.AfterFunc(0, func() { cb(ports.Message{}, err) })
	}
}

// handle is the single entry point for every incoming message.
func (n *Node) handle(from ports.NodeID, msg ports.Message) {
	if n.blockedPeers[from] {
		return // simulated partition: drop everything from a peer on the far side
	}
	// Learn the sender's failure domain BEFORE observing it, so the routing
	// table's per-domain diversity cap (H5-B) sees the domain on first contact
	// and a single-domain Sybil cluster can't crowd out honest peers.
	if msg.Domain != 0 {
		evictPeerInfoIfFull(n.peerDomains, from)
		n.peerDomains[from] = msg.Domain
	}
	// Any message is proof of life — but a short-lived client (publish/fetch
	// that keeps nothing) will vanish, so routing to it only poisons the
	// table with ghosts; process its message, but don't add it.
	if !msg.Ephemeral {
		evictPeerInfoIfFull(n.peerRelease, from)
		n.peerRelease[from] = msg.Release
		n.table.Observe(from)
		// Proof of life also clears the dead-peer negative cache: if this peer was
		// negative-cached as unreachable (a prior dial timed out → a corpse entry), hearing
		// from it means it RECOVERED — a restart+reprovide, or a NATed peer now
		// reachable via the relay. A truly departed holder sends nothing and stays
		// gated (so the dial-storm gate on the diversity sweep still holds), but a
		// recovered one must be re-dialable at once or the sweep/walk keep skipping a
		// peer that is demonstrably back (this is what broke cross-NAT restart survival
		// when the sweep gate was added).
		delete(n.dead, from)
		delete(n.refusedUntil, from) // and the refused cooldown: the peer is back
	}
	if msg.CapTotal > 0 {
		evictPeerInfoIfFull(n.peerCaps, from)
		// The two work fields land in the SAME bounded map under the SAME
		// eviction, so they add no new unbounded peer-keyed state: the bound is
		// maxPeerInfo, proved by peerinfo_bound_test.go, and two int64s per entry is
		// the whole cost.
		n.peerCaps[from] = capInfo{used: msg.CapUsed, total: msg.CapTotal, served: msg.ServedBytes, repairs: msg.RepairsDone, at: n.clock.Now()}
	}
	if msg.BondRoot != (ports.Hash{}) && !msg.Ephemeral {
		evictPeerInfoIfFull(n.peerBonds, from)
		n.peerBonds[from] = bondInfo{root: msg.BondRoot, size: msg.BondSize}
	}

	if n.floorRefuses(msg) {
		n.refuseBelowFloor(from, msg)
		return
	}
	if msg.IsReply() {
		p, ok := n.pending[msg.RID]
		if !ok || p.to != from {
			return // late, duplicate, or forged reply: drop
		}
		delete(n.pending, msg.RID)
		p.cancel()
		now := n.clock.Now()
		n.reachable[from] = now // a reply proves we can dial them
		// A completed exchange is the estimator's other sample: what this peer's path
		// actually achieved, which is what keeps the deadline from staying stretched
		// after the congestion that stretched it has cleared.
		sampled := p.payload
		if p.replySized {
			sampled = int64(len(msg.Data))
		}
		n.observeRequestRate(from, sampled, ports.Duration(now-p.sent))
		p.cb(msg, nil)
		return
	}

	if n.handleChain(from, msg) {
		return
	}

	switch msg.Kind {
	case ports.MsgFindNode:
		n.reply(from, msg, ports.Message{
			Kind:  ports.MsgFindNodeReply,
			Nodes: n.closestExcluding(msg.Target, from),
		})
	case ports.MsgGetProviders:
		// Re-serve the SIGNED records, so the fetcher self-certifies each
		// instead of trusting a bare NodeID list we could have fabricated. An
		// eclipser (H5-B test seam) suppresses the records while still routing.
		var recs []ports.ProviderRecord
		if !n.eclipser {
			// Serve only LIVE records: a lapsed record is a departed holder, and
			// re-serving it propagates the dial-storm to whoever asked us.
			recs = n.provs.Live(msg.Target, int64(n.clock.Now()))
			recs = n.withSelfIfHeld(msg.Target, recs)
		}
		n.reply(from, msg, ports.Message{
			Kind:         ports.MsgGetProvidersReply,
			ProviderRecs: recs,
			Nodes:        n.closestExcluding(msg.Target, from),
		})
	case ports.MsgAddProvider:
		// The announcer vouches for itself with a self-certifying record (H5); a
		// nil record is the legacy self-vouch (accepted only when not strict).
		// Fetchers also hash-verify chunk bytes, so a lying provider wastes time.
		// An eclipser drops the record (H5-B) but still acks, hiding the suppression.
		if rec, ok := n.acceptAnnounce(msg.Target, from, msg.Provider); ok && !n.eclipser && n.knownKeyFor(from, msg.Target) {
			n.provs.Add(rec)
		}
		n.reply(from, msg, ports.Message{Kind: ports.MsgAddProviderAck, OK: true})
	case ports.MsgStoreChunk:
		if n.freeload || (msg.Proof != nil && n.isDenied(msg.Proof.Root)) {
			n.reply(from, msg, ports.Message{Kind: ports.MsgStoreChunkAck, OK: false})
			return
		}
		c := ports.Chunk{ID: msg.ChunkID, Data: msg.Data}
		// Providers register under the placement key — the column key for a
		// coded shard, the chunk's own id otherwise — so a reader walking to
		// that key finds the whole column here.
		key := ports.Hash(msg.ChunkID)
		if msg.Proof != nil {
			key = placementKey(msg.Proof.Root, msg.ChunkID, msg.Proof.Column)
		}
		ok := c.Verify() // never store what doesn't hash right
		if ok && msg.Proof != nil && !storageProofSelfConsistent(*msg.Proof, msg.ChunkID) {
			// Refuse a proof that could not be defended under ANY root. This is NOT the
			// binding check — a receiver has no root of its own for content it was not
			// asked to care for — and the audit is where the shard is bound to an object.
			ok = false
		}
		if ok && msg.Proof != nil {
			// THE FIRST PROOF BINDS. A proof is checked only for self-consistency, and any tree
			// with the shard as a leaf passes, so the sender chooses the root. Letting a re-push
			// replace the root this node already holds the shard under let any reader re-label a
			// shard of an innocent object A under a root R of its own: a takedown of R then purged
			// A's shard, the holder stopped answering for A's column key, and its audit answer for
			// A failed — all for bytes it really holds (second red team, F2, 30 Nov 2026). A
			// re-push under the SAME root (a repair, a re-placement) is unaffected. A different
			// root is refused, so an honest placer of another object that happens to share this
			// shard moves on to another node and that object gets a holder of its own.
			if prevRoot, bound := n.boundRoot(msg.ChunkID); bound && prevRoot != msg.Proof.Root {
				n.logf(ports.LogDebug, "store refused: chunk already held under another root", "chunk", msg.ChunkID)
				n.reply(from, msg, ports.Message{Kind: ports.MsgStoreChunkAck, OK: false})
				return
			}
		}
		if ok && n.liar {
			// Keep the receipt, ditch the goods: the liar keeps the proof so it
			// can later form a (doomed) audit answer, but never stores the bytes.
			if msg.Proof != nil {
				n.proofMeta[msg.ChunkID] = metaOf(*msg.Proof)
				n.proofs.Put(msg.ChunkID, *msg.Proof)
			}
			n.provs.Add(n.providerRecord(key))
			n.reply(from, msg, ports.Message{Kind: ports.MsgStoreChunkAck, OK: true})
			return
		}
		// HOW THE NODE ALREADY HOLDS IT, read before the write. A store must never weaken that:
		// a chunk placed to be kept stays kept, whoever pushes it again and with whatever flag.
		_, wasLeased := n.leases[msg.ChunkID]
		heldToKeep := false
		if ok && !wasLeased {
			heldToKeep, _ = n.store.Has(bg(), msg.ChunkID)
		}
		if ok {
			if err := n.store.Put(bg(), c); err != nil {
				n.logf(ports.LogWarn, "store put failed", "chunk", msg.ChunkID, "err", err)
				ok = false
			} else {
				n.Stats.ChunksReceived++
				// A placement of a chunk a repair judgment has only BORROWED makes it kept: the
				// judgment's cleanup must not drop a store this node has acknowledged. Before
				// this, a shard placed on a judge mid-judgment was deleted, proof and all, when
				// the judgment ended, while the judge kept advertising it (second red team, F4).
				delete(n.judgeBorrows, msg.ChunkID)
				newKey := !slices.Contains(n.provs.IDs(key), n.id)
				n.provs.Add(n.providerRecord(key)) // we are now a provider
				if newKey && msg.Proof != nil {
					// ANNOUNCE A NEW PLACEMENT KEY NOW, not at the next reprovide. A reader
					// asks the few nodes closest to the key; a publish places on exactly
					// those, but a repair places on whichever candidate accepts, which may
					// sit outside them. Unannounced, a rebuilt shard is invisible: the
					// caretaker rebuilds the same position again and a judge cannot fetch it
					// as a survivor. Once per key, so a column's later stripes cost nothing.
					n.announceAll([]ports.ChunkID{ports.ChunkID(key)}, func() {})
				}
				// Debug narration: every byte-write into the store names its
				// path, so a disk census is attributable to a call site. It
				// does NOT name the sender: the line is written to disk beside
				// the chunk's placement key, and the sender of a fresh object
				// is its publisher.
				n.logf(ports.LogDebug, "chunk stored", "chunk", msg.ChunkID, "key", key, "lease", msg.Lease)
				if msg.Proof != nil {
					// Resident metadata for the hot-path sites; the full proof
					// write-throughs to the backing (persisted so a restart
					// re-announces under the right key and can still audit),
					// paged back into the cache only when served or audited.
					n.proofMeta[msg.ChunkID] = metaOf(*msg.Proof)
					if err := n.proofs.Put(msg.ChunkID, *msg.Proof); err != nil {
						n.logf(ports.LogWarn, "proof persist failed", "chunk", msg.ChunkID, "err", err)
					}
				}
				switch {
				case msg.Lease && !heldToKeep:
					n.takeLease(msg.ChunkID) // demand-driven cache copy: hold, but let it expire
				case !msg.Lease && wasLeased:
					// A real placement of a chunk this node held only as a cache copy: it is
					// now kept, not expiring.
					delete(n.leases, msg.ChunkID)
				}
				// A lease push of a chunk held to keep changes nothing about its keeping. Any
				// reader has the shard's bytes, so honouring the flag here let any reader make
				// every holder delete an object a few minutes later, with no takedown and no log
				// entry (second red team, F1, 30 Nov 2026).
			}
		}
		n.reply(from, msg, ports.Message{Kind: ports.MsgStoreChunkAck, OK: ok})
	case ports.MsgFetchChunk:
		if n.freeload || n.chunkDenied(msg.ChunkID) {
			n.reply(from, msg, ports.Message{Kind: ports.MsgFetchChunkReply, Found: false})
			return
		}
		c, err := n.store.Get(bg(), msg.ChunkID)
		if err != nil || !n.serveAllowed(from, int64(len(c.Data))) {
			n.reply(from, msg, ports.Message{Kind: ports.MsgFetchChunkReply, Found: false})
			return
		}
		n.Stats.ChunksServed++
		n.Stats.BytesServed += int64(len(c.Data))
		if n.ledger != nil {
			bytes := int64(len(c.Data))
			// Object-aware serve: a coded shard carries its object root in the
			// storage proof, so route a durability auto-skim of the serve revenue
			// into THAT object's escrow (popular data self-funds its
			// repair). Chunks with no proof-anchored root (manifest chunks, uncoded
			// files) keep the plain serve; the server's net credit is the same either
			// way, only a slice is diverted to durability.
			if m, ok := n.proofMeta[msg.ChunkID]; ok && m.Root != (ports.Hash{}) {
				n.ledger.RecordServeToObject(n.id, from, m.Root, msg.ChunkID, bytes)
			} else {
				n.ledger.RecordServe(n.id, from, msg.ChunkID, bytes)
			}
		}
		n.bumpDemand(msg.ChunkID)
		n.reply(from, msg, ports.Message{Kind: ports.MsgFetchChunkReply, Found: true, Data: c.Data})
	case ports.MsgHasChunk:
		ok, _ := n.store.Has(bg(), msg.ChunkID)
		if n.transient(msg.ChunkID) {
			// Held only for a moment: a piece this node pulled to read (answering "yes" would tell
			// any peer which object it is fetching — second red team, F3) or a survivor a repair
			// judgment borrowed (answering "yes" would make a real loss look healed to the
			// caretaker that asked). Neither is hosting.
			ok = false
		}
		if n.liar {
			_, ok = n.proofMeta[msg.ChunkID] // "of course I have it"
		}
		if n.freeload || n.chunkDenied(msg.ChunkID) {
			ok = false // it would refuse the fetch: a consume-only node, or a piece taken down
		}
		n.reply(from, msg, ports.Message{Kind: ports.MsgHasChunkReply, Found: ok})
	case ports.MsgChallenge:
		if n.chunkDenied(msg.ChunkID) {
			n.reply(from, msg, ports.Message{Kind: ports.MsgChallengeReply, Found: false})
			return
		}
		if !n.allowPorChallenge(from) {
			// DROPPED, not denied. Replying Found=false here would grade this node
			// as a prover without the bytes, so a rate limit would become a way to
			// slash an honest holder. An absent reply is not counted by the auditor
			// at all. See allowPorChallenge.
			return
		}
		n.reply(from, msg, n.answerChallenge(msg))
	case ports.MsgRepairClaim:
		n.handleRepairClaim(from, msg) // async: replies MsgRepairVote when the two legs settle (H7)
	case ports.MsgDeliveryReceipt:
		n.handleDeliveryReceipt(from, msg) // RETIRED: refused with a named reason; the session lane is MsgDeliveryOpen/Settle
	case ports.MsgRelayOpen:
		n.handleRelayOpen(from, msg) // PoD §7.3: open a paid relay session (M0 guards + S-clamp fire here)
	case ports.MsgRelayPay:
		n.handleRelayPay(from, msg) // PoD §7.3: a preimage reveal authorizes the next increment(s)
	case ports.MsgDeliveryOpen:
		n.handleDeliveryOpen(from, msg) // open a paid delivery session (anchor spent at open)
	case ports.MsgDeliveryFund:
		n.handleDeliveryFund(from, msg) // top up a session with a fresh anchor
	case ports.MsgDeliverySettle:
		n.handleDeliverySettle(from, msg) // settle a cumulative-count receipt (v3)
	case ports.MsgBondChallenge:
		n.reply(from, msg, n.answerBondChallenge(from, msg))
	case ports.MsgTokenRequest:
		n.reply(from, msg, n.answerTokenRequest(from, msg))
	case ports.MsgEndorseRequest:
		n.reply(from, msg, n.answerEndorseRequest(from, msg))
	case ports.MsgGetIssuerKey:
		n.reply(from, msg, n.answerIssuerKey())
	case ports.MsgGetDemandIssuerKeys:
		n.reply(from, msg, n.answerDemandIssuerKeys()) // serve the per-epoch key WINDOW
	case ports.MsgDemandTokenRequest:
		n.reply(from, msg, n.answerDemandTokenRequest(from, msg)) // blind-sign under key_current
	case ports.MsgGetCanonicalIssuers:
		n.reply(from, msg, n.answerCanonicalIssuers())
	case ports.MsgCheckReachability:
		// A peer wants to know if it is publicly reachable. Answering means
		// dialing it back at its advertised address: if the reply lands, the
		// dial succeeded, which is itself the proof. We echo the nonce so the
		// asker can match the answer to its outstanding check.
		n.send(from, ports.Message{Kind: ports.MsgReachabilityReply, Nonce: msg.Nonce})
	case ports.MsgReachabilityReply:
		// A helper reached us back — we are reachable. Resolve the probe;
		// the timeout handles the silent (NATed) case.
		if p, ok := n.reachProbes[msg.Nonce]; ok {
			delete(n.reachProbes, msg.Nonce)
			p.cancel()
			p.done(true)
		}
	}
}

func (n *Node) reply(to ports.NodeID, req ports.Message, resp ports.Message) {
	resp.RID = req.RID
	n.send(to, resp)
}

func (n *Node) closestExcluding(target ports.Hash, exclude ports.NodeID) []ports.NodeID {
	out := make([]ports.NodeID, 0, n.cfg.K)
	for _, id := range n.table.Closest(target, n.cfg.K+1) {
		if id != exclude {
			out = append(out, id)
			if len(out) == n.cfg.K {
				break
			}
		}
	}
	return out
}

// Bootstrap introduces the node to the network via seed peers, then
// looks up its own ID — the standard Kademlia join, which populates the
// buckets closest to self (the ones that matter most).
func (n *Node) Bootstrap(seeds []ports.NodeID, done func()) {
	if len(seeds) > 0 {
		n.bootstrapSeeds = seeds // remember for empty-table re-bootstrap
	}
	for _, s := range seeds {
		n.observeSeed(s)
	}
	n.IterativeFindNode(n.id, func([]ports.NodeID) { done() })
}

// IterativeFindNode drives the pure dht.Lookup over the wire and calls
// done with the k closest live nodes to target.
func (n *Node) IterativeFindNode(target ports.Hash, done func([]ports.NodeID)) {
	n.newWalk(ports.MsgFindNode, target, nil, done).step()
}

// walk drives one dht.Lookup over the transport. finished guards
// against late replies re-entering a completed walk (every callback may
// fire after the walk has already converged or been aborted).
type walk struct {
	n           *Node
	l           *dht.Lookup
	kind        ports.MsgKind
	target      ports.Hash
	onProviders func([]ports.ProviderRecord) bool // optional; true = stop the walk
	done        func([]ports.NodeID)              // fires at most once
	finished    bool
}

func (n *Node) newWalk(kind ports.MsgKind, target ports.Hash,
	onProviders func([]ports.ProviderRecord) bool, done func([]ports.NodeID)) *walk {
	return &walk{
		n:           n,
		l:           dht.NewLookup(target, n.cfg.K, n.cfg.Alpha, n.table.Closest(target, n.cfg.K)),
		kind:        kind,
		target:      target,
		onProviders: onProviders,
		done:        done,
	}
}

func (w *walk) step() {
	if w.finished {
		return
	}
	now := w.n.clock.Now()
	for {
		if w.l.Done() {
			w.finished = true
			result := w.l.Result()
			// Trampoline the terminal callback through the event loop instead of
			// firing it inline. A walk that converges SYNCHRONOUSLY — every
			// candidate dead/cooled, or the node alone — otherwise runs done on the
			// same stack that entered step; when done re-enters another walk
			// (announceAll's per-key IterativeFindNode; the
			// resolveProviders⇄probeShard⇄sweepProviders repair cycle) the frames
			// pile up O(keys) deep and overflow the goroutine stack over a large
			// held set (flixz load test: 193K keys → fatal error: stack overflow →
			// watchdog kill, blocking publish of the two largest films). Deferring
			// done bounds stack depth to O(1) across keys regardless of
			// sync-vs-async completion. AfterFunc(0) posts to the loop (walltime
			// marshals onto it, sim enqueues) — B2-safe, one extra tick per walk
			// (negligible for background repair/announce).
			w.n.clock.AfterFunc(0, func() { w.done(result) })
			return
		}
		queries := w.l.NextQueries()
		if len(queries) == 0 {
			return // at alpha in-flight; the outstanding callbacks will re-step
		}
		dispatched := 0
		for _, peer := range queries {
			peer := peer
			// Skip a peer we recently failed to reach. Dialing a dead routing
			// entry costs a full RequestTimeout, and a repair sweep walking many
			// keys drowns in these stale dials before it can probe a single shard
			// — the churn dial-storm: the caretaker never finishes a sweep, never
			// sees the loss, never repairs. Fail it in the lookup without the dial
			// (mirrors the fetch/probe negative cache); a later walk past
			// its cooldown re-queries it in case it recovered.
			if w.n.corpseGated(peer, now) {
				w.n.Stats.HolderDialsSkipped++
				w.l.OnFailure(peer)
				continue
			}
			dispatched++
			w.n.request(peer, ports.Message{Kind: w.kind, Target: w.target}, func(resp ports.Message, err error) {
				if w.finished {
					return
				}
				if err != nil {
					w.l.OnFailure(peer)
				} else {
					w.l.OnReply(peer, resp.Nodes)
					for _, id := range resp.Nodes {
						// Reply-learned, never contacted: UNVERIFIED, charged to the
						// replier's group until it answers a query itself.
						w.n.table.ObserveIntroduced(id, peer)
					}
					if w.onProviders != nil && len(resp.ProviderRecs) > 0 && w.onProviders(resp.ProviderRecs) {
						w.finished = true // caller has what it needs
						return
					}
				}
				w.step()
			})
		}
		if dispatched > 0 {
			return // real requests in flight; their callbacks drive the walk
		}
		// Every candidate this round was cooled down — loop to advance the
		// lookup
	}
}

// boundRoot returns the root a held chunk is bound to: its first accepted proof's. The resident
// index (proofMeta) answers once loaded. Until then, after a restart, it misses, so for a chunk
// already in the store the persisted proof is read instead. Without this, a re-push under another
// root that arrived before the reload finished re-labelled the shard durably — F2's fix, bypassed
// by a restart (third red team, R3-4). A chunk not yet stored has no binding, and pays no read.
func (n *Node) boundRoot(id ports.ChunkID) (ports.Hash, bool) {
	if m, ok := n.proofMeta[id]; ok {
		return m.Root, true
	}
	if held, _ := n.store.Has(bg(), id); !held {
		return ports.Hash{}, false
	}
	if p, ok, err := n.proofs.Get(id); err == nil && ok {
		return p.Root, true
	}
	return ports.Hash{}, false
}

// onUndeliverable ends the attempt a dropped frame carried, at once. The transport calls it when
// the peer's own port refused every connection (ports.Undeliverable). The request then goes on to
// its next attempt after the backoff instead of waiting out the timeout: a node restarting with
// peers.json entries for peers that are down spent about 20 s waiting out timeouts before it
// bootstrapped. Once the ladder is spent the request fails, the peer is not dialled again for
// RefusedCooldown, and it leaves the routing table as a peer that timed out does. A frame that
// was not one of this node's pending requests (a reply, say) changes nothing.
func (n *Node) onUndeliverable(u ports.Undeliverable) {
	p, ok := n.pending[u.RID]
	if !ok || p.to != u.To || p.kind != u.Kind {
		// THE LATE REPORT. A dial to a host that is gone takes its whole connect budget (2 s) to
		// fail, and a request's attempt timeout is about as long, so the timeout usually ends the
		// attempt first and the transport's report arrives for a request no longer pending. It
		// was dropped, and every later attempt and request dialled the same dead address again:
		// a fresh fetch after 6 of 16 holders left spent 40-55 s re-dialling them (51 failed
		// dials to 6 addresses), past the durability gate's deadline. The failed dial is
		// evidence about the peer, not about one request, so it cools the peer as a live
		// request's would. Only a request this node sent counts: a reply that could not be
		// delivered still changes nothing.
		if e, sent := n.expiredReqs[u.RID]; sent && e.to == u.To && e.kind == u.Kind {
			delete(n.expiredReqs, u.RID)
			if n.onlyWayIn(u.To) {
				return // its ladder goes on (onlyWayIn)
			}
			n.coolUnreachable(u.To, u.Kind)
			n.logf(ports.LogDebug, "late dial failure: peer cooled", "to", u.To, "kind", u.Kind, "err", u.Err)
		}
		return
	}
	p.cancel()
	delete(n.pending, u.RID)
	n.Stats.Undeliverable++
	// A refused port is final for a peer that is down and passing for one that is starting: its
	// process has not bound the port yet. So the refusal ends this attempt at once, and the
	// request goes on to its next one after the backoff, as a timeout would, without waiting out
	// the timeout. A peer that is down still fails within the backoffs (about 1.75 s on the
	// daemon's ladder, not the timeout ladder's 10 s or more); a peer that is starting is reached.
	// The cross-NAT restart drill needs this: after a whole-swarm restart a node came up before
	// its relay was listening, and its bootstrap and its reprovide to the relay were refused.
	// A timed-out dial to a peer's only address is not retried: unlike a refusal (which a peer
	// still starting gives), it says the host is not there, and a retry would wait out the same
	// silence. A fetch that re-dialled each departed holder this way spent most of 55 s on them.
	// The one exception is the only way in (onlyWayIn).
	if p.retry != nil && (!errors.Is(u.Err, ports.ErrDialTimedOut) || n.onlyWayIn(u.To)) && p.retry() {
		n.logf(ports.LogDebug, "request retry after a failed dial", "to", u.To, "kind", u.Kind, "err", u.Err)
		return
	}
	n.coolUnreachable(u.To, u.Kind)
	n.logf(ports.LogDebug, "request failed at once: no path to the peer", "to", u.To, "kind", u.Kind, "err", u.Err)
	p.cb(ports.Message{}, fmt.Errorf("%w (to %s): %v", ErrPeerUnreachable, u.To, u.Err))
}

// onlyWayIn says that id is a configured seed and the one peer in the routing table. A timed-out
// dial usually means the host is gone, and giving up on it at once costs nothing while other peers
// remain. Giving up on the only one ends everything this node could do, and a dial times out for a
// lost packet as well, so requests to it keep their whole ladder. When the ladder is spent the peer
// leaves the table, and is then treated as any other.
func (n *Node) onlyWayIn(id ports.NodeID) bool {
	if !slices.Contains(n.bootstrapSeeds, id) {
		return false
	}
	peers := n.table.Closest(id, 2)
	return len(peers) == 1 && peers[0] == id
}

// expiredReq is a request that ended by timeout: whom it went to and what it asked.
type expiredReq struct {
	to   ports.NodeID
	kind ports.MsgKind
}

// rememberExpired records a timed-out request so a late dial failure can be matched to it.
func (n *Node) rememberExpired(rid uint64, to ports.NodeID, kind ports.MsgKind) {
	if len(n.expiredReqs) >= maxDeadHolders {
		clear(n.expiredReqs)
	}
	n.expiredReqs[rid] = expiredReq{to: to, kind: kind}
}

// coolUnreachable is what a failed dial proves about a peer: it is not dialled again for
// RefusedCooldown (requests to it fail at once), and, unless it is a configured static peer or
// the request was a bond challenge, it leaves the routing table as a peer that timed out does.
func (n *Node) coolUnreachable(to ports.NodeID, kind ports.MsgKind) {
	now := n.clock.Now()
	if n.cfg.RefusedCooldown > 0 {
		if len(n.refusedUntil) >= maxDeadHolders {
			for id, until := range n.refusedUntil {
				if now >= until {
					delete(n.refusedUntil, id)
				}
			}
		}
		n.refusedUntil[to] = now.Add(n.cfg.RefusedCooldown)
	}
	if kind != ports.MsgBondChallenge && !n.staticPeers[to] {
		n.table.Remove(to)
		delete(n.reachable, to)
	}
}
