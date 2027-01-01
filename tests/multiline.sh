#!/bin/sh
# Verifies 1, 2, 3, 4, and 8 source-bound WAN interfaces on isolated non-masqueraded Docker bridges,
# checking both container readiness/healthcheck AND actual TCP source IP received by distinct simulated upstreams.
set -eu
cd "$(dirname "$0")/.."
case "$(docker info --format '{{.Architecture}}')" in
  amd64|x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) exit 2 ;;
esac
default_ver="v1.0.0-rc.3"
if [ -f VERSION ]; then
  default_ver=$(tr -d ' \t\r\n' < VERSION)
fi
ver="${VERSION:-$default_ver}"
image="xbox-download-proxy:$ver-$arch"
tmpdir="$(mktemp -d)"
nets=""
containers=""
harness_img="xdp-multiline-harness:$$"

cleanup() {
  set +e
  for c in $containers; do docker rm -f "$c" >/dev/null 2>&1 || true; done
  for net in $nets; do docker network rm "$net" >/dev/null 2>&1 || true; done
  docker image rm -f "$harness_img" >/dev/null 2>&1 || true
  rm -rf "$tmpdir"
}
trap cleanup EXIT

cat > "$tmpdir/harness.go" <<'GOEOF'
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

func netlinkTalk(msg []byte) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, syscall.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	if err := syscall.Sendto(fd, msg, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	nr, _, err := syscall.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	if nr >= 20 && binary.LittleEndian.Uint16(buf[4:6]) == syscall.NLMSG_ERROR {
		if errno := int32(binary.LittleEndian.Uint32(buf[16:20])); errno != 0 {
			return syscall.Errno(-errno)
		}
	}
	return nil
}

func addInterfaceIPv4(ip net.IP, ifIndex int) error {
	ip4 := ip.To4()
	b := make([]byte, 40)
	binary.LittleEndian.PutUint32(b[0:4], 40)
	binary.LittleEndian.PutUint16(b[4:6], syscall.RTM_NEWADDR)
	binary.LittleEndian.PutUint16(b[6:8], syscall.NLM_F_REQUEST|syscall.NLM_F_CREATE|syscall.NLM_F_REPLACE|syscall.NLM_F_ACK)
	binary.LittleEndian.PutUint32(b[8:12], 1)
	b[16], b[17] = syscall.AF_INET, 32
	binary.LittleEndian.PutUint32(b[20:24], uint32(ifIndex))
	binary.LittleEndian.PutUint16(b[24:26], 8)
	binary.LittleEndian.PutUint16(b[26:28], 2)
	copy(b[28:32], ip4)
	binary.LittleEndian.PutUint16(b[32:34], 8)
	binary.LittleEndian.PutUint16(b[34:36], 1)
	copy(b[36:40], ip4)
	return netlinkTalk(b)
}

func addHostRoute(dst, gw, prefSrc net.IP, ifIndex int) error {
	b := make([]byte, 60)
	binary.LittleEndian.PutUint32(b[0:4], 60)
	binary.LittleEndian.PutUint16(b[4:6], syscall.RTM_NEWROUTE)
	binary.LittleEndian.PutUint16(b[6:8], syscall.NLM_F_REQUEST|syscall.NLM_F_CREATE|syscall.NLM_F_REPLACE|syscall.NLM_F_ACK)
	binary.LittleEndian.PutUint32(b[8:12], 2)
	b[16], b[17], b[20], b[21], b[22], b[23] = syscall.AF_INET, 32, 254, 3, 0, 1
	binary.LittleEndian.PutUint16(b[28:30], 8)
	binary.LittleEndian.PutUint16(b[30:32], 1)
	copy(b[32:36], dst.To4())
	binary.LittleEndian.PutUint16(b[36:38], 8)
	binary.LittleEndian.PutUint16(b[38:40], 5)
	copy(b[40:44], gw.To4())
	binary.LittleEndian.PutUint16(b[44:46], 8)
	binary.LittleEndian.PutUint16(b[46:48], 7)
	copy(b[48:52], prefSrc.To4())
	binary.LittleEndian.PutUint16(b[52:54], 8)
	binary.LittleEndian.PutUint16(b[54:56], 4)
	binary.LittleEndian.PutUint32(b[56:60], uint32(ifIndex))
	return netlinkTalk(b)
}

func findIfIndexByIP(want string) (int, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return 0, err
	}
	for _, ifc := range ifs {
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil && ipnet.IP.String() == want {
				return ifc.Index, nil
			}
		}
	}
	return 0, fmt.Errorf("interface with IP %s not found", want)
}

func main() {
	mode := os.Args[1]
	n, _ := strconv.Atoi(os.Args[2])
	if mode == "route" {
		for i := 1; i <= n; i++ {
			srcStr := fmt.Sprintf("172.30.249.%d", 8*i+2)
			gwStr := fmt.Sprintf("172.30.249.%d", 8*i+3)
			dstStr := fmt.Sprintf("192.88.99.%d", i)
			idx, err := findIfIndexByIP(srcStr)
			if err != nil {
				os.Exit(1)
			}
			if err := addHostRoute(net.ParseIP(dstStr), net.ParseIP(gwStr), net.ParseIP(srcStr), idx); err != nil {
				os.Exit(1)
			}
		}
		return
	}

	var mu sync.Mutex
	seenSrc := map[int]string{}
	payload := bytes.Repeat([]byte("M"), 131072)
	for i := 1; i <= n; i++ {
		i := i
		upIP := fmt.Sprintf("192.88.99.%d", i)
		idx, err := findIfIndexByIP(fmt.Sprintf("172.30.249.%d", 8*i+3))
		if err != nil || addInterfaceIPv4(net.ParseIP(upIP), idx) != nil {
			os.Exit(1)
		}
		ln, err := net.Listen("tcp4", upIP+":80")
		if err != nil {
			os.Exit(1)
		}
		defer ln.Close()
		wantPath := fmt.Sprintf("/pkg/line-%d.bin", i)
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			remoteIP, _, _ := net.SplitHostPort(r.RemoteAddr)
			if r.URL.Path == wantPath {
				mu.Lock()
				seenSrc[i] = remoteIP
				mu.Unlock()
			}
			w.Header().Set("ETag", fmt.Sprintf(`"line-%d-etag"`, i))
			w.Header().Set("Content-Range", "bytes 0-131071/1048576")
			w.Header().Set("Content-Length", "131072")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
		})}
		go func() { _ = srv.Serve(ln) }()
	}

	const proxyBase = "http://172.30.249.2:18080"
	const adminTok = "multiline-check-token-2026"
	hc := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext:       (&net.Dialer{Timeout: 3 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP("172.30.249.3")}}).DialContext,
		},
	}
	apiCall := func(path string, body any) map[string]any {
		var req *http.Request
		if body == nil {
			req, _ = http.NewRequest("GET", proxyBase+path, nil)
		} else {
			raw, _ := json.Marshal(body)
			req, _ = http.NewRequest("POST", proxyBase+path, bytes.NewReader(raw))
			req.Header.Set("Origin", proxyBase)
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+adminTok)
		resp, err := hc.Do(req)
		if err != nil || resp.StatusCode != 200 {
			os.Exit(1)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}

	for tries := 0; tries < 30; tries++ {
		if resp, err := hc.Get(proxyBase + "/healthz"); err == nil && resp.StatusCode == 200 {
			resp.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	for i := 1; i <= n; i++ {
		wantLine := "line-" + strconv.Itoa(i)
		wantSrc := fmt.Sprintf("172.30.249.%d", 8*i+2)
		upIP := fmt.Sprintf("192.88.99.%d", i)
		st := apiCall("/dashboard/status", nil)
		cfg := st["Settings"].(map[string]any)
		cfg["AutoTest"] = false
		cfg["DNSRules"] = []map[string]any{{"pattern": "assets1.xboxlive.cn", "mode": "static", "addresses": []string{upIP}, "enabled": true}}
		cfg["Platforms"] = map[string]any{"xbox-cn": map[string]any{"enabled": true, "action": "proxy", "preferredLine": wantLine, "failPolicy": "strict"}}
		apiCall("/api/v1/config/apply", map[string]any{"expectedVersion": st["ConfigVersion"], "settings": cfg})

		req, _ := http.NewRequest("GET", fmt.Sprintf("%s/pkg/line-%d.bin", proxyBase, i), nil)
		req.Host = "assets1.xboxlive.cn"
		req.Header.Set("Range", "bytes=0-131071")
		resp, err := hc.Do(req)
		if err != nil {
			os.Exit(1)
		}
		gotBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		mu.Lock()
		gotSrc := seenSrc[i]
		mu.Unlock()
		if resp.StatusCode != 206 || len(gotBytes) != 131072 || resp.Header.Get("Xbox-Download-Proxy-Connection") != wantLine || gotSrc != wantSrc {
			fmt.Fprintf(os.Stderr, "mismatch n=%d line=%s gotSrc=%s wantSrc=%s\n", n, wantLine, gotSrc, wantSrc)
			os.Exit(1)
		}
	}
}
GOEOF

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false -o "$tmpdir/harness" "$tmpdir/harness.go"
cat > "$tmpdir/Dockerfile" <<'EOF'
FROM scratch
COPY harness /harness
ENTRYPOINT ["/harness"]
EOF
docker build --network=none --pull=false -t "$harness_img" "$tmpdir" >/dev/null

for num in 0 1 2 3 4 5 6 7 8; do
  key="xbox-download-proxy-check-$$-$num"
  if [ "$num" -eq 0 ]; then
    docker network create --internal --subnet "172.30.249.0/29" "$key" >/dev/null
  else
    docker network create --opt com.docker.network.bridge.enable_ip_masquerade=false --subnet "172.30.249.$((num * 8))/29" "$key" >/dev/null
  fi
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
  id=$(docker create --pull never --network "xbox-download-proxy-check-$$-0" --ip 172.30.249.2 \
    --user 65534:65534 --read-only --cap-drop ALL --security-opt no-new-privileges --memory 256m \
    -e XBOX_DOWNLOAD_PROXY_CLIENT="$client" -e XBOX_DOWNLOAD_PROXY_LISTEN=172.30.249.2:18080 \
    -e XBOX_DOWNLOAD_PROXY_SOURCES="$sources" -e XBOX_DOWNLOAD_PROXY_DASHBOARD=control \
    -e XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN=multiline-check-token-2026 "$image")
  mock=$(docker create --pull never --network "xbox-download-proxy-check-$$-0" --ip "$client" \
    --cap-add NET_ADMIN "$harness_img" verify "$n")
  containers="$containers $id $mock"
  i=1
  while [ "$i" -le "$n" ]; do
    docker network connect --ip "172.30.249.$((8*i+2))" "xbox-download-proxy-check-$$-$i" "$id"
    docker network connect --ip "172.30.249.$((8*i+3))" "xbox-download-proxy-check-$$-$i" "$mock"
    i=$((i+1))
  done
  docker start "$id" >/dev/null
  docker exec "$id" /xbox-download-proxy -check
  docker logs "$id" 2>&1 | grep -F "[$expected]"
  docker run --rm --pull never --network "container:$id" --cap-add NET_ADMIN "$harness_img" route "$n"
  docker start -a "$mock"
  docker rm -f "$mock" "$id" >/dev/null
done
