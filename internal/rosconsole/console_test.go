package rosconsole

import (
	"archive/zip"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T) *console {
	dir := t.TempDir()
	c := config{Client: "10.1.1.8", Router: "10.1.1.1", Source: "10.1.2.3", Proxy: "10.1.2.2", Interface: "lab-veth", WAN: "lab-wan", Image: strings.Repeat("a", 64), Container: "proxy"}
	return &console{cfg: c, dir: dir, key: random(32), admin: random(18), host: "127.0.0.1:18764", last: time.Now()}
}
func call(s *console, path string, q any, token string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(q)
	r := httptest.NewRequest("POST", path, bytes.NewReader(b))
	r.Host = s.host
	r.Header.Set("Origin", "http://"+s.host)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.browser(w, r)
	return w
}
func report(s *console, a receipt, peer, key string) *httptest.ResponseRecorder {
	a.Endpoint = s.cfg.Proxy + ":1053"
	b, _ := json.Marshal(a)
	r := httptest.NewRequest("POST", "/agent", bytes.NewReader(b))
	r.TLS = &tls.ConnectionState{}
	r.RemoteAddr = peer + ":4321"
	r.Header.Set("X-DNS-Bridge-Token", key)
	w := httptest.NewRecorder()
	s.agent(w, r)
	return w
}
func TestLocalBoundary(t *testing.T) {
	s := fixture(t)
	for _, p := range []string{"/status", "/plan", "/kit", "/policy"} {
		for _, key := range []string{"", s.key, "wrong"} {
			if call(s, p, nil, key).Code != 403 {
				t.Fatal(p)
			}
		}
		r := httptest.NewRequest("POST", p, nil)
		r.Host = s.host
		r.Header.Set("Origin", "http://other.invalid")
		r.Header.Set("Authorization", "Bearer "+s.admin)
		w := httptest.NewRecorder()
		s.browser(w, r)
		if w.Code != 403 {
			t.Fatal("cross origin")
		}
	}
	a := receipt{Metrics: metrics{State: "running"}}
	if report(s, a, "10.1.1.2", s.key).Code != 403 || report(s, a, s.cfg.Router, s.admin).Code != 403 {
		t.Fatal("unauthorized agent")
	}
	r := httptest.NewRequest("POST", "/agent", nil)
	r.RemoteAddr = s.cfg.Router + ":20"
	r.Header.Set("X-DNS-Bridge-Token", s.key)
	w := httptest.NewRecorder()
	s.agent(w, r)
	if w.Code != 403 {
		t.Fatal("unencrypted agent")
	}
	for _, q := range []any{request{Action: "enable"}, request{Action: "reboot"}, request{Action: "cleanup", Hosts: []string{"x"}}, map[string]string{"Action": "start", "Source": "/system reboot"}, request{Action: "rollback", Hosts: []string{"x.invalid"}}, request{Action: "start", Confirm: "stale"}} {
		if call(s, "/plan", q, s.admin).Code < 400 {
			t.Fatal(q)
		}
	}
	s.last = time.Now().Add(-time.Minute)
	if call(s, "/plan", request{Action: "start"}, s.admin).Code != 409 {
		t.Fatal("offline")
	}
}
func TestConfirmationAndReceipt(t *testing.T) {
	s := fixture(t)
	q := request{Action: "start"}
	post := func(q request, want int) {
		t.Helper()
		w := call(s, "/plan", q, s.admin)
		if w.Code != want {
			t.Fatalf("%v %s", w.Code, w.Body.String())
		}
	}
	ping := func() { report(s, receipt{Metrics: metrics{State: "stopped", Seconds: "100"}}, s.cfg.Router, s.key) }
	post(q, 200)
	post(q, 409)
	ping()
	first := s.job.ID
	if s.job.State != "dispatched" || !s.job.Preview {
		t.Fatal(s.job)
	}
	ping()
	if s.job.State != "dispatched" {
		t.Fatal("replay")
	}
	a := receipt{ID: first, Count: 1, OK: true, Stamp: "state1"}
	report(s, a, s.cfg.Router, s.key)
	if s.job.State != "ready" {
		t.Fatal(s.job)
	}
	post(request{Action: "boot-on", Confirm: first}, 409)
	q.Confirm = first
	post(q, 200)
	ping()
	if s.job.Preview || s.job.Stamp != "state1" || s.job.ID == first {
		t.Fatal(s.job)
	}
	if report(s, a, s.cfg.Router, s.key).Code != 409 {
		t.Fatal("old receipt")
	}
	a.ID = s.job.ID
	report(s, a, s.cfg.Router, s.key)
	if s.job.State != "succeeded" {
		t.Fatal(s.job)
	}
	post(q, 409)
	q.Confirm = ""
	post(q, 200)
	s.job.Expires = 0
	ping()
	if s.job.State != "expired" {
		t.Fatal("expiry")
	}
	post(q, 200)
	report(s, receipt{Metrics: metrics{State: "stopped", Seconds: "2"}}, s.cfg.Router, s.key)
	if s.job.State != "failed" {
		t.Fatal("reboot")
	}
}
func TestKitAndAllowlist(t *testing.T) {
	s := fixture(t)
	crt, _, _ := certs(s.cfg.Client, time.Now())
	if e := os.WriteFile(filepath.Join(s.dir, "console-ca.crt"), crt, 0600); e != nil {
		t.Fatal(e)
	}
	r := call(s, "/kit", nil, s.admin)
	z, e := zip.NewReader(bytes.NewReader(r.Body.Bytes()), int64(r.Body.Len()))
	if e != nil || len(z.File) != 4 {
		t.Fatal(e)
	}
	for _, f := range z.File {
		rd, _ := f.Open()
		b, _ := io.ReadAll(rd)
		rd.Close()
		v := string(b)
		if strings.Contains(v, "PRIVATE KEY") || strings.Contains(v, s.admin) || strings.Contains(v, s.key) != (f.Name == "install-console.rsc") {
			t.Fatal(f.Name)
		}
	}
	a, _ := s.scripts()
	for _, m := range []string{"disabled=yes", "type=FWD", "check-certificate=yes", "trust-store=fetch", "start-on-boot=no", "timeout=15m", "@IP@"} {
		if strings.Contains(a, m) == (m == "@IP@") {
			t.Fatal(m)
		}
	}
	if strings.Contains(a, ":parse ") || strings.Contains(a, "/system/reboot") {
		t.Fatal("unsafe")
	}
	j, e := s.build(request{Action: "rollback", Hosts: domains()[:2]})
	if e != nil || j.Bits != "11000000000000000" {
		t.Fatal(j, e)
	}
	s.cfg.WAN = "wan;test"
	if s.cfg.valid() {
		t.Fatal("invalid interface")
	}
}
