#!/bin/sh
# All interfaces are internal Docker bridges. No request goes to a real CDN.
set -eu
cd "$(dirname "$0")/.."
case "$(docker info --format '{{.Architecture}}')" in
  amd64|x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) exit 2 ;;
esac
image="xbox-download-proxy:v0.2.0-$arch"
nets=""
id=""
cleanup() {
  if [ -n "$id" ]; then docker rm -f "$id" >/dev/null; fi
  for net in $nets; do docker network rm "$net" >/dev/null; done
}
trap cleanup EXIT
for num in 0 1 2 3 4 5 6 7 8; do
  key="xbox-download-proxy-check-$$-$num"
  docker network create --internal --subnet "172.30.249.$((num * 8))/29" "$key" >/dev/null
  nets="$nets $key"
done
client=172.30.249.3
for n in 1 2 3 4 8; do
  sources=""
  expected=""
  i=1
  while [ "$i" -le "$n" ]; do
    sources="${sources:+$sources,}172.30.249.$((8*i+2))"
    expected="${expected:+$expected }line-$i"
    i=$((i+1))
  done
  id=$(docker create --pull never --network "xbox-download-proxy-check-$$-0" --ip 172.30.249.2     --read-only --cap-drop ALL --security-opt no-new-privileges --memory 256m     -e XBOX_DOWNLOAD_PROXY_CLIENT="$client" -e XBOX_DOWNLOAD_PROXY_LISTEN=172.30.249.2:18080     -e XBOX_DOWNLOAD_PROXY_SOURCES="$sources" -e XBOX_DOWNLOAD_PROXY_DASHBOARD=1 "$image")
  i=1
  while [ "$i" -le "$n" ]; do
    docker network connect --ip "172.30.249.$((8*i+2))" "xbox-download-proxy-check-$$-$i" "$id"
    i=$((i+1))
  done
  docker start "$id" >/dev/null
  docker exec "$id" /xbox-download-proxy -check
  docker logs "$id" 2>&1 | grep -F "[$expected]"
  docker rm -f "$id" >/dev/null
  id=""
done
