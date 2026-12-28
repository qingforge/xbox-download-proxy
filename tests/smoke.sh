#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
export COMPOSE_PROJECT_NAME="xbox-download-proxy-smoke-$$"
export XBOX_DOWNLOAD_PROXY_PORT=${XBOX_DOWNLOAD_PROXY_PORT:-39187}
# An existing service on the smoke port should cause a failure, not be replaced.
trap 'docker compose down' EXIT
./deploy/install.sh --offline
test "$(curl -sf --noproxy '*' -o /dev/null -w '%{http_code}' -H 'Host: example.org' "http://127.0.0.1:$XBOX_DOWNLOAD_PROXY_PORT/" || :)" = 403
test "$(curl -sS --noproxy '*' -H 'Host: assets1.xboxlive.cn' -H 'Xbox-Download-Proxy-Test-Down: first' -o /dev/null -w '%{http_code}' "http://127.0.0.1:$XBOX_DOWNLOAD_PROXY_PORT/")" = 400
test "$(curl -sS --noproxy '*' -H 'Host: assets1.xboxlive.cn' -H 'Range: bytes=1-2,4-6' -o /dev/null -w '%{http_code}' "http://127.0.0.1:$XBOX_DOWNLOAD_PROXY_PORT/")" = 416

base="http://127.0.0.1:$XBOX_DOWNLOAD_PROXY_PORT/dashboard"
test "$(curl -sS --noproxy '*' -o /dev/null -w '%{http_code}' "$base/status")" = 403
./deploy/install.sh --offline --dashboard
curl -fsS --noproxy '*' "$base/" | grep -q 'Xbox Download Proxy'
curl -fsS --noproxy '*' "$base/status" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert not d["Measuring"] and [v["Name"] for v in d["Lines"]]==["direct"]'
