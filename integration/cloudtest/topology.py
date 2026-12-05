#!/usr/bin/env python3
"""topology.py — the "brains" of the field test.

Turns a small, human-editable table of nodes (role + deterministic id-seed +
static internal IP + zone) into two artifacts:

  topology.json                        — the orchestrator + scenarios address
                                          nodes by role over SSH from this.
  terraform/topology.auto.tfvars.json  — Terraform materialises one SPOT instance
                                          per node, each with its fully-rendered
                                          `silt` argv baked into the startup script.

Why this works with zero post-apply reconfiguration: `silt id -id-seed N` is
DETERMINISTIC (cmd/silt/id.go) and the internal IPs are STATIC (we choose them
before apply), so every -bootstrap / -anchors / -attesters / relay reference is
known BEFORE any VM exists. Each node's startup script is therefore fully
self-configuring and the swarm converges without a discovery wait.

Edit NODES to change the topology; re-run to regenerate. Env knobs:
  SILT_BIN    how to invoke silt to compute NodeIDs (default: "go run ./cmd/silt"
              from the repo root; a prebuilt "silt" binary is faster)
  BOND_MODE   fast (default) | faithful   — see README (mechanism vs economics)
  SWARM_PORT / RELAY_PORT / REGISTRY_PORT
"""
import json, os, shlex, subprocess, sys

REPO_ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
SILT_BIN = os.environ.get("SILT_BIN", "go run ./cmd/silt")
SWARM_PORT = int(os.environ.get("SWARM_PORT", "4001"))
RELAY_PORT = int(os.environ.get("RELAY_PORT", "4002"))
REGISTRY_PORT = int(os.environ.get("REGISTRY_PORT", "8443"))
BOND_MODE = os.environ.get("BOND_MODE", "fast")
# LOG_LEVEL: daemon -log level for every node. Default "info" (the "block committed" line
# is enough to certify genesis). Set "debug" to also capture the propose→gather→attest
# path and the handshake attribution (concurrent count + elapsed) — the signal
# that root-causes a stall if one recurs).
LOG_LEVEL = os.environ.get("LOG_LEVEL", "info")
# VALIDATOR_LOG_LEVEL: the -log level for VALIDATORS only. Default "debug": the lines
# that attribute a consensus stall — "new-view proposal not committed",
# "gather/prepare: REFUSED", the gather start — are LogDebug. A run at info suppresses
# the decisive line, and the designee's failure can then only be INFERRED. A graded run
# is a confirmation, and a confirmation that cannot name the failing seat is not one.
# Non-validators keep LOG_LEVEL. Set VALIDATOR_LOG_LEVEL=info to fall back.
VALIDATOR_LOG_LEVEL = os.environ.get("VALIDATOR_LOG_LEVEL", "debug")
# LOOP_BUDGET=1 adds -loop-budget so every node emits its per-window event-loop
# goroutine-budget decomposition at INFO — names the handler that eats the single
# thread (or, via the always-on queue-wait/slow/hang lines, one that starves/hangs
# it) WITHOUT the -log debug firehose that would skew the measurement. For a
# throughput/latency diagnostic run (e.g. the MATURING single-goroutine analysis).
LOOP_BUDGET = " -loop-budget" if os.environ.get("LOOP_BUDGET", "") not in ("", "0") else ""
# DEBUG_PROFILE=1 adds -debug-addr 127.0.0.1:<DEBUG_PORT> to every node so the
# harness can pull a heap/goroutine profile (curl localhost / kill -USR1) to
# ATTRIBUTE the MATURING consensus-node OOM — the proof-map fix was NOT it
# (the crash-looping nodes hold ~no chunks: silt-oom-NOT-the-proof-map-FINDI-08-17).
# Off by default (adds no surface to a normal cert run). Capture:./cloudtest.sh heap <node>.
DEBUG_PORT = int(os.environ.get("DEBUG_PORT", "6060"))
DEBUG_ADDR = f" -debug-addr 127.0.0.1:{DEBUG_PORT}" if os.environ.get("DEBUG_PROFILE", "") not in ("", "0") else ""
# MEM_LIMIT sets -mem-limit on every node — the GOMEMLIMIT OOM mitigation
# (GC reclaims before the kernel OOM-kills). DEFAULT 1500M, sized to the e2-small
# 2 GB fleet: the a9cfc06 heap profiles proved backpressure + GOMEMLIMIT are
# COMPLEMENTARY (backpressure bounds the live set; the limit caps the ~2.2× GC
# amplification over it), yet the deep runs since were launched without it
# (console-the field run.log has no -mem-limit) and a434494's val-d kernel-OOM'd
# during cold-sync churn. Defaulted so the proven mitigation cannot be
# dropped again; override for bigger boxes (e.g. 3000M on e2-medium), MEM_LIMIT=0
# to disable for an attribution run.
MEM_LIMIT = f" -mem-limit {os.environ.get('MEM_LIMIT', '1500M')}" if os.environ.get("MEM_LIMIT", "1500M") not in ("", "0") else ""
DIAG = f"{DEBUG_ADDR}{MEM_LIMIT}"
PUBLIC_CIDR = os.environ.get("PUBLIC_CIDR", "10.20.0.0/24")
NAT_CIDR = os.environ.get("NAT_CIDR", "10.30.0.0/24")
DEFAULT_REGION = os.environ.get("REGION", "us-central1")
# PoC (blind field-test #2): let the PRIMARY cluster's zone follow REGION so a
# capacity-short zone (e.g. us-central1-a) can be dodged without hand-editing every
# row. Defaults to us-central1-a when REGION is unset (identical to prior behavior).
# The secondary spread (us-east1-b / europe-west1-b) is intentionally left as-is so
# the run stays multi-region and within the 8-IP/region IN_USE_ADDRESSES quota.
PRIMARY_ZONE = os.environ.get("PRIMARY_ZONE", f"{DEFAULT_REGION}-a")
STORE = "/var/lib/silt"

# ── The node table ─────────────────────────────────────────────────────────────
# role: validator | storage | registry | relay | fetcher | natgw | natted | adversary | sybil | maturer
# IPs are STATIC and must sit in the subnet the role belongs to (public vs nat).
# Zones are spread across regions on purpose, to exercise REAL inter-node latency.
NODES = [
    # name role seed ip zone
    ("val-a",     "validator", 6001, "10.20.0.11", PRIMARY_ZONE),
    ("val-b",     "validator", 6002, "10.20.0.12", "us-east1-b"),
    ("val-c",     "validator", 6003, "10.20.0.13", "europe-west1-b"),
    ("val-d",     "validator", 6004, "10.20.0.14", PRIMARY_ZONE),
    ("store-1",   "storage",   6101, "10.20.0.21", PRIMARY_ZONE),
    ("store-2",   "storage",   6102, "10.20.0.22", "us-east1-b"),
    ("registry",  "registry",  6201, "10.20.0.31", PRIMARY_ZONE),
    ("relay",     "relay",     6301, "10.20.0.41", PRIMARY_ZONE),
    ("fetch-1",   "fetcher",   6401, "10.20.0.51", PRIMARY_ZONE),
    ("adversary", "adversary", 6901, "10.20.0.91", PRIMARY_ZONE),
    ("natgw",     "natgw",        0, "10.30.0.2",  PRIMARY_ZONE),
    ("nat-1",     "natted",    6501, "10.30.0.11", PRIMARY_ZONE),
    ("nat-2",     "natted",    6502, "10.30.0.12", PRIMARY_ZONE),
]

# SMOKE=1 trims the topology to the cheapest set that still exercises the whole
# terraform → provision → SSH → publish → commit → fetch plumbing (~4 nodes, a
# few cents). Use it for the FIRST real run to shake out infra before paying for
# the full 13-node topology. Scenarios that need absent nodes (NAT, adversary,
# 4th validator) skip cleanly rather than fail.
if os.environ.get("SMOKE") == "1":
    _keep = {"val-a", "val-b", "store-1", "fetch-1"}
    NODES = [n for n in NODES if n[0] in _keep]

# SCALE=1 is the publish-throughput topology: the four validators across three
# regions, the two stores and the publisher the warm-up uses, plus one load
# generator per region. Each generator is an ordinary client host that runs many
# `silt swarm add` processes at a paced rate, so the load arrives from several
# client addresses in several regions, as it would on a worldwide network, and
# no single client address meets the registry's per-address request limit.
SCALE = 0 if os.environ.get("SMOKE") == "1" else int(os.environ.get("SCALE", "0"))
if SCALE:
    _keep = {"val-a", "val-b", "val-c", "val-d", "store-1", "store-2", "fetch-1"}
    NODES = [n for n in NODES if n[0] in _keep]
    NODES += [
        ("load-1", "fetcher", 6601, "10.20.0.61", PRIMARY_ZONE),
        ("load-2", "fetcher", 6602, "10.20.0.62", "us-east1-b"),
        ("load-3", "fetcher", 6603, "10.20.0.63", "europe-west1-b"),
    ]
# Each generator runs up to SCALE_INFLIGHT publish processes at once, every one a
# full client, so on the fleet's 2-vCPU shared-core default a busy step can be
# limited by its generators rather than by the network. SCALE_LOAD_MACHINE sizes
# the generators alone (empty = the fleet default).
_MACHINE = {}
_LOAD_MACHINE = os.environ.get("SCALE_LOAD_MACHINE", "e2-standard-4")
if SCALE and _LOAD_MACHINE:
    _MACHINE = {g: _LOAD_MACHINE for g in ("load-1", "load-2", "load-3")}
# SCALE_REGISTRY_RATE raises the per-client-IP request budget of every registry the
# validators serve (daemon -registry-rate; empty = the daemon default). The scale
# flow's few generator machines stand in for many publishers, each of which would
# have its own address; at the default budget a high step measures the per-IP
# limit, not the network.
_REGISTRY_RATE = os.environ.get("SCALE_REGISTRY_RATE", "") if SCALE else ""
_REGISTRY_FLAGS = f" -registry-rate {_REGISTRY_RATE}" if _REGISTRY_RATE else ""
# SCALE_VALIDATOR_MACHINE sizes the four validators alone (empty = the fleet
# default), so a step can be repeated on bigger validators to tell a CPU-bound
# validator from one bound by a single busy thread or by the protocol.
_VALIDATOR_MACHINE = os.environ.get("SCALE_VALIDATOR_MACHINE", "")
if SCALE and _VALIDATOR_MACHINE:
    _MACHINE.update({v: _VALIDATOR_MACHINE for v in ("val-a", "val-b", "val-c", "val-d")})

# ECONOMY killable pool (opt-in with the economy grade, 2026-08-20). The economy
# flow reserves every base non-validator storage-capable node for its own
# machinery (store-2 caretaker, relay judge, store-1 skim observer), validators
# are never killable, and the publisher self-holds nothing — so at SYBILS=0 the
# "3 columns with all-killable holders" premise is UNSATISFIABLE BY CONSTRUCTION
# (proven on LOCAL run the field run: 16 columns, all on reserved/consensus
# nodes, 0 killable — deterministic, every seed). ECONOMY=1 adds two dedicated
# killable stores. TWO, not one: 16 columns over ~9 eligible holders ≈ 1.8 per
# holder — one store expects ~2 killable columns against a need of 3. They get
# NO external IP on GCP (internal_only → island pattern: Cloud NAT egress, IAP
# reach) because ECONOMY=1 SYBILS=8 already saturates every region's default
# 8-IP quota. Deliberation:.
ECONOMY = 0 if os.environ.get("SMOKE") == "1" else int(os.environ.get("ECONOMY", "0"))
if ECONOMY:
    NODES.append(("store-3", "storage", 6103, "10.20.0.23", PRIMARY_ZONE))
    NODES.append(("store-4", "storage", 6104, "10.20.0.24", PRIMARY_ZONE))
_INTERNAL_ONLY = {"store-3", "store-4"}  # no-external-IP main-swarm nodes (quota)

# Version-floor advisory grade (opt-in, VERSION_FLOOR=1; TENETS R4, item 19 clause 4). The genesis
# names three maintainer keys at threshold 2, so every chain node's consensus flags carry them. Three
# validators present as upgraded to the next release (-advertise-release); val-d stays on this
# build's, so an enforced floor removes a quarter of the bond and the chain stays live. The keys are
# made once per run directory and reused, so a regenerated topology mints the same genesis.
VERSION_FLOOR = 0 if os.environ.get("SMOKE") == "1" else int(os.environ.get("VERSION_FLOOR", "0"))
FLOOR_OLD = "val-d"
FLOOR_UI_PORT = 8099


def floor_maintainers():
    """Make (or reuse) the run's three maintainer keys; return (key_dir, [pub hex], release)."""
    key_dir = os.path.join(os.path.dirname(os.environ.get("TOPO_OUT", os.path.abspath(__file__))), "floor-keys")
    os.makedirs(key_dir, exist_ok=True)
    pubs = []
    for i in range(3):
        key, pub = os.path.join(key_dir, f"m{i}.key"), os.path.join(key_dir, f"m{i}.pub")
        if not (os.path.exists(key) and os.path.exists(pub)):
            for f in (key, pub):
                if os.path.exists(f):
                    os.remove(f)
            out = subprocess.run(shlex.split(SILT_BIN) + ["advisory", "keygen", "-out", key],
                                 capture_output=True, text=True, check=True).stdout
            with open(pub, "w") as f:
                f.write(out.split("maintainer public key: ")[1].split()[0])
        with open(pub) as f:
            pubs.append(f.read().strip())
    usage = subprocess.run(shlex.split(SILT_BIN) + ["advisory"], capture_output=True, text=True, check=True).stdout
    rel = int(usage.split("This build is release ")[1].split(".")[0])
    return key_dir, pubs, rel

# C2 Sybil-capture cohort (opt-in; adds cost, runs on SPOT). A set of bonded but
# NON-ANCHOR validators, all committing ONE shared -domain (modeling one operator's
# satellite keys), that attempt to advance the chain WITHOUT the launch anchors.
# The C2 concentration metric discounts a single-domain cohort, so they cannot
# reach the bond-DISTINCT maturity threshold to shed the anchors — the capture is
# refused (ErrAnchorRequired), and ≥8 equal single-domain bonds trip the bond-
# atomization note. This is the property the LOCAL sybil suite can only scope down
# to the standing gate; the cloud is where the PURE anchor gate is verifies.
# Off by default (0 extra VMs). `SYBILS=8 ./cloudtest.sh` opts in. Never in SMOKE.
SYBILS = 0 if os.environ.get("SMOKE") == "1" else int(os.environ.get("SYBILS", "0"))

# MATURING topology.
# The base topology NEVER matures BY DESIGN, and neither did the original
# MATURING=1 parameterization — the latch was UNREACHABLE BY CONSTRUCTION:
# C2Metric EXCLUDES anchors (chain.go — counting the scaffolding's own bonds to
# shed the scaffolding would be circular), all 4 validators here
# ARE the anchors, and the only non-anchor cohort (8 single-domain Sybils)
# aggregates to NakamotoDomains=1 < bar 2 — the C2 discount doing its
# job. Pinned by core/chain/maturing_topology_premise_test.go.
#
# `MATURING=1 SYBILS=8 ./cloudtest.sh` therefore re-splits the 8 cohort slots:
# 4 HONEST MATURERS (non-anchor validators, full 64M bond, NO -domain — unset
# domains count as independent address-diversity groups) + 4 single-domain
# MinBond Sybils. The maturers are what the maturity metric is designed to see
# (the I3 oracle's shape, modelcheck_i3_test.go matureWeightedEpoch,
# now on the wire): at full drain the non-anchor set is 4×64M distinct +
# 4×1M one-domain → NakamotoOperators=2, NakamotoDomains=2 → min=2 ≥ bar 2
# (margin 1, uniform across every consensus role) → the everMature latch trips,
# the anchors shed at the next epoch boundary, and the post-shed regime — the
# external red team's sharpest target (seam #8) — is field-exercised: post-shed
# commits, the B2 stall drill (cheap cohort declines to attest; honest weight
# must still commit), the B2 capture drill (the cheap cohort ALONE — honest
# maturers stopped too — must be refused for lack of frozen-weight
# super-majority), and the weak-subjectivity cold-sync.
#
# WHAT THIS FIELD-PROVES, AND WHAT IT DOES NOT
# inflate): it field-confirms the handoff MECHANISM — the real shed on the
# wire, post-shed commits via the bonded set, the weight-quorum SHAPE, WS
# cold-sync. It does NOT field-test the ⅓-weight STALL BOUNDARY: the 4×1M
# Sybils are ~1.5% of bonded weight, trivially outweighed, so the stall/capture
# drills confirm shape, not boundary. The boundary stays the deterministic
# tier's job (the I3 oracle) + the red team. MATURING=0 topologies (the P1
# launch gate, 5-sybil-no-capture at 8 sybils) are UNTOUCHED by this re-split
# ). Mutually exclusive with flow 5 (the anchor-gate capture premise
# assumes a network that never sheds).
MATURING = 0 if os.environ.get("SMOKE") == "1" else int(os.environ.get("MATURING", "0"))
# Place the Sybil cohort in the SECONDARY regions' IP HEADROOM, never the primary.
# The base 13-node topology already fills the primary region to its 8-IP
# IN_USE_ADDRESSES quota, so any Sybil there overflows it (needs a manual quota bump).
# The other regions have room — europe-west1 (~5 free) then us-east1 (~3 free) — which
# exactly absorbs SYBILS=8 within every region's default 8-IP quota, so the full C2
# anchor-gate run works without a quota increase. Region placement does not affect the
# C2 property (bond-distinctness + the anchor gate), only where the VMs live. Override
# with SYB_ZONES="zoneA,zoneB,…" if your quotas differ.
_syb_zones = os.environ.get("SYB_ZONES")
if _syb_zones:
    _syb_slots = [z.strip() for z in _syb_zones.split(",") if z.strip()]
else:
    _syb_slots = ["europe-west1-b"] * 5 + ["us-east1-b"] * 3  # fill europe's headroom first, then us-east1
# MATURING re-split: the first 4 cohort slots become HONEST MATURERS (the
# non-anchor distinct-operator cohort the maturity metric gates on — see the
# MATURING comment above); the rest stay single-domain Sybils. MATURING=0 keeps
# all slots as Sybils, byte-identical to the P1 launch topology).
_N_MATURERS = 4 if MATURING else 0
for _i in range(SYBILS):
    _z = _syb_slots[_i] if _i < len(_syb_slots) else _syb_slots[_i % len(_syb_slots)]
    if _i < _N_MATURERS:
        NODES.append((f"maturer-{_i+1}", "maturer", 6601 + _i, f"10.20.0.{61+_i}", _z))
    else:
        NODES.append((f"sybil-{_i+1-_N_MATURERS}", "sybil", 6601 + _i, f"10.20.0.{61+_i}", _z))

# ── The equivocation island (owner directive 2026-08-20; design:
# ). The ONE destructive
# drill (a proven double-sign is a PERMANENT eviction, F2) runs on EVERY sheet,
# but in a fully-contained SEPARATE consensus universe so its slash never taxes
# the main sheet's fault tolerance zero-FT-tail objection).
# Four objective validators anchored ONLY to each other (own genesis, own
# -persistent-peers); no main-swarm node names them and they name no main-swarm
# node — consensus containment. On GCP they get NO external IP (Cloud NAT egress),
# so zero IN_USE_ADDRESSES quota; on LOCAL they are 4 more docker containers.
# EQV_ISLAND=0 opts out (SMOKE trims it — a 4-node shakeout needn't carry it).
EQV_ISLAND = 0 if os.environ.get("SMOKE") == "1" or SCALE else int(os.environ.get("EQV_ISLAND", "1"))
if EQV_ISLAND:
    for _i in range(4):
        NODES.append((f"island-{chr(ord('a')+_i)}", "island", 6701 + _i,
                      f"10.20.0.{71+_i}", PRIMARY_ZONE))

# CAP SHEET (opt-in, CAPSHEET=1): the bonded-set cap under load. Four fleet VMs each run
# CAP_PER_VM validator instances (one silt.service plus silt-1..silt-K-1, see
# provision/silt-startup.sh), so CAP_SEATS = 32 non-anchor validators bond against a
# genesis that caps the non-anchor set at 32 (-max-bonded) and closes publishing to the
# anchors (-token-issuers). A fifth VM, cap-new, hosts the newcomers the outbid row
# starts and the fresh-identity flood. None of them has an external IP (the economy
# stores' pattern: Cloud NAT egress, IAP reach), so the sheet costs no IN_USE_ADDRESSES
# quota; they reach the swarm on internal addresses, which the internal firewall opens.
CAPSHEET = 0 if os.environ.get("SMOKE") == "1" or SCALE else int(os.environ.get("CAPSHEET", "0"))
CAP_VMS = 4
CAP_PER_VM = int(os.environ.get("CAP_PER_VM", "8"))
CAP_SEATS = CAP_VMS * CAP_PER_VM
CAP_PORT0 = 4100          # extra instance i listens on CAP_PORT0 + i (the primary keeps SWARM_PORT)
CAP_NEW_PORT0 = 4200      # newcomer and flood processes on cap-new
CAP_UI0 = 8100            # each cap instance's loopback UI (the rows read selfBonded from it)
CAP_FLOOD_N = int(os.environ.get("CAP_FLOOD_N", "24"))
CAP_INSTANCE_MEM = os.environ.get("CAP_INSTANCE_MEM", "700M")
# Every fleet VM sits in the primary zone: it has no external IP, so it reaches the binary
# bucket and the internet through Cloud NAT, which exists only in the default region. A fleet VM
# in another region never downloads the binary (cap sheet CAP1). The throttle row shapes delay
# and loss with tc netem, so placement does not limit what the sheet exercises.
_CAP_ZONES = [PRIMARY_ZONE] * 4
if CAPSHEET:
    for _v in range(CAP_VMS):
        NODES.append((f"cap-{_v+1}", "capfleet", 7101 + _v * CAP_PER_VM, f"10.20.0.{81+_v}", _CAP_ZONES[_v]))
    NODES.append(("cap-new", "capnew", 7201, "10.20.0.85", PRIMARY_ZONE))
    _INTERNAL_ONLY = _INTERNAL_ONLY | {f"cap-{_v+1}" for _v in range(CAP_VMS)} | {"cap-new"}
    # Eight instances need more than an e2-small's 2 GB; the anchors keep the fleet default.
    _CAP_MACHINE = os.environ.get("CAP_MACHINE", "e2-standard-2")
    # cap-new runs the newcomers and up to eight flood validators at once; on a 2 GB VM the
    # kernel killed them for memory (cap sheet CAP2), so it gets the fleet's machine type.
    _MACHINE = dict(_MACHINE, **{f"cap-{_v+1}": _CAP_MACHINE for _v in range(CAP_VMS)}, **{"cap-new": _CAP_MACHINE})


def silt_supports(flag):
    """Whether this build's daemon has a flag (a sheet may run before a flag ships)."""
    out = subprocess.run(shlex.split(SILT_BIN) + ["daemon", "-h"], cwd=REPO_ROOT,
                         capture_output=True, text=True)
    return f"-{flag}" in (out.stdout + out.stderr)


def node_id(seed):
    """Deterministic NodeID for an id-seed, via `silt id`."""
    out = subprocess.run(shlex.split(SILT_BIN) + ["id", "-id-seed", str(seed)],
                         cwd=REPO_ROOT, capture_output=True, text=True)
    if out.returncode != 0:
        sys.exit(f"topology: `silt id -id-seed {seed}` failed:\n{out.stderr}")
    return out.stdout.strip().splitlines()[0]


def publish_key(seed, name):
    """An anchor's publish (token-issuing) key, minted locally under a scratch store so the
    genesis can pin it (-token-issuer-keys) before the VM exists. Returns the ID:HEX pair and the
    issuer.key file's bytes, base64, which the VM writes into its store before silt starts."""
    import base64, tempfile
    with tempfile.TemporaryDirectory() as d:
        out = subprocess.run(shlex.split(SILT_BIN) + ["id", "-id-seed", str(seed), "-store", d, "-publish-key"],
                             cwd=REPO_ROOT, capture_output=True, text=True)
        if out.returncode != 0:
            sys.exit(f"topology: `silt id -publish-key` for {name} failed:\n{out.stderr}")
        pair = next(l.split(": ", 1)[1] for l in out.stdout.splitlines() if l.startswith("publish-key: "))
        with open(os.path.join(d, "issuer", "issuer.key"), "rb") as f:
            key = base64.b64encode(f.read()).decode()
    return pair, key


def main():
    nodes = {name: {"role": role, "seed": seed, "ip": ip, "zone": zone}
             for (name, role, seed, ip, zone) in NODES}
    # PIN_ZONE forces every node into one zone (single-region mode). Use it to
    # validate the cloud path without the multi-region subnet requirement — the
    # single default-region subnet then covers every node. Default (unset) keeps
    # the real multi-region spread. (SMOKE=1 PIN_ZONE=us-central1-a → cheap,
    # single-region shakeout.)
    pin = os.environ.get("PIN_ZONE")
    if pin:
        for n in nodes.values():
            n["zone"] = pin

    # ── Per-region subnets ──────────────────────────────────────────────────────
    # GCP subnets are REGIONAL, so a node in us-east1 cannot attach to a
    # us-central1 subnet. Give each region its own /24 and remap every non-NAT
    # node's static IP into its region's network — the host octet (which encodes
    # role:.11-.14 validators,.21 storage, …) is preserved, so addressing stays
    # legible and deterministic. Cross-region internal IPs remain reachable over
    # the (global) VPC. The single NAT subnet stays in the default region.
    #  default region → 10.20.0.0/24; others → 10.21/.22/… (.30 is the NAT subnet)
    def region_of(zone):
        return zone.rsplit("-", 1)[0]
    pub_regions = sorted({region_of(n["zone"]) for n in nodes.values() if n["role"] != "natted"})
    # CANONICAL region→octet assignment: the octet a region gets must be a
    # function of the region ALONE, never of which other regions this
    # particular topology happens to use. The old subset-relative numbering
    # (sorted in-use regions take 21, 22, … after the default's 20) gave
    # us-east1 octet 21 in a SMOKE (no europe) but 22 in a full sheet — fine
    # while every run created its own subnets, fatal for a PERSISTENT VPC
    # whose subnets must match every mode's expectations. Fixed order: the
    # default region is 20, the standard secondaries follow in a fixed
    # sequence, and any novel region (custom SYB_ZONES) continues after,
    # sorted. The full-sheet assignment is unchanged (us-west1 default →
    # europe-west1 21, us-east1 22); only trimmed subsets shift, and nothing
    # persists their old numbers.
    canonical = [DEFAULT_REGION] + [r for r in ("europe-west1", "us-east1") if r != DEFAULT_REGION]
    octet, nxt = {}, 20
    for r in canonical + [r for r in pub_regions if r not in canonical]:
        if nxt == 30:            # reserved for the NAT subnet
            nxt += 1
        octet[r], nxt = nxt, nxt + 1
    region_cidrs = {r: f"10.{octet[r]}.0.0/24" for r in pub_regions}
    for n in nodes.values():
        if n["role"] == "natted":
            n["region"] = DEFAULT_REGION           # single NAT subnet, default region
            continue
        r = region_of(n["zone"])
        host = n["ip"].split(".")[-1]
        n["ip"] = f"10.{octet[r]}.0.{host}"        # e.g. natgw 10.30.0.2 → 10.20.0.2 (public)
        n["region"] = r

    for name, n in nodes.items():
        n["nodeid"] = "" if n["role"] == "natgw" else node_id(n["seed"])

    validators = [name for name, n in nodes.items() if n["role"] == "validator"]
    n_val = len(validators)
    anchors = ",".join(nodes[v]["nodeid"] for v in validators)
    # The C2 Sybil cohort is a SEPARATE set — deliberately NOT in `validators`, so
    # it never pollutes the honest quorum/anchor/maturity math. It references the
    # honest anchor set (which it does not control) and co-signs only itself.
    sybils = [name for name, n in nodes.items() if n["role"] == "sybil"]
    n_syb = len(sybils)
    # The equivocation island: its own anchor set, naming ONLY each other. Nothing
    # in the main-swarm quorum/anchor/maturity math references it, and it references
    # nothing of the main swarm — a separate consensus universe (containment).
    island = [name for name, n in nodes.items() if n["role"] == "island"]
    island_anchors = ",".join(nodes[i]["nodeid"] for i in island)
    island_boot = island[0] if island else None
    maturers = [name for name, n in nodes.items() if n["role"] == "maturer"]
    n_mat = len(maturers)
    # syb_quorum retained for the meta/report only. NOTE (cloud GAP root cause):
    # the Sybil role must run the SAME -quorum FLOOR as the rest of the swarm, NOT a
    # self-majority. -quorum WAS a hard floor on ValidateCommit (max(Quorum,
    # bftThreshold)) until direction (1) made the objective-mode bar derived and
    # -quorum a proposer-side gather target only; keep the uniform value regardless (it
    # is the gather target). Under the old rule a Sybil set to n_syb//2+1 (=5 at SYBILS=8) re-validated the
    # anchors' honestly-committed blocks (2 attestations) under ITS floor of 5, rejects
    # the whole chain in Reconcile, and stays stranded at genesis — exactly the field
    # GAP "sybil-1 never synced a committed chain (head 0)". In OBJECTIVE mode the
    # "self-majority capture" is sized by bftThreshold over the Sybils' committed bond,
    # not a config knob, so a uniform floor both lets the Sybils SYNC and makes their
    # capture attempt reach the real ANCHOR gate (ErrAnchorRequired) rather than dying
    # on a quorum count. See (the objective-mode quorum-floor footgun).
    syb_quorum = (n_syb // 2 + 1) if n_syb else 0   # reporting only; the Sybil daemon uses the uniform `quorum`
    # Size quorum for f=1 crash tolerance: after one validator is down, the
    # proposer + `quorum` attesters must still be reachable. quorum = n_val - 2
    # (min 1) means losing any one validator still leaves proposer + quorum.
    # (Byzantine-quorum defaults ON for objective validators and may raise the
    # effective bar; the fault-tolerance scenario records the observed threshold
    # so the first real run tells you the exact number to pin — see README.)
    quorum = max(1, n_val - 2)
    boot = validators[0]                              # first validator = bootstrap anchor
    bootstrap = f'{nodes[boot]["nodeid"]}@{nodes[boot]["ip"]}:{SWARM_PORT}'
    relay = next((name for name, n in nodes.items() if n["role"] == "relay"), None)
    relay_ref = f'{nodes[relay]["nodeid"]}@{nodes[relay]["ip"]}:{RELAY_PORT}' if relay else ""
    # Deterministic, dialable pinned registry ref. The boot validator serves the
    # registry on 0.0.0.0:REGISTRY_PORT; a publisher must dial its INTERNAL ip
    # (not 0.0.0.0, which the daemon prints as its bound address). We construct it
    # here from the known NodeID + ip rather than scraping the daemon's log line,
    # so REGREF is never empty (the old log-scrape regex could not match the real
    # `registry: chain-backed, serving <id>@https://...` banner) and never 0.0.0.0.
    regref = f'{nodes[boot]["nodeid"]}@https://{nodes[boot]["ip"]}:{REGISTRY_PORT}'
    # Under SCALE every validator serves the chain-backed registry too, so the load
    # can enter through all of them; regrefs lists them, boot first.
    reg_hosts = [boot] + [v for v in validators if v != boot] if SCALE else [boot]
    regrefs = ",".join(f'{nodes[v]["nodeid"]}@https://{nodes[v]["ip"]}:{REGISTRY_PORT}' for v in reg_hosts)

    # Bond economics: FAST proves the mechanism cheaply; FAITHFUL is economically real.
    if BOND_MODE == "faithful" and os.environ.get("STACKED", "0") == "1":
        # A stacked network's floor is 256 MiB (cmd/silt DerivedStackedBondFloor): a 2G stacked
        # plot cannot be sealed on the e2-small fleet (measured 2 Dec 2026), and 256M is the
        # economically real size there.
        bond, min_bond, min_floor = "256M", "256M", "256M"
    elif BOND_MODE == "faithful":
        bond, min_bond, min_floor = "2G", "1G", "1G"
    else:
        bond, min_bond, min_floor = "64M", "1M", "0"

    # Maturity parameterization (uniform across EVERY consensus role — a mismatch
    # would perturb objective quorum math). Base: bar = n_val (never reached by 4
    # equal bonds — the young-regime topology). MATURING: bar = 2 at margin 1 (the
    # coefficient 4 distinct-operator equal bonds actually reach), so the latch
    # trips on the wire; the cohort bonds the MINIMUM so B2's drills price
    # per-head cheapness honestly.
    mature_bar = 2 if MATURING else n_val
    # MATURING exercises the anchor handoff itself, on field-sized bonds far below the shipped
    # 16 TiB maturity floor and inside one field sheet's time, so it opts out of the floor and the
    # maturity window. It is genesis config: every chain role
    # carries it through margin_flag.
    margin_flag = " -operator-margin 1 -mature-bonded 0 -mature-window 0" if MATURING else ""
    floor_keys, floor_pubs, floor_release = ("", [], 0)
    if VERSION_FLOOR:
        floor_keys, floor_pubs, floor_release = floor_maintainers()
        # Rides margin_flag so every role that mints the main chain's genesis carries it.
        margin_flag += f" -maintainers {','.join(floor_pubs)} -maintainer-threshold 2"
    syb_bond = min_bond if MATURING else bond

    # -request-timeout 8s: a belt for the multi-region cert run. The product now
    # extends a request's transport deadline in proportion to the OUTBOUND payload (a
    # validator's one-time ~1.5 MB bond-registration/genesis block gets WAN headroom
    # automatically), but a generous base leaves margin on a truly bad transcontinental
    # path. Uniform across all roles so a config mismatch can't perturb objective quorum
    # math on a fresh network. holder-fetch keeps its own tighter deadline.
    # Stacked bonds (R3-7) are the daemon's default for a new network. The field sheets were derived
    # for single-layer bonds that bond in seconds, so they opt out (STACKED=0) until they are
    # re-derived for a stacked initialization; the release run sets STACKED=1.
    stacked = os.environ.get("STACKED", "0")
    common = f"-listen 0.0.0.0:{SWARM_PORT} -store {STORE} -mdns=false -log {LOG_LEVEL} -request-timeout 8s{LOOP_BUDGET}{DIAG} -stacked-activation-height {'1' if stacked == '1' else '0'} -stack-init-vdf-delay {'10000000' if stacked == '1' else '1000'}"
    # Validators log at VALIDATOR_LOG_LEVEL (debug by default — see the constant above).
    common_validator = common.replace(f"-log {LOG_LEVEL}", f"-log {VALIDATOR_LOG_LEVEL}", 1)

    # ── CAP SHEET genesis and fleet (CAPSHEET=1; empty strings otherwise) ──────────
    # capgen is GENESIS CONFIG, so every main-swarm role that holds or mints the chain
    # carries it, exactly as STACKED rides `common`; the island is a separate universe and
    # does not. Strict payloads are passed explicitly when this build has them (a build
    # with -max-bonded and -token-issuers but no -strict-payloads runs the sheet without).
    capgen, cap_writers = "", ""
    cap_instances = {}
    if CAPSHEET:
        capgen = f" -max-bonded {CAP_SEATS} -token-issuers {anchors}"
        if silt_supports("strict-payloads"):
            capgen += " -strict-payloads=true"
        # A strict closed-publishing genesis pins every issuer's publish key: mint each anchor's
        # here, pin it, and ship the key file to that anchor's VM.
        if silt_supports("token-issuer-keys"):
            pairs = []
            for v in validators:
                pair, key = publish_key(nodes[v]["seed"], v)
                pairs.append(pair)
                nodes[v]["issuer_key"] = key
            capgen += " -token-issuer-keys " + ",".join(pairs)
        # The anchors' writers: every main-swarm node AE runs (and loopback). The fleet and
        # cap-new are strangers, so on this closed-publishing network they may bond and take
        # part in consensus, and nothing else.
        writer_ips = sorted(n["ip"] for n in nodes.values()
                            if n["role"] not in ("capfleet", "capnew", "island", "natted"))
        cap_writers = " -writers " + ",".join(writer_ips + ["127.0.0.1"])
        # Bond sizes: a strictly increasing spread so one member is plainly the smallest.
        base_mib = int(bond[:-1]) * (1024 if bond.endswith("G") else 1)
        step_mib = max(4, base_mib // 16)
        k = 0
        for name, n in nodes.items():
            if n["role"] != "capfleet":
                continue
            insts = []
            for i in range(CAP_PER_VM):
                seed = n["seed"] + i
                insts.append({"seed": seed, "nodeid": n["nodeid"] if i == 0 else node_id(seed),
                              "port": SWARM_PORT if i == 0 else CAP_PORT0 + i,
                              "store": STORE if i == 0 else f"{STORE}-{i}",
                              "unit": "silt" if i == 0 else f"silt-{i}",
                              "ui_port": CAP_UI0 + i,
                              "bond_mib": base_mib + step_mib * k})
                k += 1
            cap_instances[name] = insts
    cap_bonds = sorted(i["bond_mib"] for insts in cap_instances.values() for i in insts)
    cap_val_ids = [nodes[v]["nodeid"] for v in validators]

    def cap_validator_argv(seed, ip, port, store, bond_mib, persistent=None, extra="", ui_port=None):
        """A stranger validator on a capped network: non-anchor, bonded, no -domain."""
        c = common.replace(f"-listen 0.0.0.0:{SWARM_PORT}", f"-listen 0.0.0.0:{port}", 1)
        c = c.replace(f"-store {STORE}", f"-store {store}", 1)
        if MEM_LIMIT:
            c = c.replace(MEM_LIMIT, f" -mem-limit {CAP_INSTANCE_MEM}", 1)
        peers = persistent or ",".join(f'{nodes[v]["nodeid"]}@{nodes[v]["ip"]}:{SWARM_PORT}' for v in validators)
        return (f"daemon -id-seed {seed} {c} -advertise {ip}:{port} -bootstrap {bootstrap} "
                f"-validator -objective -min-bond {min_bond} -min-bond-floor {min_floor} "
                f"-mature-validators {mature_bar}{margin_flag} -anchors {anchors} "
                f"-attesters {','.join(cap_val_ids)} -persistent-peers {peers} "
                f"-quorum {quorum} -bond {bond_mib}M -bond-audit 30s -capacity 1G{capgen}{extra}"
                + (f" -ui 127.0.0.1:{ui_port}" if ui_port else ""))

    # The consensus flags a FOLLOWER (a non-validator replica: the economy judge) needs to mint the
    # same genesis as the validators.
    follow_args = (f"-objective -min-bond {min_bond} -min-bond-floor {min_floor} "
                   f"-mature-validators {mature_bar}{margin_flag} -anchors {anchors} "
                   f"-attesters {anchors} -quorum {quorum}{capgen}")

    def argv(name):
        n = nodes[name]
        role, ip = n["role"], n["ip"]
        if role == "validator":
            attesters = ",".join(nodes[v]["nodeid"] for v in validators if v != name)
            #  Layer 2): at genesis there is no chain,
            # so a proposer cannot DISCOVER its attesters' addresses — and hub-and-spoke
            # bootstrap (one seed) never converges a full mesh because silt's routing table
            # holds bare NodeIDs. Configure every validator with the WHOLE validator set as
            # a static, never-evicted persistent-peer tier (Tendermint persistent_peers), so
            # proposer-initiated quorum can form on a fresh multi-region net.
            persistent = ",".join(f'{nodes[v]["nodeid"]}@{nodes[v]["ip"]}:{SWARM_PORT}'
                                  for v in validators if v != name)
            a = (f"daemon -id-seed {n['seed']} {common_validator} -advertise {ip}:{SWARM_PORT} -validator -objective "
                 f"-min-bond {min_bond} -min-bond-floor {min_floor} -mature-validators {mature_bar}{margin_flag} "
                 f"-anchors {anchors} -attesters {attesters} -quorum {quorum} "
                 f"-persistent-peers {persistent} "
                 f"-bond {bond} -bond-audit 30s -capacity 5G")
            if name != boot and name in reg_hosts:
                a += f" -serve-registry 0.0.0.0:{REGISTRY_PORT}{_REGISTRY_FLAGS}"
            if name == boot:
                a += f" -serve-registry 0.0.0.0:{REGISTRY_PORT}{_REGISTRY_FLAGS}"   # boot validator issues tokens
                #  paid DELIVERY lane, armed on the boot validator only (it is the token
                # issuer, -validator implies the role): the flow_delivery_lane grade drives
                # `swarm receipt` against it. The three companion flags are the daemon's own
                # start preconditions. The idle window is NO LONGER refuse-until-set — owner
                # call 4 of released it and the flag ships a 24m
                # default; what survives is the daemon's refusal BELOW the derived floor
                # (deliveryIdleBound x divisor/(divisor-1) = 430s x 4/3 ~ 573s). This comment
                # used to say "90s here so an idle close is observable inside one flow": that
                # value is not in the launch line below (it passes 24m) and a daemon started
                # at 90s would now REFUSE. A priced lane still refuses to start with the
                # faucet unlimited. The epoch clock
                # the guard needs is DERIVED on the objective path (DerivedEpochBlocks). The
                # lane ARMS either way; whether an E->key binding is COMMITTED on a given sheet
                # decides which arm row 13 grades — refused at the withdrawal with nothing spent,
                # or banked. The flow grades both and needs no harness change to move between
                # them. (This comment used to give the reason as "era-4 is dark... until the
                #  stamp raise". That is void as of 2026-09-11: this harness passes no
                # -era4-activation-height, so every daemon takes the binary default of 1 and
                # era-4 is live from height 1. Why a binding has not committed on a sheet is
                # unmeasured here — do not restate a reason in its place.)
                # The faucet bucket is 64 (not the e2e's 256): the daemon refuses to start above
                # a DERIVED capacity cap (~327 at today's inputs, cmd/silt/daemon.go), and 256
                # sat at 78 % of it — a moved input would have refused the boot validator and
                # lost the whole sheet item 6). 64 covers every identity a
                # sheet registers on it with 5x margin below the cap. The other side of that
                # trade: 64/hour is the boot validator's publish-mint
                # headroom once the lane is LIVE (17 ft_publish sites x retries); safe today by
                # the faucet's one-fee advance floor — re-measure at the stamp raise.
                # this lane: the idle window is the SHIPPED default (24m), not the 90s this
                # harness ran on every graded sheet until 2026-09-09. 90s guarantees only
                # 67.5s of survival since a real settlement (the stamp is coarsened to
                # window/4), which is under even the 190s down-designee escape bound this
                # same sheet confirms in row 6-fault-tolerance — so the paid lane was
                # graded under a window the liveness model the sheet grades can break.
                a += " -accept-delivery-receipts -delivery-idle-window 24m -grant-capacity 64 -grant-per-hour 64"
            else:
                a += f" -bootstrap {bootstrap}"
            if VERSION_FLOOR and name == "val-a":
                a += f" -ui 127.0.0.1:{FLOOR_UI_PORT}"   # the maintainers submit through val-a's API
            return a
        if role == "storage":
            return f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} -bootstrap {bootstrap} -capacity 5G"
        if role == "registry":
            return f"daemon -id-seed {n['seed']} -store {STORE} -log {LOG_LEVEL} -registry-only -serve-registry 0.0.0.0:{REGISTRY_PORT}{DIAG}"
        if role == "relay":
            # Under ECONOMY the relay is the repair JUDGE, a chain follower. It follows from boot: a
            # follower started mid-run is behind the retention horizon on a deep sheet, and validators
            # have pruned the gap, so it could never catch up without a checkpoint (field sheet
            # 5fc094d2-59498: judge stuck at h10, "behind the weak-subjectivity window").
            judge = f" -economy {follow_args}" if ECONOMY else ""
            return (f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} -bootstrap {bootstrap} "
                    f"-relay 0.0.0.0:{RELAY_PORT} -capacity 5G{judge}")
        if role == "fetcher":
            return f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} -bootstrap {bootstrap} -capacity 2G"
        if role == "natted":
            # un-dialable (no -advertise): must reach the swarm THROUGH the relay
            return f"daemon -id-seed {n['seed']} {common} -bootstrap {bootstrap} -relay-via {relay_ref} -capacity 2G"
        if role == "adversary":
            # honest by default scenarios relaunch it with -equivocate/-forge-block/etc.
            # Same maturity/attester baseline as the honest validators so its only
            # difference is the injected red-team flag — otherwise the mismatched
            # config can perturb objective quorum math on a fresh network.
            adv_attesters = ",".join(nodes[v]["nodeid"] for v in validators)
            return (f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} -bootstrap {bootstrap} "
                    f"-validator -objective -min-bond {min_bond} -min-bond-floor {min_floor} "
                    f"-mature-validators {mature_bar}{margin_flag} -anchors {anchors} -attesters {adv_attesters} "
                    f"-quorum {quorum} -bond {bond} -bond-audit 30s -capacity 2G")
        if role == "maturer":
            # HONEST MATURER (the 2026-08-15 re-split): a non-anchor validator with
            # a FULL bond and NO -domain (unset = an independent address-diversity
            # group, chain.go "unset → independent"). This is the cohort the maturity
            # metric is designed to see — C2Metric excludes anchors, so only these
            # bonds can trip the bar-2 latch (min(NakamotoOperators, NakamotoDomains)
            # ≥ 2 needs two 64M distinct-domain non-anchor bonds committed). No core
            # change is needed for their attestations to count: drain proposers
            # gather from syncTargets() ∩ AttesterEligible (chainrole.go), so once a
            # maturer's bond commits, the anchors solicit it and it lands in
            # validatorsSeen. -attesters/-persistent-peers over the REAL validator
            # set: the static tier is the chain-sync + reg-submit path
            # (configure-not-discover, network-durability §8), same as the sybils.
            mat_attesters = ",".join(nodes[v]["nodeid"] for v in validators)
            mat_persistent = ",".join(f'{nodes[v]["nodeid"]}@{nodes[v]["ip"]}:{SWARM_PORT}'
                                      for v in validators)
            return (f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} -bootstrap {bootstrap} "
                    f"-validator -objective -min-bond {min_bond} -min-bond-floor {min_floor} "
                    f"-mature-validators {mature_bar}{margin_flag} -anchors {anchors} -attesters {mat_attesters} "
                    f"-persistent-peers {mat_persistent} "
                    f"-quorum {quorum} -bond {bond} -bond-audit 30s -capacity 2G")
        if role == "sybil":
            # C2 quiet-capture attempt: bonded, NON-anchor, all sharing ONE -domain
            # (one operator's satellite keys). References the REAL anchor set it does
            # NOT control and co-signs only other sybils. The C2 concentration metric
            # discounts a single-domain cohort, so it cannot reach the bond-distinct
            # maturity threshold to shed the launch anchors: without anchor
            # attestations the chain refuses to advance (ErrAnchorRequired). ≥8 equal
            # single-domain bonds also trip the atomization note.
            #
            # -persistent-peers over the REAL validator set: a sybil's
            # -attesters are only other sybils — none of whom hold the committed
            # chain — so without a configured, dialable path to the validators the
            # cohort can neither sync the chain nor submit its bond registrations,
            # and the capture drill's precondition (banked committed Sybil standing)
            # is never met (the SYBILS=8 field GAP: "sybil-1 never synced a
            # committed chain (head 0)"). The static tier is a chain-sync target
            # (configure-not-discover, network-durability §8), so the sybils bank
            # standing through the anchors' drain blocks and the drill becomes
            # DRIVABLE. A real Sybil operator would configure exactly this — the
            # validator addresses are public; nothing here helps the attack.
            syb_attesters = ",".join(nodes[s]["nodeid"] for s in sybils if s != name)
            att = f" -attesters {syb_attesters}" if syb_attesters else ""
            syb_persistent = ",".join(f'{nodes[v]["nodeid"]}@{nodes[v]["ip"]}:{SWARM_PORT}'
                                      for v in validators)
            return (f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} -bootstrap {bootstrap} "
                    f"-validator -objective -min-bond {min_bond} -min-bond-floor {min_floor} "
                    f"-mature-validators {mature_bar}{margin_flag} -anchors {anchors}{att} "
                    f"-persistent-peers {syb_persistent} "
                    f"-quorum {quorum} -bond {syb_bond} -bond-audit 30s -capacity 2G -domain sybilnet")
        if role == "island":
            # A self-contained objective consensus set for the destructive
            # equivocation drill — anchored ONLY to the other island nodes, its own
            # genesis, quorum 1 (3-of-4 strict anchor majority via the shared floor).
            # No -serve-registry: the drill needs a live chain + a slash, not
            # publishes. One island node is the boot/persistent hub for the rest.
            isl_others = [i for i in island if i != name]
            isl_attesters = ",".join(nodes[i]["nodeid"] for i in isl_others)
            isl_persistent = ",".join(f'{nodes[i]["nodeid"]}@{nodes[i]["ip"]}:{SWARM_PORT}'
                                      for i in isl_others)
            a = (f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} "
                 f"-validator -objective -min-bond {min_bond} -min-bond-floor {min_floor} "
                 f"-mature-validators 4 -anchors {island_anchors} -attesters {isl_attesters} "
                 f"-persistent-peers {isl_persistent} -quorum 1 "
                 f"-bond {bond} -bond-audit 30s -capacity 2G")
            if name != island_boot:
                a += f' -bootstrap {nodes[island_boot]["nodeid"]}@{nodes[island_boot]["ip"]}:{SWARM_PORT}'
            # The second island anchor is the BYZANTINE equivocator, BAKED IN from
            # genesis — exactly the green e2e shape (TestEquivocatorSlashedOverTCP):
            # it participates honestly until it has PREPARED a height, then serves a
            # conflicting signed block and an honest anchor slashes it. Baked-in (not
            # relaunched mid-drill): a LOCAL run proved a relaunch leaves it re-warming
            # past the assert window (re-bootstrap + re-bond + rejoin gather + prepare
            # + serve > 120s), so the drill GAPed "did not drive". A dedicated drill
            # island whose ONLY job is this can carry a permanent adversary.
            if name == island[1]:
                a += " -equivocate objective"
            return a
        if role == "capfleet":
            # The primary instance; silt-1..silt-K-1 are this VM's argv_extra lines.
            i0 = cap_instances[name][0]
            return cap_validator_argv(i0["seed"], ip, i0["port"], i0["store"], i0["bond_mib"], ui_port=i0["ui_port"])
        if role == "capnew":
            # An ordinary node at boot: the outbid row and the flood start their own
            # processes beside it, from the meta's cap_* argv.
            return f"daemon -id-seed {n['seed']} {common} -advertise {ip}:{SWARM_PORT} -bootstrap {bootstrap} -capacity 1G{capgen}"
        if role == "natgw":
            return "NATGW"   # not a silt node — runs integration/nat/natgw.sh instead
        sys.exit(f"topology: unknown role {role} for {name}")

    for name, n in nodes.items():
        n["argv"] = argv(name)
        if CAPSHEET and n["role"] not in ("island", "registry", "natgw", "capfleet", "capnew"):
            n["argv"] += capgen          # genesis config: every main-swarm chain role
        if CAPSHEET and n["role"] == "validator":
            n["argv"] += cap_writers     # the anchors close everything but bonding and consensus to strangers
        if n["role"] == "capfleet":
            n["instances"] = cap_instances[name]
            n["argv_extra"] = "\n".join(
                cap_validator_argv(i["seed"], n["ip"], i["port"], i["store"], i["bond_mib"], ui_port=i["ui_port"])
                for i in cap_instances[name][1:])
        # Every main-chain validator but FLOOR_OLD presents as upgraded (the adversary, the
        # sybils and the maturers too), so the only bond below the floor is val-d's.
        if VERSION_FLOOR and name != FLOOR_OLD and " -validator" in n["argv"]:
            n["argv"] += f" -advertise-release {floor_release + 1}"

    meta = {
        "swarm_port": SWARM_PORT, "relay_port": RELAY_PORT, "registry_port": REGISTRY_PORT,
        # The sheet's header prints this: a stacked run (STACKED=1) says so beside the bond size.
        "bond_mode": BOND_MODE + (" + stacked (10M init VDF)" if stacked == "1" else ""), "n_val": n_val, "quorum": quorum, "bootstrap": bootstrap,
        "sybils": sybils, "n_syb": n_syb, "syb_quorum": syb_quorum, "syb_domain": "sybilnet",
        "maturers": maturers, "n_mat": n_mat,
        "island": island, "island_anchors": island_anchors, "island_boot": island_boot,
        "maturing": MATURING, "mature_bar": mature_bar,
        "relay_ref": relay_ref, "regref": regref, "regrefs": regrefs, "anchors": anchors, "boot": boot,
        "public_cidr": PUBLIC_CIDR, "nat_cidr": NAT_CIDR,
        "version_floor": VERSION_FLOOR, "floor_keys": floor_keys, "floor_old": FLOOR_OLD,
        "floor_release": floor_release, "floor_ui_port": FLOOR_UI_PORT,
        # The consensus flags a NON-VOTING replica needs to follow this network's chain
        # (a node with -economy that is not a validator keeps one to judge repair claims).
        # They must equal the validators' or the follower computes a different genesis.
        "follow_args": follow_args,
    }
    if CAPSHEET:
        meta["capsheet"] = CAPSHEET
        # The cap sheet's rows read everything they start or check from here.
        new_ip = nodes["cap-new"]["ip"]
        flood_target = next((v for v in ("val-b", "val-c") if v in nodes), validators[0])
        tgt = f'{nodes[flood_target]["nodeid"]}@{nodes[flood_target]["ip"]}:{SWARM_PORT}'
        meta.update({
            "cap_seats": CAP_SEATS, "cap_per_vm": CAP_PER_VM,
            "cap_fleet": [nm for nm, n in nodes.items() if n["role"] == "capfleet"],
            "cap_bonds_mib": cap_bonds,
            "cap_smallest_mib": cap_bonds[0] if cap_bonds else 0,
            # Two newcomers, started in turn: one bonds exactly the smallest seat's size
            # (must be refused at submit and never seat), one a size above the largest
            # (must take a seat and evict the smallest).
            "cap_equal": {"seed": 7202, "port": CAP_NEW_PORT0 + 2, "store": f"{STORE}-n2", "ui_port": CAP_UI0 + 102,
                          "nodeid": node_id(7202), "bond_mib": cap_bonds[0] if cap_bonds else 64,
                          "argv": cap_validator_argv(7202, new_ip, CAP_NEW_PORT0 + 2, f"{STORE}-n2",
                                                     cap_bonds[0] if cap_bonds else 64, ui_port=CAP_UI0 + 102)},
            "cap_bigger": {"seed": 7203, "port": CAP_NEW_PORT0 + 3, "store": f"{STORE}-n3", "ui_port": CAP_UI0 + 103,
                           "nodeid": node_id(7203), "bond_mib": (cap_bonds[-1] + 64) if cap_bonds else 256,
                           "argv": cap_validator_argv(7203, new_ip, CAP_NEW_PORT0 + 3, f"{STORE}-n3",
                                                      (cap_bonds[-1] + 64) if cap_bonds else 256, ui_port=CAP_UI0 + 103)},
            # The flood: fresh identities from ONE address, each a minimum-bond validator
            # whose only peer is the target anchor, so every bonding-kind message lands there.
            "cap_flood_target": flood_target,
            "cap_flood": [cap_validator_argv(7300 + j, new_ip, CAP_NEW_PORT0 + 10 + j, f"{STORE}-f{j}",
                                             int(min_bond[:-1]) * (1024 if min_bond.endswith("G") else 1),
                                             persistent=tgt)
                          for j in range(CAP_FLOOD_N)],
            "cap_strict": " -strict-payloads=true" in capgen,
        })
    here = os.path.dirname(os.path.abspath(__file__))
    # TOPO_OUT namespaces the state file per backend (cloud=topology.json,
    # LOCAL=topology.local.json) so a LOCAL run can never clobber a live cloud
    # run's map — the 2026-08-20 root cause. Set by cloudtest.sh from $FT_TOPO.
    topo_out = os.environ.get("TOPO_OUT", os.path.join(here, "topology.json"))
    with open(topo_out, "w") as f:
        json.dump({"meta": meta, "nodes": nodes}, f, indent=2)

    # The tfvars feed terraform (cloud ONLY — LOCAL runs docker, no terraform), so
    # a LOCAL generation must NOT overwrite the cloud tfvars a live run will destroy
    # from. WRITE_TFVARS=0 (LOCAL) skips it entirely.
    wrote_tfvars = ""
    if os.environ.get("WRITE_TFVARS", "1") == "1":
        os.makedirs(os.path.join(here, "terraform"), exist_ok=True)
        tfvars = {
            "nodes": {name: {"role": n["role"], "ip": n["ip"], "zone": n["zone"],
                             "region": n["region"], "argv": n["argv"],
                             "internal_only": name in _INTERNAL_ONLY,
                             "machine_type": _MACHINE.get(name, ""),
                             **({"argv_extra": n["argv_extra"]} if n.get("argv_extra") else {}),
                             **({"issuer_key": n["issuer_key"]} if n.get("issuer_key") else {})}
                      for name, n in nodes.items()},
            "region_cidrs": region_cidrs,
            "public_cidr": PUBLIC_CIDR, "nat_cidr": NAT_CIDR,
            "swarm_port": SWARM_PORT, "relay_port": RELAY_PORT, "registry_port": REGISTRY_PORT,
        }
        with open(os.path.join(here, "terraform", "topology.auto.tfvars.json"), "w") as f:
            json.dump(tfvars, f, indent=2)
        wrote_tfvars = " + terraform/topology.auto.tfvars.json"

    sys.stderr.write(
        f"topology: wrote {os.path.basename(topo_out)}{wrote_tfvars} "
        f"({len(nodes)} nodes, {n_val} validators, quorum {quorum}, bond={BOND_MODE})\n")


if __name__ == "__main__":
    main()
