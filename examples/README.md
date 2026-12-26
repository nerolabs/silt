# silt examples — runnable operator playbooks

Self-contained scripts that stand up a real silt swarm on loopback and walk the
core operator flows end to end. Each one builds the binary from source and **stops only
the processes it started**, so it is safe on a box already running silt. The flow scripts
print a clear `PASS`/`FAIL` and keep scratch files under `<repo>/_examples_*`, which git
ignores; delete it anytime. The other two use a temporary directory.

They run on one machine. The GCP multi-machine field test lives in
[`integration/cloudtest/`](../integration/cloudtest/).

## Try silt on your own machine

```sh
./examples/try-a-local-network.sh
```

Starts three validators and a storage node on loopback, with the web UI on the first, and prints
the UI's address and the commands to publish and fetch. Nothing leaves the machine; Ctrl-C stops
it. `--check` publishes one file, fetches it back and exits. It builds `silt` from this repository. Each
run starts a new, empty network, so a link from one run doesn't work on the next.

## Run them

```sh
go build -o silt ./cmd/silt        # optional — each script rebuilds it anyway
./examples/flow2-publish-fetch.sh
./examples/flows567-convergence-fault-restart.sh
./examples/flow8-takedown.sh
./examples/flow-tokens-issuer-restart.sh
```

Run **one at a time** — each binds fixed loopback ports (7100–7104, and
7200/7201 for the two-operator takedown). From outside the repo, point at it:
`SILT_REPO=/path/to/silt ./examples/flow2-publish-fetch.sh`.

| Script | Flows | What it proves |
|---|---|---|
| `live-network.sh` | — | A live network to watch: 3 validators, storage nodes of four sizes, 3 floor boxes following the chain by their own verdicts, and simulated people publishing and fetching. Prints one observatory link that watches every node. `--check 180` runs it for 3 minutes and checks that every fetch is bit-perfect, every node is still up, and every floor box keeps up with the chain. Uses random ports. |
| `flow2-publish-fetch.sh` | 2 | Cross-process swarm publish/fetch, bit-perfect after the publisher leaves and after a daemon holding some of its pieces is killed. |
| `flows567-convergence-fault-restart.sh` | 5, 6, 7 | 4-anchor convergence (identical head hash), survivor-quorum commit after a kill (three of four anchors; at three anchors a kill stops the chain by design), and restart with **no re-seal** + chain catch-up, with content still served after a second node restarts. |
| `flow8-takedown.sh` | 8 | Per-hash denylist on one operator; that operator deletes and refuses the file but serves another; the other operator still serves it. No global switch. |
| `flow-tokens-issuer-restart.sh` | 7 (token sub-claim) | Publisher-privacy path: validators require blind publish tokens, a tokened publish commits (no Publisher), then the **issuer is restarted** and still issues tokens its peers accept — the issuer key persists byte-identical. Includes a token-less-publish-refused negative control. |

## Two helpers the playbooks lean on

- **`silt id [-id-seed N | -store DIR] [-listen ADDR]`** — prints the NodeID a
  daemon *would* use, without launching one. That's how the validator scripts
  fill `-attesters <ID>` before starting the peer it names (validator setup is
  otherwise chicken-and-egg — you'd need B's ID to start A, and A to start B).
- **`silt chain-status [-store DIR]`** — read-only summary of a validator's
  committed chain (head height, head hash, block/entry counts). Run it on each
  replica: an identical head height **and** head hash means they hold the same history
  — how the convergence and restart-catch-up checks work without hashing
  `chain.cbor` by hand.

## The flows not scripted here

- **Flow 1 (build & first run)** and **Flow 3 (care link)** are one-liners:
  ```sh
  go build -o silt ./cmd/silt
  ./silt sim run churn                  # flow 1: erasure durability, in-process
  ./silt add somefile                   # prints a silt: link + a siltcare: care link
  ./silt get  <siltcare:...> -o x       # flow 3: REFUSED — a care link can't decrypt
  ./silt info <siltcare:...>            # flow 3: shows sealed structure only
  ```
- **Flow 9 (cross-NAT)** uses the project's Docker harness directly:
  ```sh
  ./integration/nat/run.sh              # cross-NAT publish→fetch, real kernel NAT
  RESTART=1 ./integration/nat/run.sh    # + full-swarm restart survival
  ```
