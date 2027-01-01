#!/bin/sh
set -eu
cd "$(dirname "$0")"
default_ver="dev"
if [ -f VERSION ]; then
  default_ver=$(tr -d ' \t\r\n' < VERSION)
fi
v=${VERSION:-$default_ver}
case "$v" in *[!a-zA-Z0-9._-]*) echo "invalid version: $v" >&2; exit 1;; esac

stage=$(mktemp -d .build.XXXXXXXX)
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' INT TERM HUP

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# Prepare and verify trusted CA bundle BEFORE 'binaries' mode returns so
# `deploy/install.sh --build` and `docker build --network=none` never fail on missing dist/cacert.pem.
  pinned_digest="e356a5219f234da64b8589947e3a6f1ed9fc0906358c8d354d804bf3c0ff2f12"
  expected_digest="${XBOX_CA_SHA256:-$pinned_digest}"
  if [ -n "${XBOX_CA_BUNDLE:-}" ]; then
    if [ ! -s "$XBOX_CA_BUNDLE" ]; then
      echo "ERROR: offline CA bundle XBOX_CA_BUNDLE=$XBOX_CA_BUNDLE does not exist or is empty" >&2
      exit 1
    fi
    cp "$XBOX_CA_BUNDLE" "$stage/cacert.pem"
  elif [ -s dist/cacert.pem ]; then
    cp dist/cacert.pem "$stage/cacert.pem"
  else
    if ! command -v curl >/dev/null 2>&1; then
      echo "ERROR: dist/cacert.pem is missing and curl is unavailable. Provide an offline CA bundle via XBOX_CA_BUNDLE=/path/to/cacert.pem (and matching XBOX_CA_SHA256)." >&2
      exit 1
    fi
    if ! curl -fsS --retry 2 --max-time 60 https://curl.se/ca/cacert-2026-12-03.pem -o "$stage/cacert.pem"; then
      rm -f "$stage/cacert.pem"
      echo "ERROR: failed to download CA bundle (offline environment). Supply a verified CA bundle via XBOX_CA_BUNDLE=/path/to/cacert.pem and XBOX_CA_SHA256=<sha256>." >&2
      exit 1
    fi
  fi

  if ! grep -q -- "-----BEGIN CERTIFICATE-----" "$stage/cacert.pem"; then
    echo "ERROR: dist/cacert.pem does not contain valid PEM certificates" >&2
    exit 1
  fi
  actual_digest=$(sha256_file "$stage/cacert.pem")
  if [ "$actual_digest" != "$expected_digest" ]; then
    echo "ERROR: dist/cacert.pem SHA-256 mismatch: got $actual_digest, expected $expected_digest" >&2
    exit 1
  fi
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false -trimpath -ldflags="-s -w -X main.buildVersion=$v" -o "$stage/xbox-download-proxy-$arch" .
done

(cd "$stage"; for bin in cacert.pem xbox-download-proxy-amd64 xbox-download-proxy-arm64; do
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$bin"; else shasum -a 256 "$bin"; fi
done > BINARIES.SHA256SUMS)

mkdir -p dist
mv "$stage"/* dist/

if [ "${1:-}" = binaries ]; then exit 0; fi

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker CLI is required to build container archives" >&2
  exit 1
fi

for arch in amd64 arm64; do
  tag="xbox-download-proxy:$v-$arch"
  docker build --provenance=false --network=none --platform "linux/$arch" --build-arg VERSION="$v" -t "$tag" .
  docker save -o "dist/xbox-download-proxy-$v-$arch.tar" "$tag"
done

(cd dist; for file in "xbox-download-proxy-$v-amd64.tar" "xbox-download-proxy-$v-arm64.tar"; do
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$file"; else shasum -a 256 "$file"; fi
done > SHA256SUMS)

VERSION="$v" python3 -B deploy/render.py
