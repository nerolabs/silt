#!/usr/bin/env bash
# ─────────────────────────────────────────────────────────────────────────────
# Flow 7 sub-claim — a restarted issuer keeps its key, and peers accept the tokens it issues.
# Publisher-privacy path end to end: validators require blind publish tokens
# (-require-tokens), a client acquires one (-token-quorum) so the committed entry
# carries a TOKEN and no Publisher, then the issuing validator is RESTARTED and
# must still issue tokens its peers accept — which shows that the issuer key
# persisted and that peers' copies of it are still right.
#
# PASS if:
#  (negative) with -require-tokens on, a publish WITHOUT a token is REFUSED;
#  (positive) a tokened publish commits; after restarting the issuer, its
#  issuer.key is byte-identical (no new key) and a SECOND tokened
#  publish still commits (the reloaded key's tokens still verify).
#
# ./examples/flow-tokens-issuer-restart.sh (or SILT_REPO=/path/to/silt …)
# Binds loopback ports 7100-7102 (SILT_PORT_BASE moves them); run one example at a time.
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
W="$(pwd)/_examples_tokens"; rm -rf "$W"; mkdir -p "$W"
PB=${SILT_PORT_BASE:-7100}; PREG=$PB; PA=$((PB+1)); PBV=$((PB+2))

PIDS=()
cleanup(){ for p in "${PIDS[@]:-}"; do kill "$p" 2>/dev/null; done; }
trap cleanup EXIT
await(){ local f=$1 pat=$2 i; for i in $(seq 1 40); do grep -q "$pat" "$f" 2>/dev/null && return 0; sleep 0.3; done; return 1; }
# await_s: like await, with a deadline in seconds (for chain progress, which takes longer).
await_s(){ local f=$1 pat=$2 t=$3 i; for i in $(seq 1 "$t"); do grep -q "$pat" "$f" 2>/dev/null && return 0; sleep 1; done; return 1; }
# The validators are objective launch anchors: each one's publish (token-issuing) key reaches the
# chain through the anchors' own blocks, and until it has a client cannot gather a token at all.
# tokened_add retries a tokened publish while, and only while, that gather is what failed.
tokens_not_ready(){ grep -qE 'could not gather enough publish-token signatures|no cached publish-credit issuer key|has no committed publish key' "$1"; }
tokened_add(){ # out file [swarm add args...]
  local out=$1 i; shift
  for i in $(seq 1 24); do
    $SILT swarm add "$@" >"$out" 2>&1 && return 0
    tokens_not_ready "$out" || return 1
    sleep 5
  done
  echo "(the validators' publish keys were still not usable after 120s)"; return 1
}

IDA=$($SILT id -id-seed 1); IDB=$($SILT id -id-seed 2)
echo "IDA=$IDA"; echo "IDB=$IDB"

LAST_PID=""
start_val(){ # seed port store attesters [extra args...]
  local seed=$1 port=$2 store=$3 att=$4; shift 4
  $SILT daemon -draw-window=5 -id-seed "$seed" -listen "127.0.0.1:$port" -store "$W/$store" \
    -validator -anchors "$IDA,$IDB" -mature-validators 3 -min-bond 1M -min-bond-floor 0 \
    -attesters "$att" -require-tokens 1 \
    -bond 8M -bond-audit 1s -capacity 1G -log info "$@" >"$W/$store.stdout" 2>&1 &
  LAST_PID=$!; PIDS+=("$LAST_PID")
}

echo "=== start B, then A (A serves the registry + issues tokens); both require tokens ==="
start_val 2 "$PBV" dB "$IDA";                                    DB=$LAST_PID
await "$W/dB.stdout" '^peer:'
PEERB=$(awk '/^peer:/{print $2}' "$W/dB.stdout")
start_val 1 "$PA" dA "$IDB" -serve-registry "127.0.0.1:$PREG" -bootstrap "$PEERB"
await "$W/dA.stdout" '^registry:'
REGA=$(grep '^registry:' "$W/dA.stdout" | sed -E 's/.*serving ([^ ]+).*/\1/')
PEERA=$(awk '/^peer:/{print $2}' "$W/dA.stdout")
# Wait for the anchors' first committed block: the chain is live. (A fixed sleep here let the
# token-less publish below go out before any block, so the CLIENT refused it — no issuer key to
# gather from — and the validator's refusal, which is what NEGATIVE asserts, was never reached.)
echo "waiting for the anchors' first committed block…"
await_s "$W/dA.stdout" 'committed block' 120 || { echo "FAIL: the anchors committed no block in 120s"; exit 1; }

echo ""
echo "################ NEGATIVE: a token-less publish is REFUSED ################"
head -c 1048576 /dev/urandom >"$W/f0.bin" || exit 1
# -token-quorum 0 asks for no token. Without it the client acquires the network's required token
# by default, and the publish would not be token-less.
$SILT swarm add "$W/f0.bin" -token-quorum 0 -peers "$PEERA" -registry "$REGA" >"$W/add0.out" 2>&1 || true
echo "publish output: $(tail -1 "$W/add0.out")"
# The refusal must be the VALIDATOR's, for the missing token: the registry relays the chain's
# "entry has no publish token (required)". A client-side refusal is not this property.
if grep -qiE 'entry refused: .*no publish token' "$W/add0.out"; then
  echo "NEGATIVE: PASS (the validator refused the token-less publish — 'entry has no publish token')"
else echo "NEGATIVE: FAIL (token-less publish was not refused)"; exit 1; fi

echo ""
echo "################ POSITIVE: a tokened publish commits ################"
head -c 1048576 /dev/urandom >"$W/f1.bin" || exit 1
tokened_add "$W/add1.out" "$W/f1.bin" -token-quorum 1 -peers "$PEERA" -registry "$REGA" \
  || { echo "POSITIVE: FAIL (the tokened publish did not commit: $(tail -1 "$W/add1.out"))"; exit 1; }
echo "publish output: $(tail -1 "$W/add1.out")"; sleep 3
H1=$($SILT chain-status -store "$W/dA" | awk '/head height/{print $3}')
grep -qi 'committed block' "$W/dA.stdout" && [ "${H1:-0}" -ge 1 ] || { echo "POSITIVE: FAIL (tokened publish did not commit)"; exit 1; }
echo "committed at head height $H1 (tokened, no Publisher)"

echo ""
echo "################ RESTART THE ISSUER, then issue again ################"
KEYHASH_BEFORE=$(shasum -a 256 "$W/dA/issuer/issuer.key" | awk '{print $1}')
echo "kill A (the issuer)"; kill "${PIDS[1]}"; wait "${PIDS[1]}" 2>/dev/null   # PIDS[1] = A (B started first)
mv "$W/dA.stdout" "$W/dA.boot1.stdout"
start_val 1 "$PA" dA "$IDB" -serve-registry "127.0.0.1:$PREG" -bootstrap "$PEERB"
await "$W/dA.stdout" '^registry:'
REGA=$(grep '^registry:' "$W/dA.stdout" | sed -E 's/.*serving ([^ ]+).*/\1/')
PEERA=$(awk '/^peer:/{print $2}' "$W/dA.stdout")
KEYHASH_AFTER=$(shasum -a 256 "$W/dA/issuer/issuer.key" | awk '{print $1}')
echo "A: $(grep -iE 'reloaded.*bond|no re-plot' "$W/dA.stdout" | tail -1)"
echo "issuer key unchanged: $([ "$KEYHASH_BEFORE" = "$KEYHASH_AFTER" ] && echo yes || echo NO)"
# The restarted issuer reloads its chain (its key is already committed), so the tokened publish
# needs no wait beyond the gather readiness tokened_add already allows for.
head -c 1048576 /dev/urandom >"$W/f2.bin" || exit 1
tokened_add "$W/add2.out" "$W/f2.bin" -token-quorum 1 -peers "$PEERA" -registry "$REGA" \
  || { echo "FLOW: FAIL (the restarted issuer's tokened publish did not commit: $(tail -1 "$W/add2.out"))"; exit 1; }
echo "publish output: $(tail -1 "$W/add2.out")"; sleep 3
H2=$($SILT chain-status -store "$W/dA" | awk '/head height/{print $3}')

if [ -n "$KEYHASH_BEFORE" ] && [ "$KEYHASH_BEFORE" = "$KEYHASH_AFTER" ] && [ "${H2:-0}" -gt "${H1:-0}" ]; then
  echo ""
  echo "FLOW (issuer survives restart): PASS"
  echo "  issuer key reloaded byte-identical (no re-mint), and a token issued by the"
  echo "  RESTARTED issuer still committed (head height $H1 → $H2) — peers accept it."
else
  echo "FLOW: FAIL (keyBefore=$KEYHASH_BEFORE keyAfter=$KEYHASH_AFTER  h1=$H1 h2=$H2)"; exit 1
fi
