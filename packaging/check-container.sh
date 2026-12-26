#!/usr/bin/env bash
# Build the container image and use it the way a newcomer would:
#   1. nothing outside the repository's tracked files enters the build;
#   2. the demo publishes and fetches a file inside the container;
#   3. the demo's UI opens through a published port at the printed address: the page and everything
#      it loads, a publish with the printed token (refused without it), and a fetch of that link;
#   4. the printed command line works from outside, and stopping the container stops the demo;
#   5. a node runs as an ordinary user, stops when asked, keeps its identity on its volume, and is
#      a different node on a different volume.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
IMAGE="${IMAGE:-silt-check}"
DEMO="silt-check-demo-$$"; NODE="silt-check-node-$$"; VOL="silt-check-data-$$"; VOL2="silt-check-data2-$$"
T="$(mktemp -d)"
DECOYS=(cmd/silt/ui/decoy-identity.pem cmd/silt/ui/decoy-ui-token core/.silt-decoy/identity.pem packaging/decoy-notes.md)
# The logs carry the UI's access token; never print it.
logs() { docker logs "$1" 2>&1; }
redact() { sed -E 's/token=[^[:space:]"&]+/token=REDACTED/g'; }
fail() { echo "FAIL: $*" | redact >&2; for c in "$DEMO" "$NODE"; do logs "$c" | redact | tail -30 >&2 || true; done; exit 1; }
cleanup() {
  docker rm -f "$DEMO" "$NODE" >/dev/null 2>&1 || true
  docker volume rm "$VOL" "$VOL2" >/dev/null 2>&1 || true
  rm -f "${DECOYS[@]}"; rmdir core/.silt-decoy 2>/dev/null || true
  rm -rf "$T"
}
trap cleanup EXIT

mkdir -p core/.silt-decoy
for d in "${DECOYS[@]}"; do echo decoy >"$d"; done
docker build --target build -t "$IMAGE-build" .
docker run --rm "$IMAGE-build" sh -c 'cd /src && find . -type f' | sed 's#^\./##' | sort >"$T/in-build"
git ls-files | sort >"$T/tracked"
[ "$(wc -l <"$T/in-build")" -gt 100 ] || fail "the build stage holds too few files to judge"
EXTRA=$(comm -23 "$T/in-build" "$T/tracked")
[ -z "$EXTRA" ] || fail "untracked files entered the build: $EXTRA"
docker build -t "$IMAGE" .
rm -f "${DECOYS[@]}"

docker run --rm "$IMAGE" try --check || fail "the demo's own check failed in the container"

docker run -d --name "$DEMO" -p 127.0.0.1:18080:8080 "$IMAGE" >/dev/null
for _ in $(seq 1 150); do logs "$DEMO" >"$T/demo.log"; grep -q 'Press Ctrl-C' "$T/demo.log" && break; sleep 1; done
URL=$(sed -n 's/.*Open this in your browser: *//p' "$T/demo.log")
case "$URL" in "http://localhost:8080/?token="?*) ;; *) fail "unexpected UI address: '$URL'";; esac
TOKEN="${URL#*token=}"
UI=http://localhost:18080
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }

curl -sf "$UI/${URL#http://localhost:8080/}" >"$T/index.html" || fail "the printed address does not open through the published port"
ASSETS=$(grep -oE '(src|href)="[^"/:]+\.(js|css|html)"' "$T/index.html" | cut -d'"' -f2 | sort -u)
for want in app.js publish.html; do grep -qx "$want" <<<"$ASSETS" || fail "the first page no longer loads or links $want"; done
for a in $ASSETS; do [ "$(code "$UI/$a")" = 200 ] || fail "the UI does not serve $a"; done
cmp <(curl -s "$UI/app.js") cmd/silt/ui/app.js || fail "the UI serves a different app.js"
[ "$(code -H 'Host: 192.0.2.7:8080' "$UI/api/status")" = 403 ] || fail "the UI answered a request not addressed to localhost"

head -c 100000 /dev/urandom >"$T/in.bin"
[ "$(code -F "file=@$T/in.bin" "$UI/api/publish")" = 401 ] || fail "the UI took a publish without the token"
curl -sf -H "Authorization: Bearer $TOKEN" -F "file=@$T/in.bin" "$UI/api/publish" >"$T/publish.json" || fail "the UI refused a publish with the token"
LINK=$(grep -oE 'silt:v1:[^"[:space:]]+' "$T/publish.json" | head -1) || fail "the UI's publish returned no link"
curl -sf -G --data-urlencode "link=$LINK" "$UI/api/fetch" >"$T/ui.bin" || fail "the UI could not fetch the link it returned"
cmp "$T/in.bin" "$T/ui.bin" || fail "the UI fetched a different file"

ADD=$(sed -n 's/^  Publish: *//p' "$T/demo.log"); GET=$(sed -n 's/^  Fetch: *//p' "$T/demo.log")
docker exec -i "$DEMO" sh -c 'cat > /tmp/FILE' <"$T/in.bin"
${ADD/ FILE / /tmp/FILE } >"$T/add.out" 2>&1 || fail "the printed publish command failed"
LINK=$(grep -oE 'silt:v1:[^ ]+' "$T/add.out" | head -1) || fail "the printed publish command returned no link"
GET="${GET/ LINK / $LINK }"
${GET/ OUT / /tmp/OUT } >/dev/null 2>&1 || fail "the printed fetch command failed"
docker cp "$DEMO:/tmp/OUT" "$T/out.bin" >/dev/null
cmp "$T/in.bin" "$T/out.bin" || fail "the fetched file differs"

exit_code() { docker inspect -f '{{.State.ExitCode}}' "$1"; }
docker stop -t 20 "$DEMO" >/dev/null
logs "$DEMO" | grep 'The network has stopped' >/dev/null || fail "stopping the container did not stop the network cleanly"
[ "$(exit_code "$DEMO")" = 130 ] || fail "the demo exited $(exit_code "$DEMO") when stopped, not 130"

node_id() { # node_id VOLUME — run a node on it, stop it, leave its ID in $ID
  docker run -d --name "$NODE" -v "$1:/data" "$IMAGE" daemon -store /data/node -listen 0.0.0.0:4001 -capacity 100M >/dev/null
  for _ in $(seq 1 60); do logs "$NODE" >"$T/node.log"; grep -q '^peer:' "$T/node.log" && break; sleep 1; done
  ID=$(sed -nE 's/^peer: *([0-9a-f]{64})@.*/\1/p' "$T/node.log" | head -1)
  [ -n "$ID" ] || fail "the node did not start"
  [ "$(docker exec "$NODE" id -u)" = 10001 ] || fail "the node does not run as user 10001"
  docker stop -t 20 "$NODE" >/dev/null
  [ "$(exit_code "$NODE")" != 137 ] || fail "the node had to be killed: it did not stop when asked"
  docker rm "$NODE" >/dev/null
}
node_id "$VOL"; FIRST=$ID
node_id "$VOL"; [ "$ID" = "$FIRST" ] || fail "the node changed identity with its volume kept"
node_id "$VOL2"; [ "$ID" != "$FIRST" ] || fail "two nodes on separate volumes have one identity"
echo "PASS: clean build context, demo, UI, printed commands, clean stops, identity kept on its volume"
