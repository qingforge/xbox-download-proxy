#!/bin/sh
# No published ports. Only the disposable address initializer needs NET_ADMIN,
# confined to this test's network namespace with no external interfaces.
set -eu
cd "$(dirname "$0")/.."
version=$(tr -d '[:space:]' < VERSION)
tmp=$(mktemp -d)
id=""
cleanup() {
  if [ -n "$id" ]; then docker rm -f "$id" >/dev/null || :; fi
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP
if [ "$#" -eq 0 ]; then
  case $(docker info --format '{{.Architecture}}') in
    arm64|aarch64) set -- arm64 ;;
    amd64|x86_64) set -- amd64 ;;
    *) exit 2 ;;
  esac
fi
for arch in "$@"; do
  case "$arch" in arm64|amd64) ;; *) exit 2 ;; esac
  img="xbox-download-proxy:$version-$arch"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false -o "$tmp/client" ./tests/testdata/domain-recovery
  chmod 755 "$tmp/client"
  id=$(docker run --detach --pull never --platform "linux/$arch" --network none --user 65534:65534 \
    --cap-drop ALL --security-opt no-new-privileges --read-only --memory 256m --memory-swap 256m \
    --cpus 0.5 --pids-limit 64 -v "$tmp/client:/client:ro" --entrypoint /client \
    -e XBOX_DOWNLOAD_PROXY_CLIENT=172.30.249.3 -e XBOX_DOWNLOAD_PROXY_LISTEN=172.30.249.2:18080 \
    -e XBOX_DOWNLOAD_PROXY_SOURCES=172.30.249.10,172.30.249.18,172.30.249.26 \
    -e XBOX_DOWNLOAD_PROXY_DASHBOARD=control -e XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN=isolated-recovery-fixture \
    -e RECOVERY_DEFAULTS="${RECOVERY_DEFAULTS:-0}" -e GOMAXPROCS=2 "$img")
  docker run --rm --pull never --platform "linux/$arch" --network "container:$id" --user 0 \
    --cap-drop ALL --cap-add NET_ADMIN --security-opt no-new-privileges --read-only \
    -v "$tmp/client:/client:ro" --entrypoint /client "$img" init
  code=$(docker wait "$id")
  echo "$arch $version exit=$code"
  docker logs "$id" > "$tmp/log" 2>&1
  if [ "$code" != 0 ] || grep -q 'panic serving' "$tmp/log"; then cat "$tmp/log"; exit 1; fi
  grep -E '^version |^mode=|^PASS |^cooldown_seconds=|^recovery_check_ms=|^continuation ' "$tmp/log"
  grep -Fxq "version $version" "$tmp/log"
  grep -q '^PASS ' "$tmp/log"
  docker rm "$id" >/dev/null
  id=""
done
