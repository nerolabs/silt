// Package ports holds every interface that crosses a component boundary,
// plus the primitive types those interfaces share. Core packages and
// adapters both import ports; nothing in ports imports either of them.
package ports

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// Hash is a SHA-256 digest. It doubles as a chunk's identity: content
// addressing means the name of a chunk IS its hash, so verification is
// intrinsic and no host ever has to be trusted.
type Hash [sha256.Size]byte

// ChunkID names a stored chunk. It is always the SHA-256 of the chunk's
// bytes (ciphertext for data chunks, plain bytes for manifest chunks).
type ChunkID = Hash

func (h Hash) String() string { return hex.EncodeToString(h[:]) }

// ParseHash decodes the hex form produced by Hash.String.
func ParseHash(s string) (Hash, error) {
	var h Hash
	b, err := hex.DecodeString(s)
	if err != nil {
		return h, fmt.Errorf("parse hash: %w", err)
	}
	if len(b) != len(h) {
		return h, fmt.Errorf("parse hash: got %d bytes, want %d", len(b), len(h))
	}
	copy(h[:], b)
	return h, nil
}

// HashBytes is the one hashing rule used everywhere.
func HashBytes(b []byte) Hash { return sha256.Sum256(b) }

// Chunk is a blob plus the ID it must hash to.
type Chunk struct {
	ID   ChunkID
	Data []byte
}

// NewChunk builds a chunk whose ID is derived from its data.
func NewChunk(data []byte) Chunk {
	return Chunk{ID: HashBytes(data), Data: data}
}

// Verify reports whether Data actually hashes to ID. Every component that
// receives a chunk from anywhere — a store, a peer, a file — must call
// this before using it. A node that trusts is a bug.
func (c Chunk) Verify() bool { return HashBytes(c.Data) == c.ID }

var (
	ErrNotFound           = errors.New("chunk not found")
	ErrCorrupt            = errors.New("chunk data does not match its ID")
	ErrDupPublish         = errors.New("root already published with different entry")
	ErrNoSuchEntry        = errors.New("root not in registry")
	ErrInsufficientCredit = errors.New("insufficient credit to publish")
	ErrPublisherRequired  = errors.New("gated registry requires a publisher identity")
	// ErrEntryRefused wraps a validator's refusal of an entry it checked (a bad token, an
	// unknown issuer, a malformed entry): a refusal with a reason, not unavailability.
	ErrEntryRefused = errors.New("entry refused")
	// ErrEntryRetryLater means a validator could not check the entry yet (a token signer's
	// issuer key it does not hold, say): not a refusal, and the same entry may succeed on retry.
	ErrEntryRetryLater = errors.New("this validator can't take the entry yet; retry")
	ErrStoreFull       = errors.New("store capacity exhausted")
)

// ChunkStore is anywhere chunks can live: an in-memory map, a directory
// tree, eventually a remote peer's disk.
type ChunkStore interface {
	// Put stores c. Implementations must reject chunks that fail Verify.
	Put(ctx context.Context, c Chunk) error
	// Get returns the chunk, re-verified against id.
	Get(ctx context.Context, id ChunkID) (Chunk, error)
	Has(ctx context.Context, id ChunkID) (bool, error)
	List(ctx context.Context) ([]ChunkID, error)
	// Delete exists for capacity eviction (and for sim scenarios that
	// destroy shards on purpose).
	Delete(ctx context.Context, id ChunkID) error
}

// CapacityReporter is implemented by stores with a fixed pledge
// ("silt daemon -capacity 2G"). Nodes whose store reports capacity
// piggyback it on every message, which is how the network learns its
// own total size.
type CapacityReporter interface {
	Capacity() (used, total int64)
}

// ProofStore persists the StorageProof that arrived with each hosted chunk.
// Provider records live only in peers' memories (they die with a process), so
// a restarting daemon must re-announce everything it holds — but a coded
// shard is announced under its COLUMN key hash(root‖column), which it can only
// compute from that shard's proof. Keeping proofs in memory meant a restart
// re-announced coded shards under the wrong key, leaving a disk full of
// content undiscoverable. Persisting them alongside the chunks lets the
// re-announce reconstruct the right keys — and lets the node still answer
// storage-audit challenges after a restart. A nil ProofStore means
// no persistence (memory-only, fine for sims and ephemeral clients).
// ProofMeta is the part of a StorageProof a node keeps resident for every proof it holds.
type ProofMeta struct {
	Root                 Hash
	Index, Total, Column int
	Unreadable           bool // a proof is stored, and could not be read: the other fields are empty
}

// ErrNoMetaIndex reports that a store has no complete proof-metadata index yet.
var ErrNoMetaIndex = errors.New("no proof metadata index")

// ProofMetaIndex is an optional ProofStore extension that returns every proof's metadata in
// one read. Without it a node rebuilds its resident index after a restart by reading every
// proof file — one random read per proof, which on a disk-bound host took 75 minutes over
// 140k proofs and slowed every request meanwhile. Metas returns ErrNoMetaIndex until
// WriteMetaIndex has recorded a complete picture once; after that the store keeps it current.
type ProofMetaIndex interface {
	Metas() (map[ChunkID]ProofMeta, error)
	WriteMetaIndex(map[ChunkID]ProofMeta) error
}

type ProofStore interface {
	Put(id ChunkID, p StorageProof) error
	// Get returns one proof by id; ok is false if none is stored. This is the
	// per-id read the bounded proof cache pages on a miss, so a daemon holds
	// only its HOT proofs resident instead of the whole store (the OOM fix).
	Get(id ChunkID) (StorageProof, bool, error)
	// Keys returns every stored chunk id, for repopulating resident proof
	// METADATA on startup one proof at a time (bounded RAM) instead of loading
	// the whole store into a map. Order is unspecified.
	Keys() ([]ChunkID, error)
	// Load returns every persisted proof at once. Retained for compatibility and
	// tests; the node reloads via Keys+Get to bound startup RAM.
	Load() (map[ChunkID]StorageProof, error)
	Delete(id ChunkID) error
}

// PlotStore persists a node's identity-bound storage-bond plot (core/bond) —
// the large space-time dataset behind its consensus standing. Plotting is
// deliberately expensive (that is the Sybil cost), so a restart must RELOAD
// the plot and re-verify it against its committed root (B7: persisted state is
// re-verified, not trusted) rather than re-plotting from scratch. A nil
// PlotStore means memory-only — the node re-plots on every start, fine for
// sims and tests.
type PlotStore interface {
	// Save writes this identity's plot: its committed root and blocks.
	Save(id NodeID, root Hash, blocks [][]byte) error
	// Load returns the persisted root and blocks; ok is false if none exists.
	Load(id NodeID) (root Hash, blocks [][]byte, ok bool, err error)
}

// PlotBlocks is random access to one plot's fixed-width blocks. Blocks are
// addressed by index and are all the same size, so a file-backed store is a
// fixed-stride seek — no index and no codec.
//
// It is the face a plot store offers when the plot must NOT be held in memory. A
// plot is large by design, and holding every block resident makes the largest bond
// an operator can post a function of its MEMORY rather than of the disk it
// actually bought. That caps how much standing the smallest machines can hold and
// concentrates consensus weight on larger ones — a re-centralization through a
// resource bound rather than through anyone's decision. Producing a plot is cheap
// in CPU and expensive only in residency, and answering a challenge reads a
// handful of blocks, so the plot belongs on disk and is read back sparsely.
type PlotBlocks interface {
	// ReadBlock fills into with block i. into is the store's block size.
	ReadBlock(i int, into []byte) error
	// WriteBlock stores block i.
	WriteBlock(i int, b []byte) error
}

// PlotBlockStore is a PlotStore that can also hand out random access to a plot's
// blocks, so a plot can be sealed to disk and answered from disk instead of being
// held in memory. A store that does not implement it keeps the resident path.
type PlotBlockStore interface {
	PlotStore
	// OpenBlocks prepares storage for an n-block plot belonging to id and returns
	// random access to it. An existing plot for id is replaced.
	OpenBlocks(id NodeID, n int) (PlotBlocks, error)
	// CommitBlocks finalizes a plot opened with OpenBlocks under its committed root.
	CommitBlocks(id NodeID, root Hash) error
	// LoadBlocks reopens a persisted plot for random access instead of reading it
	// whole. ok is false when no readable plot exists for id.
	LoadBlocks(id NodeID) (root Hash, blocks PlotBlocks, n int, ok bool, err error)
}

// Entry is what gets published to the global registry: the Merkle root
// that names a file, plus enough metadata to begin retrieval. The chunk
// IDs of the serialized manifest are included because the root alone
// tells you nothing about where to start; in the networked version these
// IDs are what you ask the DHT for.
type Entry struct {
	Root           Hash
	ManifestChunks []ChunkID
	// FileSize is the object's PADDED size: the payload room of its stored data frames
	// (pipeline.PublishedSize), which shows its size class and nothing finer. The exact
	// plaintext length is sealed inside the manifest. Nothing in consensus reads it.
	FileSize int64
	// Publisher identifies who pays the publish fee when the registry
	// is credit-gated. Zero in ungated (local CLI) use.
	Publisher NodeID
	// Token, when present, is a quorum-issued publish credential that
	// authorizes this entry WITHOUT a durable Publisher identity — the fix
	// for the on-chain authorship leak (F1). The chain verifies it and
	// rejects a reused serial (double-spend). Verification/issuance live in
	// core/publishtoken and core/blindtoken; this is just the wire shape.
	Token *PublishToken `cbor:",omitempty"`
	// Endorsements, on a closed-publishing network (one whose genesis pins its token issuers'
	// keys), are exactly k of the named issuers' hybrid signatures over this entry, sorted by
	// issuer ID: one stolen issuer key, or a forged token, mints nothing. Empty everywhere else,
	// and then encoded exactly as before. The chain checks them (core/chain endorse.go).
	Endorsements []Endorsement `cbor:",omitempty"`
}

// Endorsement is one token issuer's hybrid signature over a publish entry: IssuerID is the
// SHA-256 of HybridPub, so the genesis's pinned issuer ID pins the key.
type Endorsement struct {
	IssuerID  NodeID
	HybridPub []byte
	Sig       []byte
}

// TokenSig is one validator's blind signature on a publish token's serial.
type TokenSig struct {
	Validator NodeID
	Sig       []byte
}

// PublishToken is a publisher-unlinkable publish credential: a random serial
// blind-signed by a quorum of distinct validators. It carries no durable
// identity, so an observer cannot map a reputation key to the roots it published.
type PublishToken struct {
	Serial []byte
	Sigs   []TokenSig
}

// PublishCredit is a prepaid, blind-signed publish credit (M0 privacy D3 / F4):
// a random serial an issuer blind-signed at BULK MINT time (fee charged then).
// Spending it later buys a publish-token signature from that same issuer WITHOUT
// a per-publish fee debit — severing the ledger-level link from the durable
// standing key to a specific publish. The issuer blind-signed the serial, so it
// cannot tie the revealed credit back to the mint session; a spent-set stops
// double-spends (online Chaumian e-cash).
type PublishCredit struct {
	Serial []byte
	Sig    []byte
	// Epoch is the credit epoch signed into the credit with its serial; the issuer
	// accepts the credit only while that epoch is within its spending window.
	Epoch uint64 `cbor:",omitempty"`
}

// Registry is the append-only log of published roots. v1 is a single
// honest in-process instance; the interface is the seam where a
// chain-backed implementation would slot in later.
type Registry interface {
	Publish(ctx context.Context, e Entry) error
	Lookup(ctx context.Context, root Hash) (Entry, bool, error)
	All(ctx context.Context) ([]Entry, error)
}

// AsyncRegistry is an OPTIONAL Registry capability: a lookup that runs
// off the caller's thread and calls done from an arbitrary goroutine. A
// network-backed registry (httpregistry) implements it so a chainless node's
// event loop never blocks an HTTP round-trip inside a core sweep; in-memory
// registries need not bother (their sync Lookup is nanoseconds, and core's
// fallback wraps it). The CALLER owns marshalling done back onto its loop.
type AsyncRegistry interface {
	LookupAsync(ctx context.Context, root Hash, done func(Entry, bool, error))
}

// EpochSource is the ONE clock a credit ledger reads its consensus epoch from
// (rule): injected once at construction, never passed per call. The
// production source is the node's chain epoch — the same function that prunes
// the demand keyset, drives the receipt bank and verifies relay anchors, so the
// guard's expiry predicate and the keyset's validity window are two predicates
// on one clock. A nil source reads as 0, the value a chain-less node produces.
// The finalized-head epoch, a wall clock and any caller-supplied value are not
// admissible sources (the research refutes each).
type EpochSource interface{ Epoch() uint64 }

// MonotonicNanos returns nanoseconds elapsed on a source that CANNOT be stepped by an
// operator, an NTP correction or a container clock — Go's monotonic reading, which
// `time.Since` uses and which `time.Time.UnixNano` discards. It is a func rather than
// an interface because there is exactly one method and the adapter is a closure over a
// process-start instant (`cmd/silt`); core and ports may not import `time`
// (internal/depcheck), so the reading has to arrive injected.
//
// The ONE thing it is for: a quantity INDEPENDENT of the ports.Clock, so that a
// step in the wall clock shows up as a divergence between the two instead of cancelling
// out of a comparison taken twice from the same reading. The origin is whatever instant
// the consumer first calls it at; only differences are meaningful.
type MonotonicNanos func() int64

// CreditLedger is the future proof-of-retrieval seam: nodes earn credit
// for serving chunks and spend it on registry publishes. v1 accounting
// is naive and trusting; the interface is what a cryptographically
// audited version would also implement.
type CreditLedger interface {
	// RecordServe credits server for delivering bytes of chunk id to
	// requester.
	RecordServe(server, requester NodeID, id ChunkID, bytes int64)
	// RecordServeToObject is the object-aware serve (H7): like RecordServe, it
	// credits the server for delivering bytes of chunk id, but it diverts a
	// protocol-fixed auto-skim of that revenue into object root's durability
	// escrow, so popular data self-funds its own repair. Returns the credits
	// skimmed. Standing is untouched — serving funds the balance economy only.
	RecordServeToObject(server, requester NodeID, root Hash, id ChunkID, bytes int64) int64
	// RedeemRelayCredit settles a PayWord relay chain at session close (PoD §7.3). pays min(chainValue, budget) into the RELAY's
	// balance only, where budget is the Σ face of the anchors SpendRelayAnchors recorded for this session (relay-issued,
	// blind-signed, spent once on this ledger); an unanchored session has budget 0 and pays 0. Never touches the fetcher's account
	// and never standing (the γ→1/N firewall). Δ Σ_L = settled − Σ face ≤ 0.
	RedeemRelayCredit(relay, fetcher NodeID, chainValue, budget int64) int64
	// SpendRelayAnchors records k VERIFIED relay prepayment anchors as spent
	// on this ledger, all-or-nothing, and returns their summed face (k × Fee)
	// — the session budget RedeemRelayCredit may settle up to (settled ≤ Σ
	// face of spent anchors). The caller (core/node OpenRelaySession) verified
	// each anchor under the relay's OWN committed key before calling; the
	// ledger verifies nothing and guards everything: an anchor already spent,
	// a batch that would overfill the bounded (epoch, serial) guard, an
	// attached but unloaded durable store, or a store that cannot append all
	// refuse with the named reason and record NOTHING (a refused open must not
	// burn anchor 1 because anchor 2 was spent). The guard's expiry window
	// equals the relay keyset's because both read the same clock: the ledger's
	// EpochSource is the node's chain epoch, the value the keyset was pruned
	// with.
	SpendRelayAnchors(anchors []RelayAnchor) (face int64, reason string)
	// RecordAudit settles a storage challenge: a passed audit earns the
	// prover a reward, a failed one costs a slash.
	RecordAudit(prover NodeID, id ChunkID, passed bool)
	// RecordBondChallenge settles a storage-BOND challenge: the prover
	// answered (or failed) a random challenge on its identity-bound bond
	// of provenBytes, rooted at root. This is the Sybil-cost input to
	// reputation — standing that must be backed by real, challenged, held
	// storage, not self-reported serving. root binds the standing to a
	// specific plot: a root credits at most one identity, so a colluding
	// operator cannot amortise one plot across many identities. tick is a
	// monotonic clock for staleness.
	RecordBondChallenge(prover NodeID, root Hash, provenBytes int64, passed bool, tick uint64)
	// DecayStale retires bonded standing not re-proven within maxAge of
	// now, so consensus standing must be sustained by ongoing challenges.
	DecayStale(now, maxAge uint64)
	// SlashEquivocation records a PROVEN consensus double-sign (a validator
	// signed two different blocks at the same height; see chain.Equivocation),
	// burying the culprit's standing so it can no longer influence consensus.
	SlashEquivocation(id NodeID)
	// SlashFalseRepair records a PROVEN false repair claim against a caretaker
	// (H7 slice-2): the claimed rebuilt shard failed the public correctness
	// recompute, which is self-attributing (anyone can rerun it), so the
	// claimant's standing is docked. Like every slash it can only ever LOWER
	// standing, never mint it — see the Invariant-A guard.
	SlashFalseRepair(id NodeID)
	// FundEscrow moves amount credits from funder's balance into object root's
	// durability reserve — a publisher prepaying a repair budget (H7). It is a
	// BALANCE-economy move only; it never touches standing.
	FundEscrow(root Hash, funder NodeID, amount int64) error
	// PayBounty releases up to amount credits from object root's durability
	// reserve to a repairer's balance, returning the credits actually paid. The
	// caller must invoke it only on a verified proof-of-repair transcript.
	PayBounty(root Hash, repairer NodeID, amount int64) int64
	// EscrowBalance is the credit currently available to pay repair bounties for
	// object root — its remaining funded horizon. Reading it moves nothing.
	EscrowBalance(root Hash) int64
	// DurabilitySnapshot reports object root's durability accounting at this
	// instant (reserve, lifetime funded/paid, and repair count) — the raw
	// material the finite-but-renewable instruments (cost-per-repair, funded
	// horizon, instrument g) are computed from. Reading it moves nothing.
	DurabilitySnapshot(root Hash) DurabilitySnapshot
	// Reputation is a node's current consensus standing — the same number the
	// chain gates proposals and attestations on. Read so a validator can
	// narrate standing accrual/decay in the field (acceptance F7).
	Reputation(n NodeID) int64
	Balance(n NodeID) int64
	CanPublish(n NodeID) bool
	// ChargePublish deducts the publish fee, or returns
	// ErrInsufficientCredit without side effects.
	ChargePublish(n NodeID) error
}

// DurabilitySnapshot is object root's durability accounting at one instant — the
// observable state the finite-but-renewable contract is measured against.
// It is pure data; the economic instruments that read it (cost-per-repair, funded
// horizon, and instrument g — the credit-cost trend that decides whether "perpetual"
// is earned) live in core/credit and take snapshots taken over time.
type DurabilitySnapshot struct {
	Balance int64 // credits available now to pay repair bounties (the reserve)
	Funded  int64 // lifetime credits deposited: prepay + serve auto-skim (= FundedPrepay + FundedSkim)
	// The two legs of Funded (detector). The wash loop's recoverable money is
	// the SKIM, not the prepay, so "escrow recovered by self-repair" has no
	// denominator without this split. A reversal claws back FundedSkim only.
	FundedPrepay int64 // deposited by an operator through FundEscrow
	FundedSkim   int64 // routed in by the serve auto-skim
	Paid         int64 // lifetime bounties paid out of the reserve
	Repairs      int64 // count of bounty payments (shard-repairs the reserve funded)
}

// SignMark is a validator's monotonic last-signed watermark: the height,
// round, phase and block hash of the most recent consensus signature this
// identity released — committed or not. A signature is FINAL for that identity
// *within its (height, round, phase)*: signing a different block there is the
// double-sign the slash rule treats as proven malice (round-scoped per the
// research — Tendermint's persisted priv_validator_state, whose schema is
// (height, round, step); the height-only form wedged a contested height
// permanently). Round 0 is the legacy era-1 mark (a bare-hash
// signature); marks persisted before rounds load as that.
type SignMark struct {
	Height uint64
	Round  uint64
	Phase  uint8 // chain.PhaseLegacy / PhasePrepare / PhasePrecommit
	Hash   Hash
	// LockQC is the CBOR-encoded prepare-QC justifying a precommit-phase
	// mark. Empty for prepare/legacy marks.
	LockQC []byte
}

// SignMarkStore persists the watermark durably. Save MUST make the mark
// durable (fsync) before returning: the mark is written BEFORE a signature is
// released to the wire, so a crash between the two leaves an unused mark
// (safe — the node refuses to re-sign that height with different content),
// never a wire signature without a mark (which a restart would let the node
// contradict, manufacturing an honest double-sign — the crash variant).
type SignMarkStore interface {
	Load() (SignMark, bool, error) // ok=false: no mark persisted yet
	Save(SignMark) error
}

// ServeDay is a node's daily serve reservation: the UTC day number (whole days since the Unix
// epoch) and the bytes reserved against that day's -serve-daily ceiling. Reserved is always at
// least what the node served that day.
type ServeDay struct {
	Day      int64
	Reserved int64
}

// ServeDayStore persists the reservation so the daily ceiling survives a restart. Save must make
// it durable before returning: the node saves a larger reservation BEFORE it serves past the old
// one, so a crash leaves at most an unused reservation, never served bytes the store did not count.
type ServeDayStore interface {
	Load() (ServeDay, bool, error) // ok=false: nothing persisted yet
	Save(ServeDay) error
}

// EpochRecordStore keeps the epoch-handoff records a node builds at each mature epoch boundary:
// the boundary block, its certificate, and the frozen set it commits, with proofs. A light client
// walks them from the genesis to the current validator set (core/node/epochrecords.go). Records
// are opaque bytes here; they are verified by the client, never trusted by the store.
type EpochRecordStore interface {
	PutEpochRecord(height uint64, rec []byte) error
	EpochRecords() (map[uint64][]byte, error)
}

// PaidSerial is one entry of the cross-server double-redeem guard: a demand token
// that has already funded one conserved delivery payout on a ledger, the server that
// collected it, and the token's ISSUE EPOCH — the expiry key eviction is allowed to
// act on. (Epoch, Serial) identifies the TOKEN; the serial alone does not, because
// the withdrawer picks both.
type PaidSerial struct {
	Serial []byte
	Server NodeID
	Epoch  uint64
	// Relay marks the population the entry belongs to: true = a relay prepayment
	// anchor, false = a delivery anchor. OBSERVABILITY ONLY — no accounting
	// rule reads it; the guard treats both populations identically. It is persisted
	// because a restart otherwise rebuilds every entry as delivery and the per-lane
	// live counts conflate the two populations. A bool
	// and not a lane code: there are exactly two populations, so there is no byte
	// value a store can hand back that this cannot interpret.
	Relay bool
}

// RelayAnchor is one relay prepayment anchor as the ledger guards it: the (issue
// epoch, serial) pair the anchor's blind signature was made over. The
// signature itself never reaches the ledger — the node verified it under the relay's
// committed key_E; the ledger records the token as spent so it can fund exactly one
// session, and expires the record with the same window the keyset expires the key.
type RelayAnchor struct {
	Epoch  uint64
	Serial []byte
}

// PaidSerialStore persists the guard durably, so a RESTART is not an eviction.
//
// WHY IT EXISTS. The guard's soundness argument is "evicted ⇒ expired ⇒
// un-redeemable": an entry may be forgotten only once no key can verify the token it
// guards. Process memory breaks that outright — a restart forgets EVERY entry,
// in-window or not, and the identical wire receipt pays a second time (measured,
// 2026-09-03). Persisting the guard is what makes the eviction set and the expired
// set the same set across the one eviction event every node performs.
//
// DURABILITY IS ORDERED, like SignMarkStore's. Append MUST make the entry durable
// (fsync) BEFORE it returns: the ledger appends before it PAYS, so a crash between the
// two leaves a guard entry for a payout that never happened (safe — an under-pay),
// never a payout with no guard entry (which a restart would let a second server
// collect again).
//
// "Before it pays", precisely — NOT "before it moves any credit". The redeem path
// reverses the delivery's provisional self-mint (the supersede) before this append,
// and that reversal is purely subtractive, so a crash between the reversal and the
// append is again an under-pay. core/credit/delivery.go states the full ordering
// invariant.
type PaidSerialStore interface {
	// Load returns every persisted entry. An absent store is an empty slice, no error.
	Load() ([]PaidSerial, error)
	// Append durably records one entry.
	Append(PaidSerial) error
	// Compact atomically replaces the whole store with live, dropping the entries an
	// expiry sweep removed. Atomic: a crash mid-compact leaves the previous contents.
	//
	// THE HANDLE CLAUSE. After a Compact that returns an
	// error, the store MUST either remain appendable with Append still
	// durable-and-reachable (the log is then a superset of live, which only ever
	// over-refuses), or MUST fail every subsequent Append. It MUST NOT return nil
	// from an Append whose record a later Load cannot see. The ledger reads a
	// Compact error as benign and keeps redeeming; it refuses a payout only when
	// Append fails. An adapter that violates this clause turns a compaction failure
	// into an over-pay: the payout goes through against a guard entry the next
	// restart never restores.
	Compact([]PaidSerial) error
}
