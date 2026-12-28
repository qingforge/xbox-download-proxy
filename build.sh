#!/bin/sh
set -eu
cd "$(dirname "$0")"
v=${VERSION:-dev}
case "$v" in *[!a-zA-Z0-9._-]*) echo "invalid version" >&2; exit 1;; esac
mkdir -p dist
if [ ! -f dist/cacert.pem ]; then
  curl -fsS --retry 2 --max-time 60 https://curl.se/ca/cacert-2026-12-03.pem -o dist/cacert.pem.tmp
  mv dist/cacert.pem.tmp dist/cacert.pem
fi
digest=e356a5219f234da64b8589947e3a6f1ed9fc0906358c8d354d804bf3c0ff2f12
if command -v sha256sum >/dev/null; then
  echo "$digest  dist/cacert.pem" | sha256sum -c -
else
  echo "$digest  dist/cacert.pem" | shasum -a 256 -c -
fi
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false -trimpath -ldflags="-s -w -X main.buildVersion=$v" -o "dist/xbox-download-proxy-$arch" .
done
if [ "${1:-}" = binaries ]; then exit; fi
for arch in amd64 arm64; do
  tag="xbox-download-proxy:$v-$arch"
  docker build --provenance=false --network=none --platform "linux/$arch" --build-arg VERSION="$v" -t "$tag" .
  docker save -o "dist/xbox-download-proxy-$v-$arch.tar" "$tag"
done
(cd dist; for file in "xbox-download-proxy-$v-amd64.tar" "xbox-download-proxy-$v-arm64.tar"; do
  if command -v sha256sum >/dev/null; then sha256sum "$file"; else shasum -a 256 "$file"; fi
done > SHA256SUMS)
if [ "$v" = "v0.1.0" ]; then python3 -B deploy/render.py; fi
