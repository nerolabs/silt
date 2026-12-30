#!/usr/bin/env bash
# Run a small silt network on this machine, to try it.
#
# Starts three validators and one storage node on loopback, with the web UI on the first
# validator, and prints the UI's address. Everything stays on this machine: the nodes
# talk to each other over 127.0.0.1 and to nothing else. Ctrl-C stops them all.
#
#   ./examples/try-a-local-network.sh           # run until Ctrl-C
#   ./examples/try-a-local-network.sh --check   # publish and fetch one file, then stop
#
# It builds `silt` from this repository, so the network always runs the code you cloned.
# Set SILT=/path/to/silt to use a binary you built yourself; outside a clone it falls back to
# `silt` from PATH. Set SILT_TRY_UI=ADDRESS:PORT to choose where the web UI listens; the container
# image does, and sets SILT_TRY_CONTAINER so the printed commands work from outside it.
# Scratch state lives in a new directory for each run, under $SILT_TRY_DIR if you set it. Only you
# can read it: the logs in it hold the web UI's access token. A check that passes deletes it.
#
# The validators run the same consensus as a real network, objective and bond-weighted with three
# launch anchors, but with no bond floor, 8 MiB bonds and a short draw window, so a laptop is
# ready in seconds. A real network's default bond is 256 MiB.
set -uo pipefail

CHECK=0
[ "${1:-}" = "--check" ] && CHECK=1

# A silt left on PATH from an older clone would run old code against this one's flags, so a
# clone builds its own; PATH is only the fallback for a script copied out of the repository.
REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [ -n "${SILT:-}" ]; then
  [ -x "$SILT" ] || { echo "SILT=$SILT is not an executable"; exit 1; }
elif [ -d "$REPO/cmd/silt" ] && [ -f "$REPO/go.mod" ]; then
  command -v go >/dev/null 2>&1 || { echo "building silt needs Go 1.27.5 or newer: https://go.dev/dl/"; exit 1; }
  echo "building silt…"
  (cd "$REPO" && go build -o "$REPO/silt" ./cmd/silt) || exit 1
  SILT="$REPO/silt"
elif command -v silt >/dev/null 2>&1; then
  SILT="$(command -v silt)"
else
  echo "not inside the silt repository and no silt on PATH"; exit 1
fi

umask 077
[ -z "${SILT_TRY_DIR:-}" ] || mkdir -p "$SILT_TRY_DIR"
W="$(mktemp -d "${SILT_TRY_DIR:-${TMPDIR:-/tmp}}/silt-try.XXXXXX")" || { echo "could not create a scratch directory"; exit 1; }
PIDS=()
cleanup() { for p in "${PIDS[@]:-}"; do kill "$p" 2>/dev/null; done; wait 2>/dev/null; }
goodbye() {
  trap - EXIT INT TERM; cleanup; echo
  if [ -n "${SILT_TRY_CONTAINER:-}" ]; then echo "The network has stopped. Its test data is inside the container; remove the container to delete it."; exit 130; fi
  echo "The network has stopped. Its test data is in $W; delete that directory when you're done with it."; exit 130
}
trap cleanup EXIT
trap goodbye INT TERM

NAMES=(a b c store)
alive() { # say so if a node stopped: without its validators the network cannot go on
  local i
  for i in "${!PIDS[@]}"; do
    kill -0 "${PIDS[$i]}" 2>/dev/null && continue
    echo "node ${NAMES[$i]} stopped, so the network can't go on. Its last lines, from $W/${NAMES[$i]}.out:" >&2
    tail -5 "$W/${NAMES[$i]}.out" | sed -E 's/token=[^[:space:]]+/token=REDACTED/' >&2
    return 1
  done
}

await() { # await FILE REGEX SECONDS — wait for a line, print it
  local i
  for i in $(seq 1 $(( $3 * 5 ))); do
    alive || return 1
    if grep -qE "$2" "$1" 2>/dev/null; then grep -E "$2" "$1" | head -1; return 0; fi
    sleep 0.2
  done
  echo "timed out waiting for /$2/ in $1:" >&2; tail -20 "$1" | sed -E 's/token=[^[:space:]]+/token=REDACTED/' >&2; return 1
}

IDA=$("$SILT" id -id-seed 9101); IDB=$("$SILT" id -id-seed 9102); IDC=$("$SILT" id -id-seed 9103)
ANCHORS="$IDA,$IDB,$IDC"
validator() { # validator NAME SEED ATTESTERS [extra flags…]
  local name=$1 seed=$2 att=$3; shift 3
  "$SILT" daemon -draw-window=5 -id-seed "$seed" -listen 127.0.0.1:0 -store "$W/$name" -mdns=false \
    -validator -anchors "$ANCHORS" -attesters "$att" -mature-validators 3 -quorum 2 \
    -min-bond 1M -min-bond-floor 0 -bond 8M -capacity 1G "$@" >"$W/$name.out" 2>&1 &
  PIDS+=($!)
}

echo "starting the network in $W …"
# The UI's node keeps a library and cares for what it publishes. Both are off by default on a real
# network, where they show other nodes, or whoever holds the disk, what you published or can read.
validator a 9101 "$IDB,$IDC" -serve-registry 127.0.0.1:0 -ui "${SILT_TRY_UI:-127.0.0.1:0}" -library -care-published
PEERA=$(await "$W/a.out" '^peer:' 30 | awk '{print $2}') || exit 1
validator b 9102 "$IDA,$IDC" -bootstrap "$PEERA"
validator c 9103 "$IDA,$IDB" -bootstrap "$PEERA"
"$SILT" daemon -draw-window=5 -listen 127.0.0.1:0 -store "$W/store" -mdns=false -bootstrap "$PEERA" -capacity 1G >"$W/store.out" 2>&1 &
PIDS+=($!)
REG=$(await "$W/a.out" '^registry:' 30 | sed -E 's/.*serving ([^ ]+).*/\1/') || exit 1
UI=$(await "$W/a.out" '^ui: http' 30 | awk '{print $2}') || exit 1
# In a container the UI listens on every address, and is opened through a port published on the
# host's 127.0.0.1. The address is printed in numbers: "localhost" can also mean ::1, where another
# program may be listening, and the address carries the token.
if [ -n "${SILT_TRY_CONTAINER:-}" ]; then
  bound="${UI#http://}"; bound="${bound%%/*}"
  UI="http://127.0.0.1:${bound##*:}/${UI#http://*/}"
fi
for n in b c store; do await "$W/$n.out" '^peer:' 30 >/dev/null || exit 1; done
# The UI accepts a file only once the validators can issue publish tokens. Before that a publish
# is refused, so the address is printed only after validator a logs that publishing is open.
echo "waiting for the validators to set up their storage; this usually takes about half a minute…"
await "$W/a.out" '^publishing: open' 120 >/dev/null || exit 1

if [ "$CHECK" = 1 ]; then
  head -c 300000 /dev/urandom >"$W/hello.bin"
  # One attempt, as a person would make it: once publishing is open, the first publish must work.
  out=$("$SILT" swarm add "$W/hello.bin" -peers "$PEERA" -registry "$REG" 2>&1)
  link=$(printf '%s' "$out" | grep -oE '^silt:v1:[^ ]+' | head -1)
  [ -n "$link" ] || { echo "CHECK FAILED: the first publish after publishing opened was refused"; printf '%s\n' "$out" | tail -5; exit 1; }
  "$SILT" swarm get "$link" -o "$W/hello.out" -peers "$PEERA" -registry "$REG" >/dev/null 2>&1
  alive || { echo "CHECK FAILED: a node stopped during the check"; exit 1; }
  if cmp -s "$W/hello.bin" "$W/hello.out"; then
    cleanup; PIDS=(); rm -rf "$W"
    echo "CHECK PASSED: published and fetched back bit-perfect"; exit 0
  fi
  echo "CHECK FAILED: the fetched file differs from the published one"; exit 1
fi

RUN="$SILT"; WHERE="on this machine"; FILES=""
if [ -n "${SILT_TRY_CONTAINER:-}" ]; then
  RUN="docker exec $SILT_TRY_CONTAINER silt"; WHERE="in this container"
  FILES="
  Those commands read and write files inside the container. Use /tmp/FILE and /tmp/OUT in them.
    Copy a file in:    docker exec -i $SILT_TRY_CONTAINER sh -c 'cat > /tmp/FILE' < FILE
    Copy a file out:   docker cp $SILT_TRY_CONTAINER:/tmp/OUT OUT
"
fi
cat <<MSG

silt is running $WHERE: three validators and one storage node.

  Open this in your browser:  $UI

  That address carries the web UI's access token, so don't paste it anywhere public.

You don't need anything else. To use the command line instead:

  Publish:    $RUN swarm add FILE -peers $PEERA -registry $REG
  Fetch:      $RUN swarm get LINK -o OUT -peers $PEERA -registry $REG
$FILES
Each run starts a new, empty network, so a link from this one won't work on the next.
Node logs are in $W. Press Ctrl-C to stop the network.
MSG
# Run until Ctrl-C.
while alive; do sleep 2 & wait $!; done
exit 1
