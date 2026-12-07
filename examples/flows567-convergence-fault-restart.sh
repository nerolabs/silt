#!/usr/bin/env bash
# ─────────────────────────────────────────────────────────────────────────────
# Flows 5, 6, 7 — the validator field test, as a runnable operator playbook.
#  5 Convergence: every replica agrees on the committed history.
#  6 Fault tolerance: kill one validator, a survivor quorum still commits.
#  7 Restart survival: a validator reloads its bond with NO re-seal, standing
#  returns, and its chain CATCHES UP; a storage node
#  re-announces and still serves its content.
#
# FOUR launch anchors, because FLOW 6 needs one. With n anchors a commit (and a
# new-view certificate) takes n−f of them, f = ⌊(n−1)/3⌋: at three anchors f = 0,
# so every anchor must sign and killing one stops the chain by design
# (integration/rc/RC-PROPOSED.md, the launch-set sizing). At four, f = 1 and
# three survivors commit.
#
# It uses `silt id` to learn each validator's NodeID before launch (so the
# `-attesters <ID>` wiring is fillable up front) and `silt chain-status` to
# confirm convergence by head hash — no throwaway probe daemons, no hashing
# chain.cbor by hand.
#
# ./examples/flows567-convergence-fault-restart.sh # from the repo
#  SILT_REPO=/path/to/silt examples/flows567-...sh # from anywhere
# Binds loopback ports 7100-7104 (SILT_PORT_BASE moves them); run one example at a time.
# ─────────────────────────────────────────────────────────────────────────────
set -uo pipefail

REPO="${SILT_REPO:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
cd "$REPO" || exit 1
[ -d cmd/silt ] || { echo "not a silt repo: $REPO (set SILT_REPO=/path/to/silt)"; exit 1; }
# Always rebuild. A `[ -x ./silt ]` guard reuses whatever binary is lying in the repo
# root, so a stale one silently exercises source you are not looking at (it can even
# mint a different genesis hash). Go’s build cache makes a no-op rebuild cheap.
echo "building silt…"; go build -o silt ./cmd/silt || exit 1
SILT=./silt
W="$(pwd)/_examples_flows567"; rm -rf "$W"; mkdir -p "$W"
PB=${SILT_PORT_BASE:-7100}; PREG=$PB; PA=$((PB+1)); PBV=$((PB+2)); PC=$((PB+3)); PD=$((PB+4))

PIDS=()
cleanup(){ for p in "${PIDS[@]:-}"; do kill "$p" 2>/dev/null; done; }
trap cleanup EXIT

# Learn each validator's NodeID up front — no daemon launch needed (was F1).
IDA=$($SILT id -id-seed 1); IDB=$($SILT id -id-seed 2); IDC=$($SILT id -id-seed 3); IDD=$($SILT id -id-seed 4)
echo "IDA=$IDA"; echo "IDB=$IDB"; echo "IDC=$IDC"; echo "IDD=$IDD"

LAST_PID=""
start_val(){ # seed port store attesters [extra args...]
  local seed=$1 port=$2 store=$3 att=$4; shift 4
  $SILT daemon -draw-window=5 -id-seed "$seed" -listen "127.0.0.1:$port" -store "$W/$store" \
    -validator -anchors "$IDA,$IDB,$IDC,$IDD" -mature-validators 5 -min-bond 1M -min-bond-floor 0 -require-tokens 0 \
    -attesters "$att" -bond 8M -bond-audit 1s \
    -capacity 1G -log info "$@" >"$W/$store.stdout" 2>&1 &
  LAST_PID=$!; PIDS+=("$LAST_PID")
}
await(){ local f=$1 pat=$2 i; for i in $(seq 1 40); do grep -q "$pat" "$f" 2>/dev/null && return 0; sleep 0.3; done; return 1; }
await_s(){ local f=$1 pat=$2 t=$3 i; for i in $(seq 1 "$t"); do grep -qE "$pat" "$f" 2>/dev/null && return 0; sleep 1; done; return 1; }
head_hash(){ $SILT chain-status -store "$W/$1" 2>/dev/null | awk '/head hash:/{print $3}'; }
# entry_blocks: how many blocks carrying at least one entry this replica has committed.
entry_blocks(){ grep -cE 'committed block [0-9]+ \([1-9][0-9]* entries' "$W/$1.stdout" 2>/dev/null; }
# same_head <store...>: poll (up to 30 s) until every named replica reports one head hash. A
# block can be in flight between two reads, so one snapshot is not a verdict.
same_head(){ local i h n ok; for i in $(seq 1 30); do ok=1; h=$(head_hash "$1"); [ -n "$h" ] || ok=0
    for n in "$@"; do [ "$(head_hash "$n")" = "$h" ] || ok=0; done; [ $ok = 1 ] && { echo "$h"; return 0; }; sleep 1; done; return 1; }

echo "=== start B, C, D, then A (A serves the registry); all mutually attest ==="
start_val 2 "$PBV" dB "$IDA,$IDC,$IDD";                        DB=$LAST_PID
await "$W/dB.stdout" '^peer:'
PEERB=$(awk '/^peer:/{print $2}' "$W/dB.stdout")
start_val 3 "$PC" dC "$IDA,$IDB,$IDD" -bootstrap "$PEERB";      DC=$LAST_PID
start_val 4 "$PD" dD "$IDA,$IDB,$IDC" -bootstrap "$PEERB";      DD=$LAST_PID
start_val 1 "$PA" dA "$IDB,$IDC,$IDD" -serve-registry "127.0.0.1:$PREG" -bootstrap "$PEERB"
await "$W/dA.stdout" '^registry:'
REGA=$(grep '^registry:' "$W/dA.stdout" | sed -E 's/.*serving ([^ ]+).*/\1/')
PEERA=$(awk '/^peer:/{print $2}' "$W/dA.stdout")
# A real condition, not a fixed sleep: the anchors' chain is live once it commits a block.
echo "waiting for the anchors' first committed block…"
await_s "$W/dA.stdout" 'committed block' 120 || { echo "FAIL: the anchors committed no block in 120s"; exit 1; }

echo ""
echo "################ FLOW 5: CONVERGENCE ################"
dd if=/dev/urandom of="$W/f1.bin" bs=1m count=2 2>/dev/null
$SILT swarm add "$W/f1.bin" -peers "$PEERA" -registry "$REGA" >"$W/add1.out" 2>&1
grep -o 'silt:v1:[^ ]*' "$W/add1.out" | head -1 > "$W/link1"
[ -s "$W/link1" ] || { echo "FLOW 5: FAIL (the publish did not commit: $(tail -1 "$W/add1.out"))"; exit 1; }
for n in dA dB dC dD; do echo "$n: $(grep -iE 'committed block [0-9]+ \([1-9]' "$W/$n.stdout" | tail -1)"; done
if H=$(same_head dA dB dC dD); then
  $SILT chain-status -store "$W/dA" | sed 's/^/    /'
  echo "FLOW 5: PASS (all four replicas report the same head hash: ${H:0:16}…)"
else echo "FLOW 5: FAIL (head hashes differ: A=$(head_hash dA) B=$(head_hash dB) C=$(head_hash dC) D=$(head_hash dD))"; exit 1; fi

echo ""
echo "################ FLOW 6: FAULT TOLERANCE ################"
# D is the validator killed here and restarted in FLOW 7a, whose claim is a reload with NO re-seal.
# A stacked bond reloads only once the chain has bound its final layer (its initialization walks
# through the anchors' proposals over a few draw windows), so wait for that real condition first.
echo "waiting for D's stacked bond to be bound on chain…"
await_s "$W/dD/debug.log" 'stacked bond: initialization complete' 420 \
  || { echo "FLOW 6: FAIL (D's stacked bond was not bound on chain within 420s)"; exit 1; }
EA=$(entry_blocks dA); EB=$(entry_blocks dB); EC=$(entry_blocks dC)
echo "kill D (one of four anchors; f = 1, so three survivors are a quorum)"; kill "$DD" 2>/dev/null; sleep 2
dd if=/dev/urandom of="$W/f2.bin" bs=1m count=2 2>/dev/null
$SILT swarm add "$W/f2.bin" -peers "$PEERA" -registry "$REGA" >"$W/add2.out" 2>&1
LINK2=$(grep -o 'silt:v1:[^ ]*' "$W/add2.out" | head -1); sleep 3
for n in dA dB dC; do echo "$n: $(grep -iE 'committed block [0-9]+ \([1-9]' "$W/$n.stdout" | tail -1)"; done
$SILT swarm get "$LINK2" -o "$W/got2.bin" -peers "$PEERA" -registry "$REGA" >/dev/null 2>&1
if [ -n "$LINK2" ] && [ "$(entry_blocks dA)" -gt "$EA" ] && [ "$(entry_blocks dB)" -gt "$EB" ] && [ "$(entry_blocks dC)" -gt "$EC" ] \
   && diff "$W/f2.bin" "$W/got2.bin" >/dev/null 2>&1; then
  echo "FLOW 6: PASS (with D down, the three survivors committed the publish's block; fetch bit-perfect)"
else echo "FLOW 6: FAIL (link=${LINK2:-none}; entry blocks A $EA→$(entry_blocks dA) B $EB→$(entry_blocks dB) C $EC→$(entry_blocks dC))"; exit 1; fi

echo ""
echo "################ FLOW 7: RESTART SURVIVAL ################"
echo "--- 7a: restart validator D on the same -store (expect NO re-plot; chain catches up) ---"
mv "$W/dD.stdout" "$W/dD.boot1.stdout"
start_val 4 "$PD" dD "$IDA,$IDB,$IDC" -bootstrap "$PEERA";   DD=$LAST_PID
await "$W/dD.stdout" '^peer:'
echo "D: $(grep -iE 'reloaded the .*bond' "$W/dD.stdout" | tail -1)"
echo "D standing: $(grep 'reputation=' "$W/dD/debug.log" 2>/dev/null | tail -1)"
# Caught up: D's head is the survivors' head (polled, since the chain keeps committing).
if grep -qE 'reloaded the .* stacked bond.*no re-seal' "$W/dD.stdout" && HN=$(same_head dA dD); then
  echo "FLOW 7a: PASS (bond reloaded with no re-seal; D caught up to head ${HN:0:16}…)"
else echo "FLOW 7a: FAIL (A head=$(head_hash dA)  D head=$(head_hash dD))"; exit 1; fi

echo "--- 7b: restart storage node B on the same -store (content still served) ---"
LINK1=$(cat "$W/link1")
echo "kill B"; kill "$DB" 2>/dev/null; sleep 2
mv "$W/dB.stdout" "$W/dB.boot1.stdout"
start_val 2 "$PBV" dB "$IDA,$IDC,$IDD" -bootstrap "$PEERA"
await "$W/dB.stdout" '^peer:'; sleep 3
echo "B: $(grep -iE 're-announced' "$W/dB.stdout" | tail -1)"
$SILT swarm get "$LINK1" -o "$W/got1r.bin" -peers "$PEERA" -registry "$REGA" >/dev/null 2>&1
if diff "$W/f1.bin" "$W/got1r.bin" >/dev/null 2>&1; then echo "FLOW 7b: PASS (content served after restart)"; else echo "FLOW 7b: FAIL"; exit 1; fi
echo ""
echo "FLOWS 5/6/7: PASS"
