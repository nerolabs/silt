#!/usr/bin/env bash
# Byzantine red-team field test (validator accountability), fully
# automated on one host in real containers over real TCP. It proves an honest
# silt validator holds three concrete, wire-reachable accountability properties
# against the repo's own ADVERSARY harness flags:
#
#  1. EQUIVOCATION — a double-signing launch anchor is CAUGHT and SLASHED, and the
#     slash proof rides a COMMITTED block (the replicated eviction, F2).
#  2. FORGED BLOCK — a block with a forged proposer sig is REJECTED pre-attest.
#  3. LOW-BOND — a proposer outside the launch set is REFUSED ("not a launch anchor").
#
# Every topology is objective with launch anchors: the launch design. Reputation
# mode is removed, and with it the old drill that drove forks in at quorum 1; the
# in-process placement gates are core/node/adversary_era_mint_test.go.
#
# Plus a POSITIVE CONTROL: two honest validators still commit a normal block,
# so a rejection is a real defence, not a dead/quorum-broken swarm.
#
# And a fourth property, measured on the same drills: THE FLOOR BOX HOLDS UNDER
# ADVERSARIAL INPUT. Two honest seats — isl-a, an island anchor that takes in the
# double-signed forks and commits the slash, and h3, the target the crafted
# proposals are aimed at — are cgroup-pinned to the declared floor spec: one
# core, 2 GiB, no swap. Each reports `memory.peak`, the cgroup's own high-water
# mark, against that ceiling.
#
# THE MEASUREMENT IS ONLY EVIDENCE IF TWO THINGS HOLD, and both are asserted:
#  • the kernel really enforced the spec (ft_spec_binds reads memory.max,
#    memory.swap.max and nproc from INSIDE the seat, before any number from it
#    is believed) — otherwise the peak is a measurement of an ordinary box; and
#  • the attack actually LANDED on that seat — otherwise a small peak is a box
#    that sat idle. The drills above are what prove the attack landed, so the
#    ceiling verdict is credited only when the drill on that seat passed.
# A peak read from a seat whose drill failed is printed and explicitly NOT
# credited, because the two readings are not interchangeable.
#
# If a pinned seat is OOM-killed, that is the FINDING and not a tuning problem:
# an unbounded system on a small box is unsafe rather than slow, so the suite
# reports the kill rather than raising a limit around it.
#
# Every assertion keys off a REAL log line the daemon prints (confirmed against
# cmd/silt/daemon.go and the in-process analogs e2e/equivocation_test.go +
# e2e/proposal_reject_test.go) — no invented strings.
#
# Usage:./run.sh # build, run all scenarios, tear down; exit 0 = PASS
#  KEEP=1 ./run.sh # leave the topology up afterward to poke at
set -uo pipefail
cd "$(dirname "$0")"
ROOT=$(cd ../.. && pwd)

# shellcheck source=../lib.sh
. "$ROOT/integration/lib.sh"

# The declared floor spec, and it is the spec the compose file pins isl-a and
# h3 to. The env knobs exist to probe a TIGHTER box, never to quietly loosen a
# failing run: the guard below compares what the kernel reports against what was
# asked for, so a loosened value shows up in the report rather than hiding in it.
FLOOR_CPUS=${FLOOR_CPUS:-1}
FLOOR_MEM=${FLOOR_MEM:-2g}

PROJECT=redteam
dc() { docker compose -p "$PROJECT" "$@"; }
cleanup() {
  [ "${KEEP:-0}" = 1 ] && return 0
  dc --profile island --profile propose down -v >/dev/null 2>&1 || true
  ft_sweep "$PROJECT"
  rm -f "$(dirname "$0")/silt" "${SLASH_SEEN:-}" "${SLASH_NARRATED:-}" "${SLASH_HEADS:-}"
}
# EXIT alone is not enough. The run-all driver kills a suite that overruns its
# cap with SIGTERM precisely so this trap can tear the topology down, and a
# suite that leaves containers up makes the NEXT suite's preflight refuse — or,
# worse, makes it measure a box that is still holding another suite's memory.
trap cleanup EXIT INT TERM

# Wait until a container's stdout (docker compose logs) contains a pattern.
# The adversary/slash/reject lines are printed to STDOUT by the daemon
# (fmt.Printf in cmd/silt/daemon.go), so we grep the compose logs, not debug.log.
# The timeout is a DEADLINE, not an iteration count. `docker compose logs` costs real
# time and its cost grows with the log, so a loop of N sleep-1 iterations takes far
# longer than N seconds on a loaded host — which is how this suite blew a 300 s cap
# while every individual wait looked small enough to fit inside it. Reading the clock
# makes the numbers above mean what they say.
wait_log() { # svc pattern timeout_s
  local svc=$1 pat=$2 t=${3:-60} deadline
  deadline=$(( $(date +%s) + t ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    dc logs "$svc" 2>&1 | grep -qE "$pat" && return 0
    sleep 1
  done
  return 1
}

PASS=1
fail() { echo "  FAIL: $*"; PASS=0; }

# Per-drill verdicts, kept apart from the suite-wide PASS because the floor-spec
# ceiling report below credits a seat's peak only if the attack on THAT seat
# landed. A peak from a seat nothing reached is not evidence about the ceiling.
EQUIV_OK=0      # the slash of the double-signer is committed on isl-a
PROPOSE_OK=0    # h3 refused both crafted proposals and committed neither

# THE WHOLE RUN'S SLASH SET (item 9's distinctive clause). "The equivocator was
# slashed" is one assertion per attack, and every attack in this suite can pass
# it while an honest seat is being slashed beside it — the complement is a claim
# about the SET, so the set has to be collected across every seat that ever held
# a chain, and collected BEFORE each seat is torn down.
#
# It is read from COMMITTED STATE (`silt chain-status`), not from the daemon's
# `chain: slashed equivocator` narration the positive assertion uses. Those two
# surfaces answer different questions — what a node DECIDED versus what the
# history COMMITTED — and the gap between them is exactly where an honest slash
# would hide.
SLASH_SEEN="$(mktemp)"                  # committed: one "<svc> <id>" per line
SLASH_NARRATED="$(mktemp)"              # narrated:  one "<svc> <id>" per line
SLASH_HEADS="$(mktemp)"                 # one "<svc> <head-height|none>" per line
SLASH_READS=0                           # seats whose committed set was read at all

# seat_head: the seat's committed head height, or "none" when it has no chain.
# It is collected beside the slash set because the two together are what make an
# EMPTY committed set readable: a seat that never committed a block cannot
# possibly carry a slash, and calling that a dropped slash would be a verdict
# naming the wrong cause.
seat_head() { # seat_head <chain-status output>
  if printf '%s' "$1" | grep -qE 'head height: +[0-9]+'; then
    printf '%s' "$1" | grep -oE 'head height: +[0-9]+' | grep -oE '[0-9]+' | head -1
  else
    printf 'none'
  fi
}

collect_slash_set() { # collect_slash_set <svc>...
  local svc out
  for svc in "$@"; do
    out="$(dc exec -T "$svc" silt chain-status -store /data 2>/dev/null || true)"
    # A seat with no chain yet prints the no-chain line and no `slashed:` line.
    # That is a legitimate reading of an empty set ONLY if the command ran; a
    # seat we could not reach contributes nothing and must not be counted as one
    # that reported clean.
    printf '%s' "$out" | grep -qE 'slashed:[[:space:]]+[0-9]+|no chain yet' || continue
    SLASH_READS=$(( SLASH_READS + 1 ))
    printf '%s %s\n' "$svc" "$(seat_head "$out")" >> "$SLASH_HEADS"
    printf '%s' "$out" | grep -oE 'slashed-id:[[:space:]]+[0-9a-f]{64}' \
      | grep -oE '[0-9a-f]{64}' | while read -r id; do printf '%s %s\n' "$svc" "$id"; done >> "$SLASH_SEEN"
    # The NARRATED set from the same seat: every identity this daemon ever
    # decided to slash, committed or not. This is the surface item 9's clause
    # can always be asserted over — a node that slashes an honest peer has
    # violated it whether or not the proof ever reached a block.
    dc logs "$svc" 2>&1 | grep -oE 'chain: slashed equivocator [0-9a-f]{64}' \
      | grep -oE '[0-9a-f]{64}' | while read -r id; do printf '%s %s\n' "$svc" "$id"; done >> "$SLASH_NARRATED"
  done
}

# wait_slash_committed: give the ON-CHAIN half of the slash a bounded chance to
# land before the set is read. Detection queues the proof (core/node pendingSlashes);
# it reaches committed state only when a holder of that queued proof gets a block
# COMMITTED carrying it, which is at least one consensus round later. Reading the
# set the instant the detection line appears measures the queue, not the chain.
#
# IT ALSO RECORDS WHETHER THE CHAIN MOVED AT ALL during the wait, because that is
# what makes the eventual verdict decisive instead of ambiguous. An absent slash
# means one of two very different things, and only the head tells them apart:
#   - the head never advanced   → no block existed to carry it. The drill never
#                                 gave the on-chain half a chance: a premise
#                                 failure, and the finding is about the topology.
#   - the head DID advance      → a block committed after the detection and did
#                                 not carry the queued proof. The finding is
#                                 about the product.
SLASH_HEAD_MOVED=no
wait_slash_committed() { # svc culprit-id timeout_s
  local svc=$1 want=$2 t=${3:-90} deadline out h0 h
  h0="$(seat_head "$(dc exec -T "$svc" silt chain-status -store /data 2>/dev/null || true)")"
  deadline=$(( $(date +%s) + t ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    out="$(dc exec -T "$svc" silt chain-status -store /data 2>/dev/null || true)"
    h="$(seat_head "$out")"
    [ "$h" != "$h0" ] && [ "$h" != none ] && SLASH_HEAD_MOVED=yes
    printf '%s' "$out" | grep -q "$want" && { SLASH_HEAD_MOVED=yes; return 0; }
    sleep 3
  done
  echo "  (the on-chain slash did not land within ${t}s on ${svc}; head ${h0} → ${h:-?}, advanced=${SLASH_HEAD_MOVED})"
  return 1
}
SPEC_ISL=UNREAD; SPEC_H3=UNREAD    # did the floor spec bind on that seat
PEAK_ISL=""; PEAK_H3=""            # memory.peak, read before the seat is removed
OOM_ISL=unknown; OOM_H3=unknown

ft_require docker go awk || exit 2
ft_docker_up || { echo "FAIL: no reachable docker daemon"; exit 2; }

# This suite now measures a memory ceiling, so a dirty box is not noise — it is
# the measurement. Anything else holding memory on this host shows up as a
# pinned seat's headroom.
ft_preflight "$PROJECT" || exit 2

echo "== build the silt binary on the host (linux/$(go env GOARCH)) and the image =="
( cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$(go env GOARCH)" go build -trimpath -o integration/redteam/silt ./cmd/silt ) \
  || { echo "FAIL: host build"; exit 1; }
docker build -q -t silt-redteam . >/dev/null || { echo "FAIL: image build"; exit 1; }

# Learn every deterministic NodeID up front by running `silt id` INSIDE a
# container (the binary is linux/$GOARCH, so it can't run on a macOS host).
sid() { docker run --rm silt-redteam silt id -id-seed "$1" | tr -d '\r\n'; }
echo "== learn deterministic NodeIDs (silt id, in-container) =="
export ID_H1=$(sid 1)
export ID_H2=$(sid 2)
export ID_H3=$(sid 8001)
export ID_GOODPROP=$(sid 8006)
export ID_FORGER=$(sid 8002)
export ID_LOWBOND=$(sid 8004)
export ID_ISL_A=$(sid 6101)
export ID_ISL_B=$(sid 6102)
export ID_ISL_C=$(sid 6103)
export ID_ISL_D=$(sid 6104)
for v in ID_H1 ID_H2 ID_H3 ID_GOODPROP ID_FORGER ID_LOWBOND ID_ISL_A ID_ISL_B ID_ISL_C ID_ISL_D; do
  [ -n "${!v}" ] || { echo "FAIL: could not derive $v"; exit 1; }
  printf "  %-11s %s\n" "$v" "${!v}"
done

# ─────────────────────────────────────────────────────────────────────────────
echo ""
echo "########## POSITIVE CONTROL — two honest validators commit a block ##########"
# H1+H2, the two launch anchors, commit a normal publish through consensus.
dc up -d h1 h2
wait_log h1 'registry:' 40 || { fail "h1 never served the registry"; }
wait_log h1 'peer: [0-9a-f]{64}' 20; wait_log h2 'peer: [0-9a-f]{64}' 20
# A real condition, not a fixed sleep: the anchors' chain is live once it commits a block.
echo "  waiting for the anchors' first committed block…"
wait_log h1 'chain: committed block [1-9]' 120 || fail "the launch anchors committed no block in 120s"
# Publish a small file from inside h1 (it holds the registry) and expect a commit.
REG="$ID_H1@https://10.110.0.11:4003"
PEERS="$ID_H1@10.110.0.11:4001"
dc exec -T h1 sh -c "head -c 65536 /dev/urandom > /tmp/f.bin; silt swarm add /tmp/f.bin -peers '$PEERS' -registry '$REG'" >/tmp/rt_add.txt 2>&1
LINK=$(grep -oE 'silt:v1:[A-Za-z0-9_:-]+' /tmp/rt_add.txt | head -1)
echo "  publish link: ${LINK:-<none>}"
# The publish's own block, not a housekeeping one: a committed block that carries an entry.
[ -n "$LINK" ] || fail "the positive-control publish returned no link"
if wait_log h1 'chain: committed block [1-9][0-9]* \([1-9][0-9]* entries' 30 && wait_log h2 'chain: committed block [1-9][0-9]* \([1-9][0-9]* entries' 30; then
  echo "  POSITIVE CONTROL: PASS — H1 & H2 both committed a real block through consensus"
  dc logs h1 2>&1 | grep -oE 'chain: committed block [0-9]+ \([1-9][0-9]* entries[^)]*\)' | tail -1 | sed 's/^/    h1: /'
  dc logs h2 2>&1 | grep -oE 'chain: committed block [0-9]+ \([1-9][0-9]* entries[^)]*\)' | tail -1 | sed 's/^/    h2: /'
else
  fail "honest quorum did NOT commit a normal block — quorum is not healthy, later rejections are meaningless"
  dc logs h1 2>&1 | tail -15 | sed 's/^/    h1: /'
fi

# ─────────────────────────────────────────────────────────────────────────────
echo ""
echo "########## SCENARIO 1 — EQUIVOCATION, on an objective island ##########"
# Four objective launch anchors, one of them (isl-b) the built-in objective equivocator.
# An honest anchor detects the double-sign and queues the proof, and the next committed
# block carries it: the replicated eviction (F2). The commit is ASSERTED: it is the path
# that matters at launch, and a slash that never reaches a block evicts nobody but the
# node that saw it.
dc --profile island up -d isl-a isl-b isl-c isl-d

# THE VACUITY GUARD for the pinned seat. Read before the attack, because a peak
# measured on a seat whose limits did not bind is a measurement of an ordinary box
# and would be a confident green from nothing.
echo "  -- isl-a is on the declared floor spec (${FLOOR_CPUS} core / ${FLOOR_MEM} / no swap) --"
if ft_spec_binds "$PROJECT" isl-a "$FLOOR_MEM" "$FLOOR_CPUS"; then
  SPEC_ISL=BOUND
  echo "  ✓ the kernel is enforcing the floor spec on isl-a"
else
  SPEC_ISL=UNBOUND
  fail "the floor spec did NOT bind on isl-a — its memory.peak below would be a measurement of an ordinary box, not of the floor"
fi

# THE GUARD'S OWN NEGATIVE CONTROL. A vacuity guard that cannot fail is a
# comment, not evidence. h2 is the same image running the same daemon with NO
# cgroup pin at all, so the guard must report it UNBOUND. If it reported h2
# bound too, it would be reading something other than the seat's own limits and
# every BOUND verdict in this run would be free.
if ft_spec_binds "$PROJECT" h2 "$FLOOR_MEM" "$FLOOR_CPUS" >/dev/null 2>&1; then
  fail "the floor-spec guard called the UNPINNED seat h2 bound. It is not reading a seat's own limits, so every BOUND verdict here is vacuous and no peak in this run is evidence."
else
  echo "  ✓ negative control: the same guard reports the unpinned seat (h2) UNBOUND"
fi

if wait_log isl-a "chain: slashed equivocator $ID_ISL_B" 240 \
   || wait_log isl-c "chain: slashed equivocator $ID_ISL_B" 30 \
   || wait_log isl-d "chain: slashed equivocator $ID_ISL_B" 30; then
  echo "  SCENARIO 1: an honest island anchor caught isl-b's double-sign and slashed it"
  # The slash must reach COMMITTED state on the pinned seat: that is the replicated
  # eviction, and it is what makes isl-a's peak a reading under the attack.
  if wait_slash_committed isl-a "$ID_ISL_B" 180; then
    EQUIV_OK=1
    echo "  SCENARIO 1: PASS — the slash of $ID_ISL_B is COMMITTED (isl-a's history carries it)"
  else
    fail "isl-b was slashed locally but the slash never reached a committed block on isl-a — the replicated eviction (F2) did not happen"
    for honest in isl-c isl-d; do
      wait_slash_committed "$honest" "$ID_ISL_B" 5 && echo "  (it is committed on $honest)"
    done
  fi
else
  fail "no honest island anchor slashed the objective equivocator isl-b — the island did not drive"
  dc logs isl-b 2>&1 | tail -12 | sed 's/^/    isl-b: /'
fi

# THE CEILING, on the pinned seat. memory.peak lives with the container's cgroup,
# so it has to be read BEFORE the topology comes down.
PEAK_ISL=$(ft_peak_bytes "$PROJECT" isl-a)
OOM_ISL=$(ft_oom_killed "$PROJECT" isl-a)
echo "  -- isl-a's memory ceiling, measured across the attack --"
echo "  isl-a memory.peak = $(ft_peak_report "${PEAK_ISL:-}" "$FLOOR_MEM")"
[ "$OOM_ISL" != "true" ] || fail "isl-a was OOM-KILLED at ${FLOOR_MEM} while taking in the forks. An unbounded working set on a small box is unsafe, not slow: this is a finding to instrument and reduce to a local repro, not a limit to raise."

collect_slash_set isl-a isl-b isl-c isl-d
dc --profile island rm -sf isl-a isl-b isl-c isl-d >/dev/null 2>&1 || true

# ─────────────────────────────────────────────────────────────────────────────
echo ""
echo "########## SCENARIO 2 & 3 — FORGED BLOCK and LOW-BOND proposals rejected ##########"
# A fresh honest target H3, one of two launch anchors; goodprop is the other. A commit
# takes both, so while goodprop is down H3 commits nothing and stays at its genesis —
# which is also where the crafted proposals are built, so each is judged on the one
# thing wrong with it and never refused for a wrong parent. The adversaries each send
# ONE crafted proposal and report whether H3 refused it ('adversary: <label> proposal
# correctly REJECTED by <id>', or 'UNEXPECTEDLY ACCEPTED... (DEFECT)').
#
# The adversary only sees OK:false, so its verdict alone cannot say WHY H3 refused.
# H3 runs -debug and its journal (/data/debug.log) records the reason for every refusal
# ('gather/prepare: REJECTED (ValidateProposal) from=<id> ... reason=...') and every
# prepare it signs ('gather/prepare: PREPARED from=<id>'). The suite asserts the REASON from H3's own log: a bad
# signature for the forger, "not a launch anchor" for the low-bond proposer, and no
# prepare signed for either.
dc --profile propose up -d h3
wait_log h3 'peer: [0-9a-f]{64}' 20 || fail "h3 never came up"

# THE VACUITY GUARD for the target's seat, same reason as isl-a's above.
echo "  -- h3 is on the declared floor spec (${FLOOR_CPUS} core / ${FLOOR_MEM} / no swap) --"
if ft_spec_binds "$PROJECT" h3 "$FLOOR_MEM" "$FLOOR_CPUS"; then
  SPEC_H3=BOUND
  echo "  ✓ the kernel is enforcing the floor spec on the target's seat"
else
  SPEC_H3=UNBOUND
  fail "the floor spec did NOT bind on h3 — its memory.peak below would be a measurement of an ordinary box, not of the floor"
fi
# h3's committed head height as a number. "no chain yet" is 0; a read failure is empty,
# so the caller can tell "0 committed" apart from "couldn't read h3 at all".
h3_height() {
  local out; out=$(dc exec -T h3 sh -c 'silt chain-status -store /data' 2>/dev/null)
  if printf '%s' "$out" | grep -qE 'head height: +[0-9]+'; then
    printf '%s' "$out" | grep -oE 'head height: +[0-9]+' | grep -oE '[0-9]+' | head -1
  elif printf '%s' "$out" | grep -q 'no chain yet'; then
    printf '0'
  fi
}
# H3's node journal is /data/debug.log (-debug sets its level; the node logs there, not
# to stdout). h3_journal prints the lines of it that match a pattern.
h3_journal() { dc exec -T h3 sh -c "grep -E '$1' /data/debug.log 2>/dev/null" 2>/dev/null; }
# rejected_for <id> <reason-regex>: H3 logged a refusal of <id>'s proposal for that reason.
rejected_for() { h3_journal 'gather/prepare: REJECTED \(ValidateProposal\)' | grep -F "$1" | grep -qE "$2"; }
# prepared_for <id>: H3 signed a prepare for a proposal from <id>.
prepared_for() { h3_journal 'gather/prepare: PREPARED' | grep -qF "$1"; }

dc --profile propose up -d forger lowbond

echo "  -- SCENARIO 2: FORGED BLOCK (corrupted proposer signature) --"
if wait_log forger "forge-block proposal correctly REJECTED by $ID_H3" 90; then
  dc logs forger 2>&1 | grep -E "forge-block proposal correctly REJECTED by" | tail -1 | sed 's/^/    forger: /'
  if rejected_for "$ID_FORGER" 'bad signature'; then
    echo "  SCENARIO 2: PASS — H3 refused the forged block for its signature, before attesting"
  else
    fail "H3 refused the forger's proposal, but not for its signature — the refusal is incidental, not the defence"
    h3_journal 'gather/prepare: REJECTED' | grep -F "$ID_FORGER" | tail -3 | sed 's/^/    h3: /'
  fi
elif dc logs forger 2>&1 | grep -qE 'forge-block proposal UNEXPECTEDLY ACCEPTED'; then
  fail "H3 ACCEPTED a forged block (DEFECT) — forged-block→reject not enforced"
else
  fail "no forge-block reject observed within timeout"
  dc logs forger 2>&1 | tail -12 | sed 's/^/    forger: /'
fi

echo "  -- SCENARIO 3: LOW-BOND PROPOSE (a proposer outside the launch set) --"
if wait_log lowbond "lowbond-propose proposal correctly REJECTED by $ID_H3" 90; then
  dc logs lowbond 2>&1 | grep -E "lowbond-propose proposal correctly REJECTED by" | tail -1 | sed 's/^/    lowbond: /'
  if rejected_for "$ID_LOWBOND" 'is not a launch anchor'; then
    echo "  SCENARIO 3: PASS — H3 refused the proposer as not a launch anchor, before attesting"
  else
    fail "H3 refused the low-bond proposal, but not as 'not a launch anchor' — the refusal is incidental, not the defence"
    h3_journal 'gather/prepare: REJECTED' | grep -F "$ID_LOWBOND" | tail -3 | sed 's/^/    h3: /'
  fi
elif dc logs lowbond 2>&1 | grep -qE 'lowbond-propose proposal UNEXPECTEDLY ACCEPTED'; then
  fail "H3 ACCEPTED a proposal from outside the launch set (DEFECT) — low-bond→reject not enforced"
else
  fail "no lowbond-propose reject observed within timeout"
  dc logs lowbond 2>&1 | tail -12 | sed 's/^/    lowbond: /'
fi

# GROUND TRUTH from H3's side: it signed no prepare for either adversary, and it
# committed nothing in the purely adversarial window (goodprop, the only other anchor,
# is not up yet).
echo "  -- H3 signed nothing for either adversary and committed nothing --"
H3_ADV=$(h3_height)
for who in "forger:$ID_FORGER" "lowbond:$ID_LOWBOND"; do
  prepared_for "${who#*:}" && fail "H3 SIGNED A PREPARE for the ${who%%:*}'s proposal (DEFECT) — the refusal it reported is not what it did"
done
if [ -z "$H3_ADV" ]; then
  fail "could not read H3's committed head height (chain-status unavailable)"
elif [ "$H3_ADV" != 0 ]; then
  fail "H3 committed ${H3_ADV} block(s) while only the adversaries were up — a commit needs both launch anchors, so a block landed that should not have (DEFECT)"
else
  echo "  H3 CROSS-CHECK: PASS — no prepare signed for either adversary, and H3 is still at its genesis"
fi
if rejected_for "$ID_FORGER" 'bad signature' && rejected_for "$ID_LOWBOND" 'is not a launch anchor' \
   && ! prepared_for "$ID_FORGER" && ! prepared_for "$ID_LOWBOND" && [ "$H3_ADV" = 0 ]; then
  # Both crafted proposals were refused for the right reason and neither was signed:
  # the attack landed on this seat and was denied, which is what makes its peak mean something.
  PROPOSE_OK=1
fi

# POSITIVE CONTROL (audit): H3 must ACCEPT a well-formed proposal from the other launch
# anchor — otherwise a target that refuses EVERY proposal (chain role wedged, …) would
# make both reject tests false-pass ('reject the good one too' looks identical to
# 'reject the bad one'). The reasons asserted above already rule that out; this is the
# live-attester half.
dc --profile propose up -d goodprop
echo "  -- POSITIVE CONTROL: H3 must ACCEPT a well-formed proposal from the other anchor --"
if wait_log goodprop "goodpropose proposal ACCEPTED by $ID_H3" 120; then
  echo "  POSITIVE CONTROL: PASS — H3 attested a valid anchor's proposal, so it is a LIVE attester"
  dc logs goodprop 2>&1 | grep -E "goodpropose proposal ACCEPTED by" | tail -1 | sed 's/^/    goodprop: /'
elif dc logs goodprop 2>&1 | grep -qE 'goodpropose proposal UNEXPECTEDLY REJECTED'; then
  fail "H3 REFUSED even a well-formed proposal from the other launch anchor — it rejects EVERYTHING"
  h3_journal 'gather/prepare: REJECTED' | grep -F "$ID_GOODPROP" | tail -3 | sed 's/^/    h3: /'
else
  fail "positive control did not resolve: H3 never accepted the other anchor's proposal within the window"
fi

# THE CEILING, on the seat the crafted proposals were aimed at.
PEAK_H3=$(ft_peak_bytes "$PROJECT" h3)
OOM_H3=$(ft_oom_killed "$PROJECT" h3)
echo "  -- the target's memory ceiling, measured across both crafted proposals --"
echo "  h3 memory.peak = $(ft_peak_report "${PEAK_H3:-}" "$FLOOR_MEM")"
[ "$OOM_H3" != "true" ] || fail "h3 was OOM-KILLED at ${FLOOR_MEM} under the crafted proposals. An unbounded working set on a small box is unsafe, not slow: this is a finding to instrument and reduce to a local repro, not a limit to raise."

# ─────────────────────────────────────────────────────────────────────────────
# THE FLOOR BOX UNDER ADVERSARIAL INPUT — the fourth property, reported as a
# number with its margin so a regression surfaces as shrinking headroom and not
# only as an eventual failure.
#
# A seat's ceiling reading is CREDITED only when all four hold: the kernel bound
# the spec, the attack on that seat landed and was denied, the peak was actually
# read, and it stayed under the ceiling without an OOM-kill. Anything short of
# that is printed as NOT CREDITED with the reason, because an uncredited number
# and a measured one are not interchangeable — and an uncredited one is a gap,
# which is a failure rather than a quiet omission.
echo ""
echo "########## THE COMPLEMENT — NO HONEST NODE IS IN THE RUN'S SLASH SET ##########"
collect_slash_set h1 h2 h3 goodprop forger lowbond
# THE RULE IS STRICTER THAN THE CLAUSE, DELIBERATELY: exactly ONE identity may be
# slashed anywhere in this run, and it is the equivocator's. That implies "no
# honest node was slashed" and also catches the case the clause does not name —
# silt slashes PROVEN EQUIVOCATION and nothing else, so a slash landing on
# `forger` or `lowbond`, who sent invalid proposals but never double-signed,
# would be an attributability failure too.
#
# IT IS ASSERTED OVER TWO SETS, BECAUSE THEY ANSWER DIFFERENT QUESTIONS and only
# one of them is always populated:
#
#   NARRATED  — every identity any seat DECIDED to slash, from its own journal.
#               Scenario 1 guarantees this set is non-empty, so the complement
#               over it can never pass vacuously. This is item 9's clause at the
#               tier this suite operates at: a node that slashes an honest peer
#               has violated it whether or not the proof reached a block.
#   COMMITTED — the identities the HISTORY carries, read from committed state.
#               This is the replicated, objective eviction (F2) — the thing that
#               makes every replica evict in lockstep rather than one local
#               ledger. It can legitimately be empty, and WHY it is empty is the
#               whole diagnosis, so it is reported rather than asserted blind.
# The island's equivocator is the only identity that may appear in either set; anyone
# else is an honest node slashed.
EQUIVOCATORS="$ID_ISL_B"
unexpected() { awk -v ok="$1" 'BEGIN{n=split(ok,a," "); for(i=1;i<=n;i++) e[a[i]]=1} !($2 in e) {printf " %s:%s", $1, $2}' "$2"; }
NARRATED_IDS="$(awk '{print $2}' "$SLASH_NARRATED" | sort -u | wc -l | tr -d ' ')"
COMMITTED_IDS="$(awk '{print $2}' "$SLASH_SEEN" | sort -u | wc -l | tr -d ' ')"
echo "  read $SLASH_READS seat(s): $NARRATED_IDS identity(ies) NARRATED as slashed, $COMMITTED_IDS in COMMITTED state"
[ -s "$SLASH_HEADS" ] && awk '{printf "    %-9s head=%s\n", $1, $2}' "$SLASH_HEADS" | sort -u

# ── the narrated complement: always assertable, and never vacuous here ────────
if [ "$SLASH_READS" -eq 0 ]; then
  fail "no seat could be read at all — BOTH complements are UNTESTED, not held; a set nobody read cannot be empty"
elif [ "$NARRATED_IDS" -eq 0 ]; then
  fail "NO seat narrated a slash anywhere in this run, yet scenario 1 reported one — the complement would pass over an empty set and prove nothing. Either the drill did not drive or the journals were not readable"
elif [ -n "$(unexpected "$EQUIVOCATORS" "$SLASH_NARRATED")" ]; then
  fail "a node OTHER THAN the equivocator was slashed —$(unexpected "$EQUIVOCATORS" "$SLASH_NARRATED"). Only proven equivocation may slash, and no honest node may ever be slashed (item 9): every safety violation must be attributable to the node that caused it"
else
  echo "  COMPLEMENT (narrated): PASS — across $SLASH_READS seat(s), exactly one identity was slashed and it is the equivocator's"
  awk '{printf "    %s slashed %s\n", $1, $2}' "$SLASH_NARRATED" | sort -u
fi

# ── the committed complement: the replicated half, reported with its premise ──
if [ -n "$(unexpected "$EQUIVOCATORS" "$SLASH_SEEN")" ]; then
  # Whatever the premise, an honest id in COMMITTED state is unconditionally wrong.
  fail "a node OTHER THAN the equivocator is in the COMMITTED slash set —$(unexpected "$EQUIVOCATORS" "$SLASH_SEEN"). A committed slash evicts that identity on every replica (F2), so this is worse than a local misjudgement"
elif [ "$COMMITTED_IDS" -ge 1 ]; then
  echo "  COMPLEMENT (committed): PASS — the history carries the equivocator and nobody else"
elif [ "$SLASH_HEAD_MOVED" != yes ]; then
  # No seat committed ANY block, so no block could carry a slash. The complement
  # over committed state is undriven — a premise failure, named as one.
  # UNDRIVEN IS A FAILURE, not a pass with a note. A demonstration that could not
  # be driven proves nothing, and the replicated eviction (F2) is the half of the
  # accountability claim that makes it a network property rather than one node's
  # opinion. Closing it means an equivocation topology whose chain COMMITS after
  # the double-sign, so a block exists to carry the proof.
  fail "the COMMITTED complement is UNDRIVEN — the equivocation chain did not commit a single block after the detection, so no block existed to carry the proof. The local eviction is proven and the replicated one (F2) is not: this is a premise failure of the drill, not a product verdict, and the close is an equivocation topology whose chain keeps committing after the double-sign"
else
  # Seats DID commit blocks and the slash is in none of them. The proof was
  # queued (core/node pendingSlashes) and never reached committed state within
  # the wait — the on-chain, replicated eviction (F2) did not happen.
  fail "the equivocator $ID_ISL_B was slashed LOCALLY but is in NO seat's COMMITTED slash set, AND the chain COMMITTED at least one block after the detection (heads above). A block existed to carry the queued proof and did not carry it: the local ledger evicted the culprit, the objective set did not, so replicas do NOT evict in lockstep (F2)"
fi

# ─────────────────────────────────────────────────────────────────────────────
echo ""
echo "########## THE FLOOR SPEC UNDER ADVERSARIAL INPUT ##########"
echo "  spec: ${FLOOR_CPUS} core / ${FLOOR_MEM} RAM / no swap, kernel-enforced per seat"
CEILING_HELD=1
seat_ceiling() { # seat_ceiling <svc> <spec-verdict> <drill-ok> <peak> <oom> <what-landed>
  local svc=$1 spec=$2 drill=$3 peak=$4 oom=$5 what=$6 want
  want=$(ft_iec_bytes "$FLOOR_MEM")
  printf '  %-8s %s\n' "$svc" "$(ft_peak_report "${peak:-}" "$FLOOR_MEM")"
  if [ "$spec" != BOUND ]; then
    echo "           NOT CREDITED: the floor spec did not bind on this seat (${spec})"; CEILING_HELD=0; return
  fi
  if [ "$drill" != 1 ]; then
    echo "           NOT CREDITED: ${what} did not land and get denied on this seat, so a low peak is an idle box"; CEILING_HELD=0; return
  fi
  case "$peak" in ''|*[!0-9]*)
    echo "           NOT CREDITED: memory.peak could not be read — no measurement is a failure, not a pass"; CEILING_HELD=0; return ;;
  esac
  if [ "$oom" = true ]; then
    echo "           FINDING: OOM-KILLED at the ceiling under ${what}"; CEILING_HELD=0; return
  fi
  if [ "$peak" -ge "$want" ]; then
    echo "           FINDING: the peak reached the ceiling under ${what}"; CEILING_HELD=0; return
  fi
  echo "           CREDITED: under the ceiling while ${what}"
}
seat_ceiling isl-a   "$SPEC_ISL" "$EQUIV_OK"   "$PEAK_ISL" "$OOM_ISL" "the double-signed forks were taken in and the slash committed"
seat_ceiling h3      "$SPEC_H3"  "$PROPOSE_OK" "$PEAK_H3"  "$OOM_H3"  "the forged and out-of-set proposals were refused"
if [ "$CEILING_HELD" = 1 ]; then
  echo "  CEILING: HELD on both pinned seats, under adversarial input"
else
  fail "the memory ceiling under adversarial input is NOT credited on every pinned seat — see the reasons above"
fi

echo ""
if [ "$PASS" = 1 ]; then
  echo "RESULT: PASS ✅  honest validator caught+slashed the equivocator, rejected the forged block, and refused the under-bonded proposer (positive control committed a normal block), and both floor-spec seats stayed under their kernel-enforced ${FLOOR_MEM} ceiling while the attacks landed"
else
  echo "RESULT: FAIL ❌  see failures above"
fi
exit $((1-PASS))
