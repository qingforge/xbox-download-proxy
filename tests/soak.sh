#!/bin/sh
# Isolated stability & fault-injection soak runner (default 24h, configurable via first arg or env).
# Zero external internet traffic: runs entirely against deterministic in-process multi-line simulation.
set -eu
cd "$(dirname "$0")/.."
DUR="${1:-${XBOX_DOWNLOAD_PROXY_SOAK_DURATION:-24h}}"
echo "Running Xbox Download Proxy isolated stability soak for duration=$DUR ..."
XBOX_DOWNLOAD_PROXY_SOAK_DURATION="$DUR" go test -v -count=1 -timeout 0 -run '^TestStabilitySoak$' .
