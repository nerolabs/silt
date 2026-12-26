# silt cloud field test — runbook

Drives the full field test on real GCP machines across three regions: build →
apply → run scenarios → report → destroy. Every `apply` brings up billable VMs, so
follow the spending rules below.

Run every command from `integration/cloudtest/`, unless it says otherwise.

## Ground rules

1. **Confirm before every `apply`.** Never run `./cloudtest.sh up` or `all` without
   an explicit go from whoever owns the project. Each brings up real VMs.
2. **Always tear down, and verify it.** The default lifecycle destroys on exit; you
   still check. After any run
   `gcloud compute instances list --filter "labels.cloudtest:*"` must be empty. If it
   is not, run `./cloudtest.sh nuke`. It deletes the most recent run recorded in this
   directory. For an older run, use `RUN_ID_EXPLICIT=1 RUN_ID=<run> ./cloudtest.sh nuke`.
3. **Cheap first.** Run the scenarios on Docker (`LOCAL=1 ./cloudtest.sh`, free), then a
   4-node SMOKE run, then the full 17-machine run only once SMOKE is green.
4. **Iterate without provisioning again.** Bring the network up once with
   `./cloudtest.sh up`, then re-run scenarios with `./cloudtest.sh run`. The machines
   cost money the whole time they are up. Tear down when done.
5. **Read the report, not the exit code.** `cloudtest.sh` exits 0 when flows fail. Each
   result is a row in `results.jsonl` and the report. A `gap` means the run could not
   confirm the property. Investigate it.
6. **The time limit is a backstop.** Every machine shuts itself down and is deleted after
   `TTL_MINUTES`, 180 by default. A shared network created with `net-up` and the storage
   bucket are not covered by it.

## Prerequisites (once, no spend)

- A billing-enabled project, `gcloud auth login`, and `gcloud auth application-default login`,
  which Terraform needs. `./cloudtest.sh setup` does both logins, enables the APIs and writes
  `config.env`.
- APIs enabled:
  `gcloud services enable compute.googleapis.com iap.googleapis.com storage.googleapis.com`
  (add `cloudbilling.googleapis.com` only for the budget alarm).
- The account holds `roles/compute.admin`, `roles/iap.tunnelResourceAccessor` and
  `roles/storage.admin` (project Owner covers all three).
- Local tools: `terraform`, `gcloud`, `go`, `python3`, `curl`, and GNU `timeout` (on macOS,
  `brew install coreutils`).
- Without `setup`: `cp config.env.example config.env`, then set `PROJECT_ID`. Leave the rest
  at defaults for a first run.

## The three statements before a billable run

`up` and the default full run exit 2 unless these are set:

| variable | what it holds |
|---|---|
| `RUN_MECHANISM` | what the run is meant to confirm |
| `RUN_REPRO` | the local reproduction that already shows it |
| `RUN_LOCAL_PROOF` | a shell command the harness runs from the repository root; the run goes on only if it exits 0. `n/a: <reason>` skips it |

Set them once in your shell:

```bash
export RUN_MECHANISM="repair bounties pay over the wire"
export RUN_REPRO="the same loop, green on one machine"
export RUN_LOCAL_PROOF="go test ./e2e -run TestRepairBountyPaysOnTheWire -count=1"
```

`run`, `report`, `down` and `nuke` do not ask for them. Neither does `LOCAL=1`.

## Phase 0 — the same scenarios on Docker, free

```bash
LOCAL=1 ./cloudtest.sh
```

This runs `scenarios.sh` against containers on your machine. The NAT gateway and the two nodes
behind it are left out, so the cross-NAT rows are skipped.

## Phase 1 — validate with no spend

Creates nothing in the cloud:

```bash
# a) the deterministic topology generator (builds a throwaway local silt binary)
( cd ../.. && go build -o integration/cloudtest/.silt-local ./cmd/silt )
SILT_BIN="$PWD/.silt-local" SMOKE=1 python3 topology.py    # prints "4 nodes, 2 validators"
python3 -c "import json; t=json.load(open('topology.json')); print(t['nodes']['val-a']['argv'])"

# b) terraform validates the config (no apply)
terraform -chdir=terraform init -input=false
SILT_BIN="$PWD/.silt-local" SMOKE=1 python3 topology.py     # regenerate tfvars for validate
terraform -chdir=terraform validate
```

If `terraform validate` errors, fix the HCL before spending anything — usually a
provider field renamed across `google` provider majors, or `google_billing_budget`
needing its vars unset (it is guarded by `count`; `BUDGET_AMOUNT_USD=0` disables
it). If `topology.py` errors, the local silt build failed; fix that first.

## Phase 2 — the SMOKE run (4 nodes)

Validates the whole cloud path — apply, binary pull, systemd boot, IAP SSH,
publish → commit → fetch — on the smallest network. The NAT, adversary and fourth-validator
scenarios are skipped; those nodes are not in the smoke topology. The two validators run on
demand, because the network-impairment flow needs them to survive. `IMPAIR=0`
skips that flow and uses spot machines throughout.

```bash
SMOKE=1 KEEP_UP=1 ./cloudtest.sh up     # watch for: all nodes ready
./cloudtest.sh run                      # scenarios + report.md / report.html
```

For every `gap` or `fail`, use the debugging playbook, fix `scenarios.sh` (usually a
log pattern) or `topology.py`, then `./cloudtest.sh run` again. If the product is at fault, fix
the product. Changing scenarios needs no re-apply; changing `topology.py` does —
`./cloudtest.sh down`, then `SMOKE=1 KEEP_UP=1 ./cloudtest.sh up`.

When SMOKE is green, tear down and confirm:

```bash
./cloudtest.sh down
gcloud compute instances list --project "$PROJECT_ID" --filter "labels.cloudtest:*"   # must be EMPTY
```

## Phase 3 — the full run (17 machines, 3 regions)

Only after SMOKE is green, and only on an explicit go:

```bash
./cloudtest.sh                                       # build → apply → run → report → DESTROY
KEEP_UP=1 ./cloudtest.sh up && ./cloudtest.sh run    # or iterate; then ./cloudtest.sh down
```

The full topology has 13 machines plus a separate four-validator network for the equivocation
drill. One of the 13 is the Linux NAT gateway. A full run uses on-demand machines, except the
gateway, which is always spot. `ALL_ON_DEMAND=false` uses spot for the rest, apart from the
validators and the registry.

The full run covers convergence, the loss of one validator, restarts, per-hash takedown, a
publish and fetch between two nodes behind the NAT, a cross-region fetch, a commit under added
delay, loss and reordering, and the adversarial drills (equivocation → slash, partition → heal,
forged and low-bond proposals → reject). The economy, Sybil, version-floor, scale, soak and
bonded-set sheets are opt-in.

### Stacked bonds

Every network bonds through stacked initialization. The harness runs `-draw-window 5`, so a layer's challenge draw opens every 5 seconds
instead of every 12 hours and a validator bonds in minutes.

No block commits until the anchors have sealed their plots. Each validator then walks a
layer-by-layer initialization before it is bonded. The full run and `run` wait in
`wait_stacked_bonded` until val-a's chain counts as many bonds as there are validators, maturers
and sybils. `up` returns before that. The budget is `STACKED_READY_BUDGET` seconds, 3600 by
default.
- If the count is below the number of core validators when the budget ends, the run aborts.
- If it is at or above that number but short of the total, the run goes on. The check reads a
  count, not names, so the missing bond can be a validator's. Read `chain-status` if a flow gaps.

The report's bond mode reads `+ stacked (5 s draw window)`. `BOND_MODE=faithful` bonds 256M, the
stacked floor: a 2G stacked plot cannot be sealed on an e2-small. `VERSION_FLOOR=1`: every
validator runs the same build. Three advertise the next release (`-advertise-release`), and val-d
keeps advertising this one, so it plays the old release.

### The bonded-set cap: `CAPSHEET=1 FLOWS=capsheet`

Adds four VMs (`cap-1`..`cap-4`, e2-standard-2, no external IP) running eight validator
instances each (`CAP_PER_VM`), and `cap-new` for newcomers and a fresh-identity flood. The main swarm's genesis
caps the non-anchor bonded set at 32 (`-max-bonded`), closes publishing to the four anchors
(`-token-issuers`) and turns on `-strict-payloads`; the anchors run
`-writers` listing only the harness's own nodes, so the fleet may only bond and take part in
consensus. Rows:
`cap-fill`, `cap-outbid`, `cap-publish-latency`, `cap-throttle`, `cap-flood`, `cap-largest-block`.
Bonds are stacked, as everywhere: initializations pending in the same draw window share its
draw, so the 32 initialize together rather than one after another. Knobs: `CAP_FILL_S`,
`CAP_OUTBID_S`, `CAP_THROTTLE_S`, `CAP_THROTTLE_NETEM`, `CAP_FLOOD_N`, `CAP_FLOOD_WAVE`,
`CAP_FLOOD_RSS_MAX_MB`, `CAP_PUBLISH_P50_MAX_S`, `CAP_MACHINE`, `CAP_INSTANCE_MEM`.

## The two tuning points to expect

1. **Quorum versus Byzantine-quorum sizing** (`6-fault-tolerance`).
   `-quorum` sets how many votes a proposer gathers. What makes a block valid is
   derived from the launch validators and the bonds, and `-quorum` cannot lower it. The
   topology has four launch validators, and three are enough. If the flow gaps or fails,
   read val-a's journal around the publish while val-d is down. A chain that stops with
   three healthy validators is a product defect, not a setting to tune.
2. **Log patterns** (`waitfor` in `lib.sh`, called from `scenarios.sh`). Each check searches
   the daemon's output for a phrase. Validators log at `debug`, other nodes at `info`. If the live build phrases it differently, the
   check gaps. SSH to the node, read the real line, update the pattern, run again.
   The e2e tests (`e2e/*.go`) check the same kind of phrase, for example
   `chain: committed block N`.

## Debugging playbook

Every node is reachable over IAP without an external IP:

```bash
# instance names and zones for this run:
terraform -chdir=terraform output -json nodes | python3 -m json.tool

# SSH to a node:
gcloud compute ssh <instance> --zone us-central1-a --tunnel-through-iap

# on the node:
sudo systemctl status silt.service
sudo journalctl -u silt.service --no-pager -n 200      # the daemon's own log
sudo journalctl -t silt-startup --no-pager             # startup script: binary pull, unit write
cat /etc/systemd/system/silt.service                   # the exact argv it is running
```

| symptom | likely cause | fix |
|---|---|---|
| node never `active`, `silt-startup` shows curl 403 | VM cannot read the GCS bucket | confirm `storage.objectViewer` is bound (Terraform does this) and the service-account scope; re-apply |
| binary pull OK but silt exits | bad argv or flag mismatch against the live build | read `journalctl -u silt`; compare the unit's argv against `silt daemon -h`; fix `topology.py` |
| SSH hangs or permission denied | IAP not enabled, or role missing | enable `iap.googleapis.com`; grant `roles/iap.tunnelResourceAccessor`; the firewall rule allows 35.235.240.0/20 |
| `apply` fails on capacity or quota | the zone is out of machines, or the region is out of external addresses | set `REGION`, change a zone in `topology.py`, or change `MACHINE_TYPE`; re-apply |
| publish never returns a `silt:` link | validators have not earned standing yet, or the token issuer is cold | it retries for `PUBLISH_RETRY_S`; raise it, or check validator journals for standing |
| cross-NAT fails | natgw route/firewall, or the relay is unreachable | check the natgw instance's `journalctl -t natgw-startup`; confirm the relay node is up |

## A run is done when

- The SMOKE run is green: publish → commit → fetch, bit-perfect, over real machines.
- Every flow in the full run is `pass` or an understood `gap`, and `report.html` is
  generated.
- Teardown is confirmed empty for this run's label.
- Any `topology.py` or `scenarios.sh` fixes are on a branch and in a pull request.
  Never push to `main` directly.

Run artifacts (`report.md`, `report.html`, `results.jsonl`, console and evidence
logs) are written here and are gitignored. They are evidence for the run that
produced them, not repository content — keep what you need outside the tree.
