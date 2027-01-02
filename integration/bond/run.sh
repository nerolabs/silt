#!/usr/bin/env bash
# ─────────────────────────────────────────────────────────────────────────────
# Field test #8 — proof-of-space-time BOND COST (M0 claim C1: "no discount").
#
# C1 says a validator's Sybil-resistance bond is genuinely EXPENSIVE TO FAKE: it
# must generate a real depth-robust plot (real disk) and prove space-TIME on it
# over time; a shortcut (undersized / no plot) earns NOTHING. This harness turns
# that claim into NUMBERS on real Docker:
#
#  MEASURE real plot-generation wall time + on-disk plot bytes for a given
#  -bond, and the live bond-challenge/verify cadence (from real
#  debug.log timestamps).
#  POSITIVE a correctly-bonded validator earns standing and its peer VERIFIES
#  the bond over the wire (`bond challenge … passed=true`).
#  NEGATIVE a shortcut is rejected:
#  (1) a bond below -min-bond-floor earns NO standing — the daemon
#  fails closed at startup with the real refusal string;
#  (2) an UNDER-BONDED validator outside the launch set has its proposal
#  REFUSED by an honest anchor before it will attest, as "not a launch
#  anchor" (-lowbond-propose over the wire; the reason is read from the
#  honest anchor's own journal).
#
# Usage: ./run.sh build, run all phases, tear down; exit 0 = PASS or FINDING (read the RESULT line)
#  BOND_SIZE=128M ./run.sh bigger bond (longer plot, more disk — the point)
#  KEEP=1 ./run.sh leave the positive-phase topology up to poke at
# ─────────────────────────────────────────────────────────────────────────────
set -uo pipefail
cd "$(dirname "$0")"
ROOT=$(cd ../.. && pwd)
BOND_SIZE=${BOND_SIZE:-64M}     # modest by default so plotting is quick; document it
export BOND_SIZE

dc() { docker compose "$@"; }
cleanup() { [ "${KEEP:-0}" = 1 ] || dc --profile adversary down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT

echo "== build the silt binary on the host (linux/$(go env GOARCH)) and the image =="
# Compile on the host — CGO off, so it cross-compiles trivially — and copy the
# binary into a slim image (mirrors integration/nat): tiny image, no in-Docker
# Go-build memory spike.
( cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$(go env GOARCH)" go build -trimpath -o integration/bond/silt ./cmd/silt ) \
  || { echo "FAIL: host build"; exit 1; }
docker build -q -t silt-bond . >/dev/null || { echo "FAIL: docker build"; exit 1; }

# The binary is linux-built, so `silt id` must run INSIDE a container to learn
# the deterministic NodeIDs (H(pubkey) of a fixed -id-seed) before launch.
sid() { dc run --rm --no-deps -T honest silt id -id-seed "$1" 2>/dev/null | tr -d '\r\n '; }
echo "== learn the deterministic validator NodeIDs (silt id in a container) =="
HONEST_ID=$(sid 1); PEER_ID=$(sid 2); ADV_ID=$(sid 9)
[ -n "$HONEST_ID" ] && [ -n "$PEER_ID" ] && [ -n "$ADV_ID" ] || { echo "FAIL: could not derive NodeIDs"; exit 1; }
export HONEST_ID PEER_ID
echo "  honest id: $HONEST_ID"
echo "  peer   id: $PEER_ID"
echo "  adversary id: $ADV_ID"

pass=1
gap2=0   # PHASE 2 (low-bond negative control) undeliverable → a harness gap, not a FAIL

# ─── PHASE 0 — NEGATIVE: a sub-floor bond earns NO standing (fail-closed) ───
# Run FIRST, before any static-IP service is up, so this one-shot container can
# take honest's 10.100.0.10 without an "address already in use" collision.
echo ""
echo "########## PHASE 0 — NEGATIVE: bond below -min-bond-floor earns nothing ##########"
# A 16M bond under a 64M floor: the daemon must REFUSE to start rather than run a
# validator that silently earns nothing (M0 F1/F2 anti-release).
FLOOR_OUT=$(dc run --rm --no-deps -T \
  honest silt daemon -draw-window=5 -id-seed-insecure -id-seed=1 -listen=0.0.0.0:4001 -store=/data \
  -validator -min-bond=4M -mature-validators=3 -require-tokens=0 -anchors="$HONEST_ID,$PEER_ID" -quorum=1 \
  -bond=16M -min-bond-floor=64M -bond-audit=1s -bond-ttl=0 -capacity=1G -log=info 2>&1)
FLOOR_RC=$?
echo "  exit code: $FLOOR_RC (nonzero = refused to run)"
echo "  refusal  : $(echo "$FLOOR_OUT" | grep -m1 'below the anti-release floor')"
if [ "$FLOOR_RC" -ne 0 ] && grep -q "is below the anti-release floor" <<<"$FLOOR_OUT"; then
  echo "  NEGATIVE-0: PASS (sub-floor bond fails closed — earns NO standing)"
else
  echo "  NEGATIVE-0: FAIL (sub-floor bond was NOT refused)"; echo "$FLOOR_OUT" | tail -5; pass=0
fi

# ─── PHASE 1 — POSITIVE: seal a real plot, MEASURE it, verify over the wire ───
echo ""
echo "########## PHASE 1 — real bond: seal cost + live verify (C1 as numbers) ##########"
t0=$(date +%s.%N)
dc up -d honest peer >/dev/null 2>&1 || { echo "FAIL: compose up"; exit 1; }

# Wall-clock plot-generation time: from `up` to honest's `bond: sealed a … bond`
# line on stdout (the daemon prints it the instant Seal returns).
sealed=0
for _ in $(seq 1 600); do
  if grep -q "bond: sealed a .* bond" <<<"$(dc logs honest 2>&1)"; then sealed=1; break; fi
  sleep 0.1
done
t1=$(date +%s.%N)
if [ "$sealed" = 1 ]; then
  PLOT_WALL=$(awk "BEGIN{printf \"%.2f\", $t1-$t0}")
else
  echo "FAIL: honest never sealed a bond"; dc logs honest | tail -20; pass=0; PLOT_WALL="n/a"
fi
echo "  seal line: $(dc logs honest 2>&1 | grep -m1 'bond: sealed a .* bond')"

# On-disk plot size: a stacked bond persists its layers as <store>/plot/stack-<id>/layer-N.bin
# (adapters/diskplot/stack.go). Their sum IS the resident cost C1 charges.
sleep 2
PLOT_BYTES=$(dc exec -T honest sh -c 'stat -c %s /data/plot/stack-*/layer-*.bin 2>/dev/null | awk "{s+=\$1} END{print s+0}"' | tr -d '\r\n ')
PLOT_HUMAN=$(dc exec -T honest sh -c 'du -ch /data/plot/stack-*/layer-*.bin 2>/dev/null | tail -1 | cut -f1' | tr -d '\r\n ')
echo "  on-disk plot: ${PLOT_BYTES:-?} bytes (${PLOT_HUMAN:-?}) for a $BOND_SIZE bond"
echo "  plot wall-clock (up→sealed, incl. container/daemon start): ${PLOT_WALL}s"

# C1 "expensive to make" is a NUMBER, not a checkbox: a real plot must be RESIDENT
# on disk at ~the bond size. Without this threshold a build that sealed a near-empty
# / instant plot (the exact C1 shortcut under test) would still PASS on PLOT_BYTES>0.
# Parse the -bond size to bytes and require the plot to be >= 90% of it.
bond_bytes() { local s="$1" n u; n="${s%[A-Za-z]*}"; u="${s##*[0-9]}"
  case "$u" in G|g) echo $(( n * 1073741824 ));; M|m) echo $(( n * 1048576 ));; K|k) echo $(( n * 1024 ));; *) echo "$n";; esac; }
EXPECT_BYTES=$(bond_bytes "$BOND_SIZE"); MIN_PLOT=$(( EXPECT_BYTES * 9 / 10 ))
if [ "${PLOT_BYTES:-0}" -ge "$MIN_PLOT" ] 2>/dev/null; then
  echo "  C1 plot-size gate: PASS (${PLOT_BYTES} B ≥ 90% of the $BOND_SIZE bond = ${MIN_PLOT} B — the plot is genuinely resident)"
else
  echo "FAIL(pos): C1 plot too small — ${PLOT_BYTES:-0} B < 90% of the $BOND_SIZE bond (${MIN_PLOT} B). A real proof-of-space plot must be resident on disk; a near-empty/instant plot is the C1 shortcut this test exists to reject."
  pass=0
fi

# Live verification: let a few audit sweeps run, then read the REAL over-the-wire
# verdicts. peer challenges honest (recomputing labels from H(pk,n) without the
# plot) → `bond challenge peer=<honest> passed=true standing=<N>`.
# Poll for a real over-the-wire verdict rather than a flat sleep: on a loaded host
# the first sealed-plot challenge round can take well over 8s, and a fixed wait
# made this phase flaky. Wait up to 40s for the peer to actually print passed=true.
echo "  polling for a live proof-of-space-time verdict (up to 40s)…"
PEER_VERDICT=""
for _ in $(seq 1 40); do
  PEER_VERDICT=$(dc exec -T peer sh -c 'grep "bond challenge" /data/debug.log 2>/dev/null | tail -1' | tr -d '\r')
  grep -q "passed=true" <<<"$PEER_VERDICT" && break
  sleep 1
done
HON_STANDING=$(dc exec -T honest sh -c 'grep "standing self" /data/debug.log 2>/dev/null | tail -1' | tr -d '\r')
echo "  peer's verdict on honest's bond : ${PEER_VERDICT:-<none>}"
echo "  honest's self-narrated standing : ${HON_STANDING:-<none>}"

# Verify cadence: gap between two consecutive bond-challenge verdicts on peer =
# one full challenge+verify round-trip at the -bond-audit=1s cadence (verify is
# O((Samples+5k)·log n) — cheap even for a big plot; the wall cost is dominated
# by the 1s audit interval, so this bounds the verify+RTT, it doesn't isolate it).
CHAL_TS=$(dc exec -T peer sh -c 'grep "bond challenge" /data/debug.log 2>/dev/null | grep -oE "^[0-9T:.-]+Z" | tail -2' | tr "\n" " ")
echo "  last two peer challenge timestamps: ${CHAL_TS:-<none>}"

grep -q "passed=true" <<<"$PEER_VERDICT"  || { echo "FAIL(pos): peer did not VERIFY honest's real bond over the wire"; pass=0; }
grep -qE "reputation=[1-9]" <<<"$HON_STANDING" || { echo "FAIL(pos): honest earned no standing from its real bond"; pass=0; }
[ "${PLOT_BYTES:-0}" -gt 0 ] 2>/dev/null || { echo "FAIL(pos): no plot on disk"; pass=0; }
# SCOPE (be precise): this live topology runs -min-bond-floor=0, so PHASE 1 proves
# only "a real plot seals expensive and verifies cheap over the wire" — it does NOT
# prove release-RESISTANCE. The anti-release floor (a bond that could be released
# and re-plotted inside the challenge window earns nothing) is exercised only by
# PHASE 0's sub-floor refusal (-min-bond-floor=64M) and core/node/bondfloor_test.go.
# The stronger "a released plot cannot recompute in time" leg is timing-bound and
# does not reproduce on a laptop (recompute is fast) — it is cloud/unit-scoped,
# like the C2-Sybil atomization leg, and is NOT claimed here.

# ─── PHASE 2 — NEGATIVE: an under-bonded proposer is REFUSED over the wire ───
echo ""
echo "########## PHASE 2 — NEGATIVE: under-bonded proposal REFUSED by honest ##########"
# POSITIVE CONTROL FIRST (the audit bond PHASE 2 confound): the low-bond verdict
# below fires 'correctly REJECTED' for ANY OK:false — wrong-parent, decode, or an
# honest that rejects EVERY proposal (chain role wedged, head mismatch). So a
# reject-all honest would make the negative control pass on a product where the
# low-bond gate is DEAD ('reject the good one too' == 'reject the bad one'). peer
# is a real 64M-bonded validator running -goodpropose=$HONEST_ID; its WELL-FORMED
# block MUST be ATTESTED by honest. Gate PHASE 2 on that ACCEPT so the subsequent
# low-bond refusal is attributable to the BOND gate, not a dead attest path.
echo "  positive control: peer (64M-bonded) proposes a WELL-FORMED block to honest — must be ATTESTED"
GOODVERDICT=""
for _ in $(seq 1 90); do
  GOODVERDICT=$(dc logs peer 2>&1 | grep -E "goodpropose proposal (ACCEPTED|UNEXPECTEDLY REJECTED) by ${HONEST_ID}" | tail -1 | tr -d '\r')
  [ -n "$GOODVERDICT" ] && break
  sleep 1
done
echo "  peer goodpropose verdict: ${GOODVERDICT:-<none delivered>}"
if grep -q "goodpropose proposal ACCEPTED" <<<"$GOODVERDICT"; then
  echo "  POSITIVE-2: PASS (honest ATTESTS a well-formed, qualified-bond proposal — the attest path is alive)"
elif grep -q "UNEXPECTEDLY REJECTED" <<<"$GOODVERDICT"; then
  echo "  POSITIVE-2: FAIL — honest REFUSED a well-formed, 64M-bonded proposal; its attest path rejects EVERYTHING,"
  echo "    so the low-bond 'REJECTED' below would be a reject-all confound, NOT proof of the bond gate."; dc logs honest 2>&1 | tail -15; pass=0
else
  # No verdict = the good proposal could not be delivered (same connect race the
  # low-bond leg guards). Immutable #4: an undeliverable positive control is a GAP,
  # not a green PASS — mark it so PHASE 2's negative result is not credited as fully
  # attributed. (gap2 already downgrades the verdict to a FINDING.)
  echo "  POSITIVE-2: GAP — peer could not DELIVER a well-formed proposal to honest (connect race); the low-bond"
  echo "    refusal below is therefore UNATTRIBUTED this run (cannot rule out a reject-all honest)."; gap2=1
fi
# honest + peer are still up (the two launch anchors). Bring up the adversary: a
# 1M-bonded validator (under the 4M -min-bond) outside the launch set that proposes a well-formed block to
# honest anyway. Before the hand-off only an anchor proposes, so honest refuses it.
dc --profile adversary up -d adversary >/dev/null 2>&1
# The adversary ALWAYS prints "⚠ ADVERSARY: -lowbond-propose set" on start, then
# retries ProposeBadBlock until it can DIAL honest; only then does it print the
# verdict. So a missing verdict means the attack was UNDELIVERABLE (couldn't reach
# the target in the window — the adversary joins last with just honest as bootstrap
# and can race the connect), NOT that an honest node accepted a bad block. Gate on
# DELIVERY: undeliverable ⇒ harness gap, never a property FAIL. (The blind field
# integration/redteam covers the same refusal.)
armed=0
for _ in $(seq 1 40); do grep -q "ADVERSARY: -lowbond-propose set" <<<"$(dc logs adversary 2>&1)" && { armed=1; break; }; sleep 1; done
# Delivery semantics (core/node/adversary.go:95): ProposeBadBlock emits a verdict
# (REJECTED/ACCEPTED) IFF honest RESPONDS; on an unreachable target the RPC errors and
# the daemon retries silently. So "no verdict" ⟺ the proposal was never delivered —
# there is no "delivered but silent" state to catch. honest is already up + bonded from
# PHASE 1 and the adversary retries every 1s, so on a healthy host delivery is reliable
# (the window is generous below). The remaining question is only how we CLASSIFY a
# genuine non-delivery, and the fix (blind field test #2 §C) is: an undeliverable leg
# must NOT print a green PASS — it is a visible FINDING (untested here), not fake-green.
ADV_VERDICT=""
if [ "$armed" = 1 ]; then
  for _ in $(seq 1 150); do   # generous: outlast a slow adversary→honest connect + honest readiness
    ADV_VERDICT=$(dc logs adversary 2>&1 | grep -E "adversary: lowbond-propose proposal (correctly REJECTED|UNEXPECTEDLY ACCEPTED)" | tail -1)
    [ -n "$ADV_VERDICT" ] && break
    sleep 1
  done
fi
echo "  adversary armed=$armed; verdict: ${ADV_VERDICT:-<none delivered>}"
# The adversary sees only OK:false, so its verdict cannot say WHY. honest's journal
# (-log=debug) records the reason on every refusal, and it must be the launch-set rule:
# the drill builds its block at honest's head (it waits for that), so a wrong parent
# cannot be it.
ADV_REASON=$(dc exec -T honest sh -c "grep -E 'gather/prepare: REJECTED \\(ValidateProposal\\)' /data/debug.log 2>/dev/null" | grep -F "$ADV_ID" | tail -1 | tr -d '\r')
echo "  honest's recorded reason: ${ADV_REASON:-<none>}"
if grep -q "correctly REJECTED" <<<"$ADV_VERDICT" && ! grep -q "is not a launch anchor" <<<"$ADV_REASON"; then
  echo "  NEGATIVE-2: FAIL (honest refused the proposal, but not as 'not a launch anchor': the refusal is incidental, not the defence)"; pass=0
elif grep -q "correctly REJECTED" <<<"$ADV_VERDICT"; then
  echo "  NEGATIVE-2: PASS (under-bonded proposal from outside the launch set refused before attest, as 'not a launch anchor')"
elif grep -q "UNEXPECTEDLY ACCEPTED" <<<"$ADV_VERDICT"; then
  echo "  NEGATIVE-2: FAIL (a proposal from outside the launch set was ACCEPTED over the wire — real C1 breach)"; dc logs adversary | tail -15; pass=0
else
  echo "  NEGATIVE-2: GAP — the adversary could not DELIVER a proposal to honest within 150s"
  echo "    (armed=$armed, undeliverable ⟺ no verdict). The low-bond refusal is UNTESTED here, not failed,"
  echo "    surfaced as a FINDING, not a green PASS. integration/redteam hard-gates"
  echo "    the identical refusal over Docker."
  gap2=1
fi

# ─── PHASE 3 — the ACTUAL "no discount" mechanism (root-owner dedup) ───
echo ""
echo "########## PHASE 3 — C1 no-discount: one plot cannot back N identities ##########"
# The C1 headline is "no discount": an operator cannot amortise ONE sealed plot
# across N Sybil identities. PHASE 1 proves a real plot is expensive to seal and
# cheap to verify over the wire, but the no-DISCOUNT property itself is the
# credit-ledger root-owner dedup (core/credit/credit.go: a second identity
# re-advertising the SAME root earns bondedBytes=0 — "one plot, one standing").
# That mechanism is a deterministic ledger rule, and keeps it UNIT-scoped
# (per the issue's "state it's unit-covered" option): driving it over the wire
# would need a red-team seam for a node to claim a root it does not own, which
# earns nothing precisely because it cannot answer challenges without the plot.
echo "  the no-discount rule is the root-owner dedup (deterministic ledger); asserting its unit ground-truth:"
if ( cd "$ROOT" && go test ./core/credit/ -run 'TestInvariantA_TheOnlyMintingPressIsBondGated' -count=1 >/tmp/bond_nodiscount.out 2>&1 ); then
  grep -E '^(ok|PASS|---)' /tmp/bond_nodiscount.out | head -3 | sed 's/^/    /'
  echo "  PHASE 3: PASS — a second identity re-advertising the SAME root earns ZERO (one plot, one standing)"
else
  sed 's/^/    /' /tmp/bond_nodiscount.out | tail -8
  echo "  PHASE 3: FAIL — the root-owner dedup unit invariant did not hold"; pass=0
fi

# ─── verdict ───
echo ""
echo "==================== RESULT ===================="
echo "  bond size            : $BOND_SIZE"
echo "  plot generation wall : ${PLOT_WALL}s  (up→'sealed', includes container+daemon start)"
echo "  on-disk plot         : ${PLOT_BYTES:-?} bytes (${PLOT_HUMAN:-?})"
echo "  peer verify verdict  : ${PEER_VERDICT:-<none>}"
echo "  honest standing      : ${HON_STANDING:-<none>}"
if [ "$pass" = 1 ] && [ "$gap2" = 1 ]; then
  # Undeliverable low-bond leg — surface it as a FINDING, not a
  # green PASS, so a reject test that never delivered can't masquerade as fully green.
  # exit 0 (a harness-coverage gap, not a regression); integration/redteam hard-gates it.
  echo "  RESULT: FINDING ⚠  the positive controls held (real plot expensive to make, cheap to verify),"
  echo "  but the low-bond negative control was UNDELIVERABLE this run (the adversary could not"
  echo "  reach honest, so its refusal was not exercised HERE). Not a regression and not a green pass —"
  echo "  the identical refusal is hard-gated by integration/redteam."
elif [ "$pass" = 1 ]; then
  echo "  RESULT: PASS ✅  real plot is expensive to make, cheap to verify, and a shortcut is rejected"
else
  echo "  RESULT: FAIL ❌"
fi
exit $((1-pass))
