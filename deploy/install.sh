#!/bin/sh
# Start an isolated Docker preview, the source-bound Linux profile, or perform a verified rollback.
set -eu
cd "$(dirname "$0")/.."
default_ver="v1.0.0-rc.3"
if [ -f VERSION ]; then
  default_ver=$(tr -d ' \t\r\n' < VERSION)
fi
version="${VERSION:-$default_ver}"
profile=compose.yaml
mode=registry
rollback_tar=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --dashboard) export XBOX_DOWNLOAD_PROXY_DASHBOARD=1 ;;
    --control)
      token=${XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN:-}
      if [ "${#token}" -lt 16 ]; then
        echo "ERROR: --control requires XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN (>=16 chars) to be set in environment" >&2
        exit 2
      fi
      export XBOX_DOWNLOAD_PROXY_DASHBOARD=control
      ;;
    --host) profile=compose.host.yaml ;;
    --build) mode=build ;;
    --offline) mode=offline ;;
    --release) mode=release ;;
    --rollback)
      shift
      if [ "$#" -eq 0 ]; then
        echo "ERROR: --rollback requires a previous archive path or version tag" >&2
        exit 2
      fi
      mode=rollback
      rollback_tar="$1"
      ;;
    *) echo 'Usage: ./deploy/install.sh [--dashboard|--control] [--host] [--build|--offline|--release|--rollback <archive-or-tag>]' >&2; exit 2 ;;
  esac
  shift
done

if [ "${XBOX_DOWNLOAD_PROXY_DASHBOARD:-0}" = control ]; then
  token=${XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN:-}
  [ "${#token}" -ge 16 ] || { echo 'Control requires an administrator token of at least 16 characters' >&2; exit 2; }
  if [ "$profile" = compose.host.yaml ]; then
    : "${XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN:?Set an independent private IPv4 management address and port for --host --control}"
  else
    export XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN=172.29.238.2:18443
  fi
  export XBOX_DOWNLOAD_PROXY_MGMT_ONLY_TLS=1
fi

docker compose version >/dev/null
docker compose -f "$profile" config --quiet
arch=$(docker info --format '{{.Architecture}}')
case "$arch" in
 amd64|x86_64) arch=amd64 ;;
 aarch64|arm64) arch=arm64 ;;
 *) echo "Unsupported Docker server architecture: $arch" >&2; exit 1 ;;
esac
name=xbox-download-proxy-$version-$arch.tar
previous_id=""
previous=$(docker compose -f "$profile" ps -q proxy)
if [ -n "$previous" ]; then
  previous_id=$(docker inspect --format '{{.Image}}' "$previous")
fi

verify_archive() {
  file_path=$1
  sums="$(dirname "$file_path")/SHA256SUMS"
  [ -s "$sums" ] || { echo "Missing trusted $sums" >&2; return 1; }
  expected=$(awk -v name="$(basename "$file_path")" '$2==name{print $1}' "$sums")
  [ "${#expected}" = 64 ] || { echo "No unique checksum for $file_path" >&2; return 1; }
  if command -v sha256sum >/dev/null 2>&1; then
    line=$(sha256sum < "$file_path")
  else
    line=$(shasum -a 256 < "$file_path")
  fi
  [ "${line%% *}" = "$expected" ] || { echo "Checksum mismatch for $file_path" >&2; return 1; }
}

case "$mode" in
 build)
   VERSION="$version" ./build.sh binaries
   export XBOX_DOWNLOAD_PROXY_IMAGE="xbox-download-proxy:$version-$arch"
   docker build --provenance=false --network=none --platform "linux/$arch" --build-arg VERSION="$version" -t "$XBOX_DOWNLOAD_PROXY_IMAGE" .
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
   verify_archive "$folder/$name"
   docker load -i "$folder/$name"
   export XBOX_DOWNLOAD_PROXY_IMAGE="xbox-download-proxy:$version-$arch"
   ;;
 rollback)
   if [ -f "$rollback_tar" ]; then
     verify_archive "$rollback_tar"
     output=$(docker load -i "$rollback_tar")
     loaded=$(printf '%s\n' "$output" | awk '/Loaded image:/ {print $3}')
     case "$loaded" in
       xbox-download-proxy:*-"$arch") ;;
       *) echo "Unexpected rollback image or architecture" >&2; exit 1 ;;
     esac
     if [ -z "$loaded" ]; then
       echo "ERROR: failed to determine image tag from $rollback_tar" >&2
       exit 1
     fi
     export XBOX_DOWNLOAD_PROXY_IMAGE="$loaded"
   else
     docker image inspect "$rollback_tar" >/dev/null
     export XBOX_DOWNLOAD_PROXY_IMAGE="$rollback_tar"
   fi
   ;;
 registry)
   docker compose -f "$profile" pull
   ;;
esac

if ! docker compose -f "$profile" up -d --wait --wait-timeout 45 --pull never; then
  echo "ERROR: container startup or healthcheck failed for $profile" >&2
  if [ -n "$previous_id" ]; then
    export XBOX_DOWNLOAD_PROXY_IMAGE="$previous_id"
    if docker compose -f "$profile" up -d --wait --wait-timeout 45 --pull never; then
      echo "Restored previous image $previous_id. State volume retained." >&2
    else
      echo "Rollback healthcheck failed. Inspect the preserved state volume." >&2
    fi
  fi
  exit 1
fi
docker compose -f "$profile" ps

if [ "${XBOX_DOWNLOAD_PROXY_DASHBOARD:-0}" != 0 ]; then
  address="127.0.0.1:${XBOX_DOWNLOAD_PROXY_PORT:-18080}"
  if [ "$profile" = compose.host.yaml ]; then address="$XBOX_DOWNLOAD_PROXY_LISTEN"; fi
  scheme=http
  if [ "${XBOX_DOWNLOAD_PROXY_MGMT_ONLY_TLS:-0}" = 1 ]; then
    scheme=https
    address="127.0.0.1:${XBOX_DOWNLOAD_PROXY_MGMT_PORT:-18443}"
    if [ "$profile" = compose.host.yaml ]; then address="$XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN"; fi
  fi
  echo "Dashboard (${XBOX_DOWNLOAD_PROXY_DASHBOARD}): $scheme://$address/dashboard/"
fi
