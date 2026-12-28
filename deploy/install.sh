#!/bin/sh
# Start an isolated Docker preview, or the source-bound Linux profile.
set -eu
cd "$(dirname "$0")/.."
version=v0.2.0
profile=compose.yaml
mode=registry
while [ "$#" -gt 0 ]; do
  case "$1" in
    --dashboard) export XBOX_DOWNLOAD_PROXY_DASHBOARD=1 ;;
    --host) profile=compose.host.yaml ;;
    --build) mode=build ;;
    --offline) mode=offline ;;
    --release) mode=release ;;
    *) echo 'Usage: ./deploy/install.sh [--dashboard] [--host] [--build|--offline|--release]' >&2; exit 2 ;;
  esac
  shift
done
docker compose version >/dev/null
docker compose -f "$profile" config --quiet
arch=$(docker info --format '{{.Architecture}}')
case "$arch" in
 amd64|x86_64) arch=amd64 ;;
 aarch64|arm64) arch=arm64 ;;
 *) echo "Unsupported Docker server architecture: $arch" >&2; exit 1 ;;
esac
name=xbox-download-proxy-$version-$arch.tar
case "$mode" in
 build)
   VERSION=$version ./build.sh binaries
   export XBOX_DOWNLOAD_PROXY_IMAGE=xbox-download-proxy:$version-$arch
   docker build --network=none --platform "linux/$arch" --build-arg VERSION=$version -t "$XBOX_DOWNLOAD_PROXY_IMAGE" .
   ;;
 offline|release)
   folder=dist
   if [ "$mode" = release ]; then
     folder=$(mktemp -d)
     trap 'rm -f "$folder/SHA256SUMS" "$folder/$name"; rmdir "$folder"' EXIT
     for file in SHA256SUMS "$name"; do
       curl -fsSL --proto '=https' --proto-redir '=https' --retry 2 --max-time 120 \
        "https://github.com/qingforge/xbox-download-proxy/releases/download/$version/$file" -o "$folder/$file"
     done
   fi
   expected=$(awk -v name="$name" '$2==name{print $1}' "$folder/SHA256SUMS")
   [ "${#expected}" = 64 ] || exit 1
   if command -v sha256sum >/dev/null; then
     echo "$expected  $folder/$name" | sha256sum -c -
   else
     echo "$expected  $folder/$name" | shasum -a 256 -c -
   fi
   docker load -i "$folder/$name"
   export XBOX_DOWNLOAD_PROXY_IMAGE=xbox-download-proxy:$version-$arch
   ;;
 registry)
   docker compose -f "$profile" pull
   ;;
esac
docker compose -f "$profile" up -d --wait --wait-timeout 45 --pull never
docker compose -f "$profile" ps

if [ "${XBOX_DOWNLOAD_PROXY_DASHBOARD:-0}" = 1 ]; then
  address="127.0.0.1:${XBOX_DOWNLOAD_PROXY_PORT:-18080}"
  if [ "$profile" = compose.host.yaml ]; then address="$XBOX_DOWNLOAD_PROXY_LISTEN"; fi
  echo "Dashboard: http://$address/dashboard/"
fi
