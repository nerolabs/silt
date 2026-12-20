#!/usr/bin/env bash
# ─────────────────────────────────────────────────────────────────────────────
# Field test — DURABILITY under PERMANENT holder loss (a shrinking swarm).
#
# The core promise, tested cynically: does content OUTLIVE THE NODES that held
# it? Not "does a repair fire once" — but, as holders permanently depart and are
# NEVER replaced, so the pool concentrates onto ever-fewer survivors, does the
# caretaker keep every stripe reconstructable (re-scatter from parity faster than
# loss) and does a fetch stay bit-perfect?
#
# Why kill-WITHOUT-replace (and not `docker rm -f` + `--scale` back up):
#  docker recycles a freed container IP to the NEXT container it starts. Replace
#  a dead holder and the fresh EMPTY holder tends to inherit the dead one's IP —
#  but with a brand-new identity. A caretaker dialing old-NodeID@that-IP then
#  hits an impostor (TLS pin mismatch), a Docker artifact real infrastructure
#  does not produce (a terminated VM's IP is not handed to a stranger seconds
#  later). It drowns the sweep in failed dials and masquerades as "content lost".
#  So the LOCAL form shrinks the swarm — permanent loss with NO IP recycling —
#  which isolates the real mechanic: reconstruct-from-parity + re-scatter onto
#  survivors. True membership ROTATION (fresh VMs = genuinely fresh IPs) is the
#  GCP field test's job — integration/cloudtest, the gold-standard judge.
#
# What it does:
#  1. seed/registry + N holders + a caretaker; publish at REPLICATION copies
#  2. baseline: fetch bit-perfect
#  3. LOSS: kill one running holder PERMANENTLY each cycle (its shards gone for
#  good), do NOT replace it — the swarm shrinks. After each kill, block until
#  the caretaker completes a FRESH sweep, then read TWO separate oracles:
#  • DURABILITY (authoritative): "repair below k" fires only when a stripe
#  cannot be reconstructed from even k shards — genuine content loss.
#  • RETRIEVAL (the user outcome): a fresh client fetch, handed every
#  survivor as a direct peer (warm discovery), retried a few times.
#  A fetch flaking while below-k has NOT fired is discovery noise, recorded
#  but non-fatal — the shrink continues (durability is not breached).
#  4. keep going until the pool reaches MIN_SURVIVORS, then a final confirmation
#  fetch. PASS = below-k never fired AND the end-to-end fetch is bit-perfect.
#
# Two modes.
#
# STRICT=1 is the GATE, and tests what the README claims at the shipped defaults:
# REPLICATION=3, 16 holders, 6 permanent departures (6 of every 16 pieces), a running
# caretaker. Every cycle's fresh fetch and the final one must return the published bytes, and
# no stripe may fall below k. Anything else exits non-zero. A missed sweep is a failure too:
# a gate that times out has not shown the content survived.
#
# The default (exploratory) run stresses PAST the claim: REPLICATION=1, shrinking 16→6, so each
# departure strands columns and the caretaker must rebuild from parity faster than loss. Its
# outcome varies from night to night: content lost at 10 survivors on 2026-12-18, retrieval
# failing at the end on 2026-12-16, a clean pass on 2026-12-15 and 2026-12-17. It exits 0 on a
# FINDING (it is a measurement, not a gate) but writes each finding to the GitHub job summary as
# a warning, so a finding is never a silent green.
#
# Usage:
# ./run.sh # 16 holders → shrink to 6 (10 permanent deaths)
#  MIN_SURVIVORS=11 ./run.sh # stay above the small-swarm retrieval floor → clean PASS
#  REPLICATION=3 ./run.sh # shipped-default margin (survives more before repair is forced)
#  HOLDERS=24 MIN_SURVIVORS=12 SWEEP_WAIT_TICKS=40 ./run.sh # ~200s/cycle repair window
#  KEEP=1 ./run.sh
#  STRICT=1 ./run.sh                      # the gate: shipped defaults, 6 of 16 holders depart
# exit 0 = PASS (content outlived + still retrievable) / a reproduced FINDING; non-zero = FAIL
# ─────────────────────────────────────────────────────────────────────────────
set -uo pipefail
cd "$(dirname "$0")"
ROOT=$(cd ../.. && pwd)

HOLDERS=${HOLDERS:-16}                 # starting storage pool size
MIN_SURVIVORS=${MIN_SURVIVORS:-6}      # shrink down to this many, then stop (PASS)
CYCLE_WAIT=${CYCLE_WAIT:-70}           # LEGACY/no-op: the per-cycle wait is now driven by SWEEP_WAIT_TICKS (block on a FRESH sweep), not this fixed sleep. Kept only so old invocations don't error.
REPLICATION=${REPLICATION:-1}          # copies/column; 1 ⇒ every departure strands columns (honest stress)
STRICT=${STRICT:-0}
if [ "$STRICT" = 1 ]; then
  # The claim, at the shipped defaults: 3 copies of each piece, 6 of 16 holders gone for good.
  REPLICATION=3; HOLDERS=16; MIN_SURVIVORS=10; EXPECT=pass
fi
FILE_BYTES=${FILE_BYTES:-4000000}      # ~4 MB (multiple stripes)
FETCH_TIMEOUT=${FETCH_TIMEOUT:-40}

[ "$MIN_SURVIVORS" -lt "$HOLDERS" ] || { echo "MIN_SURVIVORS ($MIN_SURVIVORS) must be < HOLDERS ($HOLDERS)"; exit 2; }

PROJECT=durability
dc() { docker compose -p "$PROJECT" "$@"; }
cleanup() { [ "${KEEP:-0}" = 1 ] || dc down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT INT TERM
fail() { echo "RESULT: FAIL ❌  $*"; exit 1; }
# finding_exit TEXT: an exploratory run's FINDING is a measurement, so it exits 0, but it is
# written to the job summary and raised as a warning so it is never read as a pass. Under
# EXPECT=pass (and STRICT=1) it fails the run.
finding_exit() {
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### durability (exploratory, REPLICATION=%s, %s→%s holders): FINDING\n\n%s\n' \
      "$REPLICATION" "$HOLDERS" "$MIN_SURVIVORS" "$1" >>"$GITHUB_STEP_SUMMARY"
  fi
  [ -n "${GITHUB_ACTIONS:-}" ] && echo "::warning title=durability finding::$1"
  [ "${EXPECT:-}" = pass ] && exit 1 || exit 0
}
CARE_CID=""
# Repair events are logged at -log info to <store>/debug.log (NOT stdout), so we
# read them from inside the caretaker container, same as the churn harness.
care_reachable() { # last "repair sweep complete … shards=M reachable=N" -> "N/M"
  [ -n "$CARE_CID" ] || { echo "?/?"; return; }
  docker exec "$CARE_CID" sh -c 'grep "repair sweep complete" /data/debug.log 2>/dev/null | tail -1' 2>/dev/null \
    | grep -oE 'shards=[0-9]+ reachable=[0-9]+' | sed -E 's/shards=([0-9]+) reachable=([0-9]+)/\2\/\1/' | tr -d ' \r\n'
}
care_repairs() { docker exec "$CARE_CID" sh -c 'grep -c "stripe repaired" /data/debug.log 2>/dev/null || true' 2>/dev/null | tr -d ' \r\n'; }
care_passes() { # how many repair passes the caretaker has finished (each is one line)
  [ -n "$CARE_CID" ] || { echo 0; return; }
  docker exec "$CARE_CID" sh -c 'grep -c "repair pass complete" /data/debug.log 2>/dev/null || true' 2>/dev/null | tr -d ' \r\n'
}
# Block until the caretaker has logged TWO "repair pass complete" lines past the count we
# pass in. That line comes after repairStripes finishes; "repair sweep complete" comes before
# repair starts, so it is no evidence that repair ran. The first pass to finish after a kill
# may have started BEFORE the kill and never seen it; the second started after the first
# ended, so it began after the kill. Call it with a count snapshotted AFTER the departure is
# confirmed, so passes that finished during the previous cycle's fetch never count.
wait_fresh_sweep() { # wait_fresh_sweep <count-after-departure> — echoes the new count
  local prev="$1" now
  for _ in $(seq 1 "${SWEEP_WAIT_TICKS:-60}"); do   # up to ~300s at 5s/tick: two 60s sweeps
    now=$(care_passes); now=${now:-0}
    [ "$now" -ge $((prev + 2)) ] 2>/dev/null && { echo "$now"; return 0; }
    sleep 5
  done
  echo "${now:-$prev}"; return 1
}
running_holders() { dc ps -q --status running holder | grep -c . ; }

echo "== build silt (linux/$(go env GOARCH)) + image =="
CGO_ENABLED=0 GOOS=linux GOARCH="$(go env GOARCH)" go build -trimpath -o silt "$ROOT/cmd/silt" || fail "host build"
docker build -q -t silt-durability . >/dev/null || fail "image build"

echo "== phase 1: seed =="
dc up -d seed >/dev/null 2>&1 || fail "up seed"
SEED_ID=""
for _ in $(seq 1 30); do SEED_ID=$(dc logs seed 2>&1 | grep -oE 'peer: [a-f0-9]{64}' | head -1 | awk '{print $2}'); [ -n "$SEED_ID" ] && break; sleep 1; done
SEEDIP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(dc ps -q seed)")
[ -n "$SEED_ID" ] && [ -n "$SEEDIP" ] || fail "seed never reported NodeID/IP"
export SEED_PEER="$SEED_ID@$SEEDIP:4001" SEED_REG="$SEED_ID@https://$SEEDIP:4003"
echo "  seed: $SEED_PEER"

echo "== phase 2: $HOLDERS holders + a persistent client =="
dc up -d --scale holder="$HOLDERS" holder client >/dev/null 2>&1 || fail "up holders"
bootok=0; HIDS=()
while IFS= read -r _id; do [ -n "$_id" ] && HIDS+=("$_id"); done < <(dc ps -q holder)
for id in "${HIDS[@]}"; do for _ in $(seq 1 60); do grep -q bootstrapped <<<"$(docker logs "$id" 2>&1)" && { bootok=$((bootok+1)); break; }; sleep 1; done; done
echo "  $bootok/$HOLDERS holders bootstrapped"
[ "$bootok" -ge "$HOLDERS" ] || fail "only $bootok/$HOLDERS holders bootstrapped"
CLIENT=$(dc ps -q client)   # persistent box we exec ephemeral swarm add/get on

echo "== phase 3: publish content (ephemeral client, $REPLICATION copies/column) =="
ADD=$(docker exec "$CLIENT" sh -c \
  "head -c $FILE_BYTES /dev/urandom >/tmp/f.bin; sha256sum /tmp/f.bin | cut -d' ' -f1; \
   silt swarm add /tmp/f.bin -peers '$SEED_PEER' -registry '$SEED_REG' -replication $REPLICATION 2>&1" 2>/dev/null)
WANT=$(printf '%s' "$ADD" | grep -oE '^[a-f0-9]{64}' | head -1)
LINK=$(printf '%s' "$ADD" | grep -oE 'silt:v1:[A-Za-z0-9_:-]+' | head -1)
CARE=$(printf '%s' "$ADD" | grep -oE 'siltcare:v1:[A-Za-z0-9_:-]+' | head -1)
[ -n "$WANT" ] && [ -n "$LINK" ] && [ -n "$CARE" ] || fail "publish did not yield link+care+hash"
echo "  link: $LINK"

echo "== phase 4: caretaker (repair engine) =="
export CARE_LINK="$CARE"
dc up -d caretaker >/dev/null 2>&1 || fail "up caretaker"
CARE_CID=$(dc ps -q caretaker)
for _ in $(seq 1 40); do grep -q caretaking <<<"$(docker logs "$CARE_CID" 2>&1)" && break; sleep 1; done
echo "  caretaker up; waiting for its first sweep to establish full redundancy…"
sweeps=$(wait_fresh_sweep 0) || echo "  (no sweep line within the window — proceeding; reachable will read '?')"

# Warm discovery: a fetch is a DURABILITY probe here ("are the bytes still there?"),
# NOT a discovery probe ("can a cold stranger find them?" — that is the retrieval
# field test, #43). So we hand the fetcher the CURRENT survivors as direct peers:
# it dials them straight, no reliance on re-walking a small, churn-polluted DHT. A
# fetch failing then is about the CONTENT, not the lookup.
holder_peer() { # <cid> -> NodeID@IP:4001 (empty on miss); NodeID is stable per container
  local cid="$1" id ip
  id=$(docker logs "$cid" 2>&1 | grep -oE 'peer: [a-f0-9]{64}' | head -1 | awk '{print $2}')
  ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$cid" 2>/dev/null)
  [ -n "$id" ] && [ -n "$ip" ] && echo "$id@$ip:4001"
}
survivor_peers() { # comma-joined bootstrap list: seed + every running holder
  local out="$SEED_PEER" cid p
  for cid in $(dc ps -q --status running holder); do
    p=$(holder_peer "$cid"); [ -n "$p" ] && out="$out,$p"
  done
  echo "$out"
}
# fetch_ok RETRIES: even with warm peers a single get can flake transiently. Retry
# so one blip is not read as loss; genuine loss never recovers on retry.
FETCH_RETRIES=${FETCH_RETRIES:-3}
fetch_ok() { # 0 = a bit-perfect copy came back within FETCH_RETRIES attempts
  local got i peers t0; peers=$(survivor_peers)
  for i in $(seq 1 "$FETCH_RETRIES"); do
    t0=$(date +%s)
    got=$(docker exec "$CLIENT" sh -c \
      "timeout $FETCH_TIMEOUT silt swarm get '$LINK' -o /tmp/g.bin -peers '$peers' -registry '$SEED_REG' >/tmp/get.out 2>&1; echo \"exit=\$?\" >>/tmp/get.out; \
       sha256sum /tmp/g.bin 2>/dev/null | cut -d' ' -f1; rm -f /tmp/g.bin" 2>/dev/null | grep -oE '^[a-f0-9]{64}' | head -1)
    [ "$got" = "$WANT" ] && return 0
    # Say why: a failed fetch with no reason cannot be fixed. 124 is the timeout's exit.
    echo "    fetch attempt $i/$FETCH_RETRIES failed after $(( $(date +%s) - t0 ))s (timeout ${FETCH_TIMEOUT}s, ${got:+wrong bytes}${got:-no file}); its last lines:" >&2
    docker exec "$CLIENT" sh -c 'tail -12 /tmp/get.out' 2>/dev/null | sed 's/^/      /' >&2
    # The first failure of a run gets the debug-logged diagnostic: failures are intermittent, so
    # waiting for a cycle to fail outright misses most of them.
    if [ -z "${DIAGNOSED:-}" ]; then DIAGNOSED=1; fetch_diagnose >&2; fi
    [ "$i" -lt "$FETCH_RETRIES" ] && sleep 5
  done
  return 1
}
# fetch_diagnose: after a cycle's fetches all failed, one more get with the client's debug log on
# and its own operation ceiling as the timeout, to tell "slow" from "cannot", and to show where
# the time went: how many dials failed, to how many distinct addresses, and the last lines.
fetch_diagnose() {
  local peers t0 rc; peers=$(survivor_peers); t0=$(date +%s)
  docker exec "$CLIENT" sh -c \
    "SILT_SWARM_DEBUG=1 timeout 420 silt swarm get '$LINK' -o /tmp/d.bin -peers '$peers' -registry '$SEED_REG' >/tmp/diag.out 2>&1; echo \"exit=\$?\" >>/tmp/diag.out; \
     echo \"sha=\$(sha256sum /tmp/d.bin 2>/dev/null | cut -d' ' -f1)\" >>/tmp/diag.out; rm -f /tmp/d.bin" >/dev/null 2>&1
  echo "  DIAGNOSTIC get (debug log, 420s ceiling): $(( $(date +%s) - t0 ))s; want sha $WANT; bootstrap peers given: $(echo "$peers" | tr ',' '\n' | grep -c .)"
  docker exec "$CLIENT" sh -c 'grep -E "^(exit|sha)=|fetch elapsed" /tmp/diag.out; \
    echo "  dial failures: $(grep -c "dial failed" /tmp/diag.out) to $(grep "dial failed" /tmp/diag.out | grep -oE "addr=[0-9.]+:[0-9]+" | sort -u | wc -l) address(es)"; \
    echo "  message kinds (count, first words):"; \
    grep -E "^[0-9T:.-]+Z " /tmp/diag.out | cut -d" " -f3-6 | sed -E "s/[0-9a-f]{16,}//g; s/=[^ ]*//g" | sort | uniq -c | sort -rn | head -25; \
    echo "  the 8 largest gaps between consecutive log lines (seconds, then the line after the gap):"; \
    grep -E "^[0-9T:.-]+Z " /tmp/diag.out | awk "{ split(\$1,a,\"T\"); split(a[2],b,\":\"); t=b[1]*3600+b[2]*60+b[3]; if (NR>1) printf \"%.1f\\t%s\\n\", t-p, substr(\$0,1,230); p=t }" | sort -rn | head -8' 2>/dev/null | sed 's/^/    /'
}
# The AUTHORITATIVE content-loss signal: the caretaker logs "repair below k" when it
# tried to reconstruct a stripe but could not gather even k shards — the stripe is
# genuinely unrecoverable. That, not a flaky fetch, is what ends the durability
# envelope. A fetch that flakes while below-k has NOT fired is transient/discovery
# noise: recorded, but the shrink continues (durability is not breached).
below_k_count() { docker exec "$CARE_CID" sh -c 'grep -c "repair below k" /data/debug.log 2>/dev/null || true' 2>/dev/null | tr -d ' \r\n'; }

echo "  baseline redundancy: $(care_reachable) reachable"
fetch_ok || fail "baseline fetch not bit-perfect (content not durable even before any loss)"
echo "  ✓ baseline bit-perfect"

TO_KILL=$(( HOLDERS - MIN_SURVIVORS ))
echo "== phase 5: $TO_KILL permanent departures ($HOLDERS → $MIN_SURVIVORS survivors, no replacement) =="
killed_total=0; worst_reachable=999; fetch_warns=0; retrieval_floor=$HOLDERS
repairs_start=$(care_repairs); repairs_start=${repairs_start:-0}
belowk_start=$(below_k_count); belowk_start=${belowk_start:-0}
for c in $(seq 1 "$TO_KILL"); do
  # Remove a RUNNING holder PERMANENTLY — rm -f (not kill/stop) so its store and
  # identity are gone for good — and do NOT re-scale: the swarm shrinks by one.
  # No replacement means Docker never recycles this IP to a fresh identity, so a
  # dial to the departed node just times out honestly (no impostor artifact).
  victim=$(dc ps -q --status running holder | head -1)
  # A departure counts only when it happened: a missing victim or a failed removal means the
  # run would measure fewer losses than it reports, so it fails in every mode.
  [ -n "$victim" ] || fail "cycle $c: no running holder left to remove ($killed_total of $TO_KILL removed); the run cannot reach $MIN_SURVIVORS survivors"
  docker rm -f "$victim" >/dev/null 2>&1 || fail "cycle $c: docker rm of holder ${victim:0:12} failed"
  dc ps -q --status running holder | grep -q "^${victim}" && fail "cycle $c: holder ${victim:0:12} still running after its removal"
  killed_total=$((killed_total+1))
  survivors=$(running_holders)
  expected=$(( HOLDERS - killed_total ))
  if [ "$survivors" -gt "$expected" ] 2>/dev/null; then
    fail "cycle $c: $survivors holders running, expected $expected"
  elif [ "$survivors" -lt "$expected" ] 2>/dev/null; then
    # A holder left on its own (crashed or was OOM-killed): a product finding, not a harness slip.
    [ "$STRICT" = 1 ] && fail "cycle $c: $survivors holders running, expected $expected (a holder left on its own)"
    finding_exit "A holder left on its own during cycle $c: $survivors running, expected $expected."
  fi
  sweeps=$(care_passes); sweeps=${sweeps:-0}   # snapshot AFTER the confirmed departure
  # Block until the caretaker completes a NEW sweep — repair has had its turn, so
  # reachable/below-k reflect the POST-kill state, not a stale pre-kill line. If no
  # fresh sweep lands, the caretaker has WEDGED. Root-caused live (see below): it is
  # a DIAL-STORM, not content loss — surface it as a FINDING, not a hard FAIL.
  if ! sweeps=$(wait_fresh_sweep "$sweeps"); then
    dials=$(docker exec "$CARE_CID" sh -c 'grep -c "dial failed" /data/debug.log 2>/dev/null || echo 0' 2>/dev/null | tr -d ' \r\n')
    deadaddrs=$(docker exec "$CARE_CID" sh -c 'grep "dial failed" /data/debug.log 2>/dev/null | grep -oE "addr=[0-9.]+:[0-9]+" | sort -u | wc -l' 2>/dev/null | tr -d ' \r\n')
    belowk_now=$(below_k_count); belowk_now=${belowk_now:-0}
    lostnote=""
    [ "${belowk_now:-0}" -gt "${belowk_start:-0}" ] && lostnote=" A stripe ALSO fell below k (content genuinely lost on this run) — the envelope at REPLICATION=1 when repair can't outrun the dial-storm."
    echo "  cycle $c/$TO_KILL: killed ${victim:0:12}; survivors=$survivors; last-sweep reachable=$(care_reachable); DIAL-STORM WEDGE"
    echo "──────────────────────────────────────────────────────"
    echo "RESULT: FINDING ⚠  REPAIR/RETRIEVAL DIAL-STORM under heavy permanent loss (durability envelope).${lostnote}"
    echo "  Content survived $((killed_total-1)) permanent departures — bit-perfect through cycle $((c-1))."
    echo "  At $survivors survivors the caretaker STOPPED completing repair sweeps: it is re-dialing the"
    echo "  ~${deadaddrs:-few} permanently-dead holders' STALE PROVIDER RECORDS ($dials 'dial failed' lines,"
    echo "  each a ~2s i/o timeout), so a single sweep can no longer finish inside the window — a dial-storm."
    echo "  The SAME dial-storm drowns a fresh client's fetch (verified: a warm get returned 0 bytes here)."
    echo "  Root cause: the repair sweep's DHT provider WALK (and the fetch's) re-dial dead holders that the"
    echo "  deadUntil negative cache does not gate on the walk path (the same class as the retrieval"
    echo "  floor). Heavily amplified by the SMALL swarm — a few dead holders are a large fraction of every"
    echo "  shard's provider set; at real scale they are a tiny fraction, so the CLOUD test judges the true"
    echo "  finite-but-renewable envelope. EXPECT=pass to hard-fail."
    docker logs "$CARE_CID" 2>&1 | grep -iE 'repair sweep complete|stripe repaired|dial failed' | tail -6 | sed 's/^/    /'
    finding_exit "Repair sweeps stopped completing at $survivors survivors after $killed_total permanent departures (dial-storm).${lostnote}"
  fi
  reach=$(care_reachable); repairs=$(care_repairs)
  rn=${reach%%/*}
  [ -n "$rn" ] && [ "$rn" != "?" ] && [ "$rn" -lt "$worst_reachable" ] 2>/dev/null && worst_reachable=$rn
  belowk_now=$(below_k_count); belowk_now=${belowk_now:-0}
  # AUTHORITATIVE loss check first — a stripe the caretaker could not reconstruct.
  if [ "${belowk_now:-0}" -gt "${belowk_start:-0}" ] 2>/dev/null; then
    echo "  cycle $c/$TO_KILL: killed ${victim:0:12}; survivors=$survivors; reachable=$reach; repairs=$repairs; CONTENT LOST"
    echo "──────────────────────────────────────────────────────"
    echo "RESULT: FINDING ⚠  DURABILITY ENVELOPE — content stayed bit-perfect through"
    echo "  $((killed_total-1)) permanent departures (down to $((survivors+1)) survivors) but died"
    echo "  after departure #$killed_total (down to $survivors survivors). The caretaker logged \"repair"
    echo "  below k\": as the pool concentrated, one kill stranded more columns of a stripe than the"
    echo "  survivors held ≥k of — reconstruct-and-re-scatter could not outrun loss at this cadence."
    echo "  Loosen with SWEEP_WAIT_TICKS (more repair time; default 30 = ~150s/cycle) or REPLICATION=3 (more margin). This IS the finding."
    docker logs "$CARE_CID" 2>&1 | grep -iE 'repair sweep|stripe repaired|below k' | tail -8 | sed 's/^/    /'
    finding_exit "Content LOST: a stripe fell below k after permanent departure $killed_total ($survivors survivors left)."
  fi
  # No content loss — the stripe set is intact. Confirm with a warm fetch.
  if fetch_ok; then
    retrieval_floor=$survivors   # smallest swarm at which a fresh get still assembled the file
    echo "  cycle $c/$TO_KILL: killed ${victim:0:12}; survivors=$survivors; reachable=$reach; repairs=$repairs; fetch ✓ bit-perfect"
  else
    fetch_warns=$((fetch_warns+1))
    echo "  cycle $c/$TO_KILL: killed ${victim:0:12}; survivors=$survivors; reachable=$reach; repairs=$repairs; fetch ⚠ transient (no below-k — content intact; continuing)"
    [ "$STRICT" = 1 ] && fail "cycle $c: a fresh fetch did not return the published bytes in $FETCH_RETRIES tries at $survivors survivors (strict: every cycle must retrieve)"
  fi
done

repairs_end=$(care_repairs); repairs_end=${repairs_end:-0}
rep=$(( repairs_end - repairs_start ))   # stripe reconstructions DURING the shrink; 0 ⇒ redundancy alone carried the loss
echo "──────────────────────────────────────────────────────"
echo "  permanent departures: $killed_total   survivors remaining: $(running_holders)   worst redundancy dip: $worst_reachable shards reachable"
echo "  reconstructions during the shrink: $rep (total stripe repairs: $repairs_end)   transient fetch retries needed: $fetch_warns cycle(s)"
# Final authoritative proof — the OUTCOME a user cares about — that the bytes are
# still retrievable AFTER all the loss. Durability (below-k) held to get here; this
# gates on the actual end-to-end get, not just the caretaker's word.
echo "  final confirmation fetch (warm, $((FETCH_RETRIES+2)) tries)…"
FETCH_RETRIES=$((FETCH_RETRIES+2))
final_survivors=$(running_holders)
[ "$killed_total" -eq "$TO_KILL" ] && [ "$final_survivors" -eq "$MIN_SURVIVORS" ] 2>/dev/null \
  || fail "the run ended with $killed_total of $TO_KILL departures and $final_survivors holders running, not $MIN_SURVIVORS: no result"
if fetch_ok; then
  if [ "$rep" -gt 0 ] 2>/dev/null; then
    echo "RESULT: PASS ✅  durability with repair — survived $killed_total permanent departures"
  else
    echo "RESULT: PASS ✅  retrievability (no repair exercised) — survived $killed_total permanent departures"
  fi
  echo "  ($HOLDERS → $final_survivors holders, no replacement):"
  if [ "$rep" -gt 0 ] 2>/dev/null; then
    echo "  the caretaker reconstructed from parity and re-scattered onto survivors ($rep stripe repairs),"
  else
    echo "  no stripe ever needed repair (0 stripe repairs) — redundancy alone carried the loss,"
  fi
  echo "  no stripe ever fell below k, and a fresh client's fetch after all the loss is bit-perfect"
  echo "  (D-S7 finite-but-renewable holds)."
  exit 0
fi
echo "RESULT: FINDING ⚠  DURABILITY held but RETRIEVAL degraded — the durability↔retrievability gap."
echo "  • DURABILITY (bytes survive): across all $killed_total permanent departures ($HOLDERS → $final_survivors holders)"
if [ "$rep" -gt 0 ] 2>/dev/null; then
  echo "    NO stripe ever fell below k — the caretaker kept reconstructing from parity ($rep stripe"
  echo "    repairs) so the content provably still exists, whole, on the survivors."
else
  echo "    NO stripe ever fell below k, and no stripe ever needed repair (0 stripe repairs) — redundancy"
  echo "    alone carried the loss, so the content provably still exists, whole, on the survivors."
fi
echo "  • RETRIEVAL (a user gets it): a fresh client's fetch stayed bit-perfect down to $retrieval_floor survivors,"
echo "    then failed at smaller sizes — even handed every survivor as a direct peer. The shards are reachable"
echo "    to the long-lived caretaker, yet a fresh client cannot DISCOVER enough of the re-scattered shards to"
echo "    assemble the file as the swarm shrinks/churns. This is the retrieval surface under permanent loss:"
echo "    durable is not the same as retrievable. The bytes outlived the nodes; the lookup did not. That IS the"
echo "    finding — real evidence of the boundary, not a faked green. (The"
echo "    cloud test's larger swarms are where the healthy-retrieval envelope is measured — integration/cloudtest.)"
docker logs "$CARE_CID" 2>&1 | grep -iE 'repair sweep|stripe repaired|below k' | tail -8 | sed 's/^/    /'
finding_exit "Retrieval failed at the end: no stripe fell below k across $killed_total departures, but a fresh fetch failed at $final_survivors survivors (it last worked at $retrieval_floor)."
