#!/bin/sh
# All four interfaces are internal Docker bridges. No request goes to a real CDN.
set -eu
cd "$(dirname "$0")/.."
case "$(docker info --format '{{.Architecture}}')" in
  amd64|x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) exit 2 ;;
esac
image="xbox-download-proxy:v0.1.0-$arch"
nets=""
id=""
cleanup() {
  if [ -n "$id" ]; then docker rm -f "$id" >/dev/null; fi
  for net in $nets; do docker network rm "$net" >/dev/null; done
}
trap cleanup EXIT
for num in 0 1 2 3; do
  key="xbox-download-proxy-check-$$-$num"
  docker network create --internal --subnet "172.30.249.$((num * 8))/29" "$key" >/dev/null
  nets="$nets $key"
  cidr=$(docker network inspect -f '{{(index .IPAM.Config 0).Subnet}}' "$key")
  ip=$(python3 -c 'import sys,ipaddress;print(ipaddress.ip_network(sys.argv[1])[2])' "$cidr")
  set -- "$@" "$ip"
done
client=172.30.249.3
id=$(docker create --pull never --network "xbox-download-proxy-check-$$-0" --ip "$1" \
  --read-only --cap-drop ALL --security-opt no-new-privileges --memory 256m \
  -e XBOX_DOWNLOAD_PROXY_CLIENT="$client" -e XBOX_DOWNLOAD_PROXY_LISTEN="$1:18080" -e XBOX_DOWNLOAD_PROXY_SOURCES="$2,$3,$4" "$image")
docker network connect --ip "$2" "xbox-download-proxy-check-$$-1" "$id"
docker network connect --ip "$3" "xbox-download-proxy-check-$$-2" "$id"
docker network connect --ip "$4" "xbox-download-proxy-check-$$-3" "$id"
docker start "$id" >/dev/null
docker inspect "$id" --format "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}"
docker exec "$id" /xbox-download-proxy -check
docker logs "$id" 2>&1 | grep -F '[china-telecom china-unicom china-mobile]'
