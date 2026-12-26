#!/usr/bin/env bash
# Build the container image and use it the way a newcomer would:
#   1. the demo publishes and fetches a file inside the container;
#   2. the demo's UI is reachable from outside through a published port, at the printed address,
#      takes a publish with the printed token, refuses one without it, and refuses a request
#      that is not addressed to localhost;
#   3. the printed command line works from outside, through docker exec;
#   4. a node keeps its identity on its volume across a new container, and runs without root.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
IMAGE="${IMAGE:-silt-check}"
DEMO="silt-check-demo-$$"; NODE="silt-check-node-$$"; VOL="silt-check-data-$$"
T="$(mktemp -d)"
fail() { echo "FAIL: $*" >&2; docker logs "$DEMO" 2>&1 | tail -30 >&2 || true; exit 1; }
cleanup() { docker rm -f "$DEMO" "$NODE" >/dev/null 2>&1 || true; docker volume rm "$VOL" >/dev/null 2>&1 || true; rm -rf "$T"; }
trap cleanup EXIT

docker build -t "$IMAGE" .
docker run --rm "$IMAGE" try --check || fail "the demo's own check failed in the container"

docker run -d --name "$DEMO" -p 127.0.0.1:18080:8080 "$IMAGE" >/dev/null
for _ in $(seq 1 150); do docker logs "$DEMO" 2>&1 | grep -q 'Open this in your browser' && break; sleep 1; done
URL=$(docker logs "$DEMO" 2>&1 | sed -n 's/.*Open this in your browser: *//p')
case "$URL" in "http://localhost:8080/?token="?*) ;; *) fail "unexpected UI address: '$URL'";; esac
TOKEN="${URL#*token=}"
UI=http://localhost:18080
curl -sf "$UI/api/status" >/dev/null || fail "the UI is not reachable through the published port"
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
[ "$(code -H 'Host: 192.0.2.7:8080' "$UI/api/status")" = 403 ] || fail "the UI answered a request not addressed to localhost"
head -c 100000 /dev/urandom >"$T/in.bin"
[ "$(code -F "file=@$T/in.bin" "$UI/api/publish")" = 401 ] || fail "the UI took a publish without the token"
[ "$(code -H "Authorization: Bearer $TOKEN" -F "file=@$T/in.bin" "$UI/api/publish")" = 200 ] || fail "the UI refused a publish with the token"

ADD=$(docker logs "$DEMO" 2>&1 | sed -n 's/^  Publish: *//p'); GET=$(docker logs "$DEMO" 2>&1 | sed -n 's/^  Fetch: *//p')
docker cp "$T/in.bin" "$DEMO:/tmp/FILE" >/dev/null
LINK=$(${ADD/ FILE / /tmp/FILE } 2>&1 | grep -oE 'silt:v1:[^ ]+' | head -1) || true
[ -n "$LINK" ] || fail "the printed publish command did not return a link"
GET="${GET/ LINK / $LINK }"; ${GET/ OUT / /tmp/OUT } >/dev/null 2>&1 || fail "the printed fetch command failed"
docker cp "$DEMO:/tmp/OUT" "$T/out.bin" >/dev/null
cmp "$T/in.bin" "$T/out.bin" || fail "the fetched file differs"

docker stop -t 20 "$DEMO" >/dev/null
docker logs "$DEMO" 2>&1 | grep -q 'The network has stopped' || fail "docker stop did not stop the network cleanly"

node_id() {
  docker run -d --name "$NODE" -v "$VOL:/data" "$IMAGE" daemon -store /data/node -listen 0.0.0.0:4001 -capacity 100M >/dev/null
  for _ in $(seq 1 60); do docker logs "$NODE" 2>&1 | grep -q '^peer:' && break; sleep 1; done
  [ "$(docker exec "$NODE" id -u)" = 10001 ] || { echo "the node does not run as user 10001" >&2; return 1; }
  docker logs "$NODE" 2>&1 | sed -nE 's/^peer: *([0-9a-f]{64})@.*/\1/p' | head -1
  docker rm -f "$NODE" >/dev/null
}
FIRST=$(node_id) || fail "the node did not start"; SECOND=$(node_id) || fail "the node did not restart"
[ -n "$FIRST" ] && [ "$FIRST" = "$SECOND" ] || fail "the node changed identity with its volume kept ('$FIRST' then '$SECOND')"
echo "PASS: demo, UI through a published port, printed commands, clean stop, identity kept"
