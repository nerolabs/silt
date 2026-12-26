#!/usr/bin/env bash
# With no arguments (or `try`), run the small local network from examples/. With anything else,
# run that silt command.
set -euo pipefail
if [ "${1:-try}" = try ]; then
  [ $# -gt 0 ] && shift
  # The UI must listen beyond the container's own loopback for a published port to reach it. The
  # published port decides who can reach it from outside; another container on the same Docker
  # network can reach it too, and read what the UI shows. Changes need the printed token.
  export SILT=/usr/local/bin/silt SILT_TRY_UI="${SILT_TRY_UI:-0.0.0.0:8080}" SILT_TRY_CONTAINER="${HOSTNAME:-CONTAINER}"
  exec /usr/local/share/silt/try-a-local-network.sh "$@"
fi
exec silt "$@"
