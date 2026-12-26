#!/usr/bin/env bash
# One automated repair-under-churn integration test: stand up a real swarm
# (registry seed + a pool of holder daemons + a caretaker), publish an
# erasure-coded file, then KILL holders in waves until enough erasure columns
# are stranded that the caretaker must reconstruct the lost shards from parity
# and re-scatter them to fresh survivors — asserting the file stays bit-perfect
# through it all. This is the real-daemon analog of `silt sim run churn`.
#
# Why it is patient by design: repair is not instant. A caretaker sweeps every
# RepairInterval (60s, compiled in — not a flag), reconstructs from k=10 of a
# stripe's n=16 shards, and re-seeds. Content is also 3x-replicated, so a stripe
# only needs rebuilding once node deaths drop *every* replica of more than
# RepairSlack(=2) of its columns. So we kill progressively — one holder at a
# time, waiting a full sweep window after each — until the caretaker is forced
# to actually repair, then prove retrieval survived. A field test should run
# close to real time; we do not rush the sweeps.
#
# Usage: ./run.sh # build, churn, assert, tear down; exit 0 = PASS, 1 = FAIL, 3 = inconclusive
#  KEEP=1 ./run.sh # leave the swarm up afterward to poke at
#  HOLDERS=20 WAVES=3 FILE_BYTES=50000000 ./run.sh # crank it up
set -uo pipefail
cd "$(dirname "$0")"
ROOT=$(cd ../.. && pwd)

# ---- knobs (env-overridable; defaults chosen for signal, not for speed) ----
HOLDERS=${HOLDERS:-16}            # size of the storage pool (more = finer kill granularity,
                                  #  so kills land cleanly inside the repairable window)
PROTECTED=${PROTECTED:-3}         # holders never killed (a permanent survivor set)
WAVES=${WAVES:-2}                 # how many kill→repair→refetch cycles to run
FILE_BYTES=${FILE_BYTES:-20000000}
# REPLICATION is how many holders hold each column's shard. The default of 1
# makes this a DETERMINISTIC LAPTOP gate: with one copy per column, killing a
# holder immediately strands its columns, so a few heaviest-first kills push a
# stripe past RepairSlack and FORCE a reconstruct — repair is exercised in
# seconds on a small swarm, isolating the erasure-repair mechanic (reconstruct
# from k=10 parity + re-scatter) from replication redundancy.
#  The FAITHFUL, shipped default is 3x-replication (a stripe only needs repair
#  once ALL copies of >RepairSlack columns die). Reproducing THAT needs a large
#  swarm where placement is spread — set REPLICATION=3 HOLDERS>=50 and run it on
#  the GCP field-test harness (integration/cloudtest), not a laptop, where 16
#  holders leave every stripe a live replica after any few kills (coverage stays
#  correctly fine and no repair is forced — the small-swarm coverage cliff).
REPLICATION=${REPLICATION:-1}
STEP_WAIT=${STEP_WAIT:-120}       # wait for the forced repair of phase 3b (2 * 60s cadence + margin)
KILL_WAIT=${KILL_WAIT:-600}       # limit on the caretaker finishing its answer to one kill
STEADY_WAIT=${STEADY_WAIT:-75}    # let the caretaker's first sweep pass before baseline
SETTLE=${SETTLE:-25}              # after 'stripe repaired', let the re-seed land

dc() { docker compose "$@"; }
objcount() { docker exec "$1" sh -c 'find /data/objects -type f 2>/dev/null | wc -l' | tr -d ' \r\n'; }
# Repair events are logged at -log info to <store>/debug.log (NOT stdout), same
# as the NAT harness reads relay splices from there.
care_count() { docker exec "$CARE_CID" sh -c "grep -c \"$1\" /data/debug.log 2>/dev/null || true" | tr -d ' \r\n'; }
# Stripes the caretaker saw over the slack in its newest sweep, finished or not.
# It repairs them only when the next sweep agrees, so these are owed a repair.
care_pending() { docker exec "$CARE_CID" sh -c "awk '/stripe repair pending confirmation/{p++} /repair pass complete/{last=p; p=0} END{print last+p+0}' /data/debug.log 2>/dev/null" | tr -d ' \r\n'; }
# Every object name on every live node that can hold a piece. A piece's file is named by its content.
# A node that can't be listed fails the call: a short list would read as lost pieces.
live_objects() {
  local id
  for id in "$SEED_CID" "$CARE_CID" "$FCARE_CID" "${ALIVE[@]}"; do
    docker exec "$id" find /data/objects -type f || return 1
  done | tr -d '\r' | sed 's|.*/||' | sort -u
}
# Stripes with more than n-k=6 pieces on no live node, from the file's own stripe map: the ones
# nothing could rebuild. Prints the count; fails if a node could not be listed.
lost_stripes() {
  live_objects > /tmp/churn_live.txt || return 1
  awk 'FILENAME==ARGV[1]{live[$1]=1; next} !($2 in live){gone[$1]++} END{for (s in gone) if (gone[s]>6) n++; print n+0}' /tmp/churn_live.txt /tmp/churn_layout.txt
}
# The most pieces any one stripe is missing from the live nodes. A repair that worked leaves this at
# or under the caretaker's slack of 2, whatever its log says.
worst_stripe() {
  live_objects > /tmp/churn_live.txt || return 1
  awk 'FILENAME==ARGV[1]{live[$1]=1; next} !($2 in live){gone[$1]++} END{for (s in gone) if (gone[s]>m) m=gone[s]; print m+0}' /tmp/churn_live.txt /tmp/churn_layout.txt
}
care_last()  { docker exec "$CARE_CID" sh -c "grep \"$1\" /data/debug.log 2>/dev/null | tail -1" | tr -d '\r'; }
cleanup() { [ "${KEEP:-0}" = 1 ] || dc down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT

pass=1
finding=0   # a CHARACTERIZED small-swarm coverage-cliff shortfall (exit 0), distinct
            # from a real regression (repaired-but-still-unfetchable → FAIL, exit 1)

echo "== build the silt binary on the host (linux/$(go env GOARCH)) and the image =="
( cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$(go env GOARCH)" go build -trimpath -o integration/churn/silt ./cmd/silt ) \
  || { echo "FAIL: host build"; exit 1; }
docker build -q -t silt-churn . >/dev/null || { echo "FAIL: image build"; exit 1; }

echo "== phase 1: seed (registry + bootstrap; holds no content) =="
dc up -d seed
SEED_CID=$(dc ps -q seed)
SEEDIP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$SEED_CID")
SEED_ID=""
for _ in $(seq 1 30); do
  SEED_ID=$(dc logs seed 2>&1 | grep -oE 'peer: [a-f0-9]{64}' | head -1 | awk '{print $2}')
  [ -n "$SEED_ID" ] && break
  sleep 1
done
[ -n "$SEED_ID" ] && [ -n "$SEEDIP" ] || { echo "FAIL: seed never reported a NodeID/IP"; dc logs seed | tail -20; exit 1; }
export SEED_PEER="$SEED_ID@$SEEDIP:4001"
export SEED_REG="$SEED_ID@https://$SEEDIP:4003"
echo "  seed peer: $SEED_PEER"
echo "  seed reg : $SEED_REG"

echo "== phase 2: $HOLDERS holder daemons =="
dc up -d --scale holder="$HOLDERS" holder
HOLDER_IDS=()
while IFS= read -r _id; do [ -n "$_id" ] && HOLDER_IDS+=("$_id"); done < <(dc ps -q holder)
[ "${#HOLDER_IDS[@]}" -eq "$HOLDERS" ] || echo "  note: expected $HOLDERS holders, compose reports ${#HOLDER_IDS[@]}"
echo "== wait for every holder to bootstrap into the swarm =="
for id in "${HOLDER_IDS[@]}"; do
  ok=0
  for _ in $(seq 1 60); do
    grep -q 'bootstrapped' <<<"$(docker logs "$id" 2>&1)" && { ok=1; break; }
    sleep 1
  done
  [ "$ok" = 1 ] || { echo "FAIL: holder ${id:0:12} never bootstrapped"; docker logs "$id" | tail -15; exit 1; }
done
echo "  all ${#HOLDER_IDS[@]} holders bootstrapped"

# ── phase 3b: DETERMINISTIC forced-repair proof (runs EVERY run) ────────────────
# The wave-kill below characterizes the small-swarm coverage cliff, but whether it
# FORCES a reconstruction is random-placement-sensitive (blind field test #2 §C /
#  #6): some runs reach the survivor floor with coverage held and reconstruct
# NOTHING. So before it, prove the repair MECHANISM deterministically: publish a
# SINGLE-STRIPE file (ten data pieces of the 256 KiB default ⇒ one full 16-shard stripe) at -replication 1,
# then remove EXACTLY RepairSlack+1 (=3) of its shards — 3 > slack(2) forces a
# reconstruct, 3 ≤ n-k(6) keeps it recoverable — and assert the caretaker
# RECONSTRUCTS (stripe repaired ≥ 1) and a fresh client refetches bit-perfect.
# Holders stay RUNNING (rm precise files, no docker kill) so there is no dial-storm
# and the loss is exact. This runs BEFORE the main publish, so the only objects on
# the holders are this stripe's shards — the 3 we remove are provably its shards.
FSTRIPE_BYTES=${FSTRIPE_BYTES:-2500000}  # with padding and frame headers, ten 256 KiB data pieces ⇒ exactly one stripe
echo "== phase 3b: deterministic forced-repair proof (single stripe, rm 3 of 16 shards) =="
dc exec -T seed sh -c "head -c $FSTRIPE_BYTES /dev/urandom > /tmp/fs.bin; sha256sum /tmp/fs.bin | cut -d' ' -f1 > /tmp/fs.sha; silt swarm add /tmp/fs.bin -peers '$SEED_PEER' -registry '$SEED_REG' -replication 1" >/tmp/churn_fadd.txt 2>&1
FLINK=$(grep -oE 'silt:v1:[A-Za-z0-9_:-]+' /tmp/churn_fadd.txt | head -1)
FCARE=$(grep -oE 'siltcare:[A-Za-z0-9_:-]+' /tmp/churn_fadd.txt | head -1)
FWANT=$(dc exec -T seed cat /tmp/fs.sha | tr -d '\r\n ')
[ -n "$FLINK" ] && [ -n "$FCARE" ] && [ -n "$FWANT" ] || { echo "FAIL: forced-repair publish did not yield link+care+hash"; cat /tmp/churn_fadd.txt; exit 1; }
# The size alone decides the stripes, so a local copy of the same bytes has the same number.
fstripes=$(dc exec -T seed sh -c "silt add /tmp/fs.bin -store /tmp/flayout -mode convergent 2>/tmp/flayout.err >/dev/null && silt info \$(grep -oE 'siltcare:[A-Za-z0-9_:-]+' /tmp/flayout.err | head -1) -store /tmp/flayout -shards; rm -rf /tmp/flayout" | tr -d '\r' | grep -cE '^stripe [0-9]+:')
[ "$fstripes" = 1 ] || { echo "FAIL: the forced-repair file has ${fstripes:-no} stripes, want 1: three lost pieces would not be three of one stripe"; exit 1; }
export FCARE_LINK="$FCARE"
dc up -d fcaretaker >/dev/null 2>&1
FCARE_CID=$(dc ps -q fcaretaker)
fcare_count() { docker exec "$FCARE_CID" sh -c "grep -c \"$1\" /data/debug.log 2>/dev/null || true" | tr -d ' \r\n'; }
ok=0; for _ in $(seq 1 40); do grep -q 'caretaking' <<<"$(docker logs "$FCARE_CID" 2>&1)" && { ok=1; break; }; sleep 1; done
[ "$ok" = 1 ] || { echo "FAIL: fcaretaker never logged 'caretaking'"; docker logs "$FCARE_CID" | tail -20; exit 1; }
echo "  letting fcaretaker warm-start + complete one intact sweep (${STEADY_WAIT}s)…"
sleep "$STEADY_WAIT"
fpre=$(fcare_count 'stripe repaired')
echo "  positive control — fcaretaker 'stripe repaired' on the INTACT stripe: ${fpre:-0} (want 0)"
[ "${fpre:-0}" = 0 ] || { echo "FAIL: fcaretaker reconstructed an INTACT single stripe (false positive)"; pass=0; }
# Remove EXACTLY 3 distinct DATA/PARITY shard files (replication 1 ⇒ 3 distinct
# shards of the one stripe). Filter to shard-sized objects (> 32 KiB): a full shard
# is ~64 KiB, but the file's small MANIFEST object is only a KB or two — remove it by
# accident and the caretaker logs "manifest not yet reassembled" and can never repair
# (it needs the manifest to know the stripe). So target only the big shard objects.
removed=0
for id in "${HOLDER_IDS[@]}"; do
  [ "$removed" -ge 3 ] && break
  while IFS= read -r f; do
    [ "$removed" -ge 3 ] && break
    [ -z "$f" ] && continue
    docker exec "$id" sh -c "rm -f '$f'" && removed=$((removed + 1))
  done < <(docker exec "$id" sh -c 'find /data/objects -type f -size +32k 2>/dev/null')
done
echo "  removed $removed shard file(s) from the single stripe (want 3; > RepairSlack=2, ≤ n-k=6)"
[ "$removed" -eq 3 ] || { echo "FAIL: could not remove exactly 3 shards (removed=$removed) — forced-repair precondition unmet"; pass=0; }
echo "  waiting up to ${STEP_WAIT}s for the FORCED reconstruction…"
frepaired=0; fwaited=0
while [ "$fwaited" -lt "$STEP_WAIT" ]; do
  frepaired=$(fcare_count 'stripe repaired')
  [ "${frepaired:-0}" -ge 1 ] && break
  sleep 5; fwaited=$((fwaited + 5))
done
if [ "${frepaired:-0}" -ge 1 ]; then
  echo "  ✅ FORCED reconstruction observed: fcaretaker 'stripe repaired' = $frepaired (the repair mechanism is live)"
else
  echo "FAIL: caretaker did NOT reconstruct after 3 shards (> RepairSlack) were removed — the reconstructor is wedged"
  docker exec "$FCARE_CID" sh -c 'grep -vE "dial failed" /data/debug.log 2>/dev/null | tail -8' | sed 's/^/    /'
  pass=0
fi
FGOT=$(dc exec -T seed sh -c "timeout ${FETCH_TIMEOUT:-120} silt swarm get '$FLINK' -o /tmp/fsout.bin -peers '$SEED_PEER' -registry '$SEED_REG' && sha256sum /tmp/fsout.bin | cut -d' ' -f1" 2>/dev/null | grep -oE '^[a-f0-9]{64}' | tail -1)
if [ "$FGOT" = "$FWANT" ]; then
  echo "  ✅ post-repair refetch bit-perfect — deterministic forced-repair leg PASSED"
else
  echo "FAIL: single-stripe file NOT bit-perfect after forced repair (got ${FGOT:-<none>} want $FWANT)"; pass=0
fi

# Convergent mode, so that adding the same bytes locally gives the same pieces and their stripe map.
echo "== publish a ${FILE_BYTES}-byte file from an ephemeral client (keeps nothing) =="
dc exec -T seed sh -c "head -c $FILE_BYTES /dev/urandom > /tmp/f.bin; sha256sum /tmp/f.bin | cut -d' ' -f1 > /tmp/f.sha; silt swarm add /tmp/f.bin -peers '$SEED_PEER' -registry '$SEED_REG' -mode convergent -replication $REPLICATION" >/tmp/churn_add.txt 2>&1
LINK=$(grep -oE 'silt:v1:[A-Za-z0-9_:-]+' /tmp/churn_add.txt | head -1)
CARE=$(grep -oE 'siltcare:[A-Za-z0-9_:-]+' /tmp/churn_add.txt | head -1)
WANT=$(dc exec -T seed cat /tmp/f.sha | tr -d '\r\n ')
echo "  link: ${LINK:-<none>}"
echo "  care: ${CARE:-<none>}"
echo "  want: ${WANT:-<none>}"
[ -n "$LINK" ] && [ -n "$CARE" ] && [ -n "$WANT" ] || { echo "FAIL: publish did not yield link+care+hash"; cat /tmp/churn_add.txt; exit 1; }
# "STRIPE PIECE" lines for the published file.
dc exec -T seed sh -c "silt add /tmp/f.bin -store /tmp/layout -mode convergent >/dev/null 2>&1 && silt info '$CARE' -store /tmp/layout -shards" >/tmp/churn_info.txt 2>/tmp/churn_layout_err.txt \
  || { echo "FAIL: could not read the published file's stripe map"; cat /tmp/churn_layout_err.txt; exit 1; }
dc exec -T seed rm -rf /tmp/layout
tr -d '\r' < /tmp/churn_info.txt | awk '/^stripe [0-9]+:/{s=$2+0; next} $NF ~ /^[0-9a-f]+$/ && length($NF)==64 && / (data|parity) /{print s, $NF}' > /tmp/churn_layout.txt
want_pieces=$(sed -nE 's/^stripes: .*\(([0-9]+) data \+ ([0-9]+) parity.*/\1 \2/p' /tmp/churn_info.txt | awk '{print $1+$2}')
[ -n "$want_pieces" ] && [ "$(wc -l < /tmp/churn_layout.txt | tr -d ' ')" = "$want_pieces" ] || { echo "FAIL: the stripe map lists $(wc -l < /tmp/churn_layout.txt | tr -d ' ') pieces, want ${want_pieces:-<unknown>}"; exit 1; }
echo "  stripe map: $(cut -d' ' -f1 /tmp/churn_layout.txt | sort -u | wc -l | tr -d ' ') stripes, $(wc -l < /tmp/churn_layout.txt | tr -d ' ') pieces"

echo "== phase 3: caretaker (holds the care link, runs the repair loop) =="
export CARE_LINK="$CARE"
dc up -d caretaker
CARE_CID=$(dc ps -q caretaker)
ok=0
for _ in $(seq 1 40); do
  grep -q 'caretaking' <<<"$(docker logs "$CARE_CID" 2>&1)" && { ok=1; break; }
  sleep 1
done
[ "$ok" = 1 ] || { echo "FAIL: caretaker never logged 'caretaking'"; docker logs "$CARE_CID" | tail -20; exit 1; }
echo "  caretaker up: $(docker logs "$CARE_CID" 2>&1 | grep 'caretaking' | tail -1)"
echo "  letting the caretaker's first sweep pass (${STEADY_WAIT}s)…"
sleep "$STEADY_WAIT"

# A field test must never hang: cap the fetch. A timed-out get yields no hash,
# which the caller treats as a (loud) failure — never a stall.
FETCH_TIMEOUT=${FETCH_TIMEOUT:-120}
fetch_sha() {
  dc exec -T seed sh -c "timeout ${FETCH_TIMEOUT} silt swarm get '$LINK' -o /tmp/out.bin -peers '$SEED_PEER' -registry '$SEED_REG' && sha256sum /tmp/out.bin | cut -d' ' -f1" 2>/tmp/churn_get.txt | grep -oE '^[a-f0-9]{64}' | tail -1
}

# Dump a builder-ready diagnostic when a churn assertion fails — this harness
# exists to surface repair-under-churn defects, so a failure should be a report,
# not a mystery. Prints the caretaker's repair-decision tally, the fetch error,
# and the surviving swarm's coverage.
finding_dump() {
  echo ""
  echo "───────────────────── FIELD-TEST FINDING (repair-under-churn) ─────────────────────"
  echo "holders killed: $killed of $HOLDERS   survivors alive: ${#ALIVE[@]} holder(s) + caretaker"
  echo "caretaker repair-decision tally (its /data/debug.log):"
  echo "    stripe repaired      : $(care_count 'stripe repaired')"
  echo "    within repair slack  : $(care_count 'within repair slack')"
  echo "    repair below k       : $(care_count 'repair below k')"
  echo "    dial failed (dead)   : $(care_count 'dial failed')   <- stale provider records being re-dialed"
  echo "last non-dial caretaker lines:"
  docker exec "$CARE_CID" sh -c 'grep -vE "dial failed" /data/debug.log 2>/dev/null | tail -6' | sed 's/^/    /'
  echo "fetch error (silt swarm get):"
  grep -iE 'stripe|unrecoverable|shards|error|timeout' /tmp/churn_get.txt 2>/dev/null | tail -4 | sed 's/^/    /'
  echo "surviving-holder object coverage:"
  for _id in "${ALIVE[@]}"; do echo "    holder ${_id:0:12}: $(objcount "$_id") objects"; done
  echo "    caretaker   : $(objcount "$CARE_CID") objects"
  echo "───────────────────────────────────────────────────────────────────────────────────"
}

echo "== baseline: fetch from the swarm (publisher long gone) =="
GOT=$(fetch_sha)
echo "  got : ${GOT:-<none>}"
[ "$GOT" = "$WANT" ] || { echo "FAIL: baseline fetch not bit-perfect"; cat /tmp/churn_get.txt; exit 1; }
echo "  ✅ baseline bit-perfect"

# The live holder set. We kill HEAVIEST-COVERAGE-FIRST: with 3x replication the
# few nodes whose IDs sit closest to the most column keys hold almost everything,
# so random-order kills barely strand a column until near-total wipeout (killing
# 90% of a small swarm can strand a single column). Killing the heavy coverers is
# what actually leaves a low-coverage survivor set and forces erasure
# reconstruction — and it mirrors a realistic worst case: your biggest holders
# are the ones that die.
ALIVE=("${HOLDER_IDS[@]}")
MIN_SURVIVORS=$PROTECTED   # stop killing once this many holders remain (re-seed targets)
killed=0
remove_alive() { local out=() id; for id in "${ALIVE[@]}"; do [ "$id" = "$1" ] || out+=("$id"); done; ALIVE=("${out[@]}"); }
alive_total() { local sum=0 c id; for id in "${ALIVE[@]}"; do c=$(objcount "$id"); sum=$((sum + ${c:-0})); done; c=$(objcount "$CARE_CID"); echo $((sum + ${c:-0})); }
heaviest_alive() { local best="" bestc=-1 id c; for id in "${ALIVE[@]}"; do c=$(objcount "$id"); c=${c:-0}; [ "$c" -gt "$bestc" ] && { bestc=$c; best=$id; }; done; echo "$best $bestc"; }
echo "  objects across the live swarm at baseline: $(alive_total)  (holders alive: ${#ALIVE[@]})"

# ---- the churn: kill heaviest-first until repair is forced, prove it heals ----
# awk generator (not `seq 1 $WAVES`) so WAVES=0 cleanly runs ZERO waves — the
# deterministic forced-repair leg (phase 3b) above then stands alone (BSD `seq 1 0`
# would wrongly emit "1 0"). WAVES=0 = "prove the repair mechanism, skip the
# random-placement coverage-cliff characterization".
for w in $(awk -v n="$WAVES" 'BEGIN{for(i=1;i<=n;i++)print i}'); do
  echo ""
  echo "== wave $w: kill holders (heaviest coverage first) until repair is FORCED =="
  before=$(care_count 'stripe repaired')
  bk_before=$(care_count 'repair below k')
  forced=0
  overkilled=0
  prerepair=""
  while [ "${#ALIVE[@]}" -gt "$MIN_SURVIVORS" ]; do
    # The kill may only be blamed for a loss if the file was in good order before it. Every earlier
    # kill has been answered by now, so a stripe still past the slack is a repair that fell short.
    worst=$(worst_stripe) || { echo "FAIL: could not list the pieces on every live node."; pass=0; break 2; }
    if [ "$worst" -gt 2 ]; then
      echo "FAIL: a stripe is still missing $worst pieces (slack is 2) after the caretaker finished answering the last kill."
      finding_dump
      pass=0; break 2
    fi
    hv=$(heaviest_alive); victim="${hv% *}"; vobj="${hv##* }"
    docker kill "$victim" >/dev/null || { echo "FAIL: could not kill holder ${victim:0:12}; its pieces would be counted as lost."; pass=0; break 2; }
    remove_alive "$victim"
    killed=$((killed + 1))
    prerepair=$(alive_total)
    echo "  killed holder ${victim:0:12} (held $vobj objects; #$killed killed, ${#ALIVE[@]} left); live-swarm objects now $prerepair"
    # Wait for the caretaker to finish answering this kill before the next one.
    # A repair takes two sweeps that agree, then a pass over every stripe. A kill
    # that lands inside that pass takes pieces the repair is about to read, and
    # the file is lost to the test's timing rather than to a repair defect. The
    # first pass to finish may have started before the kill, so two must finish.
    echo "    waiting up to ${KILL_WAIT}s for the caretaker to finish answering this kill…"
    passes=$(care_count 'repair pass complete')
    waited=0; answered=0
    while [ "$waited" -lt "$KILL_WAIT" ]; do
      done_passes=$(( $(care_count 'repair pass complete') - ${passes:-0} ))
      if [ "$done_passes" -ge 2 ] && [ "$(care_pending)" = 0 ]; then answered=1; break; fi
      sleep 5; waited=$((waited + 5))
    done
    now=$(care_count 'stripe repaired')
    [ "${now:-0}" -gt "${before:-0}" ] && forced=1
    if [ "$answered" != 1 ]; then
      echo "FAIL: ${KILL_WAIT}s after a kill the caretaker had not finished answering it (passes=$done_passes pending=$(care_pending) repaired=${now:-0})."
      finding_dump
      pass=0; break 2
    fi
    watching=$(care_count 'within repair slack')
    belowk=$(care_count 'repair below k')
    if [ "$(care_count 'rebuilt shard hash mismatch')" -gt 0 ]; then
      echo "FAIL: the caretaker rebuilt a shard whose bytes are not the committed ones."
      finding_dump
      pass=0; break 2
    fi
    # One kill can take a stripe past what the code survives. The caretaker saying so is not
    # evidence of it: broken repair or retrieval reads the same. So when the file can't be fetched,
    # look for a stripe whose pieces really are gone.
    if [ "${belowk:-0}" -gt "${bk_before:-0}" ]; then
      GOT=$(fetch_sha)
      [ -n "$GOT" ] || { sleep "$SETTLE"; GOT=$(fetch_sha); }
      if [ -n "$GOT" ] && [ "$GOT" != "$WANT" ]; then
        echo "FAIL: a fetch returned the wrong bytes (got $GOT want $WANT)."
        finding_dump
        pass=0; break 2
      fi
      if [ -z "$GOT" ]; then
        lost=$(lost_stripes) || { echo "FAIL: could not list the pieces on every live node."; pass=0; break 2; }
        if [ "$lost" -eq 0 ]; then
          echo "FAIL: the file cannot be fetched, but every stripe still has enough pieces on live nodes."
          finding_dump
          pass=0; break 2
        fi
        echo "    ⚠ this kill left $lost stripe(s) with more than 6 pieces on no live node (over-killed)."
        overkilled=1; forced=0; break
      fi
    fi
    [ "$forced" = 1 ] && break
    echo "    still covered (watching=${watching:-0} belowk=${belowk:-0}) — killing another"
  done

  if [ "$forced" != 1 ]; then
    # These are the CHARACTERIZED small-swarm coverage cliff, not a regression:
    #  • overkilled — killing past the k-of-n floor on a tiny swarm before a sweep
    #  lands (documented: on a small pool the heaviest holders cover almost
    #  everything, so a kill can strand a column faster than repair catches it);
    #  • reached the survivor floor with coverage still fine, so no repair was ever
    #  FORCED (nothing to reconstruct).
    # Neither shows that repair works, so the run is INCONCLUSIVE (exit 3), never a pass. The file
    # was in good order before the last kill (worst_stripe), so an over-kill is the kill's doing.
    if [ "$overkilled" = 1 ]; then
      echo "FINDING: over-killed into 'repair below k' before a clean repair — the small-swarm coverage cliff (kill heaviest-first on a tiny pool can strand a column faster than a sweep lands)."
    else
      echo "FINDING: reached the survivor floor ($MIN_SURVIVORS) without a repair being FORCED — coverage held within the erasure margin, so nothing had to be reconstructed (the cliff wasn't crossed on this swarm)."
      # A caretaker that logged ZERO decisions of ANY kind would instead be a wedge
      # (see durability) — surface that possibility for the reader.
      dec=$(( $(care_count 'stripe repaired') + $(care_count 'within repair slack') + $(care_count 'repair below k') ))
      [ "${dec:-0}" -eq 0 ] && echo "  ⚠ note: the caretaker logged NO repair decisions at all — if reproducible, that is a repair-loop wedge (cf. durability), worth a product look."
    fi
    finding_dump
    finding=1; break
  fi
  after=$(care_count 'stripe repaired')
  echo "  ✅ REPAIR: 'stripe repaired' $before -> $after"
  echo "     $(care_last 'stripe repaired')"

  echo "  letting the reconstructed shards re-seed onto survivors (${SETTLE}s)…"
  sleep "$SETTLE"
  postrepair=$(alive_total)
  echo "  live-swarm objects: pre-repair=$prerepair post-repair=$postrepair"
  worst=$(worst_stripe) || { echo "FAIL: could not list the pieces on every live node."; pass=0; break; }
  if [ "$worst" -gt 2 ]; then
    echo "FAIL: after the repair a stripe is still missing $worst pieces (slack is 2): the rebuilt pieces are not on live nodes."
    finding_dump
    pass=0; break
  fi
  echo "  ✅ re-seed confirmed: no stripe is missing more than $worst piece(s)"

  echo "  == fetch again after wave $w — must be bit-perfect from the healed swarm =="
  GOT=$(fetch_sha)
  echo "    got : ${GOT:-<none>}"
  if [ "$GOT" = "$WANT" ]; then
    echo "  ✅ wave $w: bit-perfect after killing $killed holder(s) and repairing"
  else
    echo "FAIL: caretaker logged 'stripe repaired' but a fresh client still could not re-fetch bit-perfect after wave $w."
    finding_dump
    pass=0; break
  fi
done

echo ""
TOTAL_REPAIRED=$(care_count 'stripe repaired')
if [ "$pass" = 0 ]; then
  echo "RESULT: FAIL ❌  a real repair regression (see the failing assertion above): either the deterministic"
  echo "  forced-repair leg did not reconstruct/refetch, or the wave-kill caretaker repaired but a fresh client"
  echo "  still could not re-fetch bit-perfect."
  exit 1
elif [ "$finding" = 1 ]; then
  echo "RESULT: INCONCLUSIVE ⚠  hit the characterized small-swarm coverage cliff before a clean repair-and-refetch (see the FIELD-TEST FINDING dump above). The run neither shows a regression nor that repair works; raise HOLDERS / lower REPLICATION or run at scale (GCP)."
  exit 3
else
  echo "RESULT: PASS ✅  survived $WAVES churn wave(s): $killed/$HOLDERS holders killed, $TOTAL_REPAIRED stripe-repair sweep(s), every fetch bit-perfect"
  exit 0
fi
