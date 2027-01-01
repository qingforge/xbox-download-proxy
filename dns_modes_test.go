package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func dnsFixture(t *testing.T, code byte) (string, *atomic.Int32) {
	t.Helper()
	c, e := net.ListenPacket("udp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	n := new(atomic.Int32)
	go func() {
		buf := make([]byte, 4096)
		for {
			size, peer, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			q, ok := readQuestion(buf[:size])
			if !ok {
				continue
			}
			n.Add(1)
			ip := netip.Addr{}
			if code == 0 {
				ip = netip.MustParseAddr("9.9.9.9")
			}
			c.WriteTo(shortReply(buf[:size], q, code, ip, 60), peer)
		}
	}()
	return c.LocalAddr().String(), n
}

func TestDNSModeTransitionsAndRecovery(t *testing.T) {
	p := pickerTest(t)
	first, bad := dnsFixture(t, 2)
	second, good := dnsFixture(t, 0)
	p.upstream = []string{first, second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.bind = "127.0.0.1:0"
	p.wake = make(chan struct{}, 1)
	if e := p.start(ctx); e != nil {
		t.Fatal(e)
	}
	policy := func() dnsPolicy { p.mu.Lock(); defer p.mu.Unlock(); return p.file.Policy }
	set := func(mode string) {
		t.Helper()
		c := policy()
		c.Mode = mode
		if e := p.update(c); e != nil {
			t.Fatal(e)
		}
	}
	query := func(host, proto string, code byte, want string) {
		t.Helper()
		b := []byte{1, 2, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
		for _, v := range strings.Split(host, ".") {
			b = append(b, byte(len(v)))
			b = append(b, v...)
		}
		b = append(b, 0, 0, 1, 0, 1)
		q, _ := readQuestion(b)
		sub, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		r, e := exchange(sub, "127.0.0.1", proto, p.addr, b, q)
		if e != nil || r[3]&15 != code || want != "" && (r[7] != 1 || net.IP(r[len(r)-4:]).String() != want) {
			t.Fatal(host, proto, r, e)
		}
	}
	query("login.example", "udp4", 0, "9.9.9.9")
	if bad.Load() != 1 || good.Load() != 1 {
		t.Fatal("upstream failover")
	}
	if len(dnsSvc.snapshotRecords()) != 0 {
		t.Fatal("unrelated domain logged")
	}
	if err := p.refresh(ctx, benchHost, true); err != nil {
		t.Fatal(err)
	}
	set(dnsConditional)
	for _, proto := range []string{"udp4", "tcp4"} {
		query(benchHost, proto, 0, "8.8.8.8")
		query("extra."+benchHost, proto, 5, "")
		query("login.example", proto, 5, "")
	}
	if bad.Load() != 1 || good.Load() != 1 {
		t.Fatal("unrelated conditional queries leaked")
	}
	p.lookup = func(context.Context, string, string) []netip.Addr { return nil }
	if err := p.refresh(ctx, benchHost, true); err != nil {
		t.Fatal(err)
	}
	query(benchHost, "tcp4", 0, "9.9.9.9")
	old := p.addr
	set(dnsBenchmark)
	if p.addr != "" || p.answer("127.0.0.1", "udp4", compatQuery(0, false)) != nil {
		t.Fatal("benchmark listener active")
	}
	p.owner.picker = p
	if get(p.owner, benchHost).Code != 404 {
		t.Fatal("benchmark mode still proxies")
	}
	restored := &dnsPicker{owner: p.owner}
	if e := restored.restore(filepath.Join(filepath.Dir(p.path), "settings.json")); e != nil || restored.file.Policy.Mode != dnsBenchmark {
		t.Fatal("bad restart", e)
	}
	udp, err := net.ListenPacket("udp4", old)
	if err != nil {
		t.Fatal(err)
	}
	tcp, err := net.Listen("tcp4", old)
	if err != nil {
		t.Fatal(err)
	}
	tcp.Close()
	p.bind = old
	c := policy()
	c.Mode = dnsStandalone
	if p.update(c) == nil || policy().Mode != dnsBenchmark || p.addr != "" {
		t.Fatal("non-atomic bind failure")
	}
	udp.Close()
	set(dnsStandalone)
	query("login.example", "tcp4", 0, "9.9.9.9")
}

func TestDNSPrivateScopeAndLegacyMigration(t *testing.T) {
	for _, raw := range []string{"0.0.0.0/0", "192.168.0.0/15", "172.16.0.0/11", "10.0.0.0/7", "10.0.0.1/24", "192.0.2.1", "10.0.0.1,10.0.0.1/32", "::/0", ""} {
		if _, e := dnsNetworks(raw); e == nil {
			t.Fatal(raw)
		}
	}
	p := pickerTest(t)
	p.networks, _ = dnsNetworks("192.168.3.0/24,172.20.1.1/32")
	if err := p.refresh(context.Background(), benchHost, true); err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"192.168.3.1", "192.168.3.199", "172.20.1.1"} {
		if r := p.answer(ip, "udp4", compatQuery(0, true)); len(r) == 0 || r[7] != 1 {
			t.Fatal(ip)
		}
	}
	for _, ip := range []string{"192.168.4.1", "8.8.8.8", "172.20.1.2"} {
		if p.answer(ip, "udp4", compatQuery(0, false)) != nil {
			t.Fatal(ip)
		}
	}
	legacy := map[string]any{"Policy": map[string]any{"Line": "line-1", "Enabled": true, "Revision": 2, "Devices": map[string]bool{"192.168.3.1": true}, "Minutes": 15, "Domains": []string{benchHost}}, "Choices": p.file.Choices, "Source": p.file.Source}
	b, _ := json.Marshal(legacy)
	if err := os.WriteFile(p.path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.restore(filepath.Join(filepath.Dir(p.path), "settings.json")); err != nil || p.file.Policy.Enabled || len(p.file.Choices) != 0 {
		t.Fatal("migration widened authority", err)
	}
}

func TestDNSAutomaticSamplingAndFallback(t *testing.T) {
	p := pickerTest(t)
	p.local = false
	c := p.file.Policy
	c.Domains = []string{benchHost}
	c.Measure = true
	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if e := p.refresh(ctx, "", true); e != nil {
		t.Fatal(e)
	}
	var calls int
	p.measure = func(_ context.Context, line, h string, ip netip.Addr) nodeProbeResult {
		calls++
		r := nodeProbeResult{WAN: line, Host: h, IP: ip.String(), SpeedMbps: 80, OK: true, VerifiedSHA256: true}
		if ip.String() == "1.1.1.1" {
			r.SpeedMbps = 450
		}
		return r
	}
	check := func(want string) {
		t.Helper()
		r := p.answer("10.1.1.3", "udp4", compatQuery(0, false))
		if want == "" {
			if r[3]&15 != 2 {
				t.Fatal("unmeasured answer", r)
			}
			return
		}
		if r[7] != 1 || net.IP(r[len(r)-4:]).String() != want {
			t.Fatal(want, r)
		}
	}
	check("")
	p.measureNext(ctx)
	p.measureNext(ctx)
	if calls != 6 {
		t.Fatal("daily sample budget", calls)
	}
	check("1.1.1.1")
	p.check = func(_ context.Context, _ string, ip netip.Addr) (int64, bool) { return 4, ip.String() == "8.8.8.8" }
	if e := p.refresh(ctx, benchHost, true); e != nil {
		t.Fatal(e)
	}
	check("8.8.8.8")
	p.check = func(context.Context, string, netip.Addr) (int64, bool) { return 0, false }
	if e := p.refresh(ctx, benchHost, true); e != nil {
		t.Fatal(e)
	}
	check("")
}
func TestManagementIdentityAndHTTPBoundary(t *testing.T) {
	s := fixture()
	s.tlsOnly = true
	s.dashboard = newDashboard()
	req := httptest.NewRequest("GET", "/api/v1/dns/preference", nil)
	req.RemoteAddr = clientIP + ":1234"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("management reachable in plaintext")
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	a := netip.MustParseAddr("10.1.1.1")
	first, err := managementIdentity(path, a)
	if err != nil {
		t.Fatal(err)
	}
	second, err := managementIdentity(path, a)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Certificates[0].Leaf.Equal(second.Certificates[0].Leaf) {
		t.Fatal("rotated on restart")
	}
}

func TestAutoMeasureRealRangeAndContentMismatch(t *testing.T) {
	p := pickerTest(t)
	p.local = false
	p.measure = p.sample
	c := p.file.Policy
	host := "assets2.xboxlive.cn"
	c.Domains = []string{host}
	c.Measure = true
	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.refresh(ctx, host, true); err != nil {
		t.Fatal(err)
	}
	p.owner.open = nil
	var reads atomic.Int32
	p.owner.dial = func(ctx context.Context, line, name, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		count := reads.Add(1)
		if line != "line-1" || name != host || method != "GET" || uri != testPath || h.Get("Range") != "bytes=0-1048575" {
			t.Errorf("unexpected background request %s %s %s", line, name, uri)
		}
		b := make([]byte, block)
		if ip.String() == "8.8.8.8" {
			b[0] = byte(count)
		}
		return &http.Response{StatusCode: 206, ContentLength: block, Body: io.NopCloser(bytes.NewReader(b)), Header: http.Header{"Content-Range": {"bytes 0-1048575/309714493"}}}, ip, nil
	}
	p.measureNext(ctx)
	d := p.file.Choices[host]
	if reads.Load() != 5 || len(d.Speeds) != 1 || d.Speeds[0].IP != "1.1.1.1" || d.Speeds[0].Mbps <= 0 {
		t.Fatal("different content must be rejected", reads.Load(), d)
	}
	restored := &dnsPicker{owner: p.owner}
	if err := restored.restore(filepath.Join(filepath.Dir(p.path), "settings.json")); err != nil || restored.file.Choices[host].NextSample != d.NextSample {
		t.Fatal("measurement schedule lost", err)
	}
}
