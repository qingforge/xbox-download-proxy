package main

import (
	"context"
	"net"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pickerTest(t *testing.T) *dnsPicker {
	t.Helper()
	s := fixture()
	p := &dnsPicker{owner: s, networks: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("10.1.1.3/32")}, local: true}
	if err := p.restore(filepath.Join(t.TempDir(), "settings.json")); err != nil {
		t.Fatal(err)
	}
	p.lookup = func(_ context.Context, l, h string) []netip.Addr {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1")}
	}
	p.check = func(_ context.Context, l string, a netip.Addr) (int64, bool) {
		if !public(a) || l != "line-1" {
			t.Fatal("private address or wrong line")
		}
		if a.String() == "8.8.8.8" {
			return 8, true
		}
		return 16, true
	}
	return p
}
func TestPickerPersistenceAndFallback(t *testing.T) {
	p := pickerTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Local upstream fixture, no Internet requests.
	up, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	p.upstream = []string{up.LocalAddr().String()}
	if err := p.listen(ctx, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1024)
		for {
			n, addr, e := up.ReadFrom(buf)
			if e != nil {
				return
			}
			q, ok := readQuestion(buf[:n])
			if !ok {
				continue
			}
			up.WriteTo(shortReply(buf[:n], q, 0, netip.MustParseAddr("9.9.9.9"), 60), addr)
		}
	}()
	proof := func(want string) {
		t.Helper()
		r, e := p.prove(ctx, benchHost)
		if e != nil || r["udp4"] != want || r["tcp4"] != want {
			t.Fatalf("want %s, got %v %v", want, r, e)
		}
	}
	proof("9.9.9.9")
	c := p.file.Policy

	if err = p.update(c); err != nil {
		t.Fatal(err)
	}
	if p.update(c) == nil {
		t.Fatal("stale save")
	}
	if err = p.refresh(ctx, "", true); err != nil {
		t.Fatal(err)
	}
	proof("8.8.8.8")
	m := &nodeProbeResult{WAN: "line-1", Host: benchHost, IP: "1.1.1.1", OK: true, VerifiedSHA256: true, SpeedMbps: 225}
	tr := trialState{Epoch: p.owner.activeStore().epoch(), Lines: []string{"line-1"}, Total: 4, Done: 4, All: &sweepState{TopThree: true, Domains: []sweepDomain{{Host: benchHost, Done: 4, Finalists: []finalist{{Median: m}}}}}}
	p.learn(tr)
	proof("1.1.1.1")
	restored := &dnsPicker{owner: p.owner, networks: p.networks}
	if err := restored.restore(filepath.Join(filepath.Dir(p.path), "settings.json")); err != nil {
		t.Fatal(err)
	}
	for host, v := range map[string]string{benchHost: "1.1.1.1", "assets2.xboxlive.cn": "8.8.8.8"} {
		d := restored.file.Choices[host]
		if len(d.ranked(time.Now().UnixMilli())) != 2 || d.ranked(time.Now().UnixMilli())[0].IP != v {
			t.Fatal(host, d)
		}
	}
	lookup, check := p.lookup, p.check
	p.check = func(_ context.Context, _ string, a netip.Addr) (int64, bool) { return 8, a.String() == "8.8.8.8" }
	if err = p.refresh(ctx, benchHost, true); err != nil {
		t.Fatal(err)
	}
	proof("8.8.8.8")
	p.lookup = func(context.Context, string, string) []netip.Addr { return nil }
	if err = p.refresh(ctx, benchHost, true); err != nil {
		t.Fatal(err)
	}
	proof("9.9.9.9")
	p.lookup, p.check = lookup, check
	if err = p.refresh(ctx, benchHost, true); err != nil {
		t.Fatal(err)
	}
	proof("1.1.1.1")
}
func TestPickerDevicesAndWire(t *testing.T) {
	p := pickerTest(t)
	c := p.file.Policy
	c.Mode = "unknown"
	if p.update(c) == nil {
		t.Fatal("accepted unknown mode")
	}
	c.Mode = dnsStandalone

	if p.update(c) != nil {
		t.Fatal("save")
	}
	p.local = false
	if err := p.refresh(context.Background(), "", false); err != nil {
		t.Fatal(err)
	}
	q := []byte("\x01\x02\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07assets1\x08xboxlive\x02cn\x00\x00\x01\x00\x01")
	if p.answer("10.1.1.4", "udp4", q) != nil {
		t.Fatal("ACL")
	}
	if r := p.answer("10.1.1.3", "udp4", q); r[7] != 1 {
		t.Fatal("second network missed preference")
	}
	if r := p.answer("127.0.0.1", "udp4", q); r[7] != 1 {
		t.Fatal("preferred answer")
	}
	opt := append(append([]byte{}, q...), 0, 0, 41, 4, 208, 0, 0, 128, 0, 0, 0)
	opt[11] = 1
	if r := p.answer("127.0.0.1", "udp4", opt); r[7] != 0 {
		t.Fatal("DO query rewritten")
	}
	opt[len(opt)-4] = 0
	if r := p.answer("127.0.0.1", "udp4", opt); r[7] != 1 || r[11] != 1 {
		t.Fatal("plain EDNS")
	}
	q[len(q)-3] = 28
	if r := p.answer("127.0.0.1", "udp4", q); r[7] != 0 {
		t.Fatal("IPv6 rewritten")
	}
	q[len(q)-3] = 1
	d := p.file.Choices[benchHost]
	d.Until = 1
	p.file.Choices[benchHost] = d
	if r := p.answer("127.0.0.1", "udp4", q); r[7] != 0 {
		t.Fatal("expired")
	}
	for i := range q {
		if _, ok := readQuestion(q[:i]); ok {
			t.Fatal("truncated question")
		}
	}
	c = p.file.Policy
	c.Line = "line-2"
	if err := p.update(c); err != nil || len(p.file.Choices) != 0 {
		t.Fatal("line change", err)
	}
}
func TestPickerGuardAndCorruptState(t *testing.T) {
	p := pickerTest(t)
	p.owner.dashboard = newDashboard()
	p.owner.dashboard.controls = true
	for _, role := range []string{"viewer", "operator", "admin"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "https://localhost/api/v1/dns/preference", strings.NewReader("{}"))
		req.Header.Set("Origin", "https://unrelated.invalid")
		p.api(w, req, role)
		if w.Code != 403 {
			t.Fatal(role, w.Code)
		}
	}
	if err := os.WriteFile(p.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if p.restore(filepath.Join(filepath.Dir(p.path), "settings.json")) == nil || len(p.file.Choices) != 0 {
		t.Fatal("unsafe state")
	}
	for _, v := range []string{"0.0.0.0:1053", "8.8.8.8:1053", "127.0.0.1:53"} {
		t.Setenv("XBOX_DOWNLOAD_PROXY_DNS_LISTEN", v)
		if p.owner.startPicker(context.Background(), "") == nil {
			t.Fatal(v)
		}
	}
}
