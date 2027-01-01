package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const globalTestHost = "d1.xboxlive.com"

func crossFixture(t *testing.T) (*dnsPicker, *int) {
	t.Helper()
	p := pickerTest(t)
	p.local = false
	p.owner.hub.raw = []byte(`[{"key":"XboxCn1","entries":[{"ip":"10.1.1.4"},{"ip":"192.0.2.1"},{"ip":"::1"},{"ip":"8.8.8.8"},{"ip":"9.9.9.9"},{"ip":"9.9.9.9"},{"ip":"1.0.0.1"}]}]`)
	c := p.file.Policy
	c.Mode = dnsConditional
	c.Domains = []string{globalTestHost}
	c.Measure = true
	c.CrossPools = map[string][]string{globalTestHost: {"XboxCn1"}}
	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	p.verifyTLS = func(_ context.Context, line, h string, a netip.Addr) bool {
		if h != globalTestHost || line != "line-1" || !public(a) {
			t.Fatalf("invalid certificate scope %s %s %v", line, h, a)
		}
		return true
	}
	calls := 0
	p.measure = func(_ context.Context, line, h string, ip netip.Addr) nodeProbeResult {
		calls++
		if h != globalTestHost || line != "line-1" || !public(ip) {
			t.Fatal(h, line, ip)
		}
		speeds := map[string]float64{"8.8.8.8": 40, "1.1.1.1": 30, "9.9.9.9": 500, "1.0.0.1": 120}
		return nodeProbeResult{Host: h, WAN: line, IP: ip.String(), Bytes: block, StatusCode: 206, OK: true, SpeedMbps: speeds[ip.String()], digest: [32]byte{7}}
	}
	if e := p.refresh(context.Background(), "", true); e != nil {
		t.Fatal(e)
	}
	return p, &calls
}
func crossAnswer(p *dnsPicker, h string) string {
	q := []byte{1, 3, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, s := range strings.Split(h, ".") {
		q = append(q, byte(len(s)))
		q = append(q, s...)
	}
	q = append(q, 0, 0, 1, 0, 1)
	b := p.answer("10.1.1.3", "udp4", q)
	if len(b) < 16 || b[7] != 1 {
		return ""
	}
	return net.IP(b[len(b)-4:]).String()
}
func TestCrossPoolSelection(t *testing.T) {
	p, calls := crossFixture(t)
	ctx := context.Background()
	if crossAnswer(p, globalTestHost) != "" {
		t.Fatal("unmeasured guest")
	}
	p.measureNext(ctx)
	p.measureNext(ctx)
	if *calls != 9 || crossAnswer(p, globalTestHost) != "9.9.9.9" || crossAnswer(p, "d1.xboxlive.cn") != "" {
		t.Fatal(*calls, p.file)
	}
	d := p.file.Choices[globalTestHost]
	if len(d.Cross) != 2 || len(d.Healthy) != 1 || len(d.Speeds) != 1 {
		t.Fatal(d)
	}
	restored := &dnsPicker{owner: p.owner, networks: p.networks}
	if err := restored.restore(filepath.Join(filepath.Dir(p.path), "settings.json")); err != nil || crossAnswer(restored, globalTestHost) != "9.9.9.9" {
		t.Fatal("restore", err)
	}
	p.owner.hub.raw = []byte(`[{"key":"XboxCn1","entries":[{"ip":"1.0.0.1"}]}]`)
	if crossAnswer(p, globalTestHost) != "1.0.0.1" {
		t.Fatal("removed address still eligible")
	}
	p.verifyTLS = func(context.Context, string, string, netip.Addr) bool { return false }
	if e := p.refresh(ctx, "", true); e != nil || crossAnswer(p, globalTestHost) != "8.8.8.8" {
		t.Fatal("failed guest should leave a native backup", e)
	}
	if !p.crossCooling("line-1", globalTestHost, netip.MustParseAddr("1.0.0.1")) {
		t.Fatal("cooling")
	}
}
func TestCrossPoolBoundaries(t *testing.T) {
	for _, tc := range []string{"tls", "content", "response", "no-reference", "no-pool", "expired", "disable", "mode", "line"} {
		t.Run(tc, func(t *testing.T) {
			p, calls := crossFixture(t)
			orig := p.measure
			if tc == "tls" {
				p.verifyTLS = func(context.Context, string, string, netip.Addr) bool { return false }
			}
			if tc == "no-pool" {
				p.owner.hub.raw = []byte("[]")
			}
			p.measure = func(ctx context.Context, l, h string, a netip.Addr) nodeProbeResult {
				r := orig(ctx, l, h, a)
				if r.SpeedMbps > 100 {
					if tc == "content" {
						r.digest = [32]byte{99}
					}
					if tc == "response" {
						r.StatusCode = 200
					}
				} else if tc == "no-reference" {
					r.OK = false
				}
				return r
			}
			p.measureNext(context.Background())
			c := p.file.Policy
			switch tc {
			case "expired":
				d := p.file.Choices[globalTestHost]
				for i := range d.Cross {
					d.Cross[i].Until = time.Now().UnixMilli() - 1
				}
				p.file.Choices[globalTestHost] = d
			case "disable", "mode", "line":
				c.CrossPools = nil
				if tc == "mode" {
					c.Mode = dnsBenchmark
				}
				if tc == "line" {
					c.Line = "line-2"
				}
				if err := p.update(c); err != nil {
					t.Fatal(err)
				}
				if len(p.file.Choices[globalTestHost].Cross) != 0 {
					t.Fatal("stale pool")
				}
			}
			got := crossAnswer(p, globalTestHost)
			if got == "9.9.9.9" || got == "1.0.0.1" || *calls > 9 {
				t.Fatal(got, *calls)
			}
			if tc == "no-reference" && got != "" {
				t.Fatal("missing baseline")
			}
			if tc == "tls" && *calls != 6 {
				t.Fatal("TLS failure should precede download", *calls)
			}
		})
	}
}
func TestCrossPoolPolicy(t *testing.T) {
	p, _ := crossFixture(t)
	for _, bad := range []string{`{"d1.xboxlive.com":["Akamai"]}`, `{"d1.xboxlive.com":["XboxCn1","XboxCn1"]}`, `{"extra.com":["XboxCn1"]}`, `{"d1.xboxlive.com":["127.0.0.1"]}`, `{"assets1.xboxlive.cn":["Akamai"]}`} {
		c := p.file.Policy
		c.CrossPools = nil
		if json.Unmarshal([]byte(bad), &c.CrossPools) != nil || p.valid(c) {
			t.Fatal(bad)
		}
	}
	c := p.file.Policy
	c.Measure = false
	if p.valid(c) {
		t.Fatal("unmeasured pool")
	}
	count := 0
	for _, h := range dnsHosts() {
		if len(crossGroups(h)) > 0 {
			count++
		}
	}
	if count != 14 {
		t.Fatal(count)
	}
}

func TestCrossTLSUsesOriginalAuthority(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	endpoint := srv.Listener.Addr().String()
	if !checkPoolTLS(context.Background(), "direct", "example.com", endpoint, roots) {
		t.Fatal("valid certificate rejected")
	}
	if checkPoolTLS(context.Background(), "direct", globalTestHost, endpoint, roots) {
		t.Fatal("wrong hostname accepted")
	}
	if checkPoolTLS(context.Background(), "direct", "example.com", endpoint, x509.NewCertPool()) {
		t.Fatal("untrusted certificate accepted")
	}
}
