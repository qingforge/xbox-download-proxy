package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

func main() {
	if len(os.Args) > 1 && os.Args[1] == "init" {
		lo, err := net.InterfaceByName("lo")
		if err != nil {
			panic(err)
		}
		for _, addr := range []string{"172.30.249.2", "172.30.249.3", "172.30.249.10", "172.30.249.18", "172.30.249.26", "192.88.99.1"} {
			if err := addInterfaceIPv4(net.ParseIP(addr), lo.Index); err != nil {
				panic(err)
			}
		}
		return
	}
	for i := 0; i < 90; i++ {
		a, _ := net.InterfaceAddrs()
		if strings.Contains(fmt.Sprint(a), "192.88.99.1/") {
			break
		}
		if i == 89 {
			panic("setup timeout")
		}
		time.Sleep(time.Second)
	}
	deadline := time.AfterFunc(3*time.Minute, func() { panic("isolated test timed out") })
	defer deadline.Stop()
	cmd := exec.Command("/xbox-download-proxy")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	defer cmd.Process.Kill()
	go func() { err := cmd.Wait(); fmt.Println("unexpected proxy exit", err); os.Exit(3) }()

	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("172.30.249.3")}}).DialContext}}
	for i := 0; i < 60; i++ {
		if resp, err := client.Get(base + "/healthz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	status := func() map[string]any { return api(client, "/dashboard/status", nil) }
	st := status()
	cfg := st["Settings"].(map[string]any)
	// Isolate a forced short read from the independent slow-link heuristic.
	cfg["Parallel"], cfg["AutoTest"], cfg["SlowRepair"] = 16, false, false
	// The quick CI run shortens the hold-down. The full run must exercise
	// the default as shipped, without overwriting it in the configuration.
	cooldown := 5
	if os.Getenv("RECOVERY_DEFAULTS") == "1" {
		cooldown = 20
		require(cfg["Cooldown"] == float64(cooldown), "unexpected default cooldown")
	} else {
		cfg["Cooldown"] = cooldown
	}
	period := time.Duration(cooldown) * time.Second
	cfg["DNSRules"] = []map[string]any{{"pattern": host, "mode": "static", "addresses": []string{"192.88.99.1"}, "enabled": true}}
	api(client, "/api/v1/config/apply", map[string]any{"expectedVersion": st["ConfigVersion"], "settings": cfg})
	fmt.Println("version", st["Version"])
	require(status()["Settings"].(map[string]any)["Cooldown"] == float64(cooldown), "configured cooldown mismatch")
	fmt.Printf("cooldown_seconds=%d\n", cooldown)
	health := func(want int) {
		st := status()
		// The client can observe EOF before the server's deferred slot release.
		// Wait for drain, but never wait out the five-second hold-down.
		until := time.Now().Add(time.Second)
		for (st["Active"] != float64(0) || st["Queued"] != float64(0)) && time.Now().Before(until) {
			time.Sleep(10 * time.Millisecond)
			st = status()
		}
		require(st["Active"] == float64(0) && st["Queued"] == float64(0), "leaked requests")
		for _, raw := range st["Lines"].([]any) {
			l := raw.(map[string]any)
			require(l["DomainCooldowns"] == float64(want) && l["LineFaults"] == float64(0) && l["Active"] == float64(0), "unexpected line health", l)
		}
	}
	ln, err := net.Listen("tcp4", "192.88.99.1:80")
	check(err)
	defer ln.Close()
	var current atomic.Pointer[round]
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current.Load().serve(w, r)
	}))
	for _, n := range []int{8, 16} {
		run := func(mode string, workers, size int) {
			b := &round{mode: mode, size: size * block, seen: make(map[string]int)}
			current.Store(b)
			b.run(client, workers)
		}
		run("corrupt", 1, 8)
		health(0)
		run("unrelated", n, 8)
		run("retry", n, 8)
		run("resume", n, 32)
		health(0)
		run("offline", 1, 1)
		failedAt := time.Now()
		health(1)
		run("blocked", n, 1)
		// Verify that rejected requests neither bypass nor extend the hold-down.
		time.Sleep(time.Until(failedAt.Add(period - time.Second)))
		health(1)
		run("blocked", n, 1)
		time.Sleep(time.Until(failedAt.Add(period + 200*time.Millisecond)))
		fmt.Printf("recovery_check_ms=%d workers=%d\n", time.Since(failedAt).Milliseconds(), n)
		run("recovered", n, 1)
		health(0)
	}
	st = status()
	cfg = st["Settings"].(map[string]any)
	cfg["SlowRepair"] = true
	api(client, "/api/v1/config/apply", map[string]any{"expectedVersion": st["ConfigVersion"], "settings": cfg})
	for _, n := range []int{8, 16} {
		b := &round{mode: "slow", size: 16 * block, seen: make(map[string]int)}
		current.Store(b)
		b.run(client, n)
		health(0)
	}
	peak, _ := os.ReadFile("/sys/fs/cgroup/memory.peak")
	fmt.Printf("PASS peak_bytes=%s\n", strings.TrimSpace(string(peak)))
}

const base = "http://172.30.249.2:18080"
const host = "assets1.xboxlive.cn"
const block = 1 << 20
const tag = `"synthetic-v1"`

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func require(ok bool, args ...any) {
	if !ok {
		panic(fmt.Sprint(args...))
	}
}
func api(c *http.Client, path string, body any) map[string]any {
	req, err := http.NewRequest("GET", base+path, nil)
	if body != nil {
		raw, e := json.Marshal(body)
		check(e)
		req, err = http.NewRequest("POST", base+path, bytes.NewReader(raw))
	}
	check(err)
	req.Header.Set("Origin", base)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+os.Getenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN"))
	resp, err := c.Do(req)
	check(err)
	defer resp.Body.Close()
	require(resp.StatusCode == 200, path, resp.Status)
	var out map[string]any
	check(json.NewDecoder(resp.Body).Decode(&out))
	return out
}

type round struct {
	mode                    string
	size                    int
	mu                      sync.Mutex
	seen                    map[string]int
	attempts, cuts, resumes int
	target                  []string
}

// Each MiB has a different value so duplicate or skipped blocks change the digest.
var payload = make([]byte, block)

func init() {
	for i := range payload {
		payload[i] = byte(i % 251)
	}
}
func chunk(offset int) []byte {
	// Vary the first byte of every block without mutating shared data.
	return []byte{byte(offset / block)}
}
func (b *round) serve(w http.ResponseWriter, r *http.Request) {
	src, _, _ := net.SplitHostPort(r.RemoteAddr)
	off := 0
	_, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &off)
	check(err)
	b.mu.Lock()
	b.seen[src]++
	b.attempts++
	target := strings.HasSuffix(r.URL.Path, "/0")
	if target {
		b.target = append(b.target, src)
	}
	cut := b.mode == "corrupt" || ((b.mode == "retry" || b.mode == "resume") && target && b.cuts == 0)
	if cut {
		b.cuts++
	}
	if off != 0 {
		b.resumes++
	}
	b.mu.Unlock()
	// net/http recovers handler panics. Never assert under the round lock.
	if off != 0 {
		forced := b.mode == "resume" && target && off == 4*block
		slow := b.mode == "slow" && off > 0 && off < b.size && off%block == 0
		require((forced || slow) && r.Header.Get("If-Match") == tag, "invalid continuation ", r.URL.Path, off)
		fmt.Printf("continuation mode=%s path=%s offset=%d source=%s\n", b.mode, r.URL.Path, off, src)
	}
	if b.mode == "offline" {
		conn, _, err := w.(http.Hijacker).Hijack()
		check(err)
		conn.Close()
		return
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, b.size-1, b.size))
	w.Header().Set("Content-Length", strconv.Itoa(b.size-off))
	w.WriteHeader(206)
	for ; off < b.size; off += block {
		if cut && off >= 4*block {
			return
		}
		w.Write(chunk(off))
		if _, e := w.Write(payload[1:]); e != nil {
			return
		}
		if b.mode == "slow" && target && off == 0 {
			// Leave the original connection usable while the replacement is checked.
			time.Sleep(1150 * time.Millisecond)
		} else {
			time.Sleep(16 * time.Millisecond)
		}
	}
}

func (b *round) run(c *http.Client, n int) {
	h := sha256.New()
	for off := 0; off < b.size; off += block {
		h.Write(chunk(off))
		h.Write(payload[1:])
	}
	digest := h.Sum(nil)
	bad := b.mode == "corrupt" || b.mode == "offline" || b.mode == "blocked"
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, e := http.NewRequest("GET", fmt.Sprintf("%s/%s/%d", base, b.mode, i), nil)
			check(e)
			req.Host = host
			req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", b.size-1))
			<-start
			resp, e := c.Do(req)
			check(e)
			defer resp.Body.Close()
			hash := sha256.New()
			got, e := io.Copy(hash, resp.Body)
			check(e)
			if bad {
				require(resp.StatusCode == 503 && got < 256 && resp.Header.Get("Content-Range") == "" && resp.Header.Get("ETag") == "", b.mode, " expected rejection ", resp.Status, got)
				return
			}
			require(resp.StatusCode == 206 && got == int64(b.size) && resp.Header.Get("ETag") == tag && resp.Header.Get("Content-Range") == fmt.Sprintf("bytes 0-%d/%d", b.size-1, b.size) && bytes.Equal(hash.Sum(nil), digest), b.mode, " invalid response ", i, resp.Status, got)
		}(i)
	}
	begin := time.Now()
	close(start)
	wg.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	fmt.Printf("mode=%s workers=%d eachMiB=%d ms=%d attempts=%d cuts=%d resumes=%d sources=%v target=%v\n", b.mode, n, b.size/block, time.Since(begin).Milliseconds(), b.attempts, b.cuts, b.resumes, b.seen, b.target)
	for ip := range b.seen {
		require(ip == "172.30.249.10" || ip == "172.30.249.18" || ip == "172.30.249.26", "unexpected binding ", ip)
	}
	switch b.mode {
	case "offline", "corrupt":
		require(b.attempts == 3 && len(b.seen) == 3, "expected bounded three-line failure")
	case "blocked":
		require(b.attempts == 0, "cooldown bypassed")
	case "slow":
		require(b.cuts == 0 && b.attempts == n+b.resumes && b.resumes >= 1 && b.resumes <= n && len(b.target) == 2 && b.target[0] != b.target[1], "slow transfer did not switch once ", b.target)
	case "retry", "resume":
		require(b.attempts == n+1 && b.cuts == 1 && len(b.target) == 2 && b.target[0] != b.target[1], "expected exactly one cross-line failover")
		require((b.mode == "retry" && b.resumes == 0) || (b.mode == "resume" && b.resumes == 1), "bad resume count")
	default:
		require(b.attempts == n, "unexpected retry")
	}
}
