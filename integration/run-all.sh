#!/usr/bin/env bash
# integration/run-all.sh — run the local Docker suites and report.
#
# Runs the local Docker suites one at a time (each assumes exclusive use of its
# topology), captures each one's real RESULT + duration, and writes a shareable
# consolidated report.md alongside a terminal summary. Exit 0 iff every suite
# asked for finished with PASS or FINDING. A FAIL, a TIMEOUT or a suite with no
# run.sh exits 1: a suite that did not finish has shown nothing.
#
# Usage:
#  ./integration/run-all.sh                               the default suites
#  FULL=1 ./integration/run-all.sh                        + floor, soak, durability, retrieval, upgrade
#  SUITES="consensus bond nat" ./integration/run-all.sh   an explicit subset
#  FULL=1 SOAK_DURATION=120 ./integration/run-all.sh      a shorter soak
#
# Each suite still stands alone (./integration/<name>/run.sh); this only
# orchestrates them and rolls up the result. See integration/README.md.
set -uo pipefail
cd "$(dirname "$0")"
HERE="$(pwd)"
# shellcheck source=/dev/null
. "$HERE/lib.sh"

OUT="${OUT:-$HERE/.run-all}"
REPORT="$OUT/report.md"
mkdir -p "$OUT"

# ── suite catalog: name | tier | per-suite timeout(s) | what it checks ──
# tier: gate = run by default; slow = opt-in via FULL=1.
SUITES_CATALOG=(
  "consensus|gate|600|Objective bond-weighted commit admission: a sub-quorum partition commits nothing, stalls, and catches up to the majority history on heal"
  "bond|gate|180|Bond cost: a real plot is on disk and a peer verifies it, a bond below the floor refuses to start, a proposer outside the launch set is refused"
  "redteam|gate|480|Accountability: equivocator slashed in a committed block, forged block rejected, a proposer outside the launch set refused"
  "sybil|gate|600|No quiet capture: a young objective network commits with the honest anchors and refuses to advance for a bonded Sybil set without them"
  "retention|gate|900|Standing has to be re-proven: an identity that stops re-proving is evicted from the committed bonded set within the re-challenge TTL, while the identities that keep re-proving keep their standing, and it re-earns standing only when a fresh registration commits"
  "takedown|gate|180|Per-operator, existence-checked, reversible takedown"
  "privacy|gate|360|Publisher unlinkability: the default chain refuses a durable file→publisher link (refuse-to-surveil), the private path works, token-quorum authorizes without identity"
  "client|gate|300|Web-UI path: publish→list→fetch bit-perfect over the daemon's HTTP API, and the local-security guard holds (no-token/wrong-token→401, DNS-rebinding/cross-origin→403)"
  "nat|gate|180|Cross-NAT publish→fetch bit-perfect via the relay"
  "audit|gate|240|A node that advertises data it does not hold fails the audit and is slashed; after a holder's files are deleted the file still fetches bit-perfect"
  "economy|gate|180|Blind-signed, publisher-unlinkable publish credits over the wire; earning per byte served in the in-process simulator"
  "churn|gate|540|Repair-under-churn: kill holders, caretaker reconstructs from parity + re-scatters, bit-perfect"
  "floor|slow|900|A validator on the declared floor spec (one core, 2 GiB, 10 GiB): validates and converges under a kernel-enforced memory ceiling with no swap (honest load AT DEPTH — the same ceiling under adversarial input is measured on pinned seats in redteam and sybil), sheds heavy bond proofs below the retention horizon, and restarts from the pruned store. A SECOND box on the same spec validates by proof instead of by replica: it reaches a verdict over real witnesses at distinct committed heights while holding no tree, and its no-provider control stalls without ever accepting"
  "chaos|gate|300|Crash-recovery: SIGKILL every holder, restart, holders re-announce, cold-fetch bit-perfect (WAVES=2 probes a seed-crash discoverability gap)"
  "soak|slow|700|Sustained load + gentle churn: bit-perfect throughout, no crash-loop, bounded memory"
  "durability|slow|1800|Durability under permanent loss: shrink the swarm, caretaker reconstructs+re-scatters, content outlives the nodes (surfaces the durability↔retrievability boundary)"
  "retrieval|slow|900|Retrieval/discoverability at scale + identity churn: cold-fetch success rate against a minimum"
  "upgrade|slow|600|Binary upgrade on a persisted store: from commit e7410b53 (V1_REF picks another), HEAD reloads the chain at V1's head with content bit-perfect, or refuses a chain it cannot read and keeps its bytes"
)

# Resolve the list of suites to run.
declare -a RUN
if [ -n "${SUITES:-}" ]; then
  for s in $SUITES; do RUN+=("$s"); done
else
  for row in "${SUITES_CATALOG[@]}"; do
    IFS='|' read -r name tier _ _ <<<"$row"
    { [ "$tier" = gate ] || [ "${FULL:-0}" = 1 ]; } && RUN+=("$name")
  done
fi

catalog_field() { # catalog_field <name> <1=tier|2=timeout|3=claim>
  local name="$1" idx="$2" row
  for row in "${SUITES_CATALOG[@]}"; do
    IFS='|' read -r n tier to claim <<<"$row"
    if [ "$n" = "$name" ]; then
      case "$idx" in 1) echo "$tier" ;; 2) echo "$to" ;; 3) echo "$claim" ;; esac
      return
    fi
  done
}

# ── prereqs ────────────────────────────────────────────────────────────────
ft_require docker go awk grep || exit 1
ft_docker_up || { echo "docker is not running (start Docker / colima first)"; exit 1; }

echo "silt field-test suite — running ${#RUN[@]} suite(s): ${RUN[*]}"
echo "reports → $OUT"
echo

# ── report header ──────────────────────────────────────────────────────────
{
  echo "# silt field-test report"
  echo
  echo "_Local Docker suites, one topology each, asserting real daemon/disk/socket behavior._"
  echo
  echo "| suite | status | time | what it checks |"
  echo "|---|---|---|---|"
} >"$REPORT"

# ── run each suite ─────────────────────────────────────────────────────────
declare -a NAMES STATUSES
overall=0
for name in "${RUN[@]}"; do
  dir="$HERE/$name"
  claim="$(catalog_field "$name" 3)"; [ -n "$claim" ] || claim="(uncataloged suite)"
  timeout_s="$(catalog_field "$name" 2)"; [ -n "$timeout_s" ] || timeout_s=600
  # soak's wall-time is DURATION + build + topology-up + baseline + teardown, so a
  # fixed cap under-counts it (the blind run timed it out at 400s → false FAIL).
  # Derive the cap from the effective duration so raising SOAK_DURATION never
  # self-times-out.
  if [ "$name" = soak ]; then
    want=$(( ${SOAK_DURATION:-360} + 300 ))
    [ "$timeout_s" -lt "$want" ] && timeout_s="$want"
  fi
  # churn (H1, blind field test 2026-08-12): its wall-time is dominated by the waits it
  # is DESIGNED to do — STEADY_WAIT baseline sweep + phase-3b forced-repair + WAVES ×
  # several kills each waiting up to STEP_WAIT for a repair sweep — plus build + up. The
  # fixed cap under-counted it (the blind run TIMED OUT at 9m09s mid-wave-1, masking
  # churn's real verdict). Derive it from churn's own knobs so cranked runs scale their
  # cap too. This is a CEILING to catch a true hang, not the expected runtime.
  if [ "$name" = churn ]; then
    want=$(( ${STEADY_WAIT:-75} + ${STEP_WAIT:-120} + ${WAVES:-2} * 4 * ${STEP_WAIT:-120} + 360 ))
    [ "$timeout_s" -lt "$want" ] && timeout_s="$want"
  fi
  log="$OUT/$name.log"

  if [ ! -x "$dir/run.sh" ]; then
    printf '  %-11s %sSKIP%s  (no run.sh)\n' "$name" "$C_YELLOW" "$C_RESET"
    echo "| $name | SKIP | — | no run.sh |" >>"$REPORT"
    NAMES+=("$name"); STATUSES+=("SKIP"); overall=1; continue
  fi

  # Slow suites take an env knob; pass it through if the caller set one.
  extra=()
  [ "$name" = soak ] && [ -n "${SOAK_DURATION:-}" ] && extra+=("DURATION=$SOAK_DURATION")
  if [ "$name" = churn ]; then
    [ -n "${WAVES:-}" ]     && extra+=("WAVES=$WAVES")
    [ -n "${STEP_WAIT:-}" ] && extra+=("STEP_WAIT=$STEP_WAIT")
    [ -n "${HOLDERS:-}" ]   && extra+=("HOLDERS=$HOLDERS")
  fi

  printf '  %-11s running…' "$name"
  t0=$(date +%s)
  # SIGTERM (not SIGKILL) on timeout so the suite's `trap … docker compose down -v`
  # can tear its topology down; --kill-after is the hard backstop. A leaked topology
  # would poison the next suite (they share one host).
  ( cd "$dir" && timeout --signal=TERM --kill-after=20s "$timeout_s" env ${extra[@]+"${extra[@]}"} ./run.sh ) >"$log" 2>&1
  rc=$?
  t1=$(date +%s); dur=$((t1 - t0))

  line="$(ft_result_line "$log")"
  status="$(ft_classify "$rc" "$line")"
  [ "$rc" -eq 124 ] && line="${line:-timed out after $(ft_human_time "$timeout_s")}"
  col="$(ft_status_color "$status")"
  printf '\r  %-11s %s%-7s%s %s\n' "$name" "$col" "$status" "$C_RESET" "$C_DIM$(ft_human_time "$dur")$C_RESET"

  # Surface the raw exit code on any non-zero run so a "0-exit-no-verdict" or a
  # timeout (rc=124) is visible in the report, not hidden behind the status word.
  status_cell="$status"; [ "$rc" -ne 0 ] && status_cell="$status (rc=$rc)"
  echo "| $name | $status_cell | $(ft_human_time "$dur") | $claim |" >>"$REPORT"
  NAMES+=("$name"); STATUSES+=("$status")
  case "$status" in FAIL|TIMEOUT) overall=1 ;; esac
done

# ── roll-up ────────────────────────────────────────────────────────────────
pass=0; finding=0; fail=0; timeout=0; skip=0
for st in "${STATUSES[@]}"; do
  case "$st" in
    PASS) pass=$((pass + 1));; FINDING) finding=$((finding + 1));;
    FAIL) fail=$((fail + 1));; TIMEOUT) timeout=$((timeout + 1));; SKIP) skip=$((skip + 1));;
  esac
done

{
  echo
  echo "**$pass pass · $finding finding · $fail fail · $timeout timeout · $skip skip** — per-suite logs in \`$(basename "$OUT")/\`."
  echo
  echo "Status legend: **PASS** = green gate · **FINDING** = a measured shortfall"
  echo "or an open defect, not a pass · **FAIL** = a real regression to investigate ·"
  echo "**TIMEOUT** = the per-suite limit was hit, so the suite gave no verdict. Re-run"
  echo "it alone, or raise its limit · **SKIP** = no such suite."
} >>"$REPORT"

echo
echo "──────────────────────────────────────────────────────"
printf 'summary: %s%d pass%s · %s%d finding%s · %s%d fail%s · %s%d timeout%s · %d skip\n' \
  "$C_GREEN" "$pass" "$C_RESET" "$C_YELLOW" "$finding" "$C_RESET" "$C_RED" "$fail" "$C_RESET" \
  "$C_MAGENTA" "$timeout" "$C_RESET" "$skip"
echo "report:  $REPORT"
if [ "$overall" -ne 0 ]; then
  echo "${C_RED}NOT GREEN${C_RESET}: $fail failed, $timeout timed out, $skip not found"
else
  echo "${C_GREEN}OK${C_RESET}: no failing suites"
fi
exit "$overall"
