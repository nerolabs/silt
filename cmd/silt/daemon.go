package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"flag"
	"fmt"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	_ "net/http/pprof" // registers /debug/pprof/* on http.DefaultServeMux (gated by -debug-addr)
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	rtdebug "runtime/debug"
	"runtime/pprof"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nerolabs/silt/adapters/cachestore"
	"github.com/nerolabs/silt/adapters/capstore"
	"github.com/nerolabs/silt/adapters/chainhost"
	"github.com/nerolabs/silt/adapters/chainstore"
	"github.com/nerolabs/silt/adapters/discovery"
	"github.com/nerolabs/silt/adapters/diskissuer"
	"github.com/nerolabs/silt/adapters/diskplot"
	"github.com/nerolabs/silt/adapters/diskproofs"
	"github.com/nerolabs/silt/adapters/diskstore"
	"github.com/nerolabs/silt/adapters/epochrecords"
	"github.com/nerolabs/silt/adapters/eventloop"
	"github.com/nerolabs/silt/adapters/fileregistry"
	"github.com/nerolabs/silt/adapters/guardstore"
	"github.com/nerolabs/silt/adapters/httpregistry"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/lan"
	"github.com/nerolabs/silt/adapters/linkbook"
	"github.com/nerolabs/silt/adapters/logfile"
	"github.com/nerolabs/silt/adapters/markstore"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/nodestore"
	"github.com/nerolabs/silt/adapters/proofcache"
	"github.com/nerolabs/silt/adapters/relay"
	"github.com/nerolabs/silt/adapters/servestore"
	"github.com/nerolabs/silt/adapters/tcpnet"
	"github.com/nerolabs/silt/adapters/walltime"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/demand"
	"github.com/nerolabs/silt/core/denylist"
	"github.com/nerolabs/silt/core/dht"
	"github.com/nerolabs/silt/core/genesis"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/core/relaypay"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// cmdDaemon runs a long-lived swarm node: real TCP listener, real disk store, wall clock. One daemon per swarm also hosts the
// registry (-serve-registry) — the v1 "single honest instance", now reachable over HTTP so separate processes (and machines) can
// share it. The shipped per-block packing budgets. NAMED, not inline, so the flag default and the start-up headroom gate that
// validates it read ONE value: changing the default here moves what cmd/silt
// TestShippedSlashCapFlagDefaultsAndTheRefusalText asserts, instead of leaving a test that restates a literal and stays
// green while the shipped binary refuses to start.
const (
	defaultMaxBondRegBytesPerBlock = 2 << 20
	defaultMaxEntryBytesPerBlock   = chain.DefaultEntryBytesCap
)

func cmdDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:0", "TCP listen address for swarm traffic")
	storeDir := fs.String("store", ".silt-daemon", "chunk store directory")
	bootstrap := fs.String("bootstrap", "", "comma-separated peer list: ID@HOST:PORT")
	persistentPeers := fs.String("persistent-peers", "", "comma-separated ID@HOST:PORT of a STATIC consensus/anchor peer set — address-configured up front and NEVER evicted by churn (Tendermint persistent_peers). At genesis there is no chain, so a proposer cannot DISCOVER its attesters' addresses (silt's routing table holds bare NodeIDs; addresses live in the transport layer, learned only from inbound frames/gossip) — configure the validator set here so proposer-initiated quorum can form on a fresh multi-region net (Layer 2; the durable-WAN policy §8). These are AddPeer'd at boot AND exempt from reachability eviction (§2)")
	registryURL := fs.String("registry", "", "registry ref: ID@https://host:port (key-pinned — copy the daemon's 'registry:' line verbatim; a bare http:// or unkeyed https:// is refused)")
	serveRegistry := fs.String("serve-registry", "", "host the registry at this address (persisted in the store dir)")
	writerIDsFlag := fs.String("writer-ids", "", "with -writers: comma-separated node IDs that alone may send the kinds only an operator's fixed nodes send — bond and issuer-key registration, consensus, bond audits, repair claims and votes, the credit lanes — so a compromised writer host can still publish but cannot act as a validator or move credit. List every node you run")
	serveRate := fs.String("serve-rate", "", "most bytes per second this node serves one peer (e.g. 2M); with -writers, non-writers only. Empty: no limit")
	serveIPRate := fs.String("serve-ip-rate", "", "most bytes per second this node serves all the peers connecting directly from one address (one IPv4 address or one IPv6 /64), so fresh identities from one machine share one rate; with -writers, non-writers only. Empty: twice -serve-rate when that is set, else no limit. 0: no limit")
	serveDaily := fs.String("serve-daily", "", "most bytes per UTC day this node serves in all — pieces, chain sync and witnesses (e.g. 200G); with -writers, non-writers only, so the operator's own fetchers are never cut off. Past it, fetches are answered 'not found' and chain-sync and witness requests are declined. Empty: no ceiling")
	writersFlag := fs.String("writers", "", "comma-separated addresses or CIDRs (e.g. 203.0.113.7,10.0.0.0/8) that may WRITE to this node: store a piece, get a publish token, register a bond or issuer key, submit an entry, POST to its registry. Everyone else can still join, look up, fetch, sync the chain and serve what they hold — they cannot write. Empty (the default) lets every peer write. For a network that lets anyone read but only its operator publish")
	registryRate := fs.Float64("registry-rate", 20, "requests per second the registry serves to one client IP, with a burst of twice that. Raise it when many publishers share an address (a carrier or office NAT), or for a load test whose few machines stand in for many publishers")
	idSeed := fs.Int64("id-seed", 0, "derive the identity from a seed (default: persistent keyfile) — for scripted demos")
	care := fs.String("care", "", "comma-separated care links (siltcare:...) to repair — no decryption possible or needed")
	repairInterval := fs.Duration("repair-interval", 60*time.Second, "how often a caretaker sweeps each -care'd root for lost shards (probe → reconstruct past the slack). A liveness cadence, not a security parameter — the repair-bounty legs stay structural at any setting. Lower it on a small/local swarm so repair (and the e2e proof) fires in seconds")
	capacity := fs.String("capacity", "5G", "storage pledge, e.g. 2G, 500M (matches the client's default so the node contributes measurable, countable storage; \"\" = unlimited but doesn't count toward network storage)")
	freeload := fs.Bool("freeload", false, "role separation: serve the registry/relay/routing role but REFUSE to store or serve content — for public-infrastructure operators who run a rendezvous registry without being conscripted into hosting arbitrary content. The node still carries DHT routing; it just holds and serves no chunks")
	serveContent := fs.Bool("serve-content", true, "hold and serve content shards (the edge tier's core contribution, bounded by -capacity). ON by default — this is what an ordinary node does. The explicit form exists so a tier profile composes positively ('-serve-content -archive=false -validator=false' is the transient edge box) rather than as a double negative. '-serve-content=false' is the same refusal as -freeload; passing both with opposite senses is refused rather than silently resolved")
	acceptReceipts := fs.Bool("accept-delivery-receipts", false, "PoD neutral lane: BANK delivery receipts from fetchers this node served, and settle the conserved delivery credit — the fetcher's retrieval fee less the durability skim, which routes to the delivered object's repair escrow. Requires the token-issuer role (implied by -validator), because a receipt is verified against the issuer key that signed its retrieval token; the bilateral issuer==server shape is what the research's per-node settlement answer covers. Delivery credit is BALANCE ONLY and can never become consensus standing (the γ→1/N firewall) — a receipt is mintable with zero object bytes by design, and conservation, not possession, is what makes forging it unprofitable. Off by default")
	deliveryIdle := fs.Duration("delivery-idle-window", deliveryIdleDefault, "Paid delivery sessions: close a session idle for this long since its LAST settlement, measured on this node's injected clock (wall time in production; a forward clock STEP reaps every live session at once — ; a chain stall does NOT, the settle path reads no chain), and book its unsettled face remainder ONCE as a DEPOSIT returned to the fetcher when the anchor leaves the guard window (1′; nothing is burned). The window is a LIVENESS choice and the default is DERIVED, not chosen: the stamp is coarsened to window/4, so a window guarantees only 3/4 of itself since a real settlement, and 24m is the value whose guarantee (18m) dominates both the 430 s worst stall the liveness model admits ((21)) and the 1040 s stall the field produced. The 430 s figure is a CONSERVATIVE ENVELOPE adopted because a project decision instructs a window above the bound, not a mechanism the reaper is racing — the chain-stall path it was originally sized on is refuted. Below the derived floor the daemon refuses. A session is one durable fetcher's prepayment at this server (one demand-domain anchor = 50,000 credits = 12.21 GiB of delivery), spans objects, settles incrementally on cumulative-count receipts, and is topped up with fresh anchors")
	acceptRelayPayments := fs.Bool("accept-relay-payments", false, "PoD relay lane: ACCEPT sender-funded PayWord payment chains for forwarding content-blind bytes as a relay/gateway, ANCHORED (2026-09-04) to prepayment credentials this node blind-signs under its own per-epoch demand key and sells for the retrieval fee — a fetcher's durable identity buys k ≤ k_max anchors (k_max = 1 since the 2026-09-06 re-price; one anchor funds a whole 24.4 GiB session) here, a fresh ephemeral spends them at session open, and settlement pays min(paid increments, Σ face) into this node's operator BALANCE, burning the unconsumed remainder (settled ≤ Σ face, on this ledger). BUILT, NOT LIVE: an anchor verifies only under a chain-committed key (an era-4/v5 IssuerKeyReg — this node must be a bonded validator with the demand-key schedule, which this flag now turns on), so until this node COMMITS that key every session open is REFUSED with a named reason and nothing is paid. Era-4 activation is not the blocker it once was: -era4-activation-height defaults to 1, so v5 is live from height 1 and the missing piece is the commitment, not the era. What holds throughout: a fetcher commits a chain root once under a FRESH EPHEMERAL identity (M0 guard (i): the credential is blind, so the burn cannot be linked to the session) and reveals one preimage per forwarded increment; this node verifies each with one SHA-256 under a per-session walk budget; a fresh identity and chain are required PER SESSION (M0 guard (ii)); nothing here ever touches standing (the γ→1/N firewall). UNFIT FOR THE EDGE TIER, and off by default at EVERY tier ((1)): settlement is all-or-nothing at session CLOSE, and sweepRelaySeen drops a session at admitEpoch+2 UNSETTLED, so an over-running session forfeits 100 % of the credit it earned while the fetcher's face was already spent at open (driven: 8 increments forwarded, paid 0). A session lives 9-16 blocks = 413-734 s at the measured T_b, so clearing one 24.41 GiB face inside it needs 286-508 Mbit/s SUSTAINED on a single session; at a 100 Mbit/s uplink a session moves 4.81 of 24.41 GiB and is paid NOTHING. Enable this only if your uplink clears that ratio -- a pony or horse that turns it on is doing the work and collecting zero. The all-or-nothing settlement is tracked as design debt (a periodic relay sweep, or incremental settlement); until it lands this lane is horse-and-above by construction. Built, sim-proven, never exercised on a real network")
	archive := fs.Bool("archive", false, "ARCHIVAL tier: retain every block's heavy space-time bond proof to genesis instead of shedding it below the rolling retention horizon, so this node can serve the deep history a pruning swarm has already dropped (what a node stranded past the prune horizon needs — 's true-loss residual, ErrNeedCheckpoint). RETENTION ONLY, never validity: an archival node validates by exactly the same rules as a pruning one, so the tiers cannot fork against each other. Costs O(all history) resident payload — build-immutable #8 forbids it on the 1 vCPU / 2 GB box, which is the whole reason the tier model exists. Off by default")
	registryOnly := fs.Bool("registry-only", false, "the LEANEST public-registry role: serve a file-backed registry over HTTPS and construct NO storage node at all — no DHT, chunk store, chain, or caretaker. Unlike -freeload (a full routing node that refuses to host content), this builds nothing but the registry server, so a public-infrastructure operator runs a rendezvous registry at minimal cost. Needs -serve-registry <addr>")
	// Empty default is deliberate: no built-in seed domain (neutral infra,
	// community-run) — see the discovery package doc (Part A).
	dnsSeed := fs.String("dns-seed", "", "domain whose TXT records list bootstrap peers")
	mdns := fs.Bool("mdns", true, "announce and discover peers on the local network (LAN multicast); needs a non-loopback -listen")
	denylistPath := fs.String("denylist", "", "operator takedown list: a file of denied root hashes to refuse to store/serve (you choose which lists to honor)")
	honorCuratorsFlag := fs.String("honor-curators", "", "comma-separated curator IDs whose on-chain takedowns this node honours (drops and refuses the roots they list); \"self\" names this node. Anyone can be a curator, and each takedown names its curator and pays a fee, so following one is a choice of whose judgment to trust. Default: none — following the chain imposes no one's takedowns. The operator-local -denylist is always honoured")
	honorRevocations := fs.Bool("honor-chain-revocations", false, "honour takedowns committed before curators existed (older chain eras only, which name no curator); on a current chain use -honor-curators")
	revokeRoot := fs.String("revoke", "", "as a validator, list this root hash for takedown on chain once it is committed, signed by the curator key (-curator-key, default this node) and paid with a publish token where publishing needs one; honoured only by nodes that follow that curator (-honor-curators)")
	curatorKey := fs.String("curator-key", "", "identity file (PEM, as 'silt id' mints) whose key signs -revoke takedowns as their curator; default this node's own identity")
	validator := fs.Bool("validator", false, "keep a chain replica and take part in consensus")
	floorBox := fs.Bool("floor-box", false, "FLOOR BOX: validate by PROOF instead of by replica — keep no chain, no registry and no state tree, and judge a block against witnesses pulled from nodes that do hold one (-witness-from). This is the posture VISION calls settled for the smallest box: a semi-stateless witness-validating full validator, the same security as a tree-holding node with a narrower self-sufficiency. Its liveness rests on at least ONE reachable honest witness provider from an open, un-permissioned tier — any archival or pruning node may serve — and never on a particular one; its SAFETY rests on nothing above it, because every witness is checked against a root the box already holds, so a provider that lies, omits or vanishes produces a STALL and never an acceptance. WHAT IT DOES TODAY, stated narrowly: anchored on this release's checkpoint for the network or the operator's newer -ws-checkpoint (required on a network the release does not know), it judges the block above its pin and reports the verdict — ACCEPTED or REFUSED exactly as a tree-holding node would decide it, or a STALL where it cannot see — and follows the chain from its own verdicts: each block it accepts becomes its pin, and it never moves on a block it did not accept. It does NOT attest. Refused together with -validator: this node keeps a replica or it does not")
	floorBoxInterval := fs.Duration("floor-box-interval", 10*time.Second, "FLOOR BOX: how often to re-anchor and audit the block above the anchor. A liveness cadence, not a security parameter — the box's verdict is the same at any setting, because nothing it reads is trusted on a clock. Lower it on a fast local swarm so a verdict appears in seconds")
	witnessFrom := fs.String("witness-from", "", "FLOOR BOX: comma-separated node IDs to pull witnesses from. PLURAL and un-permissioned by design: safety never rests on these nodes, but LIVENESS does, and a box pinned to one has handed that node a switch over its ability to audit at all — so list several and the box walks past whichever is unreachable. They need no relationship with this node beyond reachability, and mixing them inside one judgement is safe because every answer is checked against a root this box already holds. Empty with -floor-box is refused")
	uiAddr := fs.String("ui", "", "serve the web UI at this address (e.g. 127.0.0.1:8081)")
	grantCapacity := fs.Int64("grant-capacity", 0, "Faucet rate limit — bucket capacity in starter grants. Unset: an untrusted (objective) validator defaults to 64 (DerivedGrantCapacity), every other node is unlimited; set this and -grant-per-hour both to 0 for an unlimited faucet. Set together with -grant-per-hour: a fresh identity's 500,000 starter grant is then applied at its first SPEND (publish, token purchase, escrow funding) only if the bucket admits; otherwise it stays grant-pending and is retried at its next spend (never permanently denied). Metered per node, on the node's own monotonic clock — never on the chain epoch. A soft, disclosed deterrent on the RATE of fresh grants (dN/dt), not a bound on the total: a patient farm recovers every deferred grant. Start-up refuses a capacity whose worst-case guard occupancy exceeds a quarter of the paid-serial cap")
	grantPerHour := fs.Int64("grant-per-hour", 0, "Faucet rate limit — sustained refill, in starter grants per hour, accrued continuously. Unset: an untrusted (objective) validator defaults to 64 an hour (DerivedGrantPerHour; its derivation is beside the constant), every other node is unlimited. The rate is a SECURITY PARAMETER bounded by build-immutable #4 on both sides; an operator who sets it owns the posture, and the start-up line prints what the value implies")
	grantDenyFloor := fs.Int64("grant-deny-floor", grantDenyFloorOneFee, "What an identity receives when the faucet bucket is EMPTY: -1 (default) = an ADVANCE of ONE publish fee (settled 2026-09-06: the honest onboarding floor stays structurally non-zero while a farm's per-identity yield is cut tenfold); 0 = nothing, it stays grant-pending and retries at its next spend (deny); N > 0 = an advance of N credits. An advance is never a settlement — the identity stays grant-pending and is topped up to the full grant when a token later admits it; a settled floor would cap an honest identity below the affordability cliff forever. Only meaningful with -grant-capacity/-grant-per-hour set")
	privacyFlag := fs.String("privacy", privacyModeName(privacyDefaultWithheld), "on|off. on: node-wide serve counters (stats, durability.balance, /api/economy/self revenue) and library link keys are withheld from readers that do not present the API token; the operator's own tokened reads are unchanged. off: publish them to any reader the guard admits — the node is then labelled as publishing PRE-RELEASE information on every response and on the dashboard. Any other value refuses to start")
	debugAddr := fs.String("debug-addr", "", "serve Go pprof (heap/goroutine/profile) at this address (e.g. 127.0.0.1:6060) — diagnostic only, off by default. Used to attribute the MATURING consensus-node memory footprint ('go tool pprof http://addr/debug/pprof/heap'). Also dumps a heap profile to <store>/heap-<pid>.pprof on SIGUSR1 for cloud nodes without a reachable port.")
	attesters := fs.String("attesters", "", "comma-separated validator IDs to gather attestations from")
	anchorList := fs.String("anchors", "", "launch-window training wheels (AT LEAST TWO on an objective launch — one anchor commits alone with zero attestations and those blocks read as final, so the daemon refuses it): comma-separated anchor validator IDs whose sign-off an immature-network commit also requires (empty = no training wheels)")
	anchorQuorum := fs.Int("anchor-quorum", 0, "LEGACY (non-objective) only: anchor attestations an immature-network commit needs (0 = off). In OBJECTIVE mode this is IGNORED — the launch gate is a DERIVED strict anchor majority ⌊A/2⌋+1, so config cannot disable quorum intersection")
	matureWindow := fs.Uint64("mature-window", 0, "GENESIS CONFIG: how many consecutive blocks the network must stay mature (both -mature-validators and -mature-bonded met at every block) before the launch anchors shed; a block below either bar restarts the count. Unset: an untrusted (objective) validator defaults to four bond re-proof cycles (4 × -bond-ttl), so every bond is re-proved four times while the network holds; 0 = shed at the first mature block")
	matureBonded := fs.String("mature-bonded", "", "GENESIS CONFIG: the total non-anchor bonded storage the network must also hold before the launch anchors shed (e.g. 16T). The Nakamoto coefficient (-mature-validators) measures how spread the bonded weight is but cannot tell one operator with many keys from many operators; this floor prices that, because shedding and then capturing a commit quorum costs more than two-thirds of it in sealed, re-proved storage. Unset: an untrusted (objective) validator defaults to 16 TiB (DerivedMatureBondedBytes); 0 = no floor")
	matureValidators := fs.Int("mature-validators", 0, "required NAKAMOTO COEFFICIENT (M0 H4): the anchor requirement sheds once this many operators are needed to reach ⅓ of the bonded weight, counting operators as bonds ÷ -operator-margin and as distinct declared domains, whichever is fewer. Both are estimates: one operator that bonds enough storage and declares many domains counts as many operators, so the shed is safe only while an adversary's bonded budget stays below the bound in docs/VISION.md (0 = never require anchors)")
	lambdaHFloor := fs.Float64("lambda-h-floor", 0, "honest-arrival floor λ_H (the maturity-before-capture conditional theorem): the minimum operator/domain-distinct bonded-arrival RATE (distinct arrivals per block-height, measured over -lambda-h-window) the launch was verified against. Below this floor — while the network is still YOUNG (pre-maturity latch) — the deployment has LEFT the theorem's hypothesis H (T_mature→∞, maturity-precedes-capture no longer proven) and a LOUD λ_H FLOOR-EXIT marker is surfaced to the log. OBSERVABILITY ONLY: it changes no validity predicate, no consensus rule, no security parameter — it reads the committed C2 metric and narrates. 0 = disabled (default; existing deployments and sims unaffected). Set it to the floor you verified your adversary budget W_A / shed threshold M_req against (P2: M_req > W_A/(2·w_min))")
	lambdaHWindow := fs.Uint64("lambda-h-window", 20, "trailing window (block-heights) the honest-arrival rate λ_H is averaged over for the -lambda-h-floor alarm. λ_H = Δ(min-Nakamoto-coefficient)/Δheight over this many committed heights — the realized net operator/domain-distinct arrival rate. Widen it to smooth per-block churn (TTL lapses can transiently drop the coefficient), narrow it to react faster. Observability only")
	operatorMargin := fs.Int("operator-margin", 1, "operator margin M (M0 C2 / D-C2): the maturity shed discounts the bond-distinct Nakamoto coefficient by M (⌊k̂/M⌋) — since on-chain data carries no operator label, one operator may split a stake across ~M keys, so a splitter must clear mature-validators×M distinct bonds to shed the wheels. LEFT UNSET it defaults to a conservative M>1 for an untrusted objective swarm (safe-by-default, like -min-bond-floor); an explicit 1 = no split margin (single-operator/trusted). M stays a heuristic — unverifiable on-chain")
	quorum := fs.Int("quorum", 3, "proposer-side GATHER TARGET (DERIVED when unset on an untrusted objective launch: the Byzantine bar over the launch set, e.g. 2 at four anchors — the shipped 3 asked every peer to attest and tolerated f=0): the attestations (excluding the proposer) this node collects before committing a block it proposes. In objective mode with -byzantine-quorum (the untrusted default) it is NOT a validity floor — ValidateCommit demands the DERIVED Byzantine bar (bftThreshold over the validator set; the >⅔ frozen-weight rule in a mature epoch) and the gather rises to at least that ((20)). Before the hand-off it is capped at the attesters the launch set can supply; after the hand-off it no longer applies: the frozen-weight rule is the bar, so the frozen set keeps its fault tolerance and a set that shrinks below it still commits. With -byzantine-quorum=false or in legacy mode it is also the commit floor. Lower only for a trusted/one-box swarm")
	byzantineQuorum := fs.Bool("byzantine-quorum", false, "size the commit quorum at the Byzantine threshold (M0 H4): the support set becomes a supermajority n−f of the qualified bonded set, so two quorums always share an honest validator (safety as the set grows). LEFT UNSET it defaults ON for an untrusted objective validator; an explicit =false opts out (trusted swarm). With it on, the local -quorum is no longer a validity term: the bar is the derived one, which may sit BELOW -quorum (3 → 2 at four anchors; 0 in a mature epoch, where weight is the bar), and -quorum stays the proposer-side gather target")
	objective := fs.Bool("objective", true, "DEFAULT-ON for an untrusted validator: consensus by OBJECTIVE on-chain bond (F6), so eligibility and quorum are a function of verifiable on-chain bond registrations — identical on every replica — and honest replicas can't diverge under a partition (the M0 consensus denial). Bootstrap a multi-validator quorum with -anchors (the launch set); validators register their real bonds live as they propose. Auto-off for a trusted swarm (-min-rep 0). -objective=false is accepted only with -min-rep 0: the reputation mode it once selected is removed")
	minBond := fs.String("min-bond", "1M", "objective mode: the minimum bonded size a validator must prove on-chain to qualify (its -bond must clear this)")
	minRep := fs.Int64("min-rep", 100, "reputation a proposer/attester must have EARNED (bonds+audits) to write — safe default; 0 = a trusted network, which runs exactly one validator: it self-commits with -quorum 0 and no -attesters (both are refused), and the genesis it mints names it (-sole-proposer). Every node on the network refuses a block anyone else proposes, and the validator reports one. Other nodes follow it with -join, or with -sole-proposer set to its node ID")
	soleProposer := fs.String("sole-proposer", "", "a trusted network's (-min-rep 0) one validator, by node ID: the genesis commits it and every node refuses a block anyone else proposes. A trusted validator names itself when this is unset; a follower or floor box sets it (or uses -join). Refused on an objective network")
	bondSize := fs.String("bond", "64M", "storage bond a validator seals to earn consensus standing, proven to peers over time (persisted to disk; a restart reloads it) — a bigger bond earns more standing")
	minBondFloor := fs.String("min-bond-floor", "0", "anti-release floor (M0 F1/F2): a bond smaller than this earns NO standing, because it could be released and re-sealed just-in-time. Size it against the anti-release COMPUTE window (re-seal time × plot throughput) — NOT the transport -request-timeout: at ~270 MB/s and a ~2s compute window that is ~540 MiB, so a real open deployment sets e.g. 1G. Build-immutable #3/#4: raising -request-timeout for durability must NOT move this floor. 0 = off (safe only for a trusted/demo swarm)")
	bondAudit := fs.Duration("bond-audit", 60*time.Second, "how often a validator challenges its peers' bonds and refreshes its own standing")
	loopBudget := fs.Bool("loop-budget", false, "emit the per-window event-loop goroutine-budget decomposition at INFO instead of DEBUG — for a load/diagnostic run that needs the per-handler CPU breakdown without the full -log debug firehose (which, logged synchronously on the loop, would itself skew the measurement). Slow-task, queue-wait, and hang lines are always-on regardless.")
	bootstrapRetry := fs.Duration("bootstrap-retry", 15*time.Second, "how often an ISOLATED node (empty routing table) re-runs the Kademlia join against its -bootstrap seeds. silt's join is otherwise one-shot, so a node that started before its bootstrap target was listening would stay stranded forever. 0 disables (single-shot join only)")
	requestTimeout := fs.Duration("request-timeout", 5*time.Second, "per-ATTEMPT deadline for a DHT/consensus RPC. Exceeding it fails THAT attempt; -request-retries then re-sends with backoff before the peer is given up. Keep it comfortably above the real one-way+reply time on your worst expected path")
	requestRetries := fs.Int("request-retries", 3, "how many times a timed-out RPC is re-sent (exponential backoff from -request-backoff) before the peer is evicted from the routing table and negative-cached. On a jittery/lossy internet path a single slow or dropped packet must NOT tear a good peer out of the mesh — that keeps the routing table sparse and consensus from ever committing (durability under adverse networks). 0 = evict on the first miss (fast/trusted LAN only)")
	requestBackoff := fs.Duration("request-backoff", 250*time.Millisecond, "base delay between RPC retries; doubles each attempt (250ms → 500ms → 1s …). A decaying retry rides out an unknown-duration impairment instead of guessing one big timeout")
	holderDialTimeout := fs.Duration("holder-dial-timeout", 2*time.Second, "tighter per-attempt deadline for speculative holder-fetch dials (chunk fetch / has-chunk), which are NOT retried: stored content lives on arbitrary holders that are often gone under churn, so a fetch from a dead holder must fail fast (the fetch loop retries at a higher level and skips known-dead holders). Kept below -request-timeout so a generous consensus timeout doesn't deepen the dead-holder dial-storm")
	auditInterval := fs.Duration("audit", 0, "run the PoR AUDIT sweep this often over every -care'd root: challenge each shard's holders and grade their answers against the per-shard root the object commits in its sealed layout — NO ground-truth fetch — settling rent for the honest and SLASHING a liar that kept its storage proof but dropped the bytes. Requires -care (supplies the root + layout key) and a -registry. 0 = off (repair-only caretaker)")
	maxBondRegBytes := fs.Int64("max-bondreg-bytes-per-block", defaultMaxBondRegBytesPerBlock, "byte budget for bond registrations embedded in ONE block. A fresh multi-validator OBJECTIVE genesis otherwise piles every founding validator's space-time proof (~120 KB at the bond floor) into one block that grows with the founding set and has to gather to quorum over a real WAN. The founding set are anchors (training wheels), so genesis commits SMALL on anchor attestations and the registrations DRAIN over the next blocks — each validator still gains real bonded weight and reaches maturity. A BYTE budget (not a count) fits ~17 full ~120 KB proofs OR more small steady-state renewals, so an attest-only validator is never starved under a tight TTL. Default ~2 MiB stays within the size that gathers cross-region; a non-positive value is REFUSED at start-up (see below) (legacy). The structural close is a succinct proof  BOUND TO CONSENSUS: this budget is an input to the derivation of chain.SlashesBytesCap, a validity rule every validator enforces, so the daemon REFUSES to start when 2*(bondreg budget + entry budget + overhead) exceeds that cap -- past the boundary a REAL double-signer's evidence no longer fits and the equivocator keeps its seat. 0 (unbounded) is therefore refused too: an unbounded body defeats the invariant at any cap.")
	proposeDelay := fs.Duration("propose-delay", time.Second, "how long after publish entries reach this validator's mempool, or after a commit leaves entries waiting, the round's designee proposes, instead of waiting for the next sync sweep. Entries arriving inside the delay share one block. 0 = propose on the sync sweep only, which commits at most one entry budget per sweep")
	maxEntryBytes := fs.Int64("max-entry-bytes-per-block", defaultMaxEntryBytesPerBlock, "byte budget for mempool publish ENTRIES folded into ONE block — SEPARATE from -max-bondreg-bytes-per-block by design: bond regs can fill the whole reg cap, so a shared budget would leave the tens-of-bytes entry no room (the publish starvation one layer down), and the dual — an entry flood must never crowd out consensus-critical renewals. Each stream is guaranteed its own slice; their SUM must stay WAN-gatherable (L2b). At least one entry always folds. a non-positive value is REFUSED at start-up (see below) BOUND TO CONSENSUS: this budget is an input to the derivation of chain.SlashesBytesCap, a validity rule every validator enforces, so the daemon REFUSES to start when 2*(bondreg budget + entry budget + overhead) exceeds that cap -- past the boundary a REAL double-signer's evidence no longer fits and the equivocator keeps its seat. 0 (unbounded) is therefore refused too: an unbounded body defeats the invariant at any cap.")
	bondLabelK := fs.Int("bond-label-k", 64, "labeling-consistency opens per bond challenge (M0 Sybil G2): each recomputes one block's label from its DRSample parents, so a prover holding arbitrary/reused/wrong-size bytes (not a real plot for its identity+size) fails. Soundness error ≤ (1-ε)^k against an ε-short prover. A per-network knob — prover and verifier must MATCH (as must the compiled bond-VDF delay, which has no flag), so set it uniformly across the swarm. Lower it only to shrink on-chain proof size, at a soundness cost. 0 = default (64)")
	bondAnswerLatency := fs.Duration("bond-answer-latency", 1500*time.Millisecond, "SOFT partial-storage timing signal on a live bond challenge. A validator that deleted part of its plot must RECOMPUTE the missing blocks on demand, and past the DRSample knee that is a sequential cost that shows up as reply latency. This is NOT a standing gate (build-immutable #3: reply-latency is transport+compute, and gating security on the sum reads network jitter/loss as a cheat —): a valid answer earns standing however slow it arrives. Instead the node tracks the windowed-MINIMUM of each peer's reply latencies (the low quantile, which filters one-sided network noise) and raises a DISCLOSED suspicion only when that floor is SUSTAINED above this deadline — a partial-storage prover is consistently slow, an honest bad-path node only randomly slow. Set generously above the honest answer time; 0 = off. The hard structural close is tight-PoS (H-track).")
	signedProviders := fs.Bool("signed-providers", true, "self-certifying DHT provider records (M0 H5): a node signs its 'I hold this' announcements with its identity key and re-verifies records served back on lookup, so a node holding the k-closest slots to a key cannot fabricate provider records for identities that never announced. Default ON; =false drops to the legacy unsigned path (trusted/demo swarm only)")
	signedProviderTTL := fs.Duration("signed-provider-ttl", 30*time.Minute, "freshness window stamped on signed provider records (M0 H5): a re-served record older than this is treated as expired, so an eclipsing node can't replay an ancient claim forever")
	dhtDomainCap := fs.Int("dht-domain-cap", 2, "failure-domain diversity cap for DHT eclipse resistance: at most this many peers sharing one -domain are kept per routing bucket, and provider records are announced to / resolved from a domain-spread set — so an adversary owning the NodeIDs closest to a key but sitting in one domain (a ~$4 /24 key-surround) can't suppress discovery. Only bites when peers set distinct -domain labels; an UNDECLARED peer is exempt (a known hole: a free label cannot price an eclipse;  keys the cap on the OBSERVED address instead — in SHADOW mode by default, see -dht-address-cap). 0 = off (no diversity constraint)")
	dhtAddressCap := fs.String("dht-address-cap", defaultAddressCapMode, "DHT eclipse cap keyed on the OBSERVED contacted-at address (the geth / Bitcoin Core form): per routing bucket at most -dht-domain-cap peers whose completed TLS conversation came from ONE IPv4 /24 (-dht-address-width) or IPv6 /32; a peer reached through a relay is keyed on the RELAY's /24 as class RELAYED (at most -dht-relay-cap per relay per bucket); ALL non-direct entries (relayed, reply-learned-but-never-contacted, unclassified) are bounded at K minus -dht-address-reserve; a reply-learned id is charged to the replier's /24 until it answers; loopback / link-local exempt, RFC1918 and CGNAT classified; -bootstrap seeds and -persistent-peers exempt; at most 10 entries per /24 across the table. Groups are salted per process — never persisted, gossiped, committed or logged. off = no rule; shadow (default) = evaluate the rule and COUNT every would-be refusal on /api/status (addressCap.wouldRefuse over the R∈{4,6,8}×cap_relay∈{2,4} grid, relayFanIn, groupCensus) while refusing NOTHING; on = refuse. Enabling on is a deliberate act after a shadow run. This prices the endhost adversary in /24s; an AS-level adversary holding many prefixes (Erebus) is NOT priced by it")
	// -bbootstrap exists ONLY in a binary built with `-tags bbootstrap`.
	// In a default build registerBBootstrapFlag declares no flag at all
	// and this reader is permanently false, so the daemon rejects
	// -bbootstrap the way it rejects any unknown flag. The full help text lives with
	// The flag, in cmd/silt/bbootstrap.go.
	bbootstrapOn := registerBBootstrapFlag(fs)
	dhtAddressWidth := fs.Int("dht-address-width", 24, "IPv4 prefix width (bits) the -dht-address-cap groups by; 24 = /24. IPv6 is fixed at /32 (an IPv6 /64 is free). A width narrower than the allocation unit hands the adversary free groups")
	dhtRelayCap := fs.Int("dht-relay-cap", 2, "cap_relay for -dht-address-cap: at most this many RELAYED peers per relay /24 per routing bucket (shadow hypothesis 2; raising it above -dht-domain-cap lowers a self-run-relay adversary's cost by one /24 per step and is the project's priced trade after the shadow run)")
	dhtAddressReserve := fs.Int("dht-address-reserve", 4, "R, the DIRECT reserve per routing bucket for -dht-address-cap — a SECURITY parameter (Evolving tier): non-direct entries are bounded at K − R, so owning a bucket costs ⌈R / -dht-domain-cap⌉ paid /24s plus K − R free slots. Must be ≥ K/2 (refused otherwise: below it honest relays hand the adversary a bucket majority for free). Shadow hypothesis 4; the printed floor at startup is the value in force")
	domain := fs.String("domain", "", "this node's failure-domain label (AS / rack / geo — e.g. \"as64500\" or \"us-east-1b\"). Two uses: DHT eclipse-resistance (H5-B, with -dht-domain-cap) AND, for a validator, it is COMMITTED in the bond so the C2 concentration metric counts ADDRESS-DIVERSE participants (A axis / D-C2) — a stake split across many keys in ONE domain cannot fake decentralization; shedding the launch anchors requires distinct domains, not just distinct keys. A WEAK signal (declared, transport-cross-checked, not proven); it prices concentration higher, it does not close the honest-whale residual. Empty = unset (independent for the C2 metric; exempt from the DHT cap — see -dht-domain-cap).")
	bondTTL := fs.Uint64("bond-ttl", 0, "objective re-challenge cadence: objective standing LAPSES this many committed blocks after a validator's latest on-chain bond registration unless it renews with a fresh space-time proof — so a validator that registers once then releases its plot cannot keep voting. LEFT UNSET it defaults ON for an untrusted objective validator (derived cadence); an explicit 0 disables it (standing never expires; safe only for a trusted/demo swarm)")
	epochBlocks := fs.Uint64("epoch-blocks", 0, "mature-phase validator-set epoch: after the young→mature handoff, the finality quorum, validator qualification, and the weight quorum are read from a SNAPSHOT of the committed bonded set frozen at the last epoch boundary (a finalized block), rotated every this-many blocks — never recomputed live from the churning bond ledger, which would let two conflicting commits finalize against two different sets. The handoff itself waits for the first boundary after the maturity latch, so the anchor→bond handoff is rooted at a finalized base. CONSENSUS-CRITICAL: set it identically across the swarm (like -min-bond). LEFT UNSET it defaults ON for an untrusted objective validator (derived cadence, well under the bond TTL); an explicit 0 disables epochs (live recompute; safe only for a trusted/demo swarm)")
	era3Activation := fs.Uint64("era3-activation-height", 1, "GENESIS CONFIG: the height at or above which era-3 (v4, the committed state root) is the required block format. Committed into the genesis block (chain.ConsensusParams cbor key 13), so a node that sets it differently computes a DIFFERENT genesis hash and cannot join — divergence is impossible to join with rather than fatal at some later block. 1 (default) starts a NEW network at the highest era from its first block, which is the settled launch posture: there is then no readiness tally and no latch, so the boundary is a genesis constant rather than a value the network votes itself into. 0 = no pre-latch override: era-3 activates only when era-3-aware bonded WEIGHT crosses the >2/3 super-quorum over a frozen epoch, which never fires without -epoch-blocks. TO JOIN AN EXISTING CHAIN, set what its genesis commits — the refusal at start-up names the field and the two values")
	era4Activation := fs.Uint64("era4-activation-height", 1, "GENESIS CONFIG: the height at or above which era-4 (v5, witnessable transitions) is the required block format. Committed at chain.ConsensusParams cbor key 14, same joining rule as -era3-activation-height, and it MUST be >= it (a v5 block commits a superset of the v4 leaves, so era-4 cannot activate below the era-3 boundary; a misconfigured pair is refused at start-up). 1 (default) = the settled launch posture: every block above the genesis is era-4, so the sub-era-4 interval where a consensus attestation carries NO chain id is EMPTY. That is not only convenience — the era-4 attestation form binds the chain id, and emptying the interval below the boundary is what leaves no height at which a signature harvested from another silt network could be replayed as evidence here. 0 = no pre-latch override (the >2/3 readiness tally, needs -epoch-blocks)")
	tokenIssuerKeys := fs.String("token-issuer-keys", "", "GENESIS CONFIG: each -token-issuers node's publish key, as ID:HEX pairs separated by commas (print a node's with 'silt id -store DIR -publish-key'). A strict network with -token-issuers requires one per issuer: every token signature is then checked against these keys from the genesis, never against a key fetched from a peer")
	strictPayloads := fs.Bool("strict-payloads", true, "GENESIS CONFIG: every block field a stranger can fill must be verified structure with a cap (compact slash evidence against a qualified culprit, canonical attestation lists, strict proof encodings, a block-size ceiling). On for every new network; a network whose genesis predates it passes -strict-payloads=false. Open bonding (-token-issuers or -max-bonded) requires it")
	publishKeyRotation := fs.Uint64("publish-key-rotation-blocks", chain.DefaultPublishKeyRotationBlocks, "GENESIS CONFIG (strict payloads, no -token-issuers): the fewest blocks between two publish-key registrations by one validator. A network that pins no issuer keys checks publish tokens only against keys its validators commit on chain; this bounds how often each may replace its key. Default about a day")
	publishKeyOverlap := fs.Uint64("publish-key-overlap-blocks", 0, "GENESIS CONFIG (strict payloads, no -token-issuers): how many blocks a replaced publish key still counts for token signatures. A token's validity depends on the height of the block that includes it, so a publisher whose signer rotated must publish within this window or collect fresh signatures. 0 = one epoch (-epoch-blocks), or 64 blocks with epochs off")
	entryBytesCap := fs.Int("entry-bytes-cap", chain.DefaultEntryBytesCap, "GENESIS CONFIG (strict payloads): the most bytes of publish entries one block may carry, summed over their encodings. A block over it is invalid. It bounds the entry history every archive keeps: at the default 32 KiB and a block every 45.9 s, about 5,600 endorsed or 75,000 token-only publishes a day. Raising it shrinks the signer count a 600 GiB archive holds for 5 years (see the archival gate). The proposer budget -max-entry-bytes-per-block never exceeds it")
	maxBonded := fs.Int("max-bonded", 0, "GENESIS CONFIG: the most non-anchor validators that may hold a bond at once. Once the set is full, a newcomer seats only with a bond strictly larger than the smallest sitting one, which loses its seat; anchors never count and are never evicted. It bounds how large a stranger can grow the validator set. 0 = no cap")
	tokenIssuers := fs.String("token-issuers", "", "GENESIS CONFIG: comma-separated node IDs that alone may sign publish tokens, which closes publishing to their operator while bonding and consensus stay open to anyone. Without it, any qualified validator signs tokens, so anyone who bonds can publish. Empty = the validator rule")
	drawWindow := fs.Uint64("draw-window", 0, "GENESIS CONFIG: T, the init-challenge draw window in seconds (committed at chain.ConsensusParams cbor key 29). A stacked layer's challenge draw opens at most once per window, which bounds the blocks the beacon can add to the archive. 0 = the default, 12 hours: a new validator's four-layer initialization then takes up to about 2 days. Test networks set it short (e2e uses 5)")
	joinFlag := fs.Bool("join", false, "ONE-STEP JOIN: read the network's genesis from a -bootstrap peer and adopt every GENESIS CONFIG rule it commits (its name included), instead of repeating the founder's flags. The genesis is saved in -store, so restarts need no peer. Refuses typed genesis flags that disagree, and refuses to start unless the genesis this node builds is the network's")
	expectNetwork := fs.String("expect-network", "", "with -join: the network's tag (12 hex characters, as every surface shows it beside the name) or full genesis hash; refuse to join any other")
	networkName := fs.String("network-name", "", "GENESIS CONFIG: this network's canonical text NAME, committed into the genesis block (chain.ConsensusParams cbor key 18) and reported at start-up beside the genesis hash. It reaches NO validity verdict — nothing in the block-validation path reads it. It exists so a node reports the network it is actually serving by a name read FROM THE CHAIN, instead of reading this flag back to you. THE HASH IS THE IDENTITY AND THE NAME IS A LABEL: name collisions are not preventable and are not meant to be, two networks may both choose \"silt mainnet\", and neither can choose the other's genesis hash — so the name is never displayed without the hash. Empty (default) = an unnamed network, reported as such. Changing it on a chain this node has already joined is REFUSED at start-up")
	requireTokens := fs.Int("require-tokens", 0, "GENESIS CONFIG (publisher privacy): every published entry carries a publish token blind-signed by this many validators, instead of a Publisher identity, and on a closed-publishing network as many issuer endorsements. Committed in the genesis, so every node's validity reads the same number; -join adopts it, and a node restarted with a different value refuses to start. Unset: a closed-publishing network derives it from its token issuers, an untrusted (objective) swarm from its launch anchors (at least one honest signer, never fewer than two), and every other network requires none. 0 = off (a trusted or demo swarm). Validators issue tokens; publishers acquire them automatically")
	allowPublisher := fs.Bool("allow-publisher", false, "permit entries that carry a durable Publisher identity (records a PERMANENT Publisher→root link on the append-only chain; off by default for privacy/M0 — only for explicitly trusted deployments)")
	blockPeers := fs.String("block-peers", "", "TEST-HARNESS / FIEL: comma-separated peer IDs to PARTITION away from — this node drops all messages to/from them, simulating a severed link (partition→heal). HEAL by restarting without the flag (the persisted chain reloads and reconciles). Empty = no partition; a real deployment never sets it")
	forgeBlock := fs.String("forge-block", "", "ADVERSARY / TEST-HARNESS ONLY: propose a block with a FORGED (corrupted) proposer signature to this peer ID, to prove an honest validator rejects it before attesting (forged-block→reject). Never honest")
	lowbondPropose := fs.String("lowbond-propose", "", "ADVERSARY / TEST-HARNESS ONLY: as an under-bonded validator, propose a well-formed block to this peer ID, to prove an honest validator refuses a proposer without a qualifying bond (low-bond→reject). Never honest")
	equivocate := fs.String("equivocate", "", "ADVERSARY / TEST-HARNESS ONLY: run this validator as a Byzantine EQUIVOCATOR (proving accountability over the real wire). OBJECTIVE mode (3-of-4): the value is a trigger; this validator participates honestly then SERVES a conflicting signed block at a height it prepared, so an honest peer slashes the double-sign on sync (slash-on-detection — a fork can't be committed under a BFT quorum). LEGACY mode: given \"idX,idYZ\" it commit-places block X on idX and a heavier fork (Y,Z) on idYZ. NEVER use on a real network; a correct node refuses to equivocate")
	maintainersFlag := fs.String("maintainers", "", "GENESIS CONFIG: the hybrid (ML-DSA-44 + Ed25519) public keys (hex, comma-separated) that may declare a version-floor advisory, committed into the genesis block with -maintainer-threshold. An advisory takes effect only when -maintainer-threshold of these keys sign it; no single key can. Empty (default) = no advisory is ever admitted. Make keys with 'silt advisory keygen'")
	maintainerThreshold := fs.Int("maintainer-threshold", 0, "GENESIS CONFIG: how many -maintainers must sign a version-floor advisory. At least 2 and at most the number of keys when -maintainers is set")
	advertiseRelease := fs.Uint("advertise-release", 0, "TEST-HARNESS ONLY: stamp this release number on every message instead of this build's, so a current binary can present as an older release against a version floor. Never set by an operator")
	forgeRepairClaim := fs.Bool("forge-repair-claim", false, "ADVERSARY / TEST-HARNESS ONLY: every repair claim this caretaker emits names a shard id the object does not commit at the claimed leaf — a signed lie, to prove a judge reports it and the chain evicts this node's bond. Never honest")
	liar := fs.Bool("liar", false, "ADVERSARY / TEST-HARNESS ONLY: run this storage node as a PoR LIAR — it keeps its storage proof but silently drops the shard bytes (\"keep the receipt, ditch the goods\"). It still answers a MsgChallenge, but holds nothing to open against the committed shard root, so an -audit auditor CATCHES it and slashes its standing. Never honest")
	goodPropose := fs.String("goodpropose", "", "TEST-HARNESS ONLY: POSITIVE CONTROL for -forge-block/-lowbond-propose. As a properly-bonded proposer, send a WELL-FORMED block to this peer ID and prove the honest target ACCEPTS it — so a target that refuses EVERY proposal (a broken/wedged node) cannot make the forged/low-bond REJECT tests false-pass ('reject the good one too' would otherwise look identical to 'reject the bad one', audit). Retries until its bond earns standing. Logs 'goodpropose proposal ACCEPTED by <id>' on accept, 'goodpropose proposal UNEXPECTEDLY REJECTED by <id>' after giving up")
	wsCheckpoint := fs.String("ws-checkpoint", "", "weak-subjectivity checkpoint HEIGHT:HASH (M0 F-1): a recent trusted committed block this node REFUSES to reorg at or before, regardless of fork weight — the long-range-attack defense that makes the objective maturity latch safe for a fresh/long-offline node. Obtain it out-of-band ('silt chain-status' and the daemon both print 'checkpoint: HEIGHT:HASH' for the committed head; cross-check several independent nodes). It must be recent — within the 30-day weak-subjectivity period; an older one, or none on a network older than that, is refused at sync with this remedy. Empty = trust the genesis (fine at launch and on a network younger than the period)")
	acceptChainLoss := fs.Bool("accept-chain-loss", false, "START even if replaying chain.cbor would DISCARD finalized history — a torn file (power loss / OOM-kill mid-write, now prevented by the fsync'd atomic write) or a block that fails structural verification. Default OFF: the daemon REFUSES TO START and names the loss, because a validator that silently restarts from genesis (or a stale prefix) re-enters consensus holding its frozen-epoch seat with a history it does not have, and below the swarm's prune horizon the suffix can never be re-synced without a fresh -ws-checkpoint. Set it ONLY after reading the refusal: the node keeps the longest valid prefix and re-syncs the rest from peers")
	livenessRecoveryHeight := fs.Uint64("liveness-recovery-height", 0, "OPERATOR-DIRECTED liveness-floor recovery (weak-subjectivity trust class, like -ws-checkpoint): an epoch-boundary height at which mature-epoch validation re-bases the finality quorum and validator qualification against the LIVE qualified bonded set instead of the frozen epoch snapshot — for ONE boundary only, after which the normal rotation governs. Use it ONLY when members holding > 1/3 of the frozen epoch's weight have genuinely left (bonds lapsed, not returning) and the chain is stalled at an epoch boundary (chain-status names the state): that loss is outside the BFT liveness model, so the stall is deliberate safety and recovery REQUIRES a human judgment the protocol cannot make. CONFIRM OUT-OF-BAND that the loss is a real outage — not a partition or an attack (a wrongly-invoked recovery can fork; that risk is the accepted weak-subjectivity residual) — and COORDINATE: every honest operator must set the SAME height, or replicas diverge. Must be a multiple of the epoch cadence (-epoch-blocks). 0 = off (default): a bled boundary stalls, which is the verified-correct behavior. A FLOOR BOX (a root-only witness-validating client) does NOT follow this recovery at all: at that boundary it is a COLD AUDITOR — it stalls unconditionally, and the stall is TERMINAL, because it would need a verified state root for H+1 and its only source is the height it just declined to reproduce. A floor box recovers ONLY by an operator supplying a fresh -ws-checkpoint H+1:HASH, on which it discards its derived state and cold-starts; if that pin cannot be reached the box treats it as a CRITICAL AND IRRECOVERABLE FAILURE and does not degrade to indeterminate-and-keep-going (D0; the design notes E2a)")
	debug := fs.Bool("debug", false, "shorthand for -log debug (the full firehose)")
	logLevel := fs.String("log", "", "write events at or above this level to <store>/debug.log (error|warn|info|debug); info narrates the normal path (placements, commits, repairs) to validate behavior in the field without the debug firehose")
	relayServe := fs.String("relay", "", "offer relay service at this address (e.g. 0.0.0.0:4002): content-blind ciphertext forwarding for NATed peers, capped; pointless unless this node is publicly reachable")
	relayVia := fs.String("relay-via", "", "RELAYID@HOST:PORT of a relay to lean on if this node turns out to be NATed — peers then reach us through it")
	advertise := fs.String("advertise", "", "publicly dialable HOST:PORT to stamp on outgoing messages — set this on a public box that listens on a wildcard address (a wildcard bind is never advertised on its own)")
	cacheSize := fs.String("cache", "", "in-RAM read cache for hot chunks, e.g. 512M (default off) — a cache hit skips the disk read and the per-read hash re-verify")
	proofCacheSize := fs.String("proof-cache", "64M", "resident RAM budget for HOT storage proofs; the rest live on disk and page in only to serve/audit, so proof RAM is O(hot) not O(held) (0 = unbounded, legacy)")
	memLimit := fs.String("mem-limit", "", "soft heap ceiling (e.g. 1500M, 85% of box RAM) — the Go GC reclaims aggressively as the heap approaches it, so a large-but-bounded working set can't grow into a kernel OOM-kill on a small box. Sets runtime/debug.SetMemoryLimit; equivalent to the GOMEMLIMIT env var (this flag wins if both are set). Empty = no soft limit (default). Not a hard cap: if the LIVE set genuinely exceeds it the GC thrashes rather than crashes — raise the limit or the box.")
	inboundCap := fs.String("inbound-cap", "256M", "bound the in-flight INBOUND message working set: bytes read off the wire but not yet processed on the single loop. A fast/adversarial sender that outruns the loop otherwise piles decoded messages onto an unbounded queue and OOMs the node (a resource-exhaustion DoS). At the cap the reader stops draining that socket → TCP flow-control pushes back on the sender (alive > crashed). A single legal-but-oversized frame is still admitted alone; no single peer may hold more than 1/4 of the budget. 0 = unbounded (legacy). SIZING pulls in two directions: the cap bounds the OOM working set (bigger cap = more RAM headroom needed) AND it bounds worst-case message latency — a full budget means ~cap/drain-rate of queued work ahead of every newly admitted frame, consensus frames included (a saturated 256M draining at 2 MiB/s is ~128s of delay). Size to satisfy both at your expected-worst drain rate; the default assumes a healthy drain (the design notes E5 records the trade and the sequenced hardening).")
	// The default is DERIVED from the transport's own constant rather than
	// restated, so the shipped value and the budget the transport's tests
	// exercise cannot drift apart.
	outboundCap := fs.String("outbound-cap", fmt.Sprintf("%dM", tcpnet.DefaultOutboundCap>>20), "bound the in-flight OUTBOUND message working set: frames this node has marshalled and handed to a delivery goroutine that have not yet reached the peer's socket. Each of those goroutines RETAINS its whole frame while it waits on the per-peer write mutex and then on a socket whose send buffer is already full, so a node producing faster than a link drains otherwise grows without limit and OOMs itself — measured in the field under composed impairment as monotone RSS growth to ~1 GiB with no plateau, against an unshaped control that stayed flat. Over the cap a frame is DROPPED, not queued: this admission runs on the single serialized loop, which must never block, and the transport's loss semantics already hand recovery to the core's timeouts. A peer with nothing in flight is never refused, so the budget bites only a link that is already backed up; no single peer may hold more than 1/4 of it. 0 = unbounded (legacy). SIZING: bigger cap = more RAM a backed-up link can pin; smaller cap = frames dropped sooner on a slow peer. It is a memory budget, never a security parameter.")
	serveFetched := fs.Bool("serve-fetched", false, "keep what this daemon's UI fetches and serve it back: the shards are hosted with storage proofs and ANNOUNCED under this node's durable identity at the root's placement keys. OFF by default because that announcement tells anyone who looks that this node fetched the root; off, a fetch keeps nothing and announces nothing")
	library := fs.Bool("library", false, "let this daemon's UI save links in a personal library (links.json in the store directory, readable only by this user). OFF by default because a link is the key that opens its file, so a saved one lets whoever gets this machine's disk read the files; the library is shown only to a tab carrying the UI's token, whatever -privacy says")
	carePublished := fs.Bool("care-published", false, "the daemon also repairs content published through its own UI. OFF by default because caring announces this node's durable identity as the new root's caretaker seconds after it commits, which links the publish to this node; hand the care link to another node to run -care instead")
	economy := fs.Bool("economy", false, "OPT IN to the S7 durability repair economy (default OFF — the economy is built and running in shadow; payout is opt-in until the delivery price lands, the roadmap): when on, a verified repair PAYS the new holder of a rebuilt shard from the object's own escrow, priced by the protocol formula c·shardBytes/(U/p) credits — the witnessed fetch price of the ONE shard that holder moves, which is the act the bounty pays for (F1, ; until 2026-09-12 the price was c·(k·shardBytes)/(U/p), the fetch cost of a reconstruction that on the remote-placement path the payee does not perform, and it over-paid the holder's own basis 10–60×; on the self-hold path, where the paramedic keeps the shard it rebuilt and IS the payee (selfHoldEligible), the new price under-pays it by a factor of k —) — × the rarest-shard multiplier (a shard below one credit of fetch, which now means any object under ~262 KB, pays ZERO and is counted in stats.BountyBaseZero) — a network-wide price, never an operator-set amount. Off, the serve auto-skim still fills escrows but no bounty disburses (the half-open state /api/status reports as bountyOn:false). Standing is never affected either way (Invariant A: credits fund durability, never consensus weight). The economy-ON config is what the confirming field runs + the red team exercise")
	fs.Parse(args)
	var joinedID ports.Hash
	var joinedDisplay string
	var joinedParams *chain.ConsensusParams
	// The removed reputation mode is refused before anything else a chain role does, -join's
	// genesis read included: the mode was never in the genesis, so only the flags carry it.
	if *validator || *floorBox || *economy {
		if err := reputationModeRemoved(*objective, *minRep); err != nil {
			return err
		}
	}
	// A trusted validator runs alone. -join's -quorum comes from the genesis, so before the read
	// only -attesters can be judged; the chain-role gate below judges both once the flags are final.
	if *validator {
		q := *quorum
		if *joinFlag {
			q = 0
		}
		if err := trustedRunsOneValidator(*objective, *minRep, q, *attesters); err != nil {
			return err
		}
	}
	if *joinFlag {
		var jerr error
		if joinedID, joinedDisplay, joinedParams, jerr = joinNetwork(fs, *storeDir, *bootstrap, *expectNetwork); jerr != nil {
			return jerr
		}
	} else if *expectNetwork != "" {
		return fmt.Errorf("-expect-network pins the network -join adopts; it needs -join")
	}
	var boxState *floorBoxState // a -floor-box daemon's audit progress, shared with the web UI
	if *floorBox {
		boxState = &floorBoxState{}
	}

	maintainerKeys, err := parseMaintainers(*maintainersFlag, *maintainerThreshold)
	if err != nil {
		return err
	}
	tokenIssuerIDs, err := parseNodeIDList("-token-issuers", *tokenIssuers)
	if err != nil {
		return err
	}
	if *maxBonded < 0 {
		return fmt.Errorf("-max-bonded %d: the cap is a count of validators, 0 for none", *maxBonded)
	}
	pinnedKeys, err := parseIssuerKeys(*tokenIssuerKeys)
	if err != nil {
		return err
	}
	if *strictPayloads && len(tokenIssuerIDs) > 0 {
		named := map[ports.NodeID]bool{}
		for _, id := range tokenIssuerIDs {
			named[id] = true
			if len(pinnedKeys[id]) == 0 {
				return fmt.Errorf("-token-issuer-keys: token issuer %s has no pinned publish key; a strict network checks every token signature against the genesis (print it with `silt id -store DIR -publish-key` on that node)", id)
			}
		}
		for id := range pinnedKeys {
			if !named[id] {
				return fmt.Errorf("-token-issuer-keys: %s is not one of -token-issuers", id)
			}
		}
	}
	if (len(tokenIssuerIDs) > 0 || *maxBonded > 0) && !*strictPayloads {
		return fmt.Errorf("this genesis opens bonding to strangers (-token-issuers or -max-bonded) without -strict-payloads: strangers who propose blocks could then put unchecked bytes into this network's chain. Create the network with -strict-payloads")
	}

	// Soft heap ceiling (flixz OOM mitigation): the field cohort OOM-crash-loops
	// on a 2 GB box from a large-but-bounded working set colliding with Go's
	// default 2×-heap GC target (not a hard leak — small-scale is stable). A
	// GOMEMLIMIT makes the GC reclaim before the kernel does, trading CPU for
	// staying alive. Diagnostic + attribution of the true footprint is separate
	// (-debug-addr); this keeps a node UP meanwhile.
	if *memLimit != "" {
		bytes, err := parseSize(*memLimit)
		if err != nil {
			return err
		}
		if bytes > 0 {
			rtdebug.SetMemoryLimit(bytes)
			fmt.Printf("mem-limit: soft heap ceiling %s (GC reclaims before this — prevents OOM crash-loops on a small box)\n", *memLimit)
		}
	}

	// Heap-profiling seam (diagnostic-only; off unless -debug-addr is set). This
	// is how we attribute the MATURING consensus-node memory footprint that OOMs
	// the field cohort — the daemon had no heap profile, which is why the wrong
	// structure got blamed (silt-oom-NOT-the-proof-map-FINDI-08-17). Edge
	// concern, cmd-only: net/http/pprof registers on http.DefaultServeMux.
	if *debugAddr != "" {
		go func() {
			// nil handler => DefaultServeMux, which net/http/pprof populates.
			if err := http.ListenAndServe(*debugAddr, nil); err != nil {
				fmt.Fprintf(os.Stderr, "debug pprof server: %v\n", err)
			}
		}()
		fmt.Printf("debug: pprof at http://%s/debug/pprof/ (heap attribution)\n", *debugAddr)
		// SIGUSR1 => write a heap profile to the store dir, for cloud nodes with
		// no reachable debug port (SSH in, `kill -USR1`, scp the file out).
		sig := make(chan os.Signal, 1)
		if hs := heapDumpSignals(); len(hs) > 0 { // none on Windows, which has no SIGUSR1
			signal.Notify(sig, hs...)
		}
		go func() {
			for range sig {
				path := filepath.Join(*storeDir, fmt.Sprintf("heap-%d.pprof", os.Getpid()))
				f, err := os.Create(path)
				if err != nil {
					fmt.Fprintf(os.Stderr, "heap dump: %v\n", err)
					continue
				}
				runtime.GC() // get up-to-date statistics
				if err := pprof.WriteHeapProfile(f); err != nil {
					fmt.Fprintf(os.Stderr, "heap dump: %v\n", err)
				}
				f.Close()
				fmt.Printf("debug: heap profile written to %s\n", path)
			}
		}()
	}

	// Identity is a keypair: NodeID = SHA-256(public key), persisted so
	// a daemon's reputation survives restarts.
	var ident *identity.Identity
	if *idSeed != 0 {
		ident = identity.FromSeed(*idSeed)
	} else {
		if err := os.MkdirAll(*storeDir, 0o755); err != nil {
			return err
		}
		var err error
		ident, err = identity.LoadOrCreate(filepath.Join(*storeDir, "identity.pem"))
		if err != nil {
			return err
		}
	}
	id := ident.NodeID()

	// -registry-only: the leanest public-registry role — serve a file-backed
	// registry over HTTPS and construct NO storage node (no DHT, chunk store, chain, or
	// caretaker). This returns before the node, transport, and everything downstream is
	// built, so a rendezvous registry runs at minimal cost. Blocks until the process is
	// stopped.
	writers, werr := parseWriters(*writersFlag)
	if werr != nil {
		return werr
	}

	if *registryOnly {
		if *serveRegistry == "" {
			return fmt.Errorf("-registry-only needs -serve-registry <addr> (the address to serve the registry on)")
		}
		if err := os.MkdirAll(*storeDir, 0o755); err != nil {
			return err
		}
		freg, err := fileregistry.Open(filepath.Join(*storeDir, "registry.jsonl"))
		if err != nil {
			return err
		}
		bound, shutdown, err := httpregistry.ServeTLS(*serveRegistry, ident, freg, httpregistry.WithClientRate(*registryRate), httpregistry.WithPublishers(writers))
		if err != nil {
			return startupBind(err)
		}
		defer shutdown()
		fmt.Printf("registry-only: %s serving a file-backed registry at https://%s (no storage node)\n", id, bound)
		fmt.Println("serving; Ctrl-C to stop")
		select {} // block until the process is stopped; the registry server runs in its own goroutine
	}

	loop := eventloop.New()
	tr, err := tcpnet.New(loop, ident, *listen)
	if err != nil {
		return startupBind(err)
	}
	// Bound the inbound working set so a fast/adversarial sender can't OOM the
	// single loop (the MATURING crash-loop root cause). The documented "0 =
	// unbounded" sentinel is handled at the flag level (parseSize requires a
	// positive size — the same pattern as -capacity in client.go).
	if *inboundCap != "" && *inboundCap != "0" {
		cap, err := parseSize(*inboundCap)
		if err != nil {
			return err
		}
		tr.SetInboundCap(cap)
		fmt.Printf("inbound-cap: %s in-flight message budget (backpressure over cap; a flood stalls, doesn't OOM)\n", *inboundCap)
	}
	// And bound the OUTBOUND working set, which is the same failure at the other
	// end of the wire: every frame handed to a delivery goroutine is retained
	// until it reaches the peer's socket, so a link that stops draining pins
	// frames without limit. Over the cap a frame is dropped rather than queued —
	// Send runs on the loop and must not block (tcpnet/outbound.go).
	if *outboundCap != "" && *outboundCap != "0" {
		cap, err := parseSize(*outboundCap)
		if err != nil {
			return err
		}
		tr.SetOutboundCap(cap)
		fmt.Printf("outbound-cap: %s in-flight frame budget (a backed-up link drops frames, doesn't OOM)\n", *outboundCap)
	}
	if *advertise != "" {
		tr.SetAdvertise(*advertise)
	}
	var store ports.ChunkStore
	if err := useStoreTempDir(*storeDir); err != nil {
		return err
	}
	disk, err := diskstore.Open(*storeDir)
	if err != nil {
		return err
	}
	store = disk
	// -cache: an in-RAM read cache just above disk and below capacity
	// accounting, so hot chunks skip the disk read and the per-read hash
	// re-verify. Off by default; capstore stays outermost so it still
	// reports capacity.
	if *cacheSize != "" {
		budget, err := parseSize(*cacheSize)
		if err != nil {
			return err
		}
		if budget > 0 {
			store = cachestore.Open(store, budget)
			fmt.Printf("cache: %s hot-chunk read cache (hits skip disk + re-verify)\n", *cacheSize)
		}
	}
	if *capacity != "" {
		pledge, err := parseSize(*capacity)
		if err != nil {
			return err
		}
		capped, err := capstore.Open(store, pledge)
		if err != nil {
			return err
		}
		store = capped
		used, total := capped.Capacity()
		fmt.Printf("pledge: %d / %d bytes used\n", used, total)
	}
	// -privacy is parsed HERE, before the node config, because it now governs the wire as
	// well as the HTTP surface. It is parsed whether or not
	// a UI is served: the help text promises a bad value refuses to start, and a
	// refusal that depended on -ui being set would let `silt daemon -privacy=bogus`
	// boot.
	privacyOn, err := parsePrivacyFlag(*privacyFlag)
	if err != nil {
		return err
	}
	// Base on DefaultConfig so new fields are inherited, not silently
	// dropped to their zero value (this is how demand-dispersion was
	// off in the daemon and the fetch-retry shipped inert). Override
	// only what the daemon genuinely needs to differ on.
	cfg := node.DefaultConfig()
	cfg.PublishWorkCounters = !privacyOn
	cfg.AdvertiseRelease = uint32(*advertiseRelease)
	cfg.RequestTimeout = ports.Duration(2 * time.Second) // patient vs the 500ms default (real WAN)
	cfg.BondAuditInterval = ports.Duration(*bondAudit)
	cfg.RepairInterval = ports.Duration(*repairInterval)
	cfg.BootstrapRetryInterval = ports.Duration(*bootstrapRetry)
	cfg.RequestTimeout = ports.Duration(*requestTimeout)
	cfg.RequestRetries = *requestRetries
	cfg.RequestBackoff = ports.Duration(*requestBackoff)
	cfg.HolderDialTimeout = ports.Duration(*holderDialTimeout)
	cfg.BondLabelSamples = *bondLabelK
	cfg.MaxBondRegBytesPerBlock = *maxBondRegBytes
	cfg.MaxEntryBytesPerBlock = *maxEntryBytes
	cfg.ProposeDelay = ports.Duration(*proposeDelay)
	// SOURCE GATE: the two budgets above are PROPOSER-SIDE ONLY, and
	// chain.SlashesBytesCap — a consensus validity rule every validator enforces — was
	// derived from their DEFAULTS. Refuse a configuration that breaks that derivation,
	// because past the boundary a real double-signer's evidence exceeds the cap and the
	// equivocator keeps its seat. Runtime cover: core/node this gate drives the
	// boundary both ways; cmd/silt
	// TestShippedSlashCapFlagDefaultsAndTheRefusalText drives this refusal. Owner
	// The route is closed.
	if err := node.CheckSlashEvidenceHeadroom(cfg); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	// THE FLOOR-BOX POSTURE, refused rather than silently resolved where it contradicts itself.
	// A node keeps a chain replica or it validates by proof; a build that tried to be both would
	// have two sources for every committed read and no rule saying which wins. And a box with no
	// providers is not a box that stalls safely — it is a box that can never audit anything, which
	// an operator should learn at start-up and not from a log line every ten seconds.
	var floorProviders []ports.NodeID
	if *floorBox {
		if *validator {
			return errors.New("-floor-box and -validator are mutually exclusive: a floor box keeps NO chain replica and validates by proof against witnesses, which is the whole posture. Drop one")
		}
		for _, raw := range strings.Split(*witnessFrom, ",") {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			pid, perr := ports.ParseHash(strings.TrimSpace(raw))
			if perr != nil {
				return fmt.Errorf("-witness-from %q: %w", raw, perr)
			}
			floorProviders = append(floorProviders, pid)
		}
		if len(floorProviders) == 0 {
			return errors.New("-floor-box needs at least one -witness-from provider: the box holds no tree, so every committed read it makes comes from one. They are not trusted — a provider that lies or vanishes stalls this box and can never make it accept — but with none configured there is nothing to audit against at all")
		}
		// THE ANCHOR RULE. A floor box's Accept counts — it is the full node's verdict, reached
		// from committed roots and witnesses — so where it is anchored decides which history it
		// says yes to. Anchored on a provider's reported head, it would inherit that provider's
		// choice; anchored on a block the operator chose, it inherits nothing. Same idiom as the
		// cold-start refusal: the safe configuration is the only one that starts.
		// The anchor is this release's checkpoint for the network or the operator's newer
		// -ws-checkpoint, decided once the box knows the network's identity (floorBoxAnchor);
		// a network the release does not know needs the flag.
		if strings.TrimSpace(*wsCheckpoint) != "" {
			if _, _, cpErr := parseCheckpoint(*wsCheckpoint); cpErr != nil {
				return fmt.Errorf("-floor-box -ws-checkpoint: %w", cpErr)
			}
		}
	} else if strings.TrimSpace(*witnessFrom) != "" {
		return errors.New("-witness-from is only meaningful with -floor-box: a node that keeps its own replica reads committed state from it, never from a provider")
	}
	// A REPAIR JUDGE FOLLOWS THE CHAIN. With -economy this node judges repair claims and
	// pays bounties, and it pays only a claimant the chain shows bonded, so it must read
	// committed bonds. A validator already holds a replica; any other economy node keeps a
	// NON-VOTING one (node.FollowChain) under the same consensus flags as the network.
	// A floor box keeps no replica, so it cannot judge.
	if *economy && *floorBox {
		return errors.New("-economy and -floor-box are incompatible: a repair judge pays only a claimant the chain shows bonded, so it keeps a chain replica, and a floor box keeps none")
	}
	// SO DOES A NODE THAT HONOURS ON-CHAIN TAKEDOWNS: the listings are on the chain, so without a
	// replica the flag would name curators and never act on one.
	honoursChain := *honorCuratorsFlag != "" || *honorRevocations
	if honoursChain && *floorBox {
		return errors.New("-honor-curators and -honor-chain-revocations need the chain the takedowns are listed on, and a floor box keeps none: use -denylist on a floor box")
	}
	follow := (*economy || honoursChain) && !*validator
	// SOURCE GATE, canon rule 8 first arm: the publish default must stay at or above the
	// chunk size that pays a non-zero repair bounty, or the publish warning's threshold
	// falls to 0 and the whole disclosure — ZERO arm included — goes permanently silent.
	// Pure local arithmetic over two compile-time constants, so it is a refusal, not
	// committed state. F1 cut the margin from 235,945 B to
	// 16 B, which is what turned this from a comment into an assertion. Not gated on
	// -economy: the publisher needs the disclosure whether or not this node pays bounties.
	if err := checkBountyDisclosureHeadroom(int64(pipeline.DefaultChunkSize), minBountyChunkBytes()); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	cfg.BondMaxAnswerLatency = ports.Duration(*bondAnswerLatency) // C1 recompute deterrent (BREAK 1 / A5); soft, generous
	cfg.RepairEconomy = *economy                                  // S7 repair-bounty payout; opt-in, default OFF (Invariant A untouched)
	// Self-certifying provider records (M0 H5): ON by default so a node can't
	// fabricate DHT provider records for identities that never announced — records
	// are signed by the provider and re-verified on lookup. Records carry an expiry
	// (freshness) tied to the wall clock. -signed-providers=false drops to the
	// legacy unsigned path (a trusted/demo swarm only).
	cfg.RequireSignedProviders = *signedProviders
	cfg.ProviderRecordTTL = ports.Duration(*signedProviderTTL)
	cfg.DHTDomainCap = *dhtDomainCap // failure-domain diversity for eclipse resistance (H5-B)
	cfg.Domain = *domain             // this node's failure-domain label (H5-B DHT diversity + committed in the bond for the A-axis C2 metric)
	// The anti-release floor is SAFE-BY-DEFAULT on the objective/open path (M0
	// Shipping the mechanism but defaulting it OFF left a
	// doc-following open validator admitting a sub-floor, releasable bond to full
	// standing — "fixed but off by default" is not fixed. So it gets the same
	// treatment -objective already has: auto-on for an untrusted swarm -min-rep
	// > 0), and an operator can still opt out EXPLICITLY with -min-bond-floor 0
	// (a trusted/demo swarm, where objective mode is off anyway).
	//
	// The derived value follows DerivedBondFloor: a plot must be too big to
	// re-seal inside the anti-release COMPUTE window (AntiReleaseComputeWindow,
	// NOT the transport -request-timeout — build-immutable #3/#4), else it can be
	// released and recomputed just-in-time. At bond.PlotSealThroughput (~270 MB/s)
	// and the ~2s compute window that is ~540 MiB, so the default carries ~2x margin.
	// On a network whose every bond is a stacked plot the floor is DerivedStackedBondFloor
	// (256 MiB): recomputing a stacked plot is sequential through every layer.
	floorSet, ttlSet, byzSet, marginSet, epochSet, quorumSet := false, false, false, false, false, false
	bondSet, tokensSet, grantSet, matureBondedSet, matureWindowSet := false, false, false, false, false
	matureValidatorsSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mature-validators":
			matureValidatorsSet = true
		case "mature-bonded":
			matureBondedSet = true
		case "mature-window":
			matureWindowSet = true
		case "grant-capacity", "grant-per-hour":
			grantSet = true
		case "require-tokens":
			tokensSet = true
		case "bond":
			bondSet = true
		case "min-bond-floor":
			floorSet = true
		case "bond-ttl":
			ttlSet = true
		case "byzantine-quorum":
			byzSet = true
		case "quorum":
			quorumSet = true
		case "operator-margin":
			marginSet = true
		case "epoch-blocks":
			epochSet = true
		}
	})
	explicitFloor, ferr := parseSize(*minBondFloor)
	if ferr != nil {
		explicitFloor = 0
	}
	// objectivePath mirrors the decision made later for the chain config (see
	// useObjective): objective fork-choice is the default for an untrusted
	// VALIDATOR, auto-off when trusted. A node that neither keeps a replica nor
	// validates by proof claims no consensus standing, so the floor never applies
	// to it.
	//
	// A FOLLOWER IS ON THIS PATH for the same reason: it keeps a replica it never votes
	// on, validated under the rules the validators committed into genesis.
	//
	// A FLOOR BOX IS ON THIS PATH. It keeps no replica, but it judges blocks under
	// the objective rules, and every value derived from this decision is committed
	// into the genesis those rules are read from. A box excluded here derives a
	// DIFFERENT genesis hash from the validators it audits — the network identity
	// rule working exactly as intended, refusing a configuration nobody is running —
	// so it would stall on every block and never say why in terms an operator could
	// act on.
	objectivePath := (*validator || *floorBox || follow) && *objective && *minRep > 0
	effFloor, defaulted := effectiveBondFloor(floorSet, explicitFloor, objectivePath, true)
	var matureBondedBytes int64
	if matureBondedSet && strings.TrimSpace(*matureBonded) == "0" {
		// The documented "no floor": parseSize refuses a zero size (a zero pledge or bond is a
		// mistake), so the flag's own documented opt-out crash-looped every node that passed it —
		// the maturing field topology does, and the whole opt-in sheet could not start.
		matureBondedBytes = 0
	} else if matureBondedSet {
		var perr error
		if matureBondedBytes, perr = parseSize(*matureBonded); perr != nil {
			return fmt.Errorf("-mature-bonded %q: %w", *matureBonded, perr)
		}
	} else if objectivePath {
		matureBondedBytes = DerivedMatureBondedBytes
		fmt.Printf("consensus: mature-bonded defaulted to %d TiB for this untrusted (objective) swarm — the launch anchors shed only once that much non-anchor storage is bonded, so one operator cannot trip the shed with many small bonds. Override with -mature-bonded, identically across the swarm (0: no floor, safe only for a trusted or demo swarm)\n", DerivedMatureBondedBytes>>40)
	}
	// The bond itself gets the same safe-by-default treatment as the floor that
	// judges it. Shipping a default BELOW the floor this same code arms produced a
	// stock validator that refused its own defaults: the operator sees a bond
	// rejected for being under a limit nobody chose and the binary derived. The
	// default now follows the floor, so the two cannot disagree, and it tracks the
	// derivation rather than a literal that drifts when the seal rate is re-measured.
	// An EXPLICIT sub-floor -bond still refuses, which is the case that means what it
	// says: an operator asked for a bond that earns no standing.
	if bsz, err := parseSize(*bondSize); err == nil {
		if eff, bondDefaulted := effectiveBondSize(bondSet, bsz, objectivePath, effFloor); bondDefaulted {
			*bondSize = fmt.Sprintf("%d", eff)
			fmt.Printf("bond: -bond defaulted to %d MiB for this untrusted (objective) swarm — the shipped default is below the anti-release floor armed above, and a bond under that floor earns NO standing. Override with -bond (an explicit bond below the floor is refused, not silently raised).\n", eff>>20)
		}
	}
	if defaulted {
		fmt.Printf("bond: anti-release floor defaulted to %d MiB for this untrusted (objective) swarm — a smaller plot could be released and re-sealed within the anti-release compute window (%s × plot throughput; independent of -request-timeout). Override with -min-bond-floor (0 disables; safe only for a trusted/demo swarm).\n", effFloor>>20, AntiReleaseComputeWindow)
	}
	// The bond TTL gets the same safe-by-default treatment as the floor (H2 /):
	// left OFF it admitted release-and-coast — a validator registers a bond once,
	// releases the plot, and keeps voting forever off a single one-time proof. On
	// the objective path it now decays un-renewed standing by default; the paired
	// non-proposer renewal path (node.SubmitBondRenewal, driven by the chain-sync
	// sweep) lets an honest attest-only validator renew without proposing, so the
	// default costs no liveness.
	effTTL, ttlDefaulted := effectiveBondTTL(ttlSet, *bondTTL, objectivePath)
	matureWindowBlocks := *matureWindow
	if !matureWindowSet && objectivePath && effTTL > 0 {
		matureWindowBlocks = DerivedMatureWindowCycles * effTTL
		fmt.Printf("consensus: mature-window defaulted to %d blocks (%d bond re-proof cycles of %d) for this untrusted (objective) swarm — the launch anchors shed only after the network stays mature that long, so the storage that trips the shed must be held and re-proved, not borrowed for a moment. Override with -mature-window, identically across the swarm (0: shed at once, safe only for a trusted or demo swarm)\n",
			matureWindowBlocks, DerivedMatureWindowCycles, effTTL)
	}

	// No window below the witnessable format. Heights from 1 up to an era-4
	// activation mint the earlier formats, and those formats carry two defects a
	// launched network must never be exposed to: the committed state root covers
	// the seating map while the seating itself is read from a block's own
	// attestations, which are signatures OVER the hash that covers that root. The
	// consequences are that no block can seat a validator the chain has not already
	// seen — so the set cannot grow, the maturity coefficient is frozen and the
	// launch anchors never shed — and that a history rewritten to carry a different
	// seating hashes identically to ours, which the finality gate, fork-choice and
	// the checkpoint all compare by hash and so cannot tell apart.
	//
	// The witnessable format resolves both by taking the seating from a carrier of
	// precommits over the PARENT, which is folded into the hash and known before
	// signing. Activation at height 1 is the shipped default; anything later opens
	// the window deliberately, and there is no configuration in which that is the
	// right thing to do.
	if *era4Activation != 1 {
		return fmt.Errorf("-era4-activation-height %d would run heights 1..%d on a pre-witnessable block format. "+
			"Those formats commit the seating map in the state root while reading the seating from the block's own "+
			"attestations, which sign over the hash covering that root: no block can seat a validator the chain has "+
			"not already seen, so the validator set cannot grow, the network never matures and the launch anchors "+
			"never shed their bond-free eligibility — and a history rewritten to carry a different seating hashes "+
			"identically, so the finality gate cannot refuse it. Set -era4-activation-height=1 (the default)",
			*era4Activation, *era4Activation-1)
	}
	if *era3Activation != 1 {
		return fmt.Errorf("-era3-activation-height %d must be 1 (the default): era 4 layers on top of era 3 and "+
			"activates at height 1, so any other era-3 height either contradicts that or opens a window on a "+
			"block format whose validator set cannot grow", *era3Activation)
	}

	if ttlDefaulted {
		fmt.Printf("bond: objective re-challenge TTL defaulted to %d blocks for this untrusted (objective) swarm — standing lapses this many blocks after a validator's latest bond proof unless it renews, so a released plot can't keep voting. Override with -bond-ttl (0 disables; safe only for a trusted/demo swarm).\n", effTTL)
	}
	// Byzantine quorum sizing gets the same safe-by-default treatment (H4): a fixed
	// quorum loses quorum-intersection safety as the validator set grows, so an
	// untrusted objective validator sizes the commit quorum at the Byzantine
	// threshold unless the operator opts out. It only ever raises the bar.
	effByz, byzDefaulted := effectiveByzantineQuorum(byzSet, *byzantineQuorum, objectivePath)
	if byzDefaulted {
		fmt.Println("consensus: Byzantine quorum sizing defaulted ON for this untrusted (objective) swarm — a commit needs a supermajority of the qualified bonded set so two quorums always share an honest validator. Override with -byzantine-quorum=false (safe only for a trusted swarm).")
	}
	// The C2 operator margin M gets the same safe-by-default treatment: shipping the
	// split-defense mechanism but defaulting M=1 left an untrusted objective swarm
	// with ZERO margin against one operator splitting real stake across NodeIDs to
	// fake decentralization — the Invariant-B footgun ("safe config is the default").
	// It only ever RAISES the bar to shed the training wheels (a splitter must clear
	// mature-validators×M distinct bonds), so an auto-armed M>1 never weakens an
	// existing config. M stays an honest heuristic (on-chain data carries no operator
	// label); this defaults it to a conservative value, tunable per deployment.
	effMargin, marginDefaulted := effectiveOperatorMargin(marginSet, *operatorMargin, objectivePath)
	if marginDefaulted {
		fmt.Printf("consensus: operator-margin defaulted to %d for this untrusted (objective) swarm — the C2 maturity shed discounts the bond-distinct Nakamoto coefficient by M, so one operator splitting real stake across ~M NodeIDs cannot fake the decentralization that sheds the launch anchors. Override with -operator-margin (1 = no split margin; safe only for a trusted/single-operator swarm).\n", effMargin)
	}
	// The mature-phase epoch gets the same safe-by-default treatment: without
	// it the post-handoff finality quorum is recomputed live from the
	// churning bond ledger, which forfeits the quorum-intersection safety
	// that makes a §3 super-quorum final. Consensus-critical — every
	// validator in the swarm must run the same value, which the shared
	// default provides; an explicit 0 opts a trusted/demo swarm out.
	effEpoch, epochDefaulted := effectiveEpochBlocks(epochSet, *epochBlocks, objectivePath)
	if epochDefaulted {
		fmt.Printf("consensus: epoch-blocks defaulted to %d for this untrusted (objective) swarm — after the young→mature handoff the finality quorum and validator set are frozen per epoch (rotated at finalized boundary blocks), so churning bonds cannot let two conflicting commits finalize against two different sets. Override with -epoch-blocks, identically across the swarm (0 disables; safe only for a trusted/demo swarm).\n", effEpoch)
	}
	if effFloor > 0 {
		cfg.MinBondBytes = effFloor
		// Only a node that bonds can earn standing: a storage-only node (a -join joiner, say, which
		// adopts the network's floor) registers no bond, so its -bond is not judged.
		if bsz, _ := parseSize(*bondSize); bsz < effFloor && *lowbondPropose == "" && (*validator || *floorBox) {
			// Fail closed rather than let the operator run a validator that
			// silently earns nothing — mirrors the -bond/-min-bond check below.
			// -lowbond-propose is the one exception: that adversary exists to be
			// under-bonded, so an honest validator can be shown refusing it.
			return fmt.Errorf("bond: -bond (%s) is below the anti-release floor (%d MiB), so this validator would earn NO standing: raise -bond, or pass -min-bond-floor 0 to accept sub-floor bonds (trusted/demo swarms only)", *bondSize, effFloor>>20)
		}
	}
	clk := walltime.New(loop)
	nd := node.New(id, cfg, clk, tr, store)
	scratch, err := openScratch(*storeDir)
	if err != nil {
		return err
	}
	nd.SetScratchStore(scratch)
	nd.SetSigner(ident.Signer()) // sign self-certifying provider records (H5), not just chain blocks
	nd.SetFloorNotice(func(line string) { fmt.Println(line) })
	// A proven weak-subjectivity gap is fatal, not a retry loop: print the remedy and exit.
	nd.SetOnWeakSubjectivity(weakSubjectivityExit)
	// The DHT eclipse cap reads the transport's observed (class, group) per peer
	// — never the declared -domain label. Shadow by default: counted, never
	// applied. The reserve is refused below K/2 (the table would clamp it; the
	// flag is refused so the operator sees it).
	addrMode, err := parseAddressCapMode(*dhtAddressCap)
	if err != nil {
		return err
	}
	if *dhtAddressReserve < (cfg.K+1)/2 || *dhtAddressReserve > cfg.K {
		return fmt.Errorf("-dht-address-reserve %d must be in [K/2, K] = [%d, %d] (research-verified floor; below K/2 the adversary owns a bucket majority for free via honest relays)", *dhtAddressReserve, (cfg.K+1)/2, cfg.K)
	}
	tr.SetAddressWidth(*dhtAddressWidth, 32)
	if *serveRate != "" || *serveDaily != "" {
		var rate, daily int64
		var serr error
		if *serveRate != "" {
			if rate, serr = parseSize(*serveRate); serr != nil {
				return fmt.Errorf("-serve-rate: %w", serr)
			}
		}
		if *serveDaily != "" {
			if daily, serr = parseSize(*serveDaily); serr != nil {
				return fmt.Errorf("-serve-daily: %w", serr)
			}
		}
		nd.SetServeLimits(rate, daily)
		if daily > 0 {
			// The day's served total is saved in the store, so a restart does not reset it.
			if err := nd.SetServeDayStore(servestore.New(filepath.Join(*storeDir, "serve-day.json"))); err != nil {
				return fmt.Errorf("-serve-daily: %w", err)
			}
		}
		who := "every peer"
		if *writersFlag != "" {
			who = "peers outside -writers"
		}
		fmt.Printf("serve limits: %s per peer per second, %s per UTC day, for %s\n", orNone(*serveRate), orNone(*serveDaily), who)
	}
	if ipRate, ierr := serveAddressRate(*serveIPRate, *serveRate); ierr != nil {
		return ierr
	} else if ipRate > 0 {
		nd.SetServeAddressRate(ipRate, tr)
		fmt.Printf("serve limits: %d bytes per second per peer address (direct connections; a relayed peer has its identity's limit)\n", ipRate)
	}
	if writers != nil {
		open, pinned := writerKinds(len(tokenIssuerIDs) > 0)
		tr.SetWriters(writers, open)
		nd.SetWriterOracle(tr)
		if ids, ierr := parseWriterIDs(*writerIDsFlag); ierr != nil {
			return ierr
		} else if len(ids) > 0 {
			tr.SetWriterIDs(ids, pinned)
			if len(tokenIssuerIDs) > 0 {
				fmt.Printf("writers: repair and credit lanes only from %d listed node identit(ies)\n", len(ids))
			} else {
				fmt.Printf("writers: registrations, consensus, repair and credit lanes only from %d listed node identit(ies)\n", len(ids))
			}
		}
		if len(tokenIssuerIDs) > 0 {
			fmt.Printf("writers: only %s may write to this node; anyone else may join, read, serve, bond and take part in consensus (publishing is closed to this network's %d token issuers)\n", *writersFlag, len(tokenIssuerIDs))
		} else {
			fmt.Printf("writers: only %s may write to this node; anyone else may join, read and serve (lookups, fetches, chain sync, witnesses) and nothing more\n", *writersFlag)
		}
	}
	nd.SetPeerClassifier(tr)
	nd.SetAddressKeyer(tr) // per-address rules: one starting stacked-plot commit per address in the queue
	nd.SetAddressDiversity(addrMode, *dhtDomainCap, *dhtRelayCap, *dhtAddressReserve)
	nd.Table().SetTableGroupCap(10) // geth's bucketIPLimit shape: one /24 holds at most 10 entries table-wide
	paidPrefixes := 0
	if *dhtDomainCap > 0 {
		paidPrefixes = (*dhtAddressReserve + *dhtDomainCap - 1) / *dhtDomainCap
	}
	fmt.Printf("dht-address-cap: %s — cap_direct=%d cap_relay=%d reserve=%d (K=%d): eclipse floor per bucket = %d paid /%d prefixes + %d free slots; IPv6 /32; loopback/link-local exempt, RFC1918 classified%s\n",
		addrMode, *dhtDomainCap, *dhtRelayCap, *dhtAddressReserve, cfg.K, paidPrefixes, *dhtAddressWidth, cfg.K-*dhtAddressReserve,
		map[bool]string{true: " (shadow: counting would-be refusals, refusing nothing)", false: ""}[addrMode == dht.AddressCapShadow])
	if addrMode == dht.AddressCapShadow {
		// The shadow run's evidence, in the log a field run collects: what the cap WOULD have
		// refused at the shipped settings. Turning the cap on is an owner's decision that rests on
		// these numbers, and a node without -ui otherwise reports them nowhere.
		var tally func()
		tally = func() {
			fmt.Println(addressCapShadowTally(nd.Table().ShadowRefusals(), *dhtAddressReserve, *dhtRelayCap, nd.Table().Size()))
			clk.AfterFunc(addressCapTallyEvery, tally)
		}
		clk.AfterFunc(addressCapTallyEvery, tally)
	}
	if *blockPeers != "" {
		var blocked []ports.NodeID
		for _, s := range strings.Split(*blockPeers, ",") {
			if s = strings.TrimSpace(s); s != "" {
				bid, berr := ports.ParseHash(s)
				if berr != nil {
					return fmt.Errorf("-block-peers %q: %w", s, berr)
				}
				blocked = append(blocked, bid)
			}
		}
		nd.SetBlockedPeers(blocked)
		fmt.Printf("⚠ PARTITION: -block-peers set — dropping all traffic to/from %d peer(s) (test-harness / field-drill, never a real deployment)\n", len(blocked))
	}
	// The content-serving axis has two spellings: the positive
	// -serve-content 's composable form and the older negative -freeload.
	// They must agree — an operator who passes both with opposite senses
	// stated two different intents, so refuse loudly rather than pick one
	// (S3: no silent resolution of a contradictory config).
	serveContentSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "serve-content" {
			serveContentSet = true
		}
	})
	refusesContent, err := resolveContentServing(*serveContent, serveContentSet, *freeload)
	if err != nil {
		return err
	}
	if refusesContent {
		nd.SetFreeload(true)
		// Both spellings on one line, on purpose: `freeload: ON` is a
		// STABLE marker the e2e harness (and any operator tooling) greps
		// for, so the rename must not silently break it — an announced line
		// is an observable contract (S5). The new positive-axis name leads
		// because that is how the tier profile is now composed.
		fmt.Println("serve-content: OFF (freeload: ON) — this node refuses to store or serve content (registry/relay/routing only)")
	}
	if *archive {
		fmt.Println("archive: ON — ARCHIVAL tier: every heavy bond proof retained to genesis, so this node can serve the deep history a pruning swarm has shed (O(all history) resident — not for the 2 GB box)")
	}

	// -log/-debug: dlog adds the daemon's own milestones (discovery,
	// bootstrap to the same artifact the node and transport narrate
	// to.
	// A node that honours listed takedowns logs by default too: the log is where each removal's
	// receipt is recorded, and an operator must be able to show it.
	level, logOn, err := resolveLogLevel(*logLevel, *debug, *validator || honoursChain)
	if err != nil {
		return err
	}
	var lg *logfile.Sink
	if logOn {
		if lg, err = openLog(*storeDir, level, tr, nd); err != nil {
			return err
		}
		defer lg.Close()
	}
	dlog := func(event string, kv ...any) {
		if lg != nil {
			lg.Log(ports.LogInfo, event, kv...)
		}
	}
	// persist each hosted chunk's storage proof so a restart re-announces
	// coded shards under the right column key (AnnounceHeld, below, reads the
	// reloaded proofs) — otherwise a disk full of content is invisible until
	// re-hosted. The reload is scheduled LAZILY onto the event loop (below), so a
	// large store does not stall startup before the relay/registry listeners bind
	// (flixz F3: ~9 min of downtime scanning a 14 GB store synchronously).
	if pf, perr := diskproofs.Open(filepath.Join(*storeDir, "proofs")); perr != nil {
		return perr
	} else {
		// Bound resident proof RAM to O(hot): the node keeps tiny metadata for
		// every held chunk, but the full proofs (the Merkle path, which grows with
		// the object) live on disk and page into this bounded cache only to serve
		// or audit. Without it a disk full of chunks pins one full proof each in
		// RAM and OOM-crash-loops the daemon (the field-corroborated fix).
		var ps ports.ProofStore = pf
		if budget, berr := parseSize(*proofCacheSize); berr != nil {
			return berr
		} else if budget > 0 {
			ps = proofcache.Open(pf, budget)
			fmt.Printf("proof-cache: %s hot-proof RAM budget (rest page from disk to serve/audit)\n", *proofCacheSize)
		}
		nd.SetProofStore(ps)
		// The O(store) proof-maturation scan runs ASYNC in bounded batches on the
		// event loop (StartProofReload) — it never blocks startup, so the relay +
		// registry listeners below bind immediately (a public node's registry/relay
		// were connection-refused for ~9 min after every restart on a 14 GB store)
		// and proofMeta matures lazily while the daemon serves. An announce that
		// races the scan self-corrects on the next reprovide sweep.
		//
		// THE OPERATOR DENYLIST PURGE HAS NO NEXT SWEEP TO CORRECT IT, so it runs from
		// the completion callback rather than at config time. EnforceDenylist sweeps
		// proofMeta, which this scan is still filling, so the config-time call below
		// found an empty index on every restart and purged nothing while reporting that
		// it was honoring the list. The denied bytes stayed on disk. SetDenylist happens
		// later in this same synchronous startup, and the loop does not turn until
		// startup finishes, so the list is always in place before this fires.
		nd.StartProofReload(func() {
			if purged := nd.EnforceDenylist(); purged > 0 {
				fmt.Printf("denylist: purged %d held chunk(s) once the proof index finished loading\n", purged)
			}
			// AND RE-ANNOUNCE, for the reason stated above this block: AnnounceHeld reads
			// the reloaded proofs to derive each chunk's PLACEMENT key (its column key when
			// coded), and that is where readers look. The startup AnnounceHeld now runs
			// BEFORE this scan fills the index, so it falls back to announcing every chunk
			// under its BARE id — "a disk full of content is invisible until re-hosted",
			// exactly as that comment warns. StartReprovide eventually corrects it, but not
			// for up to half a provider-record TTL after boot, and a reader that looks in
			// between finds nothing. Announcing once here closes that window at its source.
			// Ordered AFTER the purge so denied chunks are gone before anything advertises
			// them. AnnounceHeld is idempotent — the reprovide sweep calls it on a timer.
			nd.AnnounceHeld(func(count int) {
				if count > 0 {
					fmt.Printf("re-announced %d held chunks under their placement keys\n", count)
				}
			})
		})
	}
	// persist the bond plot so a restart reloads (and re-verifies) it
	// instead of re-plotting the deliberately-expensive dataset. Attach before
	// EnableBond, below, which loads-or-plots through it.
	if pl, perr := diskplot.Open(filepath.Join(*storeDir, "plot")); perr != nil {
		return perr
	} else {
		nd.SetPlotStore(pl)
	}
	// obs is lg as a nullable interface (a typed-nil *Sink would pass
	// the adapters' nil checks and then explode).
	var obs ports.Logger
	if lg != nil {
		obs = lg
	}
	// A task that panics on the node's thread (e.g. handling a malformed
	// frame that reaches a decoder) fails that task, not the daemon — and
	// says so, loudly. Any such panic is a top-severity bug until fixed.
	loop.OnPanic = func(r any) {
		ports.LogIf(obs, ports.LogError, "recovered panic on node thread", "panic", r)
	}

	// Single-goroutine latency instrumentation: timing as evidence.
	// The event loop is the one serialization point, so
	// timing each task names the handler that eats the node's thread — or, via
	// the watchdog, one that HANGS it, with a stack dump of where it is stuck.
	// This is the observability that a starved MATURING field run lacked (the
	// per-issuer gather legs were debug-gated), and the per-kind window summary
	// IS the goroutine-budget decomposition (which message kind dominates).
	// Thresholds are deliberately conservative; a single task on this thread
	// blocking others for >250ms is already notable, and >15s means downstream
	// requests (8s transport deadline) are already timing out behind it.
	loop.SlowThreshold = 250 * time.Millisecond
	loop.OnSlow = func(label string, d time.Duration) {
		ports.LogIf(obs, ports.LogWarn, "eventloop task slow (node thread blocked)", "kind", label, "ms", d.Milliseconds())
	}
	loop.HangThreshold = 15 * time.Second
	loop.OnHang = func(label string, d time.Duration, stack []byte) {
		ports.LogIf(obs, ports.LogError, "eventloop task HANG — node thread stuck", "kind", label, "seconds", int64(d/time.Second), "stack", string(stack))
	}
	// Queue-wait is the causal signal: a task can execute fast yet
	// blow a downstream deadline purely by WAITING behind a saturated thread. 2s is
	// well under the 8s request-timeout, so a token blind-sign that waited this long
	// is on its way to timing out — logged always-on (it only fires on pathology).
	loop.QueueWaitThreshold = 2 * time.Second
	loop.OnQueueWait = func(label string, wait time.Duration) {
		ports.LogIf(obs, ports.LogWarn, "eventloop task waited (thread saturated)", "kind", label, "wait_ms", wait.Milliseconds())
	}
	// The per-window budget decomposition is diagnostic detail (a line per active
	// kind every 30s) — debug-level by default (off at steady state), raised to
	// INFO by -loop-budget so a load run captures the full per-handler breakdown
	// WITHOUT the -log debug firehose (whose synchronous on-loop writes would skew
	// the very measurement). Carries execution time (cause) AND queue-wait (effect).
	budgetLevel := ports.LogDebug
	if *loopBudget {
		budgetLevel = ports.LogInfo
	}
	loop.SummaryEvery = 30 * time.Second
	loop.OnSummary = func(window time.Duration, stats map[string]eventloop.LabelSummary) {
		for kind, s := range stats {
			ports.LogIf(obs, budgetLevel, "eventloop budget", "window_s", int64(window/time.Second),
				"kind", kind, "count", s.Count, "total_ms", s.Total.Milliseconds(), "max_ms", s.Max.Milliseconds(),
				"wait_total_ms", s.TotalWait.Milliseconds(), "wait_max_ms", s.MaxWait.Milliseconds())
		}
	}

	// -relay: this daemon offers to forward ciphertext between NATed
	// peers. A capability, not infrastructure: any reachable node can do
	// this, none is special, and no relay is baked into the binary.
	if *relayServe != "" {
		rs, err := relay.Serve(*relayServe, ident, relay.Config{}, obs)
		if err != nil {
			return err
		}
		defer rs.Close()
		fmt.Printf("relay: serving at %s@%s (content-blind forwarding, capped)\n", id, rs.Addr())
		// PoD §7.3 Batch 3: bind the paid relay pump to the live node. With
		// --accept-relay-payments on, install the in-process seam so a paid connect
		// (a connect frame carrying a session handle) resolves to the node-owned
		// authorizer and runs the pay-as-you-go splice, settling at close. The
		// seam is additive, Option B: free swarm relay is unchanged and shares
		// the same caps; only a handle-marked connect takes the paid path, and
		// an unresolved handle is REFUSED, never downgraded to free. Without
		// this binding a paid-marked connect is refused (nil resolver), so free
		// relay works with or without payments.
		if *acceptRelayPayments {
			rs.SetPaidResolver(func(fetcher ports.NodeID, handle uint64) (relay.Authorizer, bool) {
				return nd.ResolveRelayAuthorizer(fetcher, handle)
			})
			rs.SetPaidSettler(nd.SettleRelaySessionForHandle)
			fmt.Println("relay: paid sessions bound — a handle-marked connect runs the pay-as-you-go splice (free relay unchanged, shared caps)")
		}
		// Gossip the capability on every envelope — but only in a form
		// peers can actually dial: a wildcard-bound relay borrows the
		// -advertise host, and with neither there is nothing worth
		// spreading (the swarm can't be sent "0.0.0.0:4002").
		if svc := dialableRelayAddr(rs.Addr(), *advertise); svc != "" {
			tr.SetRelayService(svc)
			fmt.Printf("relay: gossiping the service — NATed peers can discover %s@%s without -relay-via\n", id, svc)
		} else {
			fmt.Println("relay: wildcard bind and no -advertise — service not gossiped (peers must be told -relay-via by hand)")
		}
	}
	// -relay-via: parsed up front so a typo fails at start, not at the
	// moment we discover we're NATed and need it.
	var viaID ports.NodeID
	var viaAddr string
	if *relayVia != "" {
		ps, err := discovery.ParseList(*relayVia)
		if err != nil || len(ps) != 1 {
			return fmt.Errorf("-relay-via wants one RELAYID@HOST:PORT: %w", err)
		}
		viaID, viaAddr = ps[0].ID, ps[0].Addr
	}

	// Validator role: local chain replica, persisted and re-validated on
	// load; reputation judged from this daemon's own ledger observations.
	var attesterIDs []ports.NodeID
	var chainPath string
	// Assigned in the validator block once the chain exists; a no-op on a
	// chain-less daemon so the chain-gated call sites below never nil-panic.
	saveChain := func(string) {}
	// notePublishing prints the publishing-readiness line when it changes (see publishingLine): at
	// start-up, and from the commit hooks below. A no-op on a node with no chain or no token quorum.
	var lastPub *node.PublishingReadiness
	notePublishing := func() {
		r, ok := nd.PublishingReadiness()
		if !ok || r.Needed == 0 || (lastPub != nil && *lastPub == r) {
			return
		}
		lastPub = &r
		fmt.Println(publishingLine(r))
	}
	ledger := credit.New(relaypay.ShippedAnchorFace, 500_000) // the ONE fee constant: publish fee == relay anchor face (k_max derives from it); starter grant so a fresh publisher can pay token fees
	// The faucet rate limit. An untrusted (objective) validator is rate-limited by default
	// (DerivedGrantCapacity / DerivedGrantPerHour); an operator who sets either flag owns the
	// posture, and both set to 0 leaves the faucet unlimited (a trusted or demo swarm). The
	// bucket keys on Go's monotonic reading via time.Since, never the chain epoch. The
	// start-up assertion ties the four constants the guard's cliff depends on.
	capFlag, rateFlag := *grantCapacity, *grantPerHour
	if !grantSet && *validator && objectivePath {
		capFlag, rateFlag = DerivedGrantCapacity, DerivedGrantPerHour
		fmt.Printf("faucet: rate-limited by default for this untrusted (objective) validator — %d starter grants, refilled at %d per hour; a fresh identity past the bucket still gets one publish fee, so publishing is never refused for it. Override with -grant-capacity and -grant-per-hour (both 0: unlimited, a trusted or demo swarm)\n",
			DerivedGrantCapacity, DerivedGrantPerHour)
	}
	if err := faucetConfigure(ledger, capFlag, rateFlag, *grantDenyFloor); err != nil {
		return err
	}
	// The second half, structural rather than a default: a PRICED lane may not be enabled
	// with the faucet unconfigured. The two lanes a fetcher pays on today are the
	// delivery-receipt lane (-accept-delivery-receipts; a fetcher buys demand tokens
	// through ChargePublish) and the relay's pay-as-you-go splice (-accept-relay-payments;
	// anchors bought through ChargePublish); priced delivery adds its own flag here. The
	// sequencing rule — the faucet lands before priced delivery — is thereby enforced by
	// the daemon, not remembered by an operator.
	if (*acceptRelayPayments || *acceptReceipts) && !ledger.FaucetStats().Configured {
		return fmt.Errorf("-accept-delivery-receipts / -accept-relay-payments refused: a priced lane may not be enabled with the faucet unlimited — set -grant-capacity and -grant-per-hour; every fetcher that pays on this ledger first receives a starter grant, and an unbounded grant rate under a priced lane is the guard-fill and subsidy surface the rate limit exists to bound")
	}
	// A priced lane may not open unless one starter grant still buys the full 64 GiB
	// across the SUM of the prices a NAT'd fetcher pays at once (delivery + relay). The
	// pin is read from the ledger's grant and the two price constants, never
	// transcribed; the -dht-address-reserve refusal shape.
	if *acceptReceipts {
		// The idle window SHIPS a derived default
		// (deliveryIdleDefault) and the floor is what makes an operator override safe.
		// The floor is not an engineering minimum any more: it is the smallest window
		// whose GUARANTEED survival (window − window/4, the stamp coarsening) clears the
		// worst stall the liveness model admits, so a hand-set window that would reap an
		// honest fetcher gapped by a stall is refused rather than accepted quietly.
		if *deliveryIdle < deliveryIdleFloor {
			return fmt.Errorf("-accept-delivery-receipts: refusing to start — set -delivery-idle-window to at least %s (paid delivery sessions close on idleness measured from the last settlement; the stamp is coarsened to window/%d, so %s only guarantees %s of survival against the %s worst stall the liveness model admits; the shipped default is %s; the remainder is a deposit, nothing is forfeited; got %s)",
				deliveryIdleFloor, deliveryIdleStampDivisor, *deliveryIdle, *deliveryIdle-*deliveryIdle/deliveryIdleStampDivisor, deliveryIdleBound, deliveryIdleDefault, *deliveryIdle)
		}
		// The grant/r pin in WHOLE FACES — a face is indivisible and spent at one
		// server, so ⌈B_pin/D_max⌉ + ⌈B_pin/relayBytesPerAnchor⌉ must fit in ⌊g/f⌋.
		if need, have, ok := grantFundsThePinInWholeFaces(ledger.Grant(), ledger.Fee(), relaypay.RelayIncrementBytes/relaypay.RelayIncrementCredit); !ok {
			return fmt.Errorf("-accept-delivery-receipts: refusing to start — the 64 GiB grant/r pin needs %d whole anchor faces across delivery + relay but one grant (%d credits) holds only %d faces of %d; re-derive the prices or the face before enabling the lane", need, ledger.Grant(), have, ledger.Fee())
		}
	}
	if *acceptRelayPayments || *acceptReceipts {
		if got := grantOverSummedPriceBytes(ledger.Grant(), credit.DeliveryBytesPerCredit, relaypay.RelayIncrementBytes/relaypay.RelayIncrementCredit); got < credit.GrantOverRPinBytes {
			return fmt.Errorf("priced lane refused: one starter grant (%d credits) buys %d bytes across the summed delivery (%d B/credit) + relay (%d B/credit) prices, below the settled grant/r pin of %d bytes (64 GiB) — re-derive the prices before enabling a priced lane",
				ledger.Grant(), got, int64(credit.DeliveryBytesPerCredit), int64(relaypay.RelayIncrementBytes/relaypay.RelayIncrementCredit), credit.GrantOverRPinBytes)
		}
	}
	// The node's OWN account is granted unmetered, before any other account exists: a
	// node that denied itself could not publish or fund its own escrow.
	ledger.GrantOwner(id)
	// The B_bootstrap age axis rides the SAME injected clock every node gets — core
	// may not touch the wall clock (internal/depcheck), and the consensus epoch is
	// refuted for this purpose because it is identically 0 on a non-validator, which
	// is exactly the machine that will run this instrument.
	//
	// INJECTED ONLY WHEN -bbootstrap IS SET, and only in a binary built with
	// `-tags bbootstrap`. This call used to be
	// UNCONDITIONAL, and the comment it replaces said so deliberately: injecting always
	// meant flipping -bbootstrap on at the next restart yielded an already-stamped
	// population. THAT PROPERTY IS DELIBERATELY GONE — a tagged operator now restarts
	// with the flag on and waits for the population to re-stamp. The reasoning for the
	// trade lives with the function, in cmd/silt/bbootstrap.go.
	//
	// The consequence is the point: a default-flags silt node injects no observability
	// clock, so Register stamps nothing and the ledger holds no first-seen time for any
	// requester. It is placed HERE, before nd.SetLedger, so the injection cannot land
	// after the first account exists; the source gate in bbootstrap_status_test.go
	// anchors that order.
	bbootstrapInject(ledger, clk, bbootstrapOn())
	// The cross-server double-redeem guard is DURABLE, and it is
	// restored HERE — before the node exists, so before any receipt can be accepted. A
	// restart used to evict every guarded token, in-window or not, and the identical
	// wire receipt paid a second time. A store that cannot be opened or read is a
	// refuse-to-start, the same rule the sign-mark store keeps: starting with an empty
	// guard IS the eviction this closes.
	//
	// GATED ON THE LANE. The refuse-to-start is correct for a node that BANKS
	// receipts: starting with an empty guard is the eviction. It is wrong for every
	// other node, and it used to run unconditionally — so a corrupt paidserials.log
	// bricked a pure storage node that has no delivery lane and could never have
	// written the file. That is the F7 blast-radius lesson, which this same change
	// applied to demandkeys.cbor and did not apply to the file it adds. The
	// asymmetry with F7 is deliberate and is the whole point: inside the lane the
	// guard is load-bearing and a failure MUST stop the daemon; outside the lane
	// nothing can read or write it, so opening it at all is the defect.
	//
	// The relay lane's anchor guard SHARES this store (one (epoch, serial)
	// guard, two lanes — core/credit/relayanchor.go), so a relay that accepts
	// payments needs it loaded for the same reason: a restart must not re-open
	// a spent anchor for a second session.
	//
	// Both paid lanes need an EPOCH CLOCK. The (epoch, serial) guard expires entries by consensus epoch,
	// so with effective EpochBlocks == 0 an explicit -epoch-blocks 0, or the legacy
	// -objective=false posture with the flag unset) nothing ever expires and both
	// lanes brick at the guard cap — a LIVENESS precondition, not a security
	// parameter. Refused here, in cmd/silt only; core/credit and core/node stay
	// permissive at epoch 0 for in-process fixtures. Keyed on effEpoch, never the raw
	// flag: a defaulted objective validator gets DerivedEpochBlocks and must pass.
	if (*acceptReceipts || *acceptRelayPayments) && effEpoch == 0 {
		return fmt.Errorf("paid lanes: refusing to start — -accept-delivery-receipts and -accept-relay-payments need an epoch clock, and the effective -epoch-blocks is 0 (an explicit 0, or -epoch-blocks unset in a posture that derives none: -objective=false, -min-rep 0, or a node started without -validator): the paid-serial guard expires entries by consensus epoch, so with no epoch clock nothing ever expires and both lanes brick at the guard cap. Set -epoch-blocks N (N > 0, identically across the swarm) or drop the lane flags")
	}
	if *acceptReceipts || *acceptRelayPayments {
		if gs, gerr := guardstore.Open(filepath.Join(*storeDir, "paidserials.log")); gerr != nil {
			return fmt.Errorf("delivery-credit guard store: %w\n%s", gerr, remedyPaidSerials)
		} else {
			ledger.SetPaidSerialStore(gs)
			if lerr := ledger.LoadPaidSerials(); lerr != nil {
				return fmt.Errorf("delivery-credit guard store: %w\n%s", lerr, remedyPaidSerials)
			}
			// sessions and deposits are ephemeral; the guard is durable. Every
			// restored entry is an anchor whose session (and any deposit) did not
			// survive, so the count is the operator's upper bound on deposits lost
			// to this restart.
			if n := ledger.DeliverySettlementStats().RestoredGuardEntries; n > 0 {
				fmt.Printf("delivery deposits: %d paid-serial guard entries restored with no session state — any delivery deposit pending at shutdown is lost (upper bound; both lanes;)\n", n)
			}
		}
	}
	nd0ledger := ledger // wired onto the node below
	// The consensus-critical configuration is built once and read by BOTH postures: a validator
	// keeps a replica under it, a floor box audits by proof under it. One derivation, because two
	// would be two rules for one network.
	var ch *chain.Chain
	var boxChainID ports.Hash
	var boxAnchor chain.WSCheckpoint
	var minBondBytes int64
	anchorSet := map[ports.NodeID]bool{}
	useObjective := false
	if *validator || *floorBox || follow {
		if err := reputationModeRemoved(*objective, *minRep); err != nil {
			return err
		}
		if *validator {
			if err := trustedRunsOneValidator(*objective, *minRep, *quorum, *attesters); err != nil {
				return err
			}
		}
		for _, s := range strings.Split(*anchorList, ",") {
			if strings.TrimSpace(s) == "" {
				continue
			}
			aid, err := ports.ParseHash(strings.TrimSpace(s))
			if err != nil {
				return fmt.Errorf("anchor %q: %w", s, err)
			}
			anchorSet[aid] = true
		}
		if len(anchorSet) > 0 && !matureValidatorsSet && *objective && *minRep > 0 {
			// An anchor launch set with no coefficient used to refuse to start, naming a flag the
			// operator then had to guess a value for. The coefficient is derived like the other
			// launch parameters; the bonded-storage floor and the sustained window remain the
			// real barrier to the shed.
			*matureValidators = DerivedMatureValidators
			fmt.Printf("consensus: mature-validators defaulted to %d for this untrusted (objective) launch — the anchors shed only once that many independent operators are needed to reach a third of the bonded weight (and the mature-bonded floor and window also hold). Override with -mature-validators, identically across the swarm\n", DerivedMatureValidators)
		}
		if len(anchorSet) > 0 {
			// In OBJECTIVE mode the launch requirement is DERIVED — a strict anchor
			// majority ⌊A/2⌋+1, NOT the -anchor-quorum knob, so config can't
			// disable intersection. -anchor-quorum still applies in legacy (non-objective)
			// mode. Report the derived majority so the operator sees the real rule.
			fmt.Printf("training wheels: %d anchor(s), strict majority %d required (objective; derived), shed at %d independent validators\n",
				len(anchorSet), len(anchorSet)/2+1, *matureValidators)
		}
		// Objective fork-choice is the DEFAULT for an untrusted validator (the M0
		// consensus path). A trusted deployment (-min-rep 0, self-commit) does not
		// need it, so it auto-disables there rather than forcing anchor config on a
		// single trusted box.
		useObjective = *objective && *minRep > 0
		// The proposer-side GATHER TARGET gets the same safe-by-default treatment as the
		// bond floor, the TTL, the Byzantine sizing and the operator margin — except this
		// one derives DOWNWARD. Since the shipped literal 3 is no longer a validity
		// term on the objective path, but it is still a floor on the gather, so a
		// four-anchor launch asked for all three peers and tolerated f = 0 while the
		// project publishes its liveness bound at f = 1. Assigned through the pointer so
		// every consumer (the chain config, the registry line, the revocation proposer)
		// reads ONE value — a second copy is how the gather target went path-dependent
		// once already.
		if q, quorumDefaulted := effectiveQuorum(quorumSet, *quorum, useObjective, effByz, len(anchorSet)); quorumDefaulted {
			fmt.Println(derivedQuorumLine(q, len(anchorSet), *quorum))
			*quorum = q
		}
		if useObjective {
			mb, perr := parseSize(*minBond)
			if perr != nil || mb <= 0 {
				return fmt.Errorf("objective consensus needs a positive -min-bond: %q", *minBond)
			}
			minBondBytes = mb
			// Cold-start safe-default. A stock untrusted objective
			// validator with no scaffolding treats itself as MATURE from
			// genesis — Mature returns true when MatureValidators<=0, so
			// everMature latches on the first block and the anchor co-sign
			// the young regime needs never engages: a young or Sybil
			// quorum can self-certify mature and capture. There is no
			// sound *synthesizable* anchor set (weak-subjectivity
			// irreducibility — you cannot bootstrap trust in the validator
			// set from the validator set), so the safe default is to
			// REFUSE, not warn mirroring the
			// -min-bond hard failure above). Two legitimate paths satisfy it: LAUNCH a
			// fresh network with the anchor training-wheels set, or JOIN an already-
			// mature one with a weak-subjectivity checkpoint. Asserted safe-by-default
			// in invariant_b_test.go (S6).
			if !coldStartScaffoldOK(useObjective, len(anchorSet), *matureValidators, *wsCheckpoint) {
				if follow {
					return errors.New("consensus: refusing to start — -economy, -honor-curators and -honor-chain-revocations each keep a NON-VOTING chain replica, to read who is bonded or which takedowns are listed, and a replica must be built under the network's own consensus flags. Join the network with -join -bootstrap ID@HOST:PORT, or pass the validators' -anchors, -min-bond, -min-bond-floor, -mature-validators and -quorum (or -min-rep 0 with -join, or with -sole-proposer naming its validator, to follow a trusted network's chain), with -attesters naming validators to sync from")
				}
				return fmt.Errorf("consensus: refusing to start — an untrusted objective validator with no cold-start scaffolding would treat itself as mature from genesis (no anchor co-sign), letting a young or Sybil quorum self-certify and capture. Launch a fresh network with -anchors ID,... and -mature-validators N (the training-wheels launch set), OR join an already-mature network with -ws-checkpoint HEIGHT:HASH; alternatively -min-rep 0 for a trusted swarm (a launch set needs at least 2 anchors: at 1 the Byzantine threshold is 0, the anchor majority is self-satisfied by the proposer, and finality engages at 0 — the sole anchor commits alone and those blocks read as final)")
			}
		}
		// The objective anti-release floor and re-challenge cadence
		// ride the same knobs as the node-side floor: a sub-floor bond earns no
		// on-chain standing, and standing lapses without a fresh proof within the
		// TTL. cfg.MinBondBytes is 0 unless -min-bond-floor was set.
		var wsCP chain.WSCheckpoint
		if *wsCheckpoint != "" {
			h, hash, cperr := parseCheckpoint(*wsCheckpoint)
			if cperr != nil {
				return cperr
			}
			wsCP = chain.WSCheckpoint{Height: h, Hash: hash}
		}
		// The recovery directive is consensus-coordination config: refuse a
		// value that can never fire (a non-boundary height) instead of silently
		// arming nothing, and announce loudly when it IS armed — an operator
		// must know this replica will re-base one boundary against the live set.
		if *livenessRecoveryHeight > 0 {
			if effEpoch == 0 || *livenessRecoveryHeight%effEpoch != 0 {
				return fmt.Errorf("-liveness-recovery-height %d is not an epoch boundary (epoch cadence %d): the liveness recovery re-bases at a finalized boundary only", *livenessRecoveryHeight, effEpoch)
			}
			fmt.Printf("chain: LIVENESS RECOVERY ARMED at boundary %d — this replica will validate that one boundary against the LIVE qualified bonded set (weak-subjectivity trust: every honest operator must set the SAME height, and the operator vouches the > 1/3 weight loss is a real outage, not an attack)\n", *livenessRecoveryHeight)
		}
		// The era pair's layering constraint, refused HERE rather than left to
		// chain.New's panic. New is right to panic — an ill-formed pair would mint a
		// v5 block below H_era3 — but a flag pair an operator typed deserves a
		// sentence naming both values and the rule, not a stack trace. The check is
		// the same one, one layer earlier.
		if *era4Activation > 0 && *era3Activation > 0 && *era4Activation < *era3Activation {
			return fmt.Errorf("-era4-activation-height %d is below -era3-activation-height %d: era 4 layers ON TOP of era 3 (a v5 block commits a SUPERSET of the v4 leaves), so era-4 can never activate first. Raise -era4-activation-height to at least %d, or lower -era3-activation-height", *era4Activation, *era3Activation, *era3Activation)
		}
		if err := beaconFinalityConfigError(useObjective, stackedActivationHeight, effByz); err != nil {
			return err
		}
		// THE TOKEN QUORUM is genesis-committed (ConsensusParams key 31): every node's validity
		// reads the one number the genesis carries, never its own flag.
		genesisTokenQuorum, tqErr := committedTokenQuorum(*requireTokens, tokensSet, len(tokenIssuerIDs), useObjective, len(anchorSet))
		if tqErr != nil {
			return tqErr
		}
		// THE PUBLISH-KEY WINDOWS (keys 32 and 33) are committed resolved, so the overlap a node
		// applies never depends on how it reads a default.
		pkRotation, pkOverlap := committedPublishKeyWindows(*strictPayloads, len(tokenIssuerIDs)+len(pinnedKeys), *publishKeyRotation, *publishKeyOverlap, effEpoch)
		// A trusted network's genesis names its one validator, and every replica refuses a block
		// anyone else proposes (soleproposer.go).
		// The -forge-block adversary proposes on another validator's trusted network, so it names
		// that validator as a follower does (-sole-proposer) and mints the network's genesis.
		namesItself := *validator && *forgeBlock == ""
		soleID, spErr := trustedSoleProposer(!useObjective, namesItself, id, *soleProposer)
		if spErr != nil {
			return spErr
		}
		ch = chain.New(chain.Config{
			MinProposerRep: *minRep, MinAttesterRep: *minRep, Quorum: *quorum,
			ByzantineQuorum: effByz,
			Anchors:         anchorSet, AnchorQuorum: *anchorQuorum, MatureValidators: *matureValidators,
			MatureBondedBytes: matureBondedBytes, MatureWindowBlocks: matureWindowBlocks,
			OperatorMargin: effMargin,
			AllowPublisher: *allowPublisher, MinBond: minBondBytes,
			MinBondBytes: cfg.MinBondBytes, BondTTLBlocks: effTTL,
			EpochBlocks:            effEpoch,
			WSCheckpoint:           wsCP,
			LivenessRecoveryHeight: *livenessRecoveryHeight,
			Archive:                *archive,
			// GENESIS CONFIG, all three committed into ConsensusParams. They are
			// passed straight through with NO effective-value derivation,
			// deliberately: an effectiveX would make the committed value a
			// function of whether some OTHER flag was set, and the genesis hash
			// would then depend on a rule an operator cannot read off their own
			// command line. The era pair defaults to 1/1 (start a new network at
			// the highest era); New refuses era4 < era3.
			Era3ActivationHeight: *era3Activation,
			Era4ActivationHeight: *era4Activation,
			NetworkName:          *networkName,
			Maintainers:          maintainerKeys,
			MaintainerThreshold:  *maintainerThreshold,

			// Stacked bonds (third red team R3-7): genesis config, committed at ConsensusParams keys 23-24.
			StackedActivationHeight: stackedActivationHeight,
			DrawWindowSeconds:       *drawWindow,

			// Closed publishing (open bonding, one publisher): genesis config, ConsensusParams key 25.
			TokenIssuers: tokenIssuerIDs,
			MaxBonded:    *maxBonded,
			// Strict payloads: genesis config, ConsensusParams key 27.
			StrictPayloads: *strictPayloads,
			// Pinned publish keys: genesis config, ConsensusParams key 28.
			TokenIssuerKeys: pinnedKeys,
			// The entry ceiling: genesis config, ConsensusParams key 30, committed on strict networks.
			EntryBytesCap: strictEntryBytesCap(*strictPayloads, *entryBytesCap),
			// The token quorum (and, closed, the endorsement count): genesis config, key 31.
			TokenQuorum: genesisTokenQuorum,
			// Publish keys on chain: genesis config, keys 32 and 33, committed where registrations are taken.
			PublishKeyRotationBlocks: pkRotation,
			PublishKeyOverlapBlocks:  pkOverlap,
			// A trusted network's one validator: genesis config, key 34.
			SoleProposer: soleID,
		}, ledger.Reputation)
		// Every chain role checks tokens, followers and floor boxes included, against the same
		// committed quorum; on a network that pins no issuer keys it fetches them from peers.
		ch.SetIssuerKeyFetch(nd.IssuerKeyOrFetch)
		if *allowPublisher {
			fmt.Println("publisher: durable Publisher entries PERMITTED — publishes may record permanent linkage (trusted deployment)")
		}
		chainPath = filepath.Join(*storeDir, "chain.cbor")
		// The state tree's nodes live on disk beside the chain log: in memory
		// they grow by about a kilobyte per published file. The files are a
		// cache the replay below rebuilds, so the last run's are deleted, and
		// one store is opened and closed here so an unwritable directory
		// refuses to start instead of quietly keeping the tree in memory.
		stateDir := filepath.Join(*storeDir, "state")
		if err := nodestore.RemoveStale(stateDir); err != nil {
			return fmt.Errorf("state tree directory %s: %w", stateDir, err)
		}
		probe, err := nodestore.Open(stateDir)
		if err != nil {
			return fmt.Errorf("state tree directory %s: %w", stateDir, err)
		}
		probe.Close()
		ch.SetStateNodeStore(func() (statehash.NodeStore, error) {
			s, err := nodestore.Open(stateDir)
			if err != nil {
				return nil, err
			}
			return s, nil
		})
		// ROOT CAUSE FIX — wire the bond verifier BEFORE the replay.
		// objective is MinBond>0 AND verifyBond!=nil;
		// EnableObjectiveChain used to wire it ~80 lines below, so
		// every restore replayed under the LEGACY rep-gated
		// qualification (empty boot ledger ⇒ validatorsSeen rebuilt
		// EMPTY ⇒ the everMature latch silently lost ⇒ the restored
		// validator demanded launch-rule anchors for mature commits,
		// forever — the field wedge, proven by
		// the save/restore regime pairs). Reload now also REFUSES an
		// objective-config replay with no verifier, so this ordering
		// can never regress silently.
		node.WireChainVerifiers(ch, cfg.BondLabelSamples) // both: a floor box judges stacked registrations too
	}
	if *floorBox {
		// THE BOX'S NETWORK IDENTITY. A box that holds no blocks has no genesis to hash, and the
		// era-4 consensus preimage binds the chain id — so a box auditing under the wrong one
		// would be checking signatures against a network that does not exist. It derives the id
		// the same way a validator does: it MINTS the genesis its own configuration implies and
		// takes that block's hash. The consequence is the one the genesis rule already carries —
		// a box configured differently from the network it is pointed at computes a different id
		// and refuses every signature, rather than auditing under rules nobody agreed to. The
		// block itself is discarded: the chain this box holds stays empty, which is the whole
		// posture.
		gp := ch.ConsensusParams(cfg.BondLabelSamples)
		gb, _, _, gErr := genesis.Build(store, &gp)
		if gErr != nil {
			return fmt.Errorf("floor box: could not derive this network's identity from the configured consensus parameters: %w", gErr)
		}
		boxChainID = gb.Hash()
		if ch.Len() != 0 {
			return fmt.Errorf("floor box: the configuration-bearing chain must hold NO blocks, it holds %d", ch.Len())
		}
		// Rendered by the SAME rule a validator reports its network with, so an operator can compare
		// the two lines directly. A box on a different genesis is auditing a network that does not
		// exist, and the only place that is visible is here.
		fmt.Printf("floor box: validating by PROOF — no replica, no registry, no state tree\n")
		fmt.Println("network: " + chain.NetworkIdentityOf(*networkName, boxChainID))
		// THE ANCHOR, as a full node takes its checkpoint: this release's for the network (usable
		// one period from the release date), the operator's -ws-checkpoint, or the newer of the two.
		// A network the release does not know, with no flag, gets the weak-subjectivity remedy.
		var source string
		if boxAnchor, source, err = floorBoxAnchor(ch, boxChainID, *wsCheckpoint, time.Now()); err != nil {
			if errors.Is(err, chain.ErrWeakSubjectivityGap) {
				weakSubjectivityExit(err)
			}
			return err
		}
		fmt.Printf("floor box: weak-subjectivity checkpoint %d:%s from %s\n", boxAnchor.Height, boxAnchor.Hash, source)
	}
	if *validator || follow {
		// / this lane (scope call S3): a replay that would discard
		// finalized history REFUSES TO START unless the operator
		// accepts the loss with -accept-chain-loss. Before this the
		// daemon printed the failure and continued on the valid prefix
		// — from genesis when nothing decoded — and re-entered
		// consensus holding its frozen-epoch seat with a history it
		// did not have (the field run shape: an intact file an era-2
		// replay bug rejected, restarted at genesis). The replay is
		// therefore a START-BLOCKING surface: a rejected file may be
		// byte-perfect and merely unreadable by THIS binary, so
		// acceptance PRESERVES it as chain.cbor.rejected-<unix> before
		// anything is saved.
		// The writer that replays the chain log is the one every later save goes
		// through: it learns where each block sits in the file as it replays, so
		// saves append from there, and the chain can release old blocks to it.
		chainWriter := chainstore.NewWriter(chainPath)
		n, loss, refused := chainWriter.Recover(ch, *acceptChainLoss)
		if refused != nil {
			fmt.Fprintf(os.Stderr, "chain replay: REFUSING TO START — %v. %s is UNTOUCHED. Inspect it (silt chain-status -store, or run the binary that wrote it); a %d-block valid prefix would be kept and the suffix re-synced from peers, which is IMPOSSIBLE below the swarm's prune horizon without a fresh -ws-checkpoint. If the loss is understood, restart with -accept-chain-loss: the original is preserved as %s.rejected-<unix>, never overwritten.\n", refused, chainPath, n, chainPath)
			if lg != nil {
				// The loudest event in the daemon's life must reach debug.log:
				// the sink is unbuffered, so it is the LOG call — not Close —
				// that lands it there; LogError survives -log error.
				lg.Log(ports.LogError, "chain replay REFUSED — daemon exiting 3", "path", chainPath, "restored", n, "err", refused.Error())
				lg.Close()
			}
			os.Exit(3)
		}
		if loss != nil {
			// The operator accepted the loss: still NEVER quiet.
			fmt.Fprintf(os.Stderr, "chain replay: FAILED at block %d: %v — -accept-chain-loss set: the original %s is PRESERVED untouched as %s; continuing with the %d-block valid prefix; the suffix must re-sync from peers, which is IMPOSSIBLE below the swarm's prune horizon without a fresh -ws-checkpoint \n", n, loss.Cause, chainPath, loss.Preserved, n)
		} else if n > 0 {
			// The regime line is LOAD-BEARING diagnostics: the field run's
			// val-d restored 32 blocks whose live application had latched
			// everMature — and the restored replica demanded launch-rule
			// anchors forever. Chain-level replay is proven pure
			// (write-site audit + the field-shape oracle), so the next
			// divergence must name which map failed to rebuild — this line
			// does that at every restore.
			r := ch.Regime()
			fmt.Printf("chain: restored %d block(s) from disk (everMature=%v matureEpoch=%v seen=%d bonded=%d epochStart=%d epochSet=%d released=%d)\n",
				n, r.EverMature, r.MatureEpoch, r.ValidatorsSeen, r.Bonded, r.EpochStart, r.EpochSetSize, ch.ReleasedBlocks())
		}
		// Every fresh chain is born carrying the founding manifesto at
		// height 0 (declared, not agreed), and the daemon seeds the
		// genesis file into its own store so the whole swarm always hosts
		// it. Idempotent across restarts: genesis is deterministic and
		// chainstore already restored it if present.
		//
		// OWNER CALL F, THE DELIVERY: the genesis this daemon MINTS commits this
		// network's consensus-critical configuration (canon rule 8's second arm). The
		// values are projected off the CHAIN's own config — ch.ConsensusParams, not the
		// literal above — so the arm that WRITES and the arm that CHECKS read one source
		// and cannot drift apart. The two node-side verifier knobs come from cfg because
		// core/chain cannot import core/node.
		//
		// The consequence is intended and is the whole mechanism: two operators who
		// differ on -min-bond, -quorum, -anchors, -epoch-blocks or -bond-label-k — or who
		// run BUILDS with different compiled defaults, since the projection reads
		// effective values — now mint
		// DIFFERENT genesis hashes and cannot join each other's network. Divergence
		// becomes impossible to join with, instead of fatal at validation on some later
		// block.
		if ch.Len() == 0 {
			gp := ch.ConsensusParams(cfg.BondLabelSamples)
			// Minting: refuse a network that could hand off with epochs off, before a genesis
			// exists to refuse (AppendGenesis would refuse it too, but silently here).
			if err := gp.HandOffNeedsEpochs(); err != nil {
				return fmt.Errorf("genesis: refusing to mint this network — %w. Set -epoch-blocks (the default for an untrusted network is 8), or run without -anchors", err)
			}
			gb, gh, _, gerr := genesis.Build(store, &gp)
			if gerr != nil {
				// The genesis block does not depend on where its manifesto is stored. A store with
				// no room for it (a -capacity smaller than the manifesto) still mints this network's
				// genesis, from memory; this node just does not host the manifesto. Without this the
				// chain stayed empty and the validator's first proposal became a height-0 block that
				// commits no rules, and so names no trusted validator.
				fmt.Fprintln(os.Stderr, "genesis seed:", gerr, "— minting the genesis in memory; this node does not host the founding manifesto")
				gb, gh, _, gerr = genesis.Build(memstore.New(), &gp)
			}
			if gerr == nil {
				if err := ch.AppendGenesis(gb); err == nil {
					gbh := gb.Hash()
					fmt.Printf("genesis: %s\n", gh)
					fmt.Printf("genesis: block %s — height 0 COMMITS this network's consensus config (-quorum=%d -min-bond=%d -min-bond-floor=%d -epoch-blocks=%d -bond-label-k=%d, %d anchor(s), -era3-activation-height=%d -era4-activation-height=%d) and its name (-network-name=%q). A node configured differently computes a different genesis hash and cannot join this network.\n",
						gbh, gp.Quorum, gp.MinBond, gp.MinBondBytes, gp.EpochBlocks, gp.BondLabelSamples, len(gp.Anchors),
						gp.Era3ActivationHeight, gp.Era4ActivationHeight, gp.NetworkName)
					if len(gp.Maintainers) > 0 {
						fmt.Printf("genesis: version-floor advisories need %d of %d maintainer key(s) (-maintainers, -maintainer-threshold)\n", gp.MaintainerThreshold, len(gp.Maintainers))
					} else {
						fmt.Println("genesis: no maintainer keys — this network admits no version-floor advisory")
					}
				}
			} else {
				fmt.Fprintln(os.Stderr, "genesis:", gerr)
			}
		}
		if *joinFlag {
			if err := joinedGenesisCheck(ch, joinedID, joinedDisplay, joinedParams, ch.ConsensusParams(cfg.BondLabelSamples)); err != nil {
				return err
			}
		} else if *bootstrap != "" && ch.Len() > 0 {
			// A node whose own genesis is not the one its peers serve would run alone on a network
			// of one, silently: its tokens, attestations and blocks bind a network nobody else is on.
			// Ask the -bootstrap peers for their genesis (as -join does) and refuse a mismatch,
			// naming both. A peer that serves no genesis (a storage node) is no mismatch, and an
			// unreachable one is no evidence; a founder with no -bootstrap is never asked.
			if e, _, jerr := joinSwarm(*bootstrap, 0); jerr == nil {
				pn, ok := e.network, e.networkOK
				e.close()
				if err := peerGenesisCheck(ch.ChainID(), networkNameOf(ch), pn, ok); err != nil {
					return err
				}
			}
		}
		// THE REFUSE-TO-START ARM (canon rule 8's first arm, T-REFERENT). Committing the
		// values above MANUFACTURED the referent a local assertion previously lacked, so
		// this check is now possible AND required: it catches the one case joining cannot.
		// An operator who edits a flag and restarts on a chain this node has ALREADY
		// joined crosses no fork boundary — the genesis on disk is unchanged, there is no
		// hash mismatch to detect, and the node would simply begin applying different
		// rules to a history it already holds. Nothing else in the daemon notices.
		//
		// IT RUNS AFTER THE REPLAY, and the replay is the load-bearing boundary — not the
		// genesis seed above. The check is only ever meaningful against a chain LOADED FROM
		// DISK: on a fresh node the committed params and the local ones are both
		// ParamsFromConfig over this same cfg in the same process, so relative to the mint
		// the check is a tautology in either position. Placed ahead of chainWriter.Recover it
		// reads an EMPTY blocks[0], returns nil, and the daemon serves under a config its
		// own chain contradicts — measured, with the source gates green over it. It returns
		// rather than warns: a warning lets the node start and reach the divergent verdicts
		// anyway.
		// A trusted chain whose genesis names no validator (minted before the field existed)
		// accepts blocks from any key that reaches it, so no node restarts on one.
		if err := trustedGenesisCheck(ch, useObjective); err != nil {
			return err
		}
		if err := ch.CheckConsensusParams(cfg.BondLabelSamples); err != nil {
			return fmt.Errorf("consensus config: REFUSING TO START — %w", err)
		}
		// A genesis from before params were committed carries none, so AppendGenesis could not
		// apply the epochs rule to it and CheckConsensusParams has nothing to compare. Minting and
		// -join both refuse an anchored network with epochs off; a chain loaded from disk is the
		// one remaining way to run one, so this node's own config is held to the same rule.
		if err := paramlessGenesisNeedsEpochs(ch, ch.ConsensusParams(cfg.BondLabelSamples)); err != nil {
			return fmt.Errorf("consensus config: REFUSING TO START — %w", err)
		}
		// THE WEAK-SUBJECTIVITY CHECKPOINT, once the genesis is known: this release's for the
		// network (usable one period from the release date), the operator's -ws-checkpoint, or
		// the newer of the two. Logged with its source either way.
		if err := applyFullNodeCheckpoint(ch, time.Now()); err != nil {
			return err
		}
		// THE ERA PAIR (freeze manifest item 19). Printed HERE — after the replay and after the
		// genesis seed — because both halves must describe the chain this daemon will actually
		// serve: ahead of the replay it would report an empty chain on every restart, and ahead
		// of the seed it would report one on every fresh node.
		for _, ln := range eraStartupLines(ch) {
			fmt.Println(ln)
		}
		// WHICH NETWORK, printed beside WHICH ERA and for the same reason: both halves must
		// describe the chain this daemon will actually serve, so both are printed after the
		// replay and after any genesis seed. The name is read off the committed genesis, never
		// off -network-name, and the hash always travels with it.
		for _, ln := range networkIdentityLines(ch) {
			fmt.Println(ln)
		}
		if follow {
			nd.FollowChain(ch)
			fmt.Println("chain: FOLLOWING — a non-voting replica, to judge repair claims or honour listed takedowns (no proposals, no attestations)")
		} else {
			nd.EnableChain(ch, ident.Signer())
		}
		// The ledger's consensus epoch is READ from this node's chain,
		// never passed by a caller. Wired here, right after the chain is enabled and
		// before any lane can accept a receipt or a relay open; wired ONCE (the
		// source gate counts it). The seam is wireLedgerEpochSource in ledger_epoch.go.
		wireLedgerEpochSource(ledger, nd)
		// saveChain (assigned below, declared at daemon scope) persists the replica AND prints the regime snapshot + head it
		// went down with: paired with the
		// restore-time regime line, the next under-latch names its layer in one
		// diff — last-save regime ≠ restore regime ⇒ store/replay; equal-but-
		// wedged ⇒ downstream of restore; head hash pins the content itself.
		// The writer appends each commit's blocks to the file rather than rewriting
		// the whole chain, so a commit's save costs its own blocks, not the chain.
		saveChain = func(why string) {
			if err := chainWriter.Sync(ch); err != nil {
				fmt.Fprintln(os.Stderr, "chain save:", err)
				return
			}
			// Blocks now durable and final leave memory; the log serves them.
			if _, err := ch.ReleaseBlocks(chainWriter); err != nil {
				fmt.Fprintln(os.Stderr, "chain release:", err)
			}
			head, next := ch.Head()
			r := ch.Regime()
			fmt.Printf("chain: saved %d block(s) [%s] head=%d:%s (everMature=%v matureEpoch=%v seen=%d bonded=%d epochStart=%d epochSet=%d released=%d)\n",
				next, why, next-1, head, r.EverMature, r.MatureEpoch, r.ValidatorsSeen, r.Bonded, r.EpochStart, r.EpochSetSize, ch.ReleasedBlocks())
		}
		if follow {
			nd.OnCommit(func(chain.Block) { saveChain("commit"); notePublishing() })
		}
	}
	if ch != nil {
		// Epoch-handoff records: what a light client needs to walk from the genesis to the
		// current validator set after the hand-off (core/node/epochrecords.go). Kept so a
		// restart does not forget the boundaries this node witnessed.
		if err := nd.SetEpochRecordStore(epochrecords.New(filepath.Join(*storeDir, "epochrecords"))); err != nil {
			fmt.Fprintln(os.Stderr, "epoch records:", err)
			os.Exit(1)
		}
		// Every node with a replica honours the takedowns its operator chose, voting or not.
		if *honorRevocations {
			nd.SetHonorChainRevocations(true) // per-operator opt-in (F5); default OFF
			fmt.Println("takedowns: honoring pre-curator on-chain revocations (per-operator subscription, F5)")
		}
		if *honorCuratorsFlag != "" {
			curators, cerr := parseCurators(*honorCuratorsFlag, id)
			if cerr != nil {
				fmt.Fprintln(os.Stderr, "-honor-curators:", cerr)
				os.Exit(2)
			}
			nd.SetHonorCurators(curators)
			fmt.Printf("takedowns: honouring the on-chain takedowns of %d curator(s): %s\n", len(curators), strings.TrimSpace(*honorCuratorsFlag))
		}
	}
	if *validator {
		// Durable never-sign-twice watermark: the mark is fsync'd
		// BEFORE any consensus signature is released, so a crash/restart cannot
		// make this validator contradict a signature it already shipped — which
		// would be a permanent honest self-slash (F2). A load failure is
		// refuse-to-start: running without the mark re-opens that window.
		if err := nd.SetSignMarkStore(markstore.New(filepath.Join(*storeDir, "signmark.json"))); err != nil {
			fmt.Fprintln(os.Stderr, "sign-mark:", err)
			os.Exit(1)
		}
		// Only an objective chain carries BondInits, so only there does a stacked bond's size face
		// the strict-payload bound; a legacy (reputation) network never initializes one on chain.
		if sz, perr := parseSize(*bondSize); perr == nil && sz > 0 && useObjective && *strictPayloads && (sz%(1<<20) != 0 || sz > 1<<40) {
			return fmt.Errorf("-bond %s: on a strict-payloads network a stacked bond is a whole number of MiB, at most 1 TiB", *bondSize)
		}
		if sz, perr := parseSize(*bondSize); perr == nil && sz > 0 {
			// A stacked (v6) plot: every layer on disk under <store>/plot/stack-<id>/, memory-mapped
			// while the next is sealed; the chain walks its initialization through this node's
			// proposals (core/node/stackedbond.go).
			st, serr := diskplot.OpenStack(filepath.Join(*storeDir, "plot"), id, bond.NumBlocks(sz))
			if serr != nil {
				return fmt.Errorf("stacked bond store: %w", serr)
			}
			reloaded, berr := nd.EnableStackedBond(ident.Signer(), sz, st)
			if berr != nil {
				return fmt.Errorf("stacked bond: %w", berr)
			}
			if reloaded {
				fmt.Printf("bond: reloaded the %s stacked bond's final layer, bound on chain (no re-seal)\n", *bondSize)
			} else {
				fmt.Printf("bond: sealed a %s stacked bond (%d layers); it initializes on chain through this node's proposals\n", *bondSize, chain.StackLayers)
			}
		}
		// Objective fork-choice (F6): wire the on-chain-bond verifier so
		// registrations are re-checked against the real space-time primitive, and
		// (via proposeBlock) this validator registers its own bond live as it
		// proposes. Must follow EnableBond so a bond exists to register.
		if useObjective {
			if bsz, _ := parseSize(*bondSize); bsz < minBondBytes {
				if *lowbondPropose == "" {
					return fmt.Errorf("objective consensus requires -bond (%s) to clear -min-bond (%s)", *bondSize, *minBond)
				}
				fmt.Printf("⚠ ADVERSARY: -lowbond-propose set — starting with -bond %s below -min-bond %s, which can never qualify (red-team harness, never honest)\n", *bondSize, *minBond)
			}
			nd.EnableObjectiveChain()
			fmt.Printf("consensus: OBJECTIVE fork-choice (default; on-chain bond ≥ %s); %d anchor(s) bootstrap the launch set, shed at maturity\n",
				*minBond, len(anchorSet))
		} else {
			sole, _ := ch.SoleProposer()
			fmt.Printf("consensus: trusted self-commit (-min-rep 0) — objective fork-choice off; the genesis names %s as this network's one validator, and every node refuses a block anyone else proposes\n", sole)
		}
		// Publisher privacy (T3): this validator issues blind-signed publish
		// tokens, and (when -require-tokens) the chain accepts only entries that
		// carry one — no Publisher identity on-chain. The issuer key PERSISTS
		// (§3d): a restart reuses it, so outstanding tokens stay verifiable
		// and peers' cached issuer keys don't go stale.
		// Demand-key rotation state: the epoch the band was last built for,
		// and the (off-loop) rotation step. Both stay nil/zero unless
		// -accept-delivery-receipts wires the demand lane.
		var rotateDemandKeys func(cur uint64)
		var demandEpoch uint64
		if is, ierr := diskissuer.Open(filepath.Join(*storeDir, "issuer")); ierr != nil {
			return fmt.Errorf("token issuer store: %w", ierr)
		} else if issuerKey, kerr := is.LoadOrCreate(rand.Reader); kerr == nil {
			if pinned, isIssuer := pinnedKeys[ident.NodeID()]; isIssuer && !bytes.Equal(pinned, blindtoken.MarshalPub(&issuerKey.PublicKey)) {
				return fmt.Errorf("this node is a token issuer, but its publish key in %s is not the one this network's genesis pins: every token it signs would be refused", filepath.Join(*storeDir, "issuer"))
			}
			nd.EnableTokenIssuer(rand.Reader, issuerKey)
			// The credit-spent guard is DURABLE, in a SECOND
			// guardstore file beside paidserials.log. The publish key above
			// persists, so a credit it signed stays valid across every
			// restart; a guard that lived in process memory re-opened every
			// held credit for a second spend per restart. Opened wherever
			// the publish issuer runs (the only role that can write it — the
			// H-3 lane-gating rule), attached, then LOADED before the node
			// serves anything. A load error is refuse-to-start: silently
			// starting with an empty guard IS the eviction. Never the
			// paid-serial file: its Compact keeps only the ledger's live
			// set.
			if cs, cerr := guardstore.Open(filepath.Join(*storeDir, "creditspent.log")); cerr != nil {
				return fmt.Errorf("publish-credit guard store: %w\n%s", cerr, remedyCreditSpent)
			} else {
				nd.SetCreditSpentStore(cs)
				if lerr := nd.LoadCreditSpent(); lerr != nil {
					return fmt.Errorf("publish-credit guard store: %w\n%s", lerr, remedyCreditSpent)
				}
			}
			// The per-epoch demand-key schedule runs under
			// EITHER lane. A relay accepting payments blind-signs its prepayment anchors
			// under the same key_E (a fourth FDH domain, one key); without the schedule
			// it could issue nothing and would refuse every open. Only the BANK
			// (EnableDemandBank) stays receipt-lane-specific.
			if *acceptReceipts || *acceptRelayPayments {
				// PoD neutral lane: bank receipts against the key that signed
				// their tokens. issuer == server here — the bilateral shape
				// settlement answer covers (per-node bookkeeping suffices;
				// committed balances are only needed for a credit a THIRD
				// operator must honor).
				//
				// The demand issuer key is PER-EPOCH, SCHEDULED
				// here, and is NEVER the publish key. Two rules, both load-bearing:
				//
				// - THE PUBLISH KEY NEVER ENTERS THE DEMAND KEYSET. It cannot be
				// rotated (committed publish tokens re-verify against it on
				// replay), so installing it as key_{boot} gave the demand lane a
				// life of exactly W+1 epochs — after which the bank rejected
				// every token while the fee-charging paths kept charging. With
				// the lanes separated, a demand blind bought on the publish lane
				// is simply not a demand token, and every shipped withdrawal
				// path now runs on the pinned demand lane.
				// - ROTATION IS SCHEDULED, NOT OPS POLICY. The band [cur, cur+W]
				// is pre-published so key_E is committed before epoch E opens,
				// and [cur−W, cur] is retained so an in-window past epoch is
				// still signable (the epoch-boundary race). Keygen and the disk
				// write run OFF the node loop; only the installs are posted back.
				//
				// Until the commitment for an epoch is on-chain, the bank
				// verifies nothing — refusing an unanchored key is the
				// behavior, not a bug (without the binding, per-epoch keys are
				// worse for privacy than no epoch at all).
				des, derr := diskissuer.OpenEpochs(filepath.Join(*storeDir, "issuer"))
				if derr != nil {
					return fmt.Errorf("demand issuer key store: %w", derr)
				}
				// DEGRADE TO LANE-OFF, NEVER TO DAEMON-DEAD. A corrupt or
				// unreadable demand key file used to come straight out of
				// runDaemon, so one bad byte in demandkeys.cbor stopped chain
				// participation, storage and serving too — a blast radius wildly
				// out of proportion to an OPTIONAL receipt lane. The file is
				// NEVER rewritten or regenerated on this path: quietly minting
				// new keys over already-committed fingerprints is the
				// UNRECOVERABLE failure (F6), so the store is left exactly as
				// found for an operator to restore. The refusal is loud, on
				// stdout, at boot. Build the issuer-key hardness primorial off
				// the node loop, once, so the first key pin does not pay ~40 ms
				// on the loop.
				blindtoken.PrewarmValidatePub()
				_, lerr := des.Load()
				switch {
				case lerr != nil:
					fmt.Printf("delivery receipts: LANE OFF — the demand issuer key store is unreadable: %v\n", lerr)
					fmt.Printf("delivery receipts: %s was NOT modified; restore it from backup and restart to re-enable the lane. Chain, storage and serving continue.\n",
						filepath.Join(*storeDir, "issuer", "demandkeys.cbor"))
				default:
					// Boot install runs synchronously: the lane must not be dark for the
					// first commits, and this is before the loop is running.
					demandEpoch = nd.DemandEpoch()
					if kerr := installDemandKeys(nd, des, rand.Reader, demandEpoch); kerr != nil {
						fmt.Printf("delivery receipts: LANE OFF — the boot key rotation failed: %v\n", kerr)
						break
					}
					// ARM THE EPOCH SCHEDULER — ONLY NOW, below the boot install's
					// one failure exit. This assignment used to sit ABOVE the
					// install, so a failed boot rotation printed "LANE OFF" and
					// `break`ed out with rotateDemandKeys still non-nil: the
					// OnCommit hook kept rotating from the next epoch turn, and
					// the node went on holding demand keys, STAGING IssuerKeyReg
					// commitments into consensus, serving MsgGetDemandIssuerKeys
					// and blind-signing withdrawals — charging the withdrawal fee
					// — while demandBank stayed nil and denied every receipt those
					// tokens bought. That is the "a fee burned for a token the
					// system will never honour" failure this scheduler exists to
					// close, resurrected on the degrade path.
					//
					// The fix is the ORDER, not a compensating `rotateDemandKeys = nil` on
					// the failure branch: with the only assignment below the only failure
					// exit, there is no branch left that can arm a lane it has just declared
					// off. Pinned by cmd/silt TestDaemonArmsTheRotatorOnlyAfterABootInstall.
					//
					// The band is generated and written to disk OFF the node loop (an
					// RSA-2048 keygen is hundreds of milliseconds and the loop is
					// single-threaded), and only the installs are posted back onto it.
					rotateDemandKeys = func(cur uint64) {
						var band []struct {
							e uint64
							k *rsa.PrivateKey
						}
						if err := des.RotateWindow(rand.Reader, cur, demand.DefaultWindow,
							func(e uint64, k *rsa.PrivateKey) {
								band = append(band, struct {
									e uint64
									k *rsa.PrivateKey
								}{e, k})
							}); err != nil {
							fmt.Printf("delivery receipts: demand key rotation for epoch %d FAILED: %v\n", cur, err)
							return
						}
						loop.Post("demand-keys", func() {
							for _, kv := range band {
								nd.SetDemandIssuerKey(rand.Reader, kv.e, kv.k)
							}
						})
					}
					if *acceptReceipts {
						nd.EnableDemandBank(nd.ID())
						// The paid delivery session lane rides the same flag (it IS
						// the priced receipt lane, re-timed: the token is spent at
						// session OPEN). The reaper sweeps lazily on activity and here
						// on a wall-clock ticker at idle/2 so a silent server still
						// closes idle sessions.
						nd.EnableDeliverySessions(ports.Duration(*deliveryIdle))
						// Every consumer below reads the window BACK OUT of the reaper
						// (nd.DeliveryIdleWindow), never the flag a second time. The
						// floor check above and this install are two reads of one
						// variable and only the check is gated, so an install that
						// diverges from the checked value would otherwise be silent:
						// reading back makes the daemon ANNOUNCE what it installed,
						// and e2e TestDeliveryIdleWindowDefaultBootsThePaidLane
						// asserts the announced window. this gate pins the identifier
						// at both sites.
						installedIdle := time.Duration(nd.DeliveryIdleWindow())
						go func() {
							t := time.NewTicker(deliverySweepInterval(installedIdle))
							defer t.Stop()
							for range t.C {
								loop.Post("delivery-sweep", nd.SweepDeliverySessions)
							}
						}()
						fmt.Println("delivery receipts: ACCEPTING — banking witnessed deliveries and settling the conserved delivery credit (balance only, never standing)")
						fmt.Println(deliveryAffordabilityLine(ledger.Grant(), ledger.Fee(), relaypay.RelayIncrementBytes/relaypay.RelayIncrementCredit, installedIdle.String()))
					}
					fmt.Printf("demand keys: token validity window = %d epochs; per-epoch demand keys pre-published to epoch %d; key_E is resolved against the committed E→key binding (needs an era-4/v5 chain)\n",
						demand.DefaultWindow, demandEpoch+demand.DefaultWindow)
				}
			}
			if *acceptRelayPayments {
				// PoD relay lane (§7.3): accept
				// sender-funded PayWord chains for forwarding content-blind bytes,
				// each anchored to prepayment credentials this node signed under its
				// own committed key_E and spent once at open. Settlement pays
				// min(count, Σ face), balance only, never standing (the γ→1/N
				// firewall). The two M0 guards are enforced by OpenRelaySession.
				nd.EnableRelayAccept()
				fmt.Println("relay payments: ACCEPTING — verifying sender-funded PayWord chains anchored to blind prepayment credentials under this node's committed demand key; settlement pays min(count, Σ face) (balance only, never standing); DARK until THIS NODE commits a demand issuer key (era-4/v5 is live from height 1 on the shipped -era4-activation-height default; the missing piece is the committed IssuerKeyReg, which needs an objective, bonded, epoch-enabled validator)")
			}
			// The quorum is the genesis-committed one (committedTokenQuorum, ConsensusParams key 31).
			if reqTokens := ch.TokenQuorum(); reqTokens > 0 {
				if len(tokenIssuerIDs) > 0 {
					fmt.Printf("publish tokens: publishing is closed to this network's %d token issuers; a token needs %d of their signatures\n", len(tokenIssuerIDs), reqTokens)
				} else if !tokensSet && useObjective && len(anchorSet) > 0 {
					fmt.Printf("publish tokens: required by default for this untrusted (objective) swarm — %d validator signatures of the %d launch anchors, so at least one honest issuer signs and charges every token; publishers acquire them automatically. The founder sets it with -require-tokens at genesis (0 opts out: a trusted or demo swarm)\n", reqTokens, len(anchorSet))
				}
				fmt.Printf("publish tokens: required (%d validator signatures, committed in the genesis), issuing\n", reqTokens)
			}
			if ch.PublishKeysOnChain() {
				fmt.Printf("publish keys: committed on chain; this node registers its own and counts a token signature only under a committed key (rotation every %d blocks at most, overlap %d)\n", ch.PublishKeyRotationBlocks(), ch.PublishKeyOverlapBlocks())
			}
		} else {
			return fmt.Errorf("token issuer key: %w", kerr)
		}
		nd.OnSlash(func(culprit ports.NodeID, height uint64) {
			fmt.Printf("chain: slashed equivocator %s (double-signed at height %d)\n", culprit, height)
		})
		// The narration names what the shipped rules can actually
		// produce. Fork choice ranks on HEIGHT then head hash and has
		// NO weight or bond term (heavier, core/chain/chain.go — the weight
		// term is retired), so "heavier fork" was vocabulary from a
		// retired mechanism. And with the finality gate on (every
		// objective && ByzantineQuorum posture) Reconcile admits only
		// forks that CONTAIN the committed head, so dropped > 0 is
		// structurally impossible — this callback can only fire in a
		// gate-OFF posture. Source:, finding R-6.
		nd.OnReorg(func(dropped int, newHeight uint64) {
			fmt.Printf("chain: adopted a competing fork, DROPPING %d committed block(s) (new head height %d). "+
				"Fork choice ranks on HEIGHT then head hash — there is no bond or weight term. "+
				"With the finality gate ON this cannot happen (it admits only forks containing the committed head), "+
				"so this line means the gate is OFF: a non-objective chain (-min-bond 0, or no bond verifier) "+
				"or the -byzantine-quorum=false opt-out.\n", dropped, newHeight)
		})
		// λ_H arrival-rate observer (CT-1 conditional theorem, §6): trails the committed
		// distinctness coefficient A(t) to record the honest-arrival RATE and alarm on a
		// floor exit. Ephemeral observer state — the chain stays a pure reader.
		lambdaH := newLambdaHTracker(*lambdaHWindow)
		nd.OnCommit(func(b chain.Block) {
			// advance the per-epoch demand key schedule when the consensus
			// epoch turns. Generating RSA keys and writing them to disk
			// would block the single loop for hundreds of milliseconds, so
			// the work runs in a goroutine and posts the installs back.
			//
			// Bumping demandEpoch here, on the loop, before the goroutine
			// starts prevents a DUPLICATE rotation for the SAME epoch. It does
			// NOT serialize rotations: a band is ~5 RSA keygens ~1s and an
			// epoch is 8 blocks, so turns for DIFFERENT epochs routinely
			// overlap and complete out of order. That is the case that used to
			// lose keys, and the store — not this comment — is what makes it
			// safe: EpochStore serializes the whole load-generate-save cycle
			// and its prune's upper edge is monotone, so no turn can shrink
			// another turn's pre-publication. See
			// adapters/diskissuer/epochkeys.go.
			if rotateDemandKeys != nil {
				if cur := nd.DemandEpoch(); cur > demandEpoch {
					demandEpoch = cur
					go rotateDemandKeys(cur)
				}
			}
			// bond-regs is the DRAIN CURVE's per-block resolution: without
			// it a journal cannot say which committed blocks banked which
			// registrations (run the field run read entries=0 as "empty"
			// while regs were landing).
			fmt.Printf("chain: committed block %d (%d entries, %d bond-regs, %d attestations)\n",
				b.Height, len(b.Entries), len(b.BondRegs), len(b.Atts))
			notePublishing()
			// C2 — no-quiet-capture concentration, from the COMMITTED bond ledger
			// (not gossip). Operators is the coefficient discounted by the operator
			// margin M; the training wheels are shed only once it clears the maturity bar.
			if ch.Objective() {
				m := ch.C2Metric()
				// In objective mode the launch gate is DERIVED (strict anchor majority
				// ⌊A/2⌋+1) and cannot be disabled by config — so this line is true
				// whenever the network is objective and young, not contingent on a flag.
				wheels := "engaged (young network — strict anchor majority still required)"
				if ch.EverMature() {
					// One-way latch: once shed, the anchors never re-arm.
					wheels = "shed permanently (network matured — F-1 one-way latch)"
					if !ch.Mature() {
						wheels = "shed permanently (matured; live decentralization has since dropped — real-bond super-quorum in force, anchors NOT re-armed)"
					}
				}
				// Measure and publish: the A-axis numbers were computed but never printed.
				fmt.Printf("  C2: nakamoto %d bonds → %d operators (margin ×%d) → %d domains of %d distinct | cost-to-corrupt %d MiB of %d MiB bonded across %d | concentration HHI %.2f Gini %.2f top %.0f%% uniformity %.0f%% | wheels %s\n",
					m.NakamotoBonds, m.NakamotoOperators, m.Margin, m.NakamotoDomains, m.DistinctDomains,
					m.CostToCorruptBytes>>20, m.TotalBondedBytes>>20, m.Participants,
					m.HHI, m.Gini, m.TopShare*100, m.WeightUniformity*100, wheels)
				// Concentration alarm (D-C2 / F-1 follow-up): the honest whale C2 cannot
				// close on-chain, made LOUD out-of-band. A single bond at/above the ⅓
				// Byzantine capture fraction is one step from being able to stall or
				// (with more) capture consensus — a social/operational trigger, not an
				// on-chain enforcement (impossible per Kwon).
				if m.TopShare >= 1.0/3 {
					fmt.Printf("  ⚠ CONCENTRATION ALARM: one bond holds %.0f%% of bonded weight (≥ the ⅓ capture fraction) — real standing is concentrating; this is the honest-whale residual C2 measures but cannot close on-chain. Act out-of-band.\n", m.TopShare*100)
				}
				// Atomization note: the whale alarm above reads TopShare, which an
				// equal-bond SPLIT (one operator, many identical min-bonds) drives to its
				// most-decentralized value — invisible to it. When the weight signals look
				// clean (no whale) but the distribution is many bonds at implausibly uniform
				// weight, surface the "many atoms" fingerprint so the operator verifies real
				// independence out-of-band. Necessary-not-sufficient: a size-varying
				// splitter evades it, and healthy decentralization is also uniform.
				if m.TopShare < 1.0/3 && m.Participants >= 8 && m.WeightUniformity >= 0.9 {
					fmt.Printf("  ⓘ atomization note: %d bonds at near-identical weight (uniformity %.0f%%) read as maximally decentralized on HHI/Gini/top-share, but an equal-bond SPLIT (one operator across many keys) produces exactly this fingerprint. The weight signals can't tell it from real decentralization — verify independent operators via out-of-band address/timing diversity.\n", m.Participants, m.WeightUniformity*100)
				}
				// Export the committed head as a copy-pasteable weak-subjectivity
				// checkpoint: a fresh/long-offline node pins one via -ws-checkpoint
				// to refuse a long-range reorg. Publish it / cross-check across nodes.
				fmt.Printf("  checkpoint: %d:%s\n", b.Height, b.Hash())
				if line := handOffHeldLine(ch); line != "" {
					fmt.Println("  " + line)
				}
				// λ_H — the honest-arrival RATE the maturity-before-capture
				// conditional theorem needs (§6). A(t) is the SAME
				// operator/domain-distinct distinctness the shed gates on
				// (MatureCoefficient); λ_H = ΔA/Δheight over the trailing window
				// is the realized net arrival rate. RECORD it; it parameterizes
				// the theorem, not the code (reads the committed metric, changes
				// no rule).
				a := ch.MatureCoefficient()
				lambdaH.observe(b.Height, a)
				if lambdaH.ready() {
					fmt.Printf("  λ_H: %.3f distinct arrivals/height (A=%d over %d heights) | shed at %d\n",
						lambdaH.rate(), a, lambdaH.span(), *matureValidators)
				} else {
					fmt.Printf("  λ_H: window filling (A=%d) — arrival rate reported once ≥2 heights are trailed\n", a)
				}
				// Floor-exit alarm: the launch was against an honest- arrival
				// floor. If the measured λ_H falls below it WHILE THE NETWORK
				// IS STILL YOUNG (pre-maturity latch), the deployment has left
				// hypothesis H — T_mature→∞, maturity-precedes-capture no
				// longer holds — and the operator must NOT treat CT-1 as
				// holding. After the one-way latch (EverMature) the floor is
				// moot (P4: post-maturity concentration cannot re-arm
				// anchors), so the alarm is gated on !EverMature; the λ_H LINE
				// above always prints.
				if !ch.EverMature() && lambdaH.belowFloor(*lambdaHFloor) {
					fmt.Printf("  ⚠ λ_H FLOO: honest-arrival rate %.3f/height is BELOW the declared floor %.3f/height while the network is still young — the launch has LEFT the CT-1 hypothesis (T_mature→∞; maturity-precedes-capture is no longer proven). Do NOT treat the maturity race as verified. Investigate stalled/reversed honest bonded arrivals out-of-band.\n",
						lambdaH.rate(), *lambdaHFloor)
				}
			}
			saveChain("commit")
		})
	}
	if *validator || follow {
		for _, s := range strings.Split(*attesters, ",") {
			if strings.TrimSpace(s) == "" {
				continue
			}
			aid, err := ports.ParseHash(strings.TrimSpace(s))
			if err != nil {
				return fmt.Errorf("attester %q: %w", s, err)
			}
			attesterIDs = append(attesterIDs, aid)
		}
	}

	// PUBLISHING READINESS. A network whose publishes carry tokens takes none until it names as many
	// issuers as a token needs signatures; on a fresh network that waits on the anchors' bonds (and,
	// where keys are committed on chain, their publish keys). The operator hears when it opens, and
	// why not yet, at start-up and on each change: the commit hooks above call notePublishing too
	// (OnCommit holds one hook, so it rides theirs rather than replacing them).
	notePublishing()

	// ANOTHER VALIDATOR ON A TRUSTED NETWORK. Its blocks are invalid on every node (the genesis names
	// this validator, -sole-proposer); the operator hears of it here, on the status page and in
	// debug.log. The node keeps running: a block from a peer must never be able to stop it.
	if *validator && ch != nil && !useObjective {
		nd.SetOnOtherValidator(func(o node.OtherValidator) {
			fmt.Printf("consensus: another validator %s is proposing on this network; the genesis names this node as the network's one validator. Its block at height %d (via %s) is refused and this chain is unchanged (%d refused)\n", o.ID, o.Height, o.Via, o.Count)
		})
	}

	// PUBLISH KEYS ON A TRUSTED (non-objective) NETWORK. There a block is proposed only for a publish,
	// and no publish carries a valid token until a key is committed: this validator proposes its own
	// registration until it lands. Objective networks carry it through the drain.
	if *validator && !follow && ch != nil && !ch.Objective() && ch.PublishKeysOnChain() {
		var landPublishKey func()
		landPublishKey = func() {
			if !nd.PublishKeyRegDue() {
				return
			}
			nd.ProposeOwnPublishKey(attesterIDs, attesterIDs, *quorum, func(err error) {
				if err != nil {
					fmt.Printf("publish keys: registration not committed yet (%v); retrying\n", err)
					clk.AfterFunc(5*ports.Second, landPublishKey)
					return
				}
				if !nd.PublishKeyRegDue() {
					fmt.Println("publish keys: this node's key is committed")
					saveChain("publish-key")
				}
			})
		}
		clk.AfterFunc(1*ports.Second, landPublishKey)
	}

	// A validator running below the safe thresholds self-commits the
	// registry (a lone/fresh node can rubber-stamp). Legitimate for a
	// one-box or fully-trusted swarm, dangerous on an open network — so it
	// is an explicit, LOUD choice, never a silent default.
	if *validator && (*quorum < 1 || *minRep <= 0) {
		fmt.Printf("⚠ trusted-deployment mode (quorum %d, min-rep %d): this validator self-commits the registry — safe only for a one-box or fully-trusted swarm, NOT an open network\n", *quorum, *minRep)
	}

	// -care with no registry would silently never caretake (the care loop below
	// requires reg != nil to resolve the entry: a caretaker that looks
	// healthy and repairs nothing is the silent-skip shape, so refuse to
	// start instead — the operator meant to caretake and the config can't.
	if *care != "" && *serveRegistry == "" && *registryURL == "" {
		return fmt.Errorf("-care needs a registry to resolve the cared entry: add -registry ID@https://host:port (or -serve-registry)")
	}
	var reg ports.Registry
	switch {
	case *serveRegistry != "" && *validator:
		host := &chainhost.Host{Loop: loop, Node: nd,
			Attesters: attesterIDs, Broadcast: attesterIDs, Quorum: *quorum}
		bound, _, err := httpregistry.ServeTLS(*serveRegistry, ident, host, httpregistry.WithClientRate(*registryRate), httpregistry.WithPublishers(writers))
		if err != nil {
			return startupBind(err)
		}
		reg = host
		fmt.Printf("registry: chain-backed, serving %s@https://%s (quorum %d)\n", id, bound, *quorum)
	case *serveRegistry != "":
		freg, err := fileregistry.Open(filepath.Join(*storeDir, "registry.jsonl"))
		if err != nil {
			return err
		}
		bound, _, err := httpregistry.ServeTLS(*serveRegistry, ident, freg, httpregistry.WithClientRate(*registryRate), httpregistry.WithPublishers(writers))
		if err != nil {
			return startupBind(err)
		}
		reg = freg
		fmt.Printf("registry: serving %s@https://%s (persisted in %s)\n", id, bound, *storeDir)
	case *registryURL != "":
		reg, err = openRegistry(*registryURL)
		if err != nil {
			return err
		}
		fmt.Printf("registry: %s\n", *registryURL)
		// Each publish through the registry says, at debug, how it used its connection, so a
		// publish that fails on EOF can be read from this node's log.
		if d, ok := reg.(interface {
			SetDebugLog(func(string, ...any))
		}); ok && lg != nil {
			d.SetDebugLog(func(event string, kv ...any) { lg.Log(ports.LogDebug, event, kv...) })
		}
	}

	if *denylistPath != "" {
		f, err := os.Open(*denylistPath)
		if err != nil {
			return err
		}
		dl := denylist.New()
		if err := denylist.LoadInto(dl, f); err != nil {
			f.Close()
			return err
		}
		f.Close()
		nd.SetDenylist(dl)
		if purged := nd.EnforceDenylist(); purged > 0 {
			fmt.Printf("denylist: %d root(s) denied; purged %d held chunk(s)\n", dl.Len(), purged)
		} else {
			fmt.Printf("denylist: honoring %d denied root(s)\n", dl.Len())
		}
	}

	fmt.Printf("peer: %s@%s\n", id, tr.Addr())
	fmt.Printf("store: %s\n", *storeDir)

	if *uiAddr != "" {
		// A tagged daemon with
		// -bbootstrap set refuses to start unless -ui is a loopback bind. Checked
		// before the token is minted and before anything is bound, so a refused
		// combination leaves nothing behind. A no-op in a default build.
		if err := bbootstrapRefuseRoutableBind(*uiAddr, bbootstrapOn()); err != nil {
			return err
		}
		// And the second refusal: the block is served to whoever presents the
		// token, so the token file must be owner-only. Also a no-op in a default
		// build.
		if err := bbootstrapRefuseInsecureTokenFile(*storeDir, bbootstrapOn()); err != nil {
			return err
		}
		var capRep ports.CapacityReporter
		if rep, ok := store.(ports.CapacityReporter); ok {
			capRep = rep
		}
		token, err := loadOrCreateUIToken(*storeDir)
		if err != nil {
			return err
		}
		var links *linkbook.Book
		if *library {
			if links, err = linkbook.Open(filepath.Join(*storeDir, "links.json")); err != nil {
				return err
			}
		}
		ui := &uiServer{
			links: links,
			loop:  loop, nd: nd, reg: reg, capRep: capRep, floorBox: boxState,
			selfPeer:  fmt.Sprintf("%s@%s", id, tr.Addr()),
			validator: *validator, started: time.Now(),
			peerCount:     func() int { return tr.PeerCount() },
			traffic:       tr.Traffic,
			carePublished: *carePublished,
			careList:      careListIf(*carePublished, *storeDir),
			serveFetched:  *serveFetched,
			token:         token,
			privacy:       privacyOn,
			addressCap: addressCapConfig{Mode: addrMode.String(), Width: *dhtAddressWidth,
				CapDirect: *dhtDomainCap, CapRelay: *dhtRelayCap, Reserve: *dhtAddressReserve},
		}
		if writers != nil {
			ui.writesRefused = tr.WritesRefused
		}
		if ch == nil && joinedID != (ports.Hash{}) {
			ui.setNetwork(joinedDisplay, joinedID) // it keeps no chain to read its network from
		}
		for _, ref := range strings.Split(*registryURL, ",") {
			if at := strings.Index(strings.TrimSpace(ref), "@"); at > 0 {
				if rid, err := ports.ParseHash(strings.TrimSpace(ref)[:at]); err == nil {
					ui.registryValidators = append(ui.registryValidators, rid)
				}
			}
		}
		if _, ok := reg.(*chainhost.Host); ok {
			// A UI publish on this validator is handed to every validator — this one included —
			// from the publish client's throwaway identity, never from this node's.
			ui.forwardPeers = func() ([]ports.NodeID, string) {
				want := map[ports.NodeID]bool{id: true}
				for _, a := range attesterIDs {
					want[a] = true
				}
				var ids []ports.NodeID
				for v := range want {
					ids = append(ids, v)
				}
				var addrs []string
				for _, pr := range tr.Peers() {
					if want[pr.ID] && pr.ID != id {
						addrs = append(addrs, pr.ID.String()+"@"+pr.Addr)
					}
				}
				return ids, strings.Join(addrs, ",")
			}
		}
		// installs the status renderer only when -bbootstrap is set, and only in a
		// tagged build. A no-op otherwise, so ui.statusExtra stays nil and there
		// is no path from /api/status to the ledger's census.
		bbootstrapWireUI(ui, bbootstrapOn())
		bound, err := ui.serve(*uiAddr)
		if err != nil {
			return startupBind(err)
		}
		// The token rides the URL query so the operator's browser is
		// authorized in one click; state-changing calls need it, reads don't.
		fmt.Printf("ui: http://%s/?token=%s\n", bound, token)
	}

	// Discovery, in layers: explicit flag, DNS seed, and the persisted
	// address book from last run.
	peersPath := filepath.Join(*storeDir, "peers.json")
	var seeds []ports.NodeID
	seeded := make(map[ports.NodeID]bool)
	addSeeds := func(peers []tcpnet.Peer, source string) {
		for _, p := range peers {
			if p.ID == id {
				continue
			}
			// A peer can appear once per address form (direct + relay);
			// both feed the book, the ID seeds the bootstrap once.
			tr.AddPeer(p.ID, p.Addr)
			if !seeded[p.ID] {
				seeded[p.ID] = true
				seeds = append(seeds, p.ID)
			}
		}
		if len(peers) > 0 {
			fmt.Printf("discovery: %d peer(s) via %s\n", len(peers), source)
			dlog("discovery", "peers", len(peers), "source", source)
		}
	}
	if *bootstrap != "" {
		ps, err := discovery.ParseList(*bootstrap)
		if err != nil {
			return err
		}
		addSeeds(ps, "-bootstrap")
		for _, p := range ps {
			nd.MarkSeed(p.ID) // operator-typed: exempt from the address cap)
		}
	}
	// The static consensus/anchor tier: configure the validator set's addresses
	// up front so a proposer can INITIATE the gather at genesis, and mark each
	// never-evicted so a transient WAN miss doesn't tear it out of the mesh /§2.
	// addSeeds already AddPeer's the address + seeds the Kademlia join;
	// AddStaticPeer adds the eviction exemption.
	if *persistentPeers != "" {
		ps, err := discovery.ParseList(*persistentPeers)
		if err != nil {
			return fmt.Errorf("-persistent-peers: %w", err)
		}
		addSeeds(ps, "-persistent-peers")
		nStatic := 0
		for _, p := range ps {
			if p.ID == id {
				continue
			}
			nd.AddStaticPeer(p.ID)
			nStatic++
		}
		if nStatic > 0 {
			fmt.Printf("persistent-peers: %d configured (static, never-evicted consensus tier)\n", nStatic)
		}
	}
	if *dnsSeed != "" {
		if ps, err := discovery.FromDNS(*dnsSeed); err == nil {
			addSeeds(ps, "dns:"+*dnsSeed)
		} else {
			fmt.Fprintln(os.Stderr, "dns seed:", err)
		}
	}
	if ps, err := discovery.LoadFile(peersPath); err == nil {
		addSeeds(ps, "peers.json (warm restart)")
	}
	// Local-network discovery: announce on the LAN and fold any peer we
	// hear into the routing table. This is the zero-config rung — two nodes
	// in one house find each other with no flags at all.
	if *mdns {
		if adv, err := lan.AdvertiseAddr(tr.Addr()); err != nil {
			fmt.Fprintln(os.Stderr, "mdns: local discovery off —", err)
		} else {
			beacon := lan.New(tcpnet.Peer{ID: id, Addr: adv}, func(p tcpnet.Peer) {
				loop.Post("mdns", func() {
					tr.AddPeer(p.ID, p.Addr)
					nd.Bootstrap([]ports.NodeID{p.ID}, func() {})
					fmt.Printf("mdns: discovered %s@%s\n", p.ID, p.Addr)
					dlog("mdns discovered", "peer", p.ID, "addr", p.Addr)
				})
			})
			if err := beacon.Start(); err != nil {
				fmt.Fprintln(os.Stderr, "mdns:", err)
			} else {
				defer beacon.Close()
				fmt.Printf("mdns: announcing %s on the local network\n", adv)
			}
		}
	}
	// Persist the living address book so the next start needs no flags —
	// but only peers we've actually reached, not every address ever
	// observed. Otherwise a warm restart reloads a graveyard of dead
	// ephemeral publisher identities and drowns lookups in timeouts.
	// The reachable set lives on the (lock-free) node loop, so snapshot it
	// there and do the disk write off-loop.
	go func() {
		for range time.Tick(30 * time.Second) {
			done := make(chan []tcpnet.Peer, 1)
			loop.Post("peer-persist", func() {
				reachable := nd.ReachablePeers()
				all := tr.Peers()
				live := all[:0]
				for _, p := range all {
					if reachable[p.ID] {
						live = append(live, p)
					}
				}
				done <- live
			})
			discovery.SaveFile(peersPath, <-done)
		}
	}()
	// leanOnRelay registers with a relay (configured via -relay-via or
	// discovered through gossip), switches our advertised address to the
	// relay form, and — the important part — RE-bootstraps: the first
	// bootstrap of a NATed node may have come up empty (peers had no way
	// to answer someone with no dialable address), so the join is
	// retried now that every envelope carries an address the swarm can
	// actually reach us at.
	//
	// result, when non-nil, is told ONCE how the first registration went (nil =
	// registered; err = refused) — the de-herd path re-picks on a refusal.
	leanOnRelay := func(viaID ports.NodeID, viaAddr string, result func(error)) {
		report := func(err error) {
			if result != nil {
				result(err)
				result = nil
			}
		}
		rc, err := relay.NewClient(ident, viaID, viaAddr, tr.RelayInbound, obs)
		if err != nil {
			fmt.Fprintln(os.Stderr, "relay-via:", err)
			report(err)
			return
		}
		// let the transport upgrade a relay path to a direct one. The
		// relay coordinates (RequestPunch); when it signals us, punch the peer
		// from our registration port (HolePunch).
		rc.SetOnPunch(func(peer ports.NodeID, peerAddr string, localPort int) {
			tr.HolePunch(peer, peerAddr, localPort)
		})
		tr.SetRequestPunch(rc.RequestPunch)
		go rc.Run(func(err error) {
			if err != nil {
				fmt.Fprintln(os.Stderr, "relay-via: registration failed:", err)
				report(err)
				return
			}
			report(nil)
			loop.Post("relay-via", func() {
				tr.SetAdvertise(rc.Addr())
				fmt.Printf("relay-via: registered — peers reach us at %s\n", rc.Addr())
				dlog("relay-via registered", "addr", rc.Addr())
				if seen := rc.Observed(); seen != "" { // STUN-style, for hole-punching
					nd.SetObservedAddr(seen)
					fmt.Printf("relay-via: this node's public endpoint looks like %s (observed by the relay)\n", seen)
					dlog("observed public endpoint", "addr", seen)
				}
				nd.Bootstrap(seeds, func() {
					fmt.Printf("re-bootstrapped through the relay (%d table entries)\n", nd.Table().Size())
					dlog("re-bootstrapped via relay", "table", nd.Table().Size())
					nd.AnnounceHeld(func(int) {})
				})
			})
		})
	}
	nd.SetLedger(nd0ledger)
	if *forgeRepairClaim {
		nd.SetForgeRepairClaims(true) // ADVERSARY HARNESS: sign claims naming a shard the object does not commit
		fmt.Println("ADVERSARY: emitting FALSE repair claims (a wrong shard id at the claimed leaf) — never honest")
	}
	if *liar {
		nd.SetLiar(true) // ADVERSARY HARNESS: keep the proof tags, drop the bytes
		fmt.Println("ADVERSARY: running as a PoR LIAR (keeps proof tags, drops shard bytes) — never honest")
	}
	// checkReachable runs when the node first has peers to ask: at the join, or, when every peer was
	// down then, when the retry reaches one. A node behind NAT that skipped it would never look for
	// a relay, and nobody could reach it until its next restart.
	reachabilityAsked := false
	checkReachable := func() {
		if reachabilityAsked {
			return
		}
		reachabilityAsked = nd.Table().Size() > 0
		// Reachability (AutoNAT): ask a couple of known peers to dial us
		// back. A public node advertises its direct address; a NATed one
		// leans on the -relay-via relay, if given.
		if helpers := nd.Table().Closest(nd.ID(), 3); len(helpers) > 0 {
			nd.CheckReachability(helpers, func(reachable bool) {
				switch {
				case reachable:
					if host, _, err := net.SplitHostPort(tr.Addr()); err == nil && net.ParseIP(host).IsLoopback() {
						fmt.Println("reachability: local — nodes on this machine can dial this node; it is not on the internet")
					} else {
						fmt.Println("reachability: public — peers can dial this node directly")
					}
				case *relayVia != "":
					fmt.Println("reachability: no peer could dial back — NATed; leaning on the -relay-via relay")
					leanOnRelay(viaID, viaAddr, nil)
				default:
					// No relay configured — but the swarm gossips
					// relay capability, so one may already be (or soon
					// become) known. Adopt the first that shows up.
					fmt.Println("reachability: no peer could dial back — this node looks NATed; watching the swarm for a gossiped relay (-relay-via RELAYID@HOST:PORT skips the wait)")
					dlog("natted, watching for gossiped relay")
					// De-herd: pick among the gossiped relays per node
					// (min over H(self ‖ relayID), so a swarm spreads across its
					// relays instead of every NATed pony adopting the lowest-ID
					// relay for life), fail over past a relay that refuses
					// registration, and commit to the one that registers
					// (leanOnRelay then reconnects it with backoff for the node's
					// lifetime, exactly as an explicit -relay-via would).
					go func() {
						refused := map[ports.NodeID]bool{}
						for {
							r, ok := pickRelay(id, tr.KnownRelays(), refused)
							if !ok {
								if len(refused) > 0 && len(tr.KnownRelays()) > 0 {
									refused = map[ports.NodeID]bool{} // every known relay refused: retry them all
								}
								time.Sleep(5 * time.Second)
								continue
							}
							fmt.Printf("relay: discovered %s@%s via gossip — leaning on it\n", r.ID, r.Addr)
							dlog("gossiped relay adopted", "relay", r.ID, "addr", r.Addr)
							result := make(chan error, 1)
							leanOnRelay(r.ID, r.Addr, func(err error) { result <- err })
							if err := <-result; err != nil {
								refused[r.ID] = true
								fmt.Printf("relay: %s refused registration (%v) — picking another\n", r.ID, err)
								dlog("gossiped relay refused; re-picking", "relay", r.ID, "err", err)
								continue
							}
							return
						}
					}()
				}
			})
		} else if *relayVia != "" {
			// Nobody to ask (a lone node bootstrapping into an empty
			// swarm): assume the conservative answer and take the relay.
			fmt.Println("reachability: no peers to check with — assuming NATed; leaning on the -relay-via relay")
			reachabilityAsked = true // the answer is taken; a later peer must not start a second lean
			leanOnRelay(viaID, viaAddr, nil)
		}
	}
	loop.Post("bootstrap", func() {
		// Self-heal if the join races a not-yet-listening bootstrap target: while
		// the table stays empty, re-run the Kademlia join against the seeds so the
		// node recovers on its own instead of staying isolated.
		nd.StartBootstrapRetry(func(size int) {
			fmt.Printf("re-bootstrapped: recovered from an empty routing table (%d table entries)\n", size)
			dlog("re-bootstrapped from empty table", "table", size)
			checkReachable()
		})
		nd.Bootstrap(seeds, func() {
			fmt.Printf("bootstrapped (%d table entries)\n", nd.Table().Size())
			dlog("bootstrapped", "table", nd.Table().Size())
			checkReachable()
			// Start challenging peers' storage bonds (and refreshing our own
			// standing): consensus writes are gated on earned, held storage.
			// This comes BEFORE chain sync on purpose — a restarted node re-earns
			// its view of peer reputation here, and SyncChain needs that view to
			// judge which fork carries real standing (F1).
			if follow {
				nd.StartChainSync(attesterIDs, func(added int) {
					if added > 0 {
						fmt.Printf("chain: caught up %d block(s) from peers\n", added)
					}
					saveChain("catch-up") // also an equal-height reorg, which adds none but moves the head
				})
			}
			if *floorBox {
				// The blocks come from the peer set, the witnesses from the providers, and they are
				// deliberately separate lists: a box that could not reach a block has nothing to
				// judge, while a box that reached the block and cannot reach a witness is the case
				// the whole posture turns on — it must stall, not accept. Collapsing them would make
				// those two failures indistinguishable in the field.
				sources := attesterIDs
				if len(sources) == 0 {
					sources = floorProviders
				}
				startFloorBox(nd, clk, ch, boxChainID, sources, floorProviders, boxAnchor, *floorBoxInterval, boxState)
			}
			if *validator {
				nd.StartBondAudit()
				// Fetch the other validators' token-issuer keys so we can verify
				// the publish tokens they blind-signed (chain token check).
				for _, aid := range attesterIDs {
					nd.FetchIssuerKey(aid, func(error) {})
				}
				// Catch up on any blocks committed while we were down — and keep
				// retrying, because peer standing (above) is re-earned live and
				// isn't ready the instant we boot. NOT gated on -attesters: a node
				// restarted with only -bootstrap still discovers validators via
				// gossip and rejoins (F1). Persist each catch-up.
				nd.StartChainSync(attesterIDs, func(added int) {
					if added > 0 {
						fmt.Printf("chain: caught up %d block(s) from peers\n", added)
					}
					saveChain("catch-up") // also an equal-height reorg, which adds none but moves the head
				})
				// -forge-block / -lowbond-propose: ADVERSARY / TEST HARNESS — send ONE crafted
				// proposal to a peer and report whether the honest validator refused it, proving
				// the two ValidateProposal defences
				// over the real wire. Retry until the target is reachable and its head has not
				// moved under the proposal. NEVER honest.
				badPropose := func(targetStr string, forge bool, label string) {
					if targetStr == "" {
						return
					}
					tid, terr := ports.ParseHash(strings.TrimSpace(targetStr))
					if terr != nil {
						fmt.Fprintf(os.Stderr, "-%s: %v\n", label, terr)
						return
					}
					fmt.Printf("⚠ ADVERSARY: -%s set — sending a bad proposal to prove honest rejection (red-team harness, never honest)\n", label)
					var try func()
					try = func() {
						nd.ProposeBadBlock(tid, forge, func(refused bool, err error) {
							if err != nil {
								clk.AfterFunc(1*ports.Second, try) // target not reachable yet; retry
								return
							}
							if refused {
								fmt.Printf("adversary: %s proposal correctly REJECTED by %s\n", label, tid)
							} else {
								fmt.Printf("adversary: %s proposal UNEXPECTEDLY ACCEPTED by %s (DEFECT)\n", label, tid)
							}
						})
					}
					clk.AfterFunc(2*ports.Second, try)
				}
				badPropose(*forgeBlock, true, "forge-block")
				badPropose(*lowbondPropose, false, "lowbond-propose")
				// -goodpropose: TEST HARNESS — the POSITIVE CONTROL for the two rejections.
				// A well-formed, properly-bonded proposal the honest target must
				// ACCEPT, so a reject-everything target can't false-pass the
				// forged/low-bond REJECT tests. Unlike badPropose, RETRY ON
				// REJECTION too: this proposer earns standing over the first few
				// bond audits, so early rejections are expected until its bond
				// qualifies — accept the first OK:true; give up after ~40 tries.
				if *goodPropose != "" {
					if gid, gerr := ports.ParseHash(strings.TrimSpace(*goodPropose)); gerr != nil {
						fmt.Fprintf(os.Stderr, "-goodpropose: %v\n", gerr)
					} else {
						fmt.Println("goodpropose set — sending a well-formed, bonded proposal to prove the honest target ACCEPTS it (positive control)")
						var tries int
						var gtry func()
						gtry = func() {
							tries++
							nd.ProposeGoodBlock(gid, func(accepted bool, err error) {
								if accepted {
									fmt.Printf("goodpropose proposal ACCEPTED by %s\n", gid)
									return
								}
								if tries >= 40 {
									fmt.Printf("goodpropose proposal UNEXPECTEDLY REJECTED by %s\n", gid)
									return
								}
								clk.AfterFunc(2*ports.Second, gtry) // not reachable / standing not yet earned — retry
							})
						}
						clk.AfterFunc(2*ports.Second, gtry)
					}
				}
				// -equivocate: ADVERSARY / TEST HARNESS — drive a deliberate double-sign so
				// honest replicas catch and slash it over the real wire. Retry on the
				// loop-safe clock until this node has earned standing with both peers (early
				// attempts are refused). NEVER honest; a correct node refuses to equivocate.
				if *equivocate != "" && nd.Chain() != nil && nd.Chain().Objective() {
					// OBJECTIVE mode (3-of-4): a fork can NEVER be committed onto a
					// target (quorum-short; a minority fork is an I1 violation), so the
					// legacy commit-based placement cannot drive here. The faithful route
					// is slash-on-DETECTION: this validator
					// participates honestly (its prepare lands on-chain), then SERVES a
					// conflicting signed block at that height; an honest peer fetches it on
					// sync and slashes the double-sign unaided. Peer IDs are irrelevant
					// (the fork is served on GetChain to whoever syncs). Retry until this
					// node has a committed prepare to fork.
					fmt.Println("⚠ ADVERSARY: -equivocate set (objective mode) — this validator will DELIBERATELY double-sign via a served conflicting fork (red-team harness, never honest)")
					var tryPlace func()
					tryPlace = func() {
						h, err := nd.PlaceConflictingSigned()
						if err != nil {
							clk.AfterFunc(1*ports.Second, tryPlace) // no committed prepare yet; retry
							return
						}
						fmt.Printf("adversary: equivocation complete (double-signed height %d)\n", h)
					}
					clk.AfterFunc(2*ports.Second, tryPlace)
				} else if *equivocate != "" {
					parts := strings.Split(*equivocate, ",")
					idX, e1 := ports.ParseHash(strings.TrimSpace(parts[0]))
					var idYZ ports.NodeID
					var e2 error
					if len(parts) == 2 {
						idYZ, e2 = ports.ParseHash(strings.TrimSpace(parts[1]))
					} else {
						e2 = fmt.Errorf("need exactly two peer IDs \"idX,idYZ\"")
					}
					if e1 != nil || e2 != nil {
						fmt.Fprintln(os.Stderr, "-equivocate: bad peer ids:", e1, e2)
					} else {
						fmt.Println("⚠ ADVERSARY: -equivocate set — this validator will DELIBERATELY double-sign (red-team harness, never honest)")
						var tryEquiv func()
						tryEquiv = func() {
							nd.Equivocate(idX, idYZ, func(err error) {
								if err != nil {
									// Narrate every refused attempt: a silent retry loop that can
									// wedge (e.g. a PARTIAL placement — X committed on idX, then the
									// fork synced back so later attempts build on a head idYZ refuses)
									// is undiagnosable from the outside.
									fmt.Println("adversary: equivocation attempt refused:", err)
									clk.AfterFunc(1*ports.Second, tryEquiv) // not qualified with peers yet; retry
									return
								}
								fmt.Printf("adversary: equivocation complete (double-signed height %d)\n", nd.EquivocateHeight())
							})
						}
						clk.AfterFunc(2*ports.Second, tryEquiv)
					}
				}
				// -revoke: propose an on-chain takedown of the named root once it is
				// committed and we have earned standing to gather a quorum (F5). Poll
				// on the loop-safe clock; existence + quorum are enforced by the chain.
				if *revokeRoot != "" {
					root, rerr := ports.ParseHash(strings.TrimSpace(*revokeRoot))
					if rerr != nil {
						fmt.Fprintln(os.Stderr, "-revoke:", rerr)
					} else {
						// Tell the operator what -revoke is doing: it does NOT act
						// immediately — it polls until the root is committed on-chain and
						// this validator has standing to gather a quorum. Without this a
						// bogus/uncommitted root leaves the daemon silently inert.
						curator := ident.Signer()
						if *curatorKey != "" {
							ck, kerr := identity.Load(*curatorKey)
							if kerr != nil {
								fmt.Fprintln(os.Stderr, "-curator-key:", kerr)
								os.Exit(2)
							}
							curator = ck.Signer()
						}
						fmt.Printf("revoke: target %s, curator %s — waiting until it is committed on-chain and this validator has standing to gather a takedown quorum\n",
							root, ports.HashBytes(curator.Public()))
						sawCommitted := false
						lastRevokeErr := ""         // each distinct failure is printed once, so a stuck revoke says why
						var fee *ports.PublishToken // acquired once, reused across quorum retries
						var tryRevoke func()
						tryRevoke = func() {
							ch := nd.Chain()
							if _, ok := ch.LookupRoot(root); !ok {
								clk.AfterFunc(2*ports.Second, tryRevoke) // root not committed yet
								return
							}
							if ch.Listed(chain.Listing{Curator: ports.HashBytes(curator.Public()), Root: root}) {
								fmt.Printf("takedown: proposed on-chain revocation of %s (this curator's listing is live)\n", root)
								return // committed, perhaps by an attempt whose reply was lost
							}
							if !sawCommitted {
								sawCommitted = true
								fmt.Printf("revoke: %s is committed — gathering a takedown quorum\n", root)
							}
							if k := ch.TokenQuorum(); k > 0 && fee == nil {
								acquirePublishToken(nd, ch.CanonicalIssuers(canonicalIssuers), k, nil, func(t *ports.PublishToken, terr error) {
									if terr != nil {
										fmt.Printf("revoke: no fee token yet (%v); retrying\n", terr)
									}
									fee = t
									clk.AfterFunc(2*ports.Second, tryRevoke)
								})
								return
							}
							auth := chain.SignTakedown(curator, ch.ChainID(), chain.RevOp, root, uint64(time.Now().UnixNano())) // a fresh nonce per listing
							auth.Token = fee
							nd.ProposeRevocation([]ports.Hash{root}, []chain.TakedownAuth{auth}, attesterIDs, attesterIDs, *quorum, func(err error) {
								if err != nil {
									if msg := err.Error(); msg != lastRevokeErr {
										lastRevokeErr = msg
										fmt.Printf("revoke: proposal of %s not committed (%v); retrying every 2s\n", root, err)
									}
									if errors.Is(err, publishtoken.ErrInsufficientSigs) {
										// Its signers left the epoch set at a boundary: resending it is
										// refused for good, so the retry acquires a new fee token from
										// the current canonical issuers.
										fee = nil
									}
									clk.AfterFunc(2*ports.Second, tryRevoke) // no quorum yet; retry
									return
								}
								fmt.Printf("takedown: proposed on-chain revocation of %s\n", root)
								saveChain("takedown")
							})
						}
						clk.AfterFunc(2*ports.Second, tryRevoke)
					}
				}
			}
			nd.AnnounceHeld(func(count int) {
				if count > 0 {
					fmt.Printf("re-announced %d held chunks\n", count)
				}
				if reg != nil && *carePublished {
					// Content published through this daemon's UI with -care-published on: care for
					// it again after a restart, as it was cared for before.
					saved, lerr := newCareList(*storeDir).Load()
					if lerr != nil {
						fmt.Fprintln(os.Stderr, "care-published:", lerr)
					}
					for _, ch := range saved {
						nd.Care(reg, ch)
					}
					if len(saved) > 0 {
						fmt.Printf("caretaking %d file(s) published through this UI (saved in %s)\n", len(saved), careListFile)
					}
				}
				if reg != nil && *care != "" {
					for _, r := range strings.Split(*care, ",") {
						ch, err := link.ParseAnyCare(strings.TrimSpace(r))
						if err != nil {
							fmt.Fprintln(os.Stderr, "bad -care link:", err)
							continue
						}
						nd.Care(reg, ch)
						fmt.Printf("caretaking %s\n", ch.Root)
						if *auditInterval > 0 {
							ch := ch // capture per-root
							var sweep func()
							sweep = func() {
								nd.Audit(reg, ch, func(rep node.AuditReport) {
									// Unaudited is printed beside the verdicts, never folded into
									// them: a shard the sweep could not check is not a shard that
									// passed and not one that failed, and a line that showed it as
									// either would be the dashboard that flatters (S5).
									fmt.Printf("audit %s: %d challenged, %d passed, %d FAILED (slashed liars), %d no-truth, %d UNAUDITED (no commitment)\n",
										ch.Root, rep.Challenges, rep.Passed, rep.Failed, rep.NoTruth, rep.Unaudited)
								})
								clk.AfterFunc(ports.Duration(*auditInterval), sweep)
							}
							clk.AfterFunc(ports.Duration(*auditInterval), sweep)
							fmt.Printf("auditing %s every %s (hash-only spot check)\n", ch.Root, *auditInterval)
						}
					}
				}
			})
			// Provider records lease out after ProviderRecordTTL; a holder that never
			// re-announces goes invisible the moment its startup records lapse.
			// Reprovide on a timer set well inside the TTL — a full re-announce, safe over
			// a large held set now that the DHT walk terminal is trampolined.
			nd.StartReprovide()
		})
	})

	fmt.Println("serving; Ctrl-C to stop")
	loop.Run() // forever
	return nil
}

// resolveLogLevel turns the -log/-debug flags into (level, on): -log wins when
// set, -debug is shorthand for the debug firehose. A VALIDATOR with neither flag
// defaults to info — the M0 trust plane (standing accrual, commits, catch-up,
// caretaker sweeps) is exactly what an operator must be able to see, so it
// narrates the normal path by default rather than staying silent until someone
// knows to ask (acceptance F7). A non-validator with resolveContentServing
// settles the content-serving axis from its two spellings: the positive
// -serve-content (the composable tier form) and the older negative -freeload. It
// reports whether the node REFUSES to store or serve content.
//
// The two must agree. An operator who passes -freeload together with an EXPLICIT
// -serve-content=true stated two contradictory intents, and silently picking one
// would give them a node doing the opposite of half their command line — so this
// refuses loudly instead (S3: a config contradiction fails visibly, never
// silently resolved). An unset -serve-content simply defaults true, so plain
// -freeload keeps working exactly as before.
func resolveContentServing(serveContent, serveContentSet, freeload bool) (refuses bool, err error) {
	if freeload && serveContentSet && serveContent {
		return false, fmt.Errorf("-freeload and -serve-content=true contradict each other: -freeload IS the refusal to serve content. Pass one (-serve-content=false has the same effect as -freeload)")
	}
	return freeload || !serveContent, nil
}

// neither flag keeps logging off (LogError is a harmless placeholder the
// caller ignores when on is false).
func resolveLogLevel(name string, debug, validatorDefault bool) (ports.LogLevel, bool, error) {
	if name != "" {
		lvl, err := ports.ParseLevel(name)
		if err != nil {
			return 0, false, err
		}
		return lvl, true, nil
	}
	if debug {
		return ports.LogDebug, true, nil
	}
	if validatorDefault {
		return ports.LogInfo, true, nil
	}
	return ports.LogError, false, nil
}

// openLog wires the file sink: everything the node and transport narrate
// at or above level lands in a grep-able debug.log next to the store, so
// a failure in the field leaves an artifact. The caller closes the sink.
func openLog(storeDir string, level ports.LogLevel, tr *tcpnet.Transport, nd *node.Node) (*logfile.Sink, error) {
	logPath := filepath.Join(storeDir, "debug.log")
	lg, err := logfile.Open(logPath, level)
	if err != nil {
		return nil, err
	}
	tr.SetLogger(lg)
	nd.SetLogger(lg)
	fmt.Printf("log: %s and above → %s\n", level, logPath)
	return lg, nil
}

// dialableRelayAddr turns the relay listener's bound address into one
// worth gossiping. A concrete bind speaks for itself; a wildcard bind
// ("0.0.0.0:4002") borrows the host the daemon already advertises for
// swarm traffic (-advertise), keeping the relay's own port. Neither →
// "" (nothing gossiped).
func dialableRelayAddr(bound, advertise string) string {
	host, port, err := net.SplitHostPort(bound)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsUnspecified() {
		return bound
	}
	if advertise == "" {
		return ""
	}
	advHost, _, err := net.SplitHostPort(advertise)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(advHost, port)
}

// openRegistry accepts either "http://host:port" (plain, trusted
// loopback) or "ID@https://host:port" (TLS pinned to the hosting
// daemon's identity).
// exitStartupBind is the daemon's exit status when a listener it binds before its event loop
// starts finds its address in use. Nothing has run yet, so starting again on the same command line
// is safe; a supervisor (or the e2e harness) may retry on this status and on no other.
const exitStartupBind = 4

// startupBindError marks a listen failure, before the event loop, whose address was in use.
type startupBindError struct{ err error }

func (e startupBindError) Error() string { return e.err.Error() }
func (e startupBindError) Unwrap() error { return e.err }

// startupBind marks err as a startup-bind failure when its address was in use, and returns any
// other error unchanged. Only the listeners bound before loop.Run go through it.
func startupBind(err error) error {
	if err != nil && errors.Is(err, syscall.EADDRINUSE) {
		return startupBindError{err}
	}
	return err
}

func openRegistry(ref string) (ports.Registry, error) {
	c, err := openRegistryClient(ref)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// openRegistries opens a comma-separated list of registry refs. One ref is that
// registry. Several are a set that starts at a random one, so publishers spread
// over every listed registry and a publish moves past any that is down.
func openRegistries(refs string) (ports.Registry, error) {
	var cs []*httpregistry.Client
	for _, ref := range strings.Split(refs, ",") {
		if ref = strings.TrimSpace(ref); ref == "" {
			continue
		}
		c, err := openRegistryClient(ref)
		if err != nil {
			return nil, err
		}
		cs = append(cs, c)
	}
	switch len(cs) {
	case 0:
		return nil, fmt.Errorf("registry %q names no registry", refs)
	case 1:
		return cs[0], nil
	}
	return httpregistry.NewSet(cs, mathrand.IntN(len(cs))), nil
}

func openRegistryClient(ref string) (*httpregistry.Client, error) {
	if at := strings.Index(ref, "@"); at == 64 {
		hostID, err := ports.ParseHash(ref[:at])
		if err != nil {
			return nil, fmt.Errorf("registry ref %q: %w", ref, err)
		}
		return httpregistry.NewPinnedClient(ref[at+1:], hostID), nil
	}
	// A bare https:// URL can't be verified without the host's identity to
	// pin. This is the common first-run mistake, so name the fix.
	if strings.HasPrefix(ref, "https://") {
		return nil, fmt.Errorf("registry %q is HTTPS but has no pinned identity; a key-pinned registry needs the ID@https://host:port form the daemon prints on start — copy its 'registry:' line verbatim", ref)
	}
	return httpregistry.NewClient(ref), nil
}

// parseSize reads human sizes: 2G, 500M, 64K, or plain bytes.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "T"):
		mult, s = 1<<40, strings.TrimSuffix(s, "T")
	case strings.HasSuffix(s, "G"):
		mult, s = 1<<30, strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		mult, s = 1<<20, strings.TrimSuffix(s, "M")
	case strings.HasSuffix(s, "K"):
		mult, s = 1<<10, strings.TrimSuffix(s, "K")
	}
	var n int64
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil || n <= 0 {
		return 0, fmt.Errorf("bad size %q (want e.g. 2G, 500M)", s)
	}
	return n * mult, nil
}

// ephemeral spins up a short-lived in-memory node joined to a swarm —
// the client side of daemon mode. Its identity is a throwaway keypair;
// clients don't accumulate reputation. Returned run posts fn onto the
// node's loop and waits for completion.
type ephemeral struct {
	nd       *node.Node
	loop     *eventloop.Loop
	tr       *tcpnet.Transport
	stageDir string // the client's on-disk staging store, removed by close
	// network is the network the peers serve, from their genesis (FetchNetworkIdentity); ok is
	// false when no peer answered.
	network   node.PeerNetwork
	networkOK bool
}

func joinSwarm(peers string, replication int) (*ephemeral, func(fn func(done func())) error, error) {
	ident, err := identity.Generate(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	loop := eventloop.New()
	go loop.Run()
	tr, err := tcpnet.New(loop, ident, "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	// The client's network posture is one named thing (node.SwarmClientConfig),
	// because the retry-don't-evict rule that keeps a publish alive on a lossy
	// path is the same rule a daemon runs under and must not drift from it. The
	// repair/demand fields it inherits are harmless: this node stages one object
	// and leaves, and never caretakes.
	cfg := node.SwarmClientConfig()
	if replication > 0 {
		cfg.Replication = replication // a publisher may pick a lower redundancy (parity backstops copies)
	}
	// The client stages on DISK, in a directory removed when it closes. A publish stages the
	// whole object plus its parity before placing it, so an in-memory store held 1.6× the
	// file in RAM — a 2.4 GB film could not be published from a 2 GB box. Staged pieces are
	// ciphertext, so a directory a crash leaves behind holds nothing readable.
	stageDir, err := os.MkdirTemp("", "silt-client-")
	if err != nil {
		tr.Close()
		loop.Stop()
		return nil, nil, err
	}
	stage, err := diskstore.Open(stageDir)
	if err != nil {
		os.RemoveAll(stageDir)
		tr.Close()
		loop.Stop()
		return nil, nil, err
	}
	nd := node.New(ident.NodeID(), cfg, walltime.New(loop), tr, stage)
	nd.SetSigner(ident.Signer()) // sign self-certifying provider records (H5)
	nd.SetEphemeral(true)        // a publish/fetch client that keeps nothing — peers must not route to it
	if os.Getenv("SILT_SWARM_DEBUG") != "" {
		// Per-attempt narration to stderr: a swarm add/get client is
		// otherwise silent about placement attempts, so a delivered-but-unacked
		// store (a silent extra copy on the receiver) is invisible from the
		// client side. Opt-in via env — the CLI's normal output stays one line.
		lg := logfile.New(os.Stderr, ports.LogDebug)
		nd.SetLogger(lg)
		tr.SetLogger(lg) // dial failures and timeouts are the transport's to report
	}

	ps, err := discovery.ParseList(peers)
	if err != nil {
		(&ephemeral{loop: loop, tr: tr, stageDir: stageDir}).close()
		return nil, nil, err
	}
	var seeds []ports.NodeID
	for _, p := range ps {
		tr.AddPeer(p.ID, p.Addr)
		seeds = append(seeds, p.ID)
	}
	run := func(fn func(done func())) error {
		ch := make(chan struct{})
		loop.Post("api", func() { fn(func() { close(ch) }) })
		return awaitWithProgress(ch, swarmClientOperationCeiling(), progressPoll, func() int64 {
			got := make(chan int64, 1)
			loop.Post("api-progress", func() { got <- nd.Stats.ShardsPlaced })
			select {
			case v := <-got:
				return v
			case <-time.After(progressPoll):
				return -1 // the loop is busy; read as no news, not as progress
			}
		})
	}
	e := &ephemeral{nd: nd, loop: loop, tr: tr, stageDir: stageDir}
	if err := run(func(done func()) { nd.Bootstrap(seeds, func() { done() }) }); err != nil {
		e.close()
		return nil, nil, err
	}
	// Which network these peers are on: their genesis names it, and its hash is its identity.
	// Printed on stderr so a command's stdout (a link, a listing) stays what scripts parse.
	if err := run(func(done func()) {
		nd.FetchNetworkIdentity(seeds, func(pn node.PeerNetwork, ferr error) {
			if ferr == nil {
				e.network, e.networkOK = pn, true
			}
			done()
		})
	}); err == nil {
		if e.networkOK {
			fmt.Fprintln(os.Stderr, "network: "+e.network.Display)
		} else {
			fmt.Fprintln(os.Stderr, "network: unknown — no peer served the genesis block")
		}
	}
	return e, run, nil
}

func (e *ephemeral) close() {
	e.tr.Close()
	e.loop.Stop()
	if e.stageDir != "" {
		os.RemoveAll(e.stageDir)
	}
}

// AntiReleaseComputeWindow is the COMPUTE budget the anti-release floor is sized
// against: the time a released prover would need to re-seal its plot just-in-time
// to answer a challenge. Build-immutable #3/#4: this is a
// *compute* window, deliberately DECOUPLED from the transport -request-timeout
// And the -bond-answer-latency reply gate. It is NOT the network reply deadline —
// so raising -request-timeout for durability (adverse-network hardening) does not
// widen it, and the anti-release floor never balloons with a network timeout
// (that would price out small validators — immutable #4). Enforcement of the
// window is a floor large enough that a re-seal is a multi-second sequential
// cost, caught by the bond-audit statistics over history — not a single hard
// wall-clock reply deadline (immutable #3).
const AntiReleaseComputeWindow = 2 * time.Second

// DerivedBondFloor is the anti-release floor an untrusted (objective) validator
// gets when the operator sets none — the smallest bond too big to re-seal inside
// AntiReleaseComputeWindow, with a 2× margin, so releasing and recomputing
// just-in-time is not a viable strategy. Derived (not a magic number) from the
// measured seal rate bond.PlotSealThroughput: 2s × ~270 MB/s ≈ 540 MiB × 2 ≈ 1 GiB.
const DerivedBondFloor = int64(2) * (int64(AntiReleaseComputeWindow/time.Second) * bond.PlotSealThroughput)

// StackedAttackerSpeedup is how much faster than this repository's sealing code an attacker is
// assumed to recompute a stacked plot: tuned SHA-256 (SHA-NI) code is about 2× faster, and a faster
// core about 2× again. Sealing within a layer is sequential, so the speedup is per core, not
// parallelism.
const StackedAttackerSpeedup = 4

// stackedFloorFormula is DerivedBondFloor's rule applied to a stacked plot: the smallest plot an
// attacker StackedAttackerSpeedup× faster than bond.StackedSealThroughput cannot recompute inside
// AntiReleaseComputeWindow, with the same 2× margin. About 198 MB.
const stackedFloorFormula = StackedAttackerSpeedup * int64(2) * (int64(AntiReleaseComputeWindow/time.Second) * bond.StackedSealThroughput)

// DerivedStackedBondFloor is the anti-release floor on a network whose every bond is a stacked plot
// (stacked bonds active from height 1): stackedFloorFormula rounded up to 256 MiB.
//
// What it buys: an attacker 4× faster than this code recomputes 256 MiB in about 5.4 s (this code:
// 21.7 s in memory), against the 1.5 s -bond-answer-latency at which a validator that answers late
// every time is flagged (sustained-latency suspicion: soft and disclosed, as with the single-layer
// floor) and the 2 s compute window. The MFL Council reviewed the derivation on 2 December 2026
// (a full sequential recompute is the right threat model; keeping part of the final layer saves
// about 1/(2L); cheaper routes come only from inconsistent labels, which the ε bound prices).
//
// Why not the single-layer floor (~1 GiB): measured the same day, a 1 GiB stacked plot cannot be
// sealed on a 2 GB machine (the layer below and the layer being written share the page cache, and
// random parent reads stall for hours); 256 MiB seals in 11 minutes on an e2-small. If this margin
// ever looks thin, add layers rather than bytes: recompute time grows with layers × size, but the
// memory sealing needs grows only with size.
const DerivedStackedBondFloor = int64(256 << 20)

// MinObjectiveAnchors is the smallest launch set an untrusted objective validator may
// start from.
//
// At A = 1 no count gate holds anything. bftThreshold(1) = 0, so the sole anchor commits
// on its own signature with zero attestations; requiredLaunchAnchors is ⌊1/2⌋+1 = 1 and
// countAnchorSupport credits the proposer itself, so the anchor gate is
// self-satisfied; and finalityQuorumActive is true (0 >= 0), so those zero-attestation
// blocks are treated as final. What actually holds at A = 1 is f = 0 plus the fact that
// one qualified proposer never signs twice at a height — a property of there being
// nobody else, not a quorum. Two anchors is the smallest set where the launch gate is a
// gate: the majority is 2, so a commit needs the other anchor's signature.
//
// This refuses a config that used to start. That is the point: it was starting into a
// posture where the consensus gates were decorative.
const MinObjectiveAnchors = 2

// coldStartScaffoldOK reports whether an untrusted objective validator has the
// cold-start scaffolding it needs to be safe from genesis. Either satisfies
// it: the anchor LAUNCH set (anchors + mature-validators>0), which imposes the
// anchor co-sign until the network measurably decentralizes; or a
// weak-subjectivity CHECKPOINT, which is how a node safely JOINS an
// already-mature network without re-supplying the launch set. With neither, a
// stock validator latches everMature at genesis and runs with no cold-start
// gate. Off the untrusted objective path (trusted/legacy)
// there is nothing to gate.
func coldStartScaffoldOK(useObjective bool, anchorCount, matureValidators int, wsCheckpoint string) bool {
	if !useObjective {
		return true
	}
	hasLaunchSet := anchorCount >= MinObjectiveAnchors && matureValidators > 0
	hasCheckpoint := wsCheckpoint != ""
	return hasLaunchSet || hasCheckpoint
}

// effectiveQuorum decides the proposer-side GATHER TARGET, mirroring the bond-floor,
// TTL, Byzantine and operator-margin derivations: an explicit -quorum always wins, and
// the untrusted objective path DERIVES one when the operator sets none.
//
// Why a derived default at all. The shipped literal is 3, and
// -quorum is no longer a validity term on the objective path — ValidateCommit reads the
// DERIVED bar — but it is still a FLOOR on the gather, so at a four-anchor launch the
// literal asks for all three peers and the swarm tolerates f = 0. The published liveness
// bound (≤ f′+1 rounds after GST) is stated at f = 1, so the shipped default contradicted
// the number the project publishes. Deriving it to chain.ByzantineThreshold over the
// launch set gives 2 at four anchors: exactly the bar validity already demands, so the
// gather stops asking for more than the commit needs, and f = 1 is tolerated.
//
// It applies ONLY where Byzantine sizing is on, because that is the only regime where
// validity reads a DERIVED bar; with -byzantine-quorum=false the local floor is itself the
// validity term and lowering it would widen what the node accepts.
//
// It can only ever LOWER the ask, never raise it: gatherTwoPhase gathers max(caller
// floor, ConfigQuorum, RequiredQuorum), so the derived Byzantine bar is a floor
// underneath this whatever the operator sets. Safety is untouched — it is not a validity
// term here — and a trusted or one-box swarm still sets -quorum explicitly.
//
// Sized over the LAUNCH SET (the anchors), which is what validatorSetSize itself uses
// while the network is young; once the network hands off, RequiredQuorum re-sizes over
// the frozen epoch set at runtime and this default stops mattering.
// derivedQuorumLine is the start-up line announcing a derived gather target q for a launch of n
// anchors, where shipped is the -quorum literal it replaces. It states the launch's real fault
// tolerance f, read back from chain.ByzantineThreshold (a commit needs n−f signers, the proposer and
// n−f−1 attestations) rather than re-derived here. Below four anchors f is 0 and every anchor must
// sign, and the line says so plainly rather than implying a tolerance the launch lacks.
func derivedQuorumLine(q, n, shipped int) string {
	f := n - 1 - chain.ByzantineThreshold(n)
	if f < 1 {
		return fmt.Sprintf("consensus: gather target derived to %d for this untrusted (objective) launch of %d anchor(s): a commit needs the proposer and %d attestation(s), which is every anchor (f = 0). This launch tolerates NO faulty or offline anchor: while any anchor is down, nothing commits. Four anchors are the fewest that tolerate one. Set -quorum explicitly to override",
			q, n, q)
	}
	return fmt.Sprintf("consensus: gather target derived to %d for this untrusted (objective) launch of %d anchor(s): a commit needs the proposer and %d attestation(s), so the launch tolerates f = %d faulty or offline anchor(s). The shipped default %d would have asked every peer to attest and tolerated none. It never sits below the Byzantine bar the commit demands; set -quorum explicitly to override",
		q, n, q, f, shipped)
}

func effectiveQuorum(quorumSet bool, explicit int, objectivePath, byzantineSizing bool, anchorCount int) (q int, defaulted bool) {
	if quorumSet {
		return explicit, false // an explicit choice always wins, including a raised one
	}
	// byzantineSizing is NOT optional here, and its absence was a real defect caught in
	// review. With -byzantine-quorum=false, RequiredQuorum returns cfg.Quorum VERBATIM
	// (chain.go leg (c)) — the local floor IS the validity bar in that regime, so
	// deriving it downward would make the node ACCEPT a block it previously refused.
	// That is exactly where the boundary sits: the trusted opt-out
	// (-byzantine-quorum=false) and legacy mode keep cfg.Quorum unchanged. The
	// derivation is sound ONLY where the bar is derived elsewhere.
	if !objectivePath || !byzantineSizing {
		return explicit, false
	}
	if anchorCount < 2 {
		// Dead today because MinObjectiveAnchors = 2 refuses a smaller launch set, and
		// bftThreshold(n) < 1 exactly when n < 2. Kept, and kept explicit: narrow that
		// refusal later and this guard silently becomes load-bearing again.
		return explicit, false
	}
	derived := chain.ByzantineThreshold(anchorCount)
	if derived < 1 {
		return explicit, false // never derive a self-commit; keep the shipped literal
	}
	return derived, true
}

// effectiveBondFloor decides the anti-release floor (M0).
// Shipping the floor mechanism but defaulting it OFF left a doc-following open
// validator admitting sub-floor, releasable bonds — "fixed but off by default"
// is not fixed. So the floor is SAFE-BY-DEFAULT on the objective/open path, the
// same treatment -objective already has, while an operator can still opt out
// EXPLICITLY (-min-bond-floor 0) for a trusted/demo swarm. defaulted reports
// whether the value was derived rather than operator-set.
// effectiveBondSize is the bond an untrusted (objective) validator seals when the
// operator names none. It mirrors effectiveBondFloor: an explicit choice always
// wins — including one below the floor, which is then refused rather than raised,
// because silently sealing ten times what an operator asked for is worse than
// telling them their number earns nothing. Off the objective path the floor does
// not apply and the shipped default stands, so a trusted or demo swarm keeps
// paying for the small plot it asked for.
func effectiveBondSize(bondSet bool, explicit int64, objectivePath bool, floor int64) (size int64, defaulted bool) {
	if bondSet || !objectivePath || floor <= 0 || explicit >= floor {
		return explicit, false
	}
	return floor, true
}

// allStacked: stacked bonds are active from height 1, so every bond on the network is a stacked
// plot and the stacked floor prices its release. A network that activates them later holds
// single-layer bonds first, so it keeps the single-layer floor.
func effectiveBondFloor(floorSet bool, explicit int64, objectivePath, allStacked bool) (floor int64, defaulted bool) {
	if floorSet {
		return explicit, false // an explicit choice always wins, including 0 (opt out)
	}
	if objectivePath {
		if allStacked {
			return DerivedStackedBondFloor, true
		}
		return DerivedBondFloor, true
	}
	return explicit, false
}

// DerivedBondTTL is the objective re-challenge cadence an untrusted (objective)
// validator gets when the operator sets none: standing lapses this many committed
// blocks after a validator's latest on-chain bond registration unless it renews
// with a fresh space-time proof. Shipping the TTL mechanism
// but defaulting it OFF left release-and-coast live — a validator registers a
// bond once, releases the plot, and votes forever off one proof — so like
// -objective and -min-bond-floor it is now SAFE-BY-DEFAULT on the objective path.
// The value trades liveness margin against how long a released bond can coast:
// the paired non-proposer renewal path (node.SubmitBondRenewal) fires every
// chain-sync sweep, so an honest validator gets many inclusion chances per window
// and never lapses, while a coaster is pruned within this many blocks. A tuning
// knob (Evolving), not a fixed law — BEFORE LAUNCH. Once a network's genesis
// commits this value, tightening it and rebuilding makes every upgrading node
// refuse to start on that chain with an unchanged argv, so it is a NEW NETWORK
// and not a tuning change, driven Part IX.
const DerivedBondTTL = uint64(32)

// effectiveBondTTL decides the objective re-challenge TTL, mirroring
// effectiveBondFloor: an explicit -bond-ttl always wins (including 0, the
// trusted/demo opt-out), otherwise the untrusted objective path gets
// DerivedBondTTL and every other posture stays at the explicit (0) value.
func effectiveBondTTL(ttlSet bool, explicit uint64, objectivePath bool) (ttl uint64, defaulted bool) {
	if ttlSet {
		return explicit, false
	}
	if objectivePath {
		return DerivedBondTTL, true
	}
	return explicit, false
}

// DerivedEpochBlocks is the mature-phase validator-set epoch an untrusted
// (objective) validator gets when the operator sets none. The cadence trades
// two bounded windows: a bond that joins/renews/TTL-lapses mid-epoch integrates
// only at the next rotation (so a lapsed bond's vote can outlive its TTL by at
// most one epoch), against how often the finality set moves at all. 8 keeps
// that slop ≤ ¼ of DerivedBondTTL (32) — comfortably inside the TTL's own
// renewal margin — while still freezing the set across the multi-block window a
// WAN commit gathers in. Rotation itself is free (a map snapshot at an
// already-final boundary block). A tuning knob (Evolving), not a fixed law —
// but CONSENSUS-CRITICAL: it must match across the swarm, which the shared
// default provides.
const DerivedEpochBlocks = uint64(8)

// effectiveEpochBlocks decides the mature-phase epoch cadence, mirroring the
// floor/TTL derivations: an explicit -epoch-blocks always wins (including 0, the
// trusted/demo opt-out), otherwise the untrusted objective path gets
// DerivedEpochBlocks and every other posture stays at the explicit (0) value.
func effectiveEpochBlocks(epochSet bool, explicit uint64, objectivePath bool) (blocks uint64, defaulted bool) {
	if epochSet {
		return explicit, false
	}
	if objectivePath {
		return DerivedEpochBlocks, true
	}
	return explicit, false
}

// effectiveByzantineQuorum decides Byzantine quorum sizing (H4), mirroring the
// floor/TTL derivations: an explicit -byzantine-quorum always wins (including =false,
// the trusted opt-out), otherwise the untrusted objective path turns it on and every
// other posture leaves it off. Why default-on is safe: with it on, the validity bar
// is the DERIVED, replica- identical Byzantine rule (bftThreshold(N); the >⅔
// frozen-weight rule in a mature epoch) and the local -quorum is not a validity term
// at all — so every untrusted replica computes the same rule and a -quorum skew
// cannot strand a node. It is NOT a strict raise: with -quorum above bftThreshold(N)
// the validity bar goes DOWN (3 → 2 at four anchors; 0 in a mature epoch), while the
// proposer-side gather target stays at max(-quorum, derived). The trade is
// intersection-by-derivation over an operator's local floor, which never contributed
// intersection.
func effectiveByzantineQuorum(byzSet, explicit, objectivePath bool) (on, defaulted bool) {
	if byzSet {
		return explicit, false
	}
	if objectivePath {
		return true, true
	}
	return false, false
}

// DerivedOperatorMargin is the C2 split-defense margin M an untrusted (objective)
// validator gets when the operator sets none. M discounts the bond-distinct Nakamoto
// coefficient to ⌊k̂/M⌋, so a single operator splitting real stake across ~M NodeIDs
// cannot fake the decentralization that sheds the launch anchors — a splitter must
// clear mature-validators×M distinct bonds. Shipping the mechanism but defaulting M=1
// (no margin) was a footgun. The value is a
// conservative heuristic (Evolving) — M stays fundamentally unverifiable on-chain, so
// this is margin, not proof; a real deployment can raise it.
const DerivedOperatorMargin = 2

// effectiveOperatorMargin decides the C2 operator margin, mirroring the floor/TTL/
// Byzantine derivations: an explicit -operator-margin always wins (including 1, the
// trusted/single-operator opt-out), otherwise the untrusted objective path gets
// DerivedOperatorMargin and every other posture keeps the explicit value. It only ever
// raises the bar to shed the wheels, so defaulting it up for an untrusted validator can
// never weaken an existing config.
func effectiveOperatorMargin(marginSet bool, explicit int, objectivePath bool) (margin int, defaulted bool) {
	if marginSet {
		return explicit, false
	}
	if objectivePath && explicit < DerivedOperatorMargin {
		return DerivedOperatorMargin, true
	}
	return explicit, false
}

// faucetConfigure wires the faucet from the three operator flags. Both rate flags must be set
// together or neither; a half-configuration, a negative value, or a capacity whose
// worst-case guard occupancy `capacity × (grant/fee) × (W+1)` exceeds a quarter of the
// paid-serial cap refuses to start (the assertion ties the faucet's
// burst, the grant, the fee and the guard cap — four constants in three packages re-tuned by
// three different processes — so raising any one past the guard's cliff refuses to start
// instead of silently opening a hole). IT IS A COHERENCE GATE, NOT A SECURITY BOUND: it
// bounds the FLOW of fresh entitlement per bucket-fill, never the STOCK — balances never
// expire and accounts are never deleted, so the accumulated entitlement is bounded only by
// the ledger's ephemerality. With both flags at 0 the ledger stays UNCONFIGURED and behaves
// exactly as before; there is NO shipped default, because the rate is a security parameter
// bounded by build-immutable #4 on both sides, so it is set deliberately against an
// admissible interval. The assumption the derivation rests on is printed beside the
// operator's values so whoever reads one line knows what would move them.
// DerivedGrantCapacity and DerivedGrantPerHour are the faucet an untrusted validator runs when
// the operator sets neither flag (owner decision 2026-11-26). The interval they sit in:
//   - above: the guard assertion in faucetConfigure admits a bucket of at most
//     MaxPaidSerial/4 / ((grant/fee) × (W+1)) = 65,536/4 / (10 × 5) = 327 grants;
//   - below: honest identities that need a FULL grant are durable ones — a node funding
//     durability — which arrive at a validator at the rate nodes join, far under 64 an hour on
//     any network this build runs. A publish uses a fresh throwaway identity, and an empty
//     bucket still advances it one publish fee (-grant-deny-floor's default), so the faucet
//     never refuses a publish; it cuts what a farm of fresh identities collects tenfold.
//
// 64 and 64 sit inside that interval and are the values the field sheet ran its token-issuing
// validator with. faucet.grantsDenied on /api/status is the signal to re-derive them.
const (
	DerivedGrantCapacity = 64
	DerivedGrantPerHour  = 64
)

// derivedTokenQuorum is how many validator signatures a publish token needs by default on a
// network of n launch anchors: enough that at least one honest issuer signed — and so charged
// its fee — when up to a third of the validators are faulty (⌊(n−1)/3⌋+1), and never fewer than
// two, so no single key can mint a token. It is capped at n: 2 of 3 or 4 anchors, 3 of 7.
func derivedTokenQuorum(n int) int {
	q := (n-1)/3 + 1
	if q < 2 {
		q = 2
	}
	if q > n {
		q = n
	}
	return q
}

// DerivedMatureWindowCycles is how many bond re-proof cycles (-bond-ttl blocks each) an untrusted
// swarm must stay mature before its anchors shed (owner decision 2026-11-26). Four cycles means
// every bond behind the shed is re-proved four times while the network holds, so the storage has
// to be kept, not rented for the length of one block.
const DerivedMatureWindowCycles = 4

// DerivedMatureBondedBytes is the bonded-storage floor an untrusted swarm's anchor shed waits for
// when the operator sets none (owner decision 2026-11-26). The coefficient that gates the shed
// cannot tell one operator with many keys from many operators: at -mature-validators 4 and the
// derived operator margin, about 24 plots of the 1 GiB bond floor satisfy it, and one disk holds
// those. A floor of 16 TiB of non-anchor bonded storage makes the shed, and the two-thirds of
// weight that capture needs after it, cost more than 10 TiB of sealed, continuously re-proved
// storage. A network smaller than that keeps its anchors, which is the safe side.
const DerivedMatureBondedBytes = int64(16) << 40

// DerivedMatureValidators is the Nakamoto coefficient an untrusted launch's anchor shed waits for
// when the operator names anchors but no coefficient. Four is the smallest set of independent
// operators that tolerates one faulty one (n >= 3f+1 at f = 1): below it, one operator can stall or
// split a third of the weight. It is a floor, not the barrier — the shed also waits for
// DerivedMatureBondedBytes of non-anchor bonded storage held through the maturity window, so a
// small network keeps its anchors.
const DerivedMatureValidators = 4

// grantDenyFloorOneFee is the -grant-deny-floor default: the sentinel resolves to ONE
// publish fee read from the ledger, never a duplicated literal. An empty bucket advances
// one fee; 0 opts into deny.
const grantDenyFloorOneFee = -1

// faucetConfigure applies the faucet flags to the ledger (the doc above the constants).
//
// Under the delivery lane's DEPOSIT (the unsettled remainder is released at ANCHOR EXPIRY,
// never at close) the (grant/fee) term below is the exact CONCURRENCY of anchors one
// identity can hold live at once — the assertion survives verbatim and becomes tight
// (refund, §6.3). What weakens is the STOCK reading: under the burn a fixed stock filled the
// guard ONCE; under the deposit the same stock can fill it every window (bounded by Σ
// credits ever granted / f per window) — the honest price of a renewable honest budget.
func faucetConfigure(l *credit.Ledger, capacity, perHour, denyFloor int64) error {
	grant, fee := l.Grant(), l.Fee() // from the LEDGER, never a duplicated literal
	if capacity == 0 && perHour == 0 {
		if denyFloor != grantDenyFloorOneFee && denyFloor != 0 {
			return fmt.Errorf("-grant-deny-floor %d refused: it has no effect without -grant-capacity and -grant-per-hour", denyFloor)
		}
		return nil
	}
	if capacity <= 0 || perHour <= 0 {
		return fmt.Errorf("-grant-capacity %d / -grant-per-hour %d refused: set BOTH to positive values to rate-limit the faucet, or neither to leave it unlimited", capacity, perHour)
	}
	if denyFloor == grantDenyFloorOneFee {
		denyFloor = fee
	}
	if denyFloor < 0 {
		return fmt.Errorf("-grant-deny-floor %d refused: -1 (one fee, the default), 0 (deny) or a positive credit amount (advance)", denyFloor)
	}
	if denyFloor > grant {
		return fmt.Errorf("-grant-deny-floor %d refused: the floor cannot exceed the %d starter grant it degrades", denyFloor, grant)
	}
	// Overflow guard before the multiply: a capacity above the whole guard cap can
	// never pass the quarter-cap assertion below, so refuse it here rather than let
	// capacity × (grant/fee) × (W+1) wrap int64 into a small positive number.
	if capacity > int64(credit.MaxPaidSerial) {
		return fmt.Errorf("-grant-capacity %d refused: above the paid-serial guard cap itself (%d); no rate makes that admissible", capacity, credit.MaxPaidSerial)
	}
	occupancy := capacity * (grant / fee) * int64(credit.PaidSerialWindow+1)
	if limit := int64(credit.MaxPaidSerial) / 4; occupancy > limit {
		return fmt.Errorf("-grant-capacity %d refused: a full bucket spent as publish tokens can occupy %d paid-serial guard slots (capacity × grant/fee %d × (W+1) %d), above a quarter of the %d cap (%d); the guard would evict live lanes instead of expiring them — lower the capacity, or re-derive the guard cap first", capacity, occupancy, grant/fee, credit.PaidSerialWindow+1, credit.MaxPaidSerial, limit)
	}
	start := time.Now()
	l.SetFaucet(capacity, perHour, int64(time.Hour), denyFloor, func() int64 { return int64(time.Since(start)) })
	mode := "deny (pending until a token accrues)"
	if denyFloor > 0 {
		mode = fmt.Sprintf("advance %d credits now, top up to the full grant when a token accrues", denyFloor)
	}
	fmt.Printf("faucet: rate-limited — capacity %d grants, %d/hour accrued continuously, empty bucket = %s; worst-case guard occupancy per bucket-fill %d of %d (%.1f%%; a flow bound, not a stock bound). This value is operator-set: the rate is a security parameter with no verified interval yet; watch faucet.grantsDenied (distinct identities refused) on /api/status — grantsPending counts registrations, not denials — and re-derive on two consecutive hours of denials under honest load, never on one datapoint\n",
		capacity, perHour, mode, occupancy, credit.MaxPaidSerial, 100*float64(occupancy)/float64(credit.MaxPaidSerial))
	return nil
}

// eraStartupLines is the daemon's half of the era pair (freeze manifest item 19): what block era
// THIS BUILD declares, printed beside the era the chain it just loaded reports.
//
// WHY ONE NUMBER ANSWERS NEITHER QUESTION. Cloud row 13b-delivery-settlement must separate "era-4
// is dark — the chain has not activated and the binary is fine" from "something else is wrong".
// shipped the observed half; a chain carrying no v5 block is a HEALTHY dark network under a
// build that declares v5 and the WRONG BUILD under one that declares v2, and those are the same
// observation. The pair is the deliverable, so the two numbers are printed together, by one call,
// and can never be read apart.
//
// THE DECLARED NUMBER IS NOT A SETTING. It is chain.DeclaredMaxBlockVersion, a compile-time
// constant checked against this build's real decode and mint ceilings — this function takes no
// flag, reads no config and has no parameter an operator can reach. A declared era an operator
// could type would report a belief, and whoever was debugging the dark network would be reading
// their own input back. TestEraStartupLinesDeclareTheBUILDNotTheFlags ablates it.
func eraStartupLines(ch *chain.Chain) []string {
	return chain.StartupEraLines(chain.DeclaredMaxBlockVersion, ch.EraState())
}

// networkIdentityLines is the daemon's half of the network-identity pair: WHICH NETWORK this node
// is on, by both identifiers — a canonical text name and the
// cryptographic one.
//
// LIKE eraStartupLines, IT TAKES NO FLAG. It reads the name off the committed genesis through
// (*Chain).NetworkIdentity, which is the only accessor there is. A function that took
// -network-name would print the operator's own input back, and whoever was working out which
// network a node had actually joined would be reading their own typo — the same vacuity the
// declared-era line is built to avoid, one field along.
func networkIdentityLines(ch *chain.Chain) []string {
	return chain.NetworkIdentityLines(ch)
}

// startFloorBox runs the audit cycle of a validator that keeps no replica.
//
// THE CYCLE, and what each step is trusted for. The box pins on the operator's -ws-checkpoint,
// waits for a block to land above the pin, and judges that block against witnesses. The operator's
// checkpoint is the only trust decision — the root every later answer is checked against — and a
// box whose Accept counts never anchors on a provider's reported head.
//
// THE BOX FOLLOWS THE CHAIN FROM ITS OWN VERDICTS. When the box accepts the block above its pin,
// that block's committed roots are as trusted as the pin's were — the box checked the block against
// them — so the pin advances to it and the next cycle judges the block after. A refusal or a stall
// leaves the pin where it is: the box never moves on a block it did not accept, and never re-takes
// an anchor from a provider. While it is behind it judges block after block without waiting; at the
// head it waits -floor-box-interval between looks.
func startFloorBox(nd *node.Node, clk ports.Clock, cold *chain.Chain, chainID ports.Hash,
	sources, providers []ports.NodeID, anchor chain.WSCheckpoint, interval time.Duration, state *floorBoxState) {
	// The anchor was decided at start-up (floorBoxAnchor), so it is present here.
	pin := node.FloorBoxPin{ChainID: chainID}
	h, hash := anchor.Height, anchor.Hash
	pin.Height, pin.Hash = h, hash
	state.start(h)
	fmt.Printf("floor box: anchored on the checkpoint %d:%s — every witness is checked against this block's committed roots, so nothing else needs trusting\n", h, hash)
	var cycle func()
	cycle = func() {
		again := func(wait time.Duration) { clk.AfterFunc(ports.Duration(wait), cycle) }
		nd.AuditAbovePin(cold, pin, floorBoxWitnessBudgetBytes, sources, providers,
			func(v node.FloorBoxVerdict) {
				switch {
				case errors.Is(v.Err, node.ErrFloorBoxNothingAbovePin):
					fmt.Printf("floor-box: verdict=WAITING height=%d reason=nothing committed above the pin yet\n", pin.Height)
					state.record("WAITING", pin.Height, pin.Height, "")
					again(interval)
				case v.Outcome == chain.Accept:
					// The verdict counts: the same Accept a tree-holding node reaches, from committed
					// roots and witnesses. The box follows it: the accepted block becomes the pin.
					pin.Height, pin.Hash = v.Height, v.Hash
					fmt.Printf("floor-box: verdict=ACCEPTED height=%d providers=%d (judged against witnesses, holding no tree — the full node's verdict; following: pin advanced to %d)\n", v.Height, len(providers), v.Height)
					state.record("ACCEPTED", v.Height, pin.Height, "")
					again(0) // behind the head, judge the next block at once
				case errors.Is(v.Err, node.ErrFloorBoxIssuerKeysPending):
					// Not a refusal: the box lacks a token signer's issuer key and is fetching it.
					fmt.Printf("floor-box: verdict=WAITING height=%d providers=%d reason=%v\n", v.Height, len(providers), v.Err)
					state.record("WAITING", v.Height, pin.Height, fmt.Sprint(v.Err))
					again(interval)
				case errors.Is(v.Err, node.ErrFloorBoxIssuerKeysUndecidable):
					// Still not a refusal: the key has not come within the wait, so the box cannot
					// check the token and says so by name. It keeps asking; the pin stays.
					fmt.Printf("floor-box: verdict=UNDECIDABLE height=%d providers=%d reason=%v\n", v.Height, len(providers), v.Err)
					state.record("UNDECIDABLE", v.Height, pin.Height, fmt.Sprint(v.Err))
					again(interval)
				case v.Outcome == chain.Reject:
					fmt.Printf("floor-box: verdict=REFUSED height=%d providers=%d reason=%v\n", v.Height, len(providers), v.Err)
					state.record("REFUSED", v.Height, pin.Height, fmt.Sprint(v.Err))
					again(interval)
				default:
					// A stall is no verdict. The pin stays: moving it would be the box quietly choosing
					// a different anchor.
					fmt.Printf("floor-box: verdict=STALL height=%d providers=%d reason=%v\n", v.Height, len(providers), v.Err)
					state.record("STALL", v.Height, pin.Height, fmt.Sprint(v.Err))
					again(interval)
				}
			})
	}
	cycle()
}

// parseCheckpoint reads a HEIGHT:HASH weak-subjectivity anchor. ONE rule, two callers: the
// validator pins its replica against a reorg with it, and a floor box anchors its audit on it.
// Two parsers would be two definitions of what an operator typed.
func parseCheckpoint(s string) (uint64, ports.Hash, error) {
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return 0, ports.Hash{}, fmt.Errorf("-ws-checkpoint must be HEIGHT:HASH, got %q", s)
	}
	h, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, ports.Hash{}, fmt.Errorf("-ws-checkpoint height %q: %w", parts[0], err)
	}
	hash, err := ports.ParseHash(parts[1])
	if err != nil {
		return 0, ports.Hash{}, fmt.Errorf("-ws-checkpoint hash %q: %w", parts[1], err)
	}
	return h, hash, nil
}

// floorBoxWitnessBudgetBytes is the ceiling a floor box puts over one block's frame plus the
// witnesses it needs to judge it. It is the box's OWN limit and is not a validity rule: a block
// whose evidence exceeds it is a STALL for this box, never a rejection anyone else must honour.
// Four MiB leaves room for an ordinary block's payload proofs and the whole-set pre-images the
// state-root recompute folds, well inside the 2 GiB the declared floor spec allows.
const floorBoxWitnessBudgetBytes = 4 << 20

// parseCurators reads -honor-curators: comma-separated curator IDs (hex), where "self" names this
// node.
func parseCurators(s string, self ports.NodeID) ([]ports.NodeID, error) {
	var out []ports.NodeID
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		switch f {
		case "":
			continue
		case "self":
			out = append(out, self)
			continue
		}
		id, err := ports.ParseHash(f)
		if err != nil {
			return nil, fmt.Errorf("%q is not a curator ID: %w", f, err)
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("names no curator")
	}
	return out, nil
}

// useStoreTempDir points this daemon's temporary files — a publish client's staged pieces and
// an uploaded file's spill — at <store>/tmp, emptied at startup, unless the operator set
// TMPDIR. A large publish stages its whole object plus parity before placing it, and the
// system temp directory is often a small RAM-backed tmpfs: a 2.5 GB film failed there with
// "disk quota exceeded", and a smaller one would quietly have cost RAM instead of disk.
// Leftovers from a crash are ciphertext, and are removed here.
// openScratch opens the store a fetch's working set is pulled into: <store>/working/<pid>. Pieces
// a node only READS never enter its hosted store, so a crash mid-fetch leaves nothing that a
// restart would answer for, serve or announce (third red team, R3-1, 1 Dec 2026). The hosted store
// lists only <store>/objects, so this directory is invisible to it. Each process has its own
// directory, because two client commands can share ~/.silt; at start, a process removes the
// directories of processes that are gone. That cleanup is housekeeping only: nothing reads scratch
// to answer a peer, whether or not it is cleaned.
func openScratch(storeDir string) (ports.ChunkStore, error) {
	base := filepath.Join(storeDir, "working")
	if entries, err := os.ReadDir(base); err == nil {
		for _, e := range entries {
			pid, perr := strconv.Atoi(e.Name())
			if perr != nil || pid <= 0 || !processAlive(pid) {
				_ = os.RemoveAll(filepath.Join(base, e.Name()))
			}
		}
	}
	dir := filepath.Join(base, strconv.Itoa(os.Getpid()))
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("clearing %s: %w", dir, err)
	}
	return diskstore.Open(dir)
}

func useStoreTempDir(storeDir string) error {
	if os.Getenv("TMPDIR") != "" {
		return nil
	}
	dir := filepath.Join(storeDir, "tmp")
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("clearing %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Setenv("TMPDIR", dir)
}

// progressPoll is how often a client operation checks whether it is still making progress.
const progressPoll = 15 * time.Second

// awaitWithProgress waits for done. It gives up only when ceiling passes with no progress —
// progress() reports a count that rises while work lands (a publish's placed shards). The
// ceiling is the derived backstop against a HANG (swarmClientOperationCeiling); a fixed
// deadline instead capped how LARGE a publish could be: a 2.5 GB film needs ~4 GB of pieces
// placed, half an hour at a couple of MB/s, and was killed at 6m39s every time.
func awaitWithProgress(done <-chan struct{}, ceiling, poll time.Duration, progress func() int64) error {
	deadline := time.Now().Add(ceiling)
	last := progress()
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return nil
		case <-tick.C:
			if v := progress(); v > last {
				last, deadline = v, time.Now().Add(ceiling)
			}
			if time.Now().After(deadline) {
				// The same ceiling the client REPORTS in its fetch posture, so the number an
				// operator is shown cannot drift from the one enforced.
				return fmt.Errorf("swarm operation made no progress for %s", ceiling)
			}
		}
	}
}

// serveAddressRate reads -serve-ip-rate: a size, 0 for no limit, or empty for twice -serve-rate
// (room for two machines behind one address), and no limit when -serve-rate is empty too.
func serveAddressRate(ipRate, perPeer string) (int64, error) {
	switch strings.TrimSpace(ipRate) {
	case "0":
		return 0, nil
	case "":
		if perPeer == "" {
			return 0, nil
		}
		r, err := parseSize(perPeer)
		if err != nil {
			return 0, fmt.Errorf("-serve-rate: %w", err)
		}
		return 2 * r, nil
	}
	r, err := parseSize(ipRate)
	if err != nil {
		return 0, fmt.Errorf("-serve-ip-rate: %w", err)
	}
	return r, nil
}

func orNone(s string) string {
	if s == "" {
		return "no limit"
	}
	return s
}

// beaconFinalityConfigError refuses an objective network with stacked bonds that opts out of the
// Byzantine quorum (-byzantine-quorum=false). Stacked layers draw their challenges from the
// init-challenge beacon, which rests on BFT finality: under the Byzantine quorum every committed
// block is final, so no beacon draw is ever reorged. A trusted swarm (-min-rep 0) runs the legacy
// path, which has no objective chain and no beacon, and is unaffected. The chain refuses the same
// configuration at its genesis (chain.ErrBeaconNeedsFinality); this says so before any state is built.
func beaconFinalityConfigError(objective bool, stackedActivation uint64, byzantine bool) error {
	if objective && stackedActivation > 0 && !byzantine {
		return fmt.Errorf("-byzantine-quorum=false with stacked bonds (active from height %d) on an objective network: "+
			"each stacked layer's challenge comes from the init-challenge beacon, which needs every committed block to be final, "+
			"and only the Byzantine quorum makes it so. Drop -byzantine-quorum=false, or run a trusted swarm (-min-rep 0)", stackedActivation)
	}
	return nil
}

// stackedActivationHeight is the stacked-bond activation every network this binary mints commits
// (ConsensusParams key 23): stacked plots from height 1. Single-layer (v5) bonds were removed from
// the launch era (MFL Council, 5 Dec 2026), so there is no flag: an objective genesis with any
// other value is refused (chain.ErrSingleLayerBonds), and a trusted swarm (-min-rep 0) has no
// objective chain for it to govern.
const stackedActivationHeight = 1

// weakSubjectivityExit is the daemon's answer to a proven weak-subjectivity gap: the node is more than
// the period behind the network with nothing recent it trusts, so it prints the remedy and exits
// non-zero rather than retry a sync that can never become safe. It is a variable so a test can
// observe it without exiting.
var weakSubjectivityExit = func(err error) {
	fmt.Fprintf(os.Stderr, "silt: refusing to sync: %v\n", err)
	os.Exit(3)
}

// committedPublishKeyWindows is the publish-key rotation window and overlap a genesis commits: on a
// strict network that names no token issuers (the one kind that takes registrations), the rotation
// flag and the overlap flag, an unset overlap resolved to one epoch or, with epochs off, 64 blocks;
// elsewhere nothing, so such a genesis encodes exactly as before.
func committedPublishKeyWindows(strict bool, issuers int, rotation, overlap, epochBlocks uint64) (uint64, uint64) {
	if !strict || issuers > 0 {
		return 0, 0
	}
	if overlap == 0 {
		overlap = epochBlocks
		if overlap == 0 {
			overlap = chain.DefaultPublishKeyOverlapEpochsOff
		}
	}
	return rotation, overlap
}

// strictEntryBytesCap is the entry ceiling a genesis commits: the flag's value on a strict network,
// where it is a validity rule, and nothing on a network without strict payloads, whose genesis then
// encodes exactly as before.
func strictEntryBytesCap(strict bool, v int) int {
	if !strict {
		return 0
	}
	return v
}

// committedTokenQuorum is the token quorum a genesis commits: the founder's -require-tokens when
// set, else on a closed-publishing network the number derived from its issuers, else on an
// untrusted (objective) swarm the number derived from its launch anchors, else none. Every node of
// a network computes it from the same genesis flags (and -join sets them from the genesis), so it
// is one number; validity reads only the committed value. A quorum the named issuers cannot meet is
// refused here rather than discovered as a network that can never publish.
func committedTokenQuorum(flag int, set bool, issuers int, objective bool, anchors int) (int, error) {
	q := flag
	switch {
	case issuers > 0:
		if !set {
			q = derivedTokenQuorum(issuers)
		}
		if q < 1 || q > issuers {
			return 0, fmt.Errorf("-require-tokens %d: this network's genesis names %d token issuers, so a token needs between 1 and %d of their signatures", q, issuers, issuers)
		}
	case !set && objective && anchors > 0:
		q = derivedTokenQuorum(anchors)
	}
	return q, nil
}

// publishingLine is the daemon's publishing-readiness line for r (r.Needed > 0).
func publishingLine(r node.PublishingReadiness) string {
	if r.Open {
		return fmt.Sprintf("publishing: open — %d validator(s) can issue publish tokens; a publish needs %d issuer signature(s)", r.Issuers, r.Needed)
	}
	return fmt.Sprintf("publishing: not open yet — this network needs %d issuer signature(s); only %d validator(s) can issue so far. It opens once %d validators can issue (anchors bonded and, where keys are committed on chain, their publish keys committed)", r.Needed, r.Issuers, r.Needed)
}

// handOffHeldLine is the on-chain answer to "why hasn't this network handed off?" while its genesis
// anchors govern: how many of them hold a qualified bond, of the strict majority the hand-off needs.
// Empty once the network has handed off, or when it has no anchors.
func handOffHeldLine(ch *chain.Chain) string {
	bonded, anchors := ch.AnchorsBonded()
	if anchors == 0 || ch.HandedOff() {
		return ""
	}
	return fmt.Sprintf("hand-off held: %d of %d anchors bonded (it needs %d, and the maturity bar)", bonded, anchors, anchors/2+1)
}

// paramlessGenesisNeedsEpochs refuses a chain whose genesis commits no params when this node's own
// config would hand off with epochs off (ConsensusParams.HandOffNeedsEpochs). A genesis with params
// was already held to the rule at AppendGenesis.
func paramlessGenesisNeedsEpochs(ch *chain.Chain, local chain.ConsensusParams) error {
	if ch.Len() == 0 || ch.BlockAt(0).Params != nil {
		return nil
	}
	return local.HandOffNeedsEpochs()
}

// peerGenesisCheck refuses a node whose own genesis differs from the one its -bootstrap peers serve,
// naming both networks. served=false (no peer served a genesis) is no mismatch.
func peerGenesisCheck(own ports.Hash, ownName string, peers node.PeerNetwork, served bool) error {
	if !served || peers.ID == own {
		return nil
	}
	return fmt.Errorf("genesis: REFUSING TO START — this node's chain is %s, but its -bootstrap peers serve %s. "+
		"It would run alone on a network of one. Start with -join to adopt the peers' network (move this store's chain aside first), "+
		"or point -bootstrap at peers of %s", chain.NetworkIdentityOf(ownName, own), peers.Display, chain.NetworkIdentityOf(ownName, own))
}

// networkNameOf is the name ch's genesis commits ("" if none).
func networkNameOf(ch *chain.Chain) string {
	if g := ch.BlockAt(0); g.Params != nil {
		return g.Params.NetworkName
	}
	return ""
}

// errReputationModeRemoved refuses the removed reputation mode.
var errReputationModeRemoved = errors.New("consensus: REFUSING TO START — reputation mode (-objective=false with -min-rep > 0) is removed. " +
	"Two of its validators publishing at the same height each signed its own block and refused the other's, and the mode never " +
	"changed round, so the chain stopped for good. Run the default objective mode (drop -objective=false; launch with -anchors), " +
	"or a trusted self-commit deployment with -min-rep 0")

// errTrustedHasPeers refuses a trusted validator configured to share its network.
var errTrustedHasPeers = errors.New("consensus: REFUSING TO START — a trusted network (-min-rep 0) runs exactly one validator, " +
	"so a trusted validator takes no -quorum and no -attesters. Two trusted validators fork the chain or stop it for good. " +
	"For one validator, pass -quorum 0 and drop -attesters (other nodes follow it with -bootstrap). " +
	"For more than one validator, run the default objective mode: drop -min-rep 0 and launch with -anchors")

// trustedRunsOneValidator refuses a trusted (non-objective) validator whose flags name a quorum or
// attesters, at every start: minting, -join (whose -quorum is the genesis's) and a restart. The
// runtime half, a block from another validator on this genesis, is the node's trusted-sole check.
func trustedRunsOneValidator(objective bool, minRep int64, quorum int, attesters string) error {
	if objective && minRep > 0 {
		return nil
	}
	if quorum > 0 || strings.TrimSpace(attesters) != "" {
		return errTrustedHasPeers
	}
	return nil
}

// reputationModeRemoved refuses -objective=false with -min-rep > 0 on a chain role, at every start:
// minting, -join (the mode was node-local, so the flags decide) and a restart on an existing store.
func reputationModeRemoved(objective bool, minRep int64) error {
	if !objective && minRep > 0 {
		return errReputationModeRemoved
	}
	return nil
}

// careListIf returns the UI's care list when -care-published is on, and nil otherwise.
func careListIf(on bool, storeDir string) *careList {
	if !on {
		return nil
	}
	return newCareList(storeDir)
}
