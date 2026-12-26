# Silt integration and field tests

Silt is tested in four places:

- **Unit tests**: `go test -short ./...`.
- **End-to-end tests** in `e2e/`: real daemons as separate processes over real TCP on one
  machine. `go test ./...` without `-short` runs them too.
- **The in-process simulator**: `silt sim run …`.
- **The suites in this directory**: the shipped binary in Docker containers on one host, or on
  Google Cloud machines in three regions.

| | **Local (Docker)** | **Google Cloud** |
|---|---|---|
| Where | `integration/<name>/` | `integration/cloudtest/` |
| Shape | one suite per property, one topology each | one combined run on many machines |
| Network | Docker bridges on one host | real machines in three regions, a cloud network and a Linux NAT gateway |
| Cost | free | real money: billable machines for as long as they exist |
| Good for | protocol logic, fast repeats, continuous integration | independent machines and clocks, wide-area latency, scale |

Get a change right on Docker first. Go to the cloud for the questions one host cannot answer.

---

## Rules for every field test

1. **Be cynical.** Assume the property is broken and try to break it. Measure what survives. Do
   not settle for "the function ran" or "the log line appeared".
2. **Test the outcome, not the mechanism.** Ask what a user or an adversary experiences: can I get
   my data back, does it stay alive, is it private, can consensus be captured? Gate on a
   threshold.
3. **Use real evidence only.** Assert on daemon output, disk contents, checksums and chain state.
   Never assert on a string the harness itself printed.
4. **Never fake green.** A property that falls short is a **FINDING**, reported with the measured
   number and a way to reproduce it. A regression is a **FAIL**. A capability the suite cannot
   drive is stated as a gap.
5. **Say what the substrate cannot show.** One host has one clock and no real distance. If the
   answer depends on either, say so, and let a cloud flow decide.

Read the header of a suite's `run.sh` before you rely on its result or extend it. The header says
what the suite asserts and what it leaves out.

---

## Quick start

**Local.** You need Docker with Compose, a Go toolchain and GNU `timeout` (on macOS,
`brew install coreutils`).

```sh
./integration/run-all.sh            # the default suites, one after another
FULL=1 ./integration/run-all.sh     # adds the slow ones: floor, soak, durability, retrieval, upgrade
./integration/audit/run.sh          # one suite
```

`run-all.sh` prints one line per suite. It writes `integration/.run-all/report.md` and keeps each
suite's output in `integration/.run-all/<suite>.log`. It exits 0 only if every suite you asked for
finished with PASS or FINDING. A failure, a timeout or a missing suite exits 1. Plan for the
better part of an hour for the default set on a laptop.

**Google Cloud.** Read [`cloudtest/README.md`](cloudtest/README.md) first. It covers the
prerequisites, the three statements the harness asks for before it spends money, the cost
controls and the teardown check.

To run the cloud scenarios for free on Docker instead:

```sh
cd integration/cloudtest && LOCAL=1 ./cloudtest.sh
```

---

## The local suites

Each suite builds `silt` on the host, puts it in a small image, starts its topology, drives it,
asserts, and removes the topology on exit.

```sh
./integration/<name>/run.sh            # build, run, assert, remove
KEEP=1 ./integration/<name>/run.sh     # leave the topology up
```

Run the suites one at a time. Several use the same Docker subnet, so two at once can collide.
Sizes, durations and other settings are in each `run.sh` header.

The last line reads `RESULT: PASS`, `RESULT: FAIL` or `RESULT: FINDING`. A finding exits 0 in most
suites, so read the line and not only the exit code.

| suite | what it checks |
|---------|----------------|
| `nat/run.sh` | two nodes behind different NATs publish and fetch bit-perfect through a relay; `RESTART=1` restarts the whole swarm and fetches again |
| `nat/holepunch.sh` | behind cone NATs, two daemons move from the relay to a direct connection; with `NAT_MODE=symmetric` the relay coordinates an attempt, no direct connection forms, and they stay on the relay |
| `nat/loadtest.sh` | many concurrent fetches through a bandwidth-capped relay all finish bit-perfect |
| `consensus/run.sh` | the majority side of a partition commits; the side without a quorum commits nothing, and catches up when the partition heals |
| `redteam/run.sh` | an equivocating validator is slashed in a committed block, a forged block is rejected, and a proposer outside the launch set is refused; two honest seats stay under the floor spec's memory ceiling while attacked |
| `sybil/run.sh` | a young network commits with its launch anchors and does not advance for a bonded Sybil set without them; an anchor stays under the floor spec's memory ceiling while the farm feeds it |
| `bond/run.sh` | a 64 MiB bond puts a real plot on disk and a peer verifies it over the wire; a bond below the floor refuses to start; a proposer outside the launch set is refused. Two identities sharing one plot earning one standing is checked by a Go test the suite runs |
| `retention/run.sh` | a validator that stops re-proving its bond leaves the committed bonded set; validators that keep re-proving stay |
| `audit/run.sh` | a node that advertises data it does not hold fails the storage audit and is slashed; after a holder's files are deleted the published file still fetches bit-perfect. Repair activity is printed, not asserted |
| `churn/run.sh` | holders are killed until the caretaker has to rebuild pieces, and the file stays bit-perfect |
| `chaos/run.sh` | every holder is killed with `SIGKILL` and restarted; each announces its data again and a new client fetches bit-perfect; `WAVES=2` also kills the only bootstrap node |
| `durability/run.sh` | holders leave for good and are not replaced. `STRICT=1` is the gate: shipped replication, six departures, every fetch bit-perfect. The default run goes past the claim to find the limit, and can pass without needing a repair |
| `retrieval/run.sh` | the share of cold fetches by new clients that return bit-perfect while short-lived identities come and go, against a set minimum |
| `soak/run.sh` | sustained fetches with one holder at a time restarting: every fetch bit-perfect, no crash loop, memory growth under a set limit |
| `floor/run.sh` | a validator limited by the kernel to one core and 2 GiB commits, drops old bond proofs and restarts from its store. Disk use is measured against 10 GiB, not limited by the kernel. A second box with no chain copy accepts blocks from witnesses at several heights, and a control with no witness provider never accepts |
| `upgrade/run.sh` | an older build's stores under the current build: the chain reloads at the head the old build reported, or the daemon refuses it and leaves the file unchanged |
| `takedown/run.sh` | one operator stops serving a file while another still serves it; revoking a file that was never published commits nothing; the operator can reverse it |
| `privacy/run.sh` | the default chain refuses an entry that names its publisher; an ordinary publish commits and fetches back; a publish authorised by blind tokens carries no publisher identity in its link |
| `client/run.sh` | publish, list and fetch through the web UI's HTTP API; requests with no token, a wrong token, a foreign host name or a foreign origin are refused |
| `economy/run.sh` | validators that require tokens refuse a publish without one, and accept a blind-signed one with no publisher on the chain. Earning per byte served is checked by the in-process simulator here, and over TCP by the `e2e` tests |
| `adversarial/run.sh` | selected `e2e` tests over a loopback with added delay, jitter, loss or reordering; `SUITE=` picks consensus attacks, liveness, recovery, privacy or all |
| `flakynet/run.sh` | four validators on Docker links with added delay and jitter commit a block and serve a bit-perfect fetch; `NETEM=""` is the clean control, which has to pass |
| `shippeddefault/` | a Go test: the built daemon started as an edge node and as a validator with no option beyond the role |

`run-all.sh` does not run `adversarial`, `flakynet`, `shippeddefault`, `nat/holepunch.sh` or
`nat/loadtest.sh`.

---

## The cloud harness

`integration/cloudtest/` starts 17 machines for a full run: 16 silt nodes (validators, storage
nodes, a registry, a relay, a fetcher, two nodes behind a NAT gateway and an adversary) and the
gateway itself. They are in `us-central1`, `us-east1` and `europe-west1`. `SMOKE=1` starts four.

The run covers bootstrap, publishing, fetching, faults, restarts, takedown, a partition, added
network delay and loss, and attacks on consensus. Scale, long soaks, the bonded-set cap and other
long or expensive sheets are opt-in.

Both nodes behind the NAT share one gateway. The three-way NAT comparison is the local `nat` suite.

The project's policy is a full cloud run before a release. No workflow enforces it.

Two related directories are not finished:

- `integration/awstest/` runs the same scenarios on AWS. It has been validated but never run on
  real machines.
- `integration/twocloud/` is a scaffold for one network split over both clouds. It stops at the
  first unwritten step.
