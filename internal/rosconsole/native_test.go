package rosconsole

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNativeAccessAndPreview(t *testing.T) {
	base := fixture(t)
	c := base.cfg
	n, err := NewNative(c.Proxy, c.Client, c.Router, c.Source, c.WAN, c.Interface, c.Container, base.key, base.dir, func(_ string, d any) error {
		p := d.(*preference)
		p.Bind = c.Proxy + ":1053"
		p.Listen = p.Bind
		p.Networks = []string{c.Client + "/32"}
		p.Persistent = true
		p.File.Policy.Enabled = true
		p.File.Policy.Mode = "conditional"
		p.File.Policy.Domains = domains()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	host := c.Proxy + ":18443"
	call := func(path, remote, token string, admin, secure, origin bool, q any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(q)
		r := httptest.NewRequest("POST", "/routeros/"+path, bytes.NewReader(body))
		if secure {
			r.TLS = &tls.ConnectionState{}
		}
		if origin {
			r.Header.Set("Origin", "https://"+host)
		}
		r.Host = host
		r.RemoteAddr = remote + ":1234"
		r.Header.Set("X-DNS-Bridge-Token", token)
		w := httptest.NewRecorder()
		n.Serve(w, r, admin)
		return w
	}
	var a receipt
	a.Endpoint = c.Proxy + ":1053"
	a.Metrics.State = "running"
	a.Metrics.Links = "wan-a|true|192.0.2.1|100|20;wan-b|false|||;"
	for _, w := range []*httptest.ResponseRecorder{
		call("status", c.Client, "", false, true, true, nil), call("status", c.Client, "", true, false, true, nil),
		call("status", c.Client, "", true, true, false, nil), call("status", c.Router, "", true, true, true, nil),
		call("agent", c.Client, base.key, true, true, true, a), call("agent", c.Router, "wrong", false, true, false, a),
	} {
		if w.Code != 403 {
			t.Fatalf("unexpected access %d", w.Code)
		}
	}
	web := func(path string, body any) *httptest.ResponseRecorder {
		return call(path, c.Client, "", true, true, true, body)
	}
	bridge := func(q receipt) *httptest.ResponseRecorder {
		return call("agent", c.Router, base.key, false, true, false, q)
	}
	for _, path := range []string{"kit", "exchange", "pair"} {
		if web(path, nil).Code != 404 {
			t.Fatal("desktop feature exposed")
		}
	}
	if web("plan", request{Action: "cleanup"}).Code != 409 || bridge(a).Code != 200 {
		t.Fatal("offline guard")
	}
	status := web("status", nil).Body.String()
	if !strings.Contains(status, `"Name":"wan-a"`) || strings.Contains(status, `"Links"`) {
		t.Fatal("expected only decoded counters")
	}
	for _, action := range []string{"start", "stop", "enable", "redial_wan", "switch_route"} {
		if web("plan", request{Action: action}).Code != 409 {
			t.Fatal(action)
		}
	}
	if web("policy", nil).Code != 200 {
		t.Fatal("cannot read internal policy")
	}
	q := request{Action: "install", Hosts: domains()[:1]}
	if web("plan", q).Code != 200 {
		t.Fatal("preview")
	}
	var j job
	if json.Unmarshal(bridge(a).Body.Bytes(), &j) != nil || !j.Preview || j.ID == "" {
		t.Fatal("unexpected dispatch")
	}
	if bridge(receipt{Endpoint: a.Endpoint, ID: j.ID, OK: true, Count: 4, Stamp: "lab"}).Code != 200 {
		t.Fatal("preview receipt")
	}
	q.Confirm = j.ID
	if web("plan", q).Code != 200 {
		t.Fatal("confirmation")
	}
	if json.Unmarshal(bridge(a).Body.Bytes(), &j) != nil || j.Preview || j.ID == q.Confirm || j.Stamp != "lab" {
		t.Fatal("commit dispatch")
	}
	if bridge(receipt{Endpoint: a.Endpoint, ID: j.ID, OK: true, Count: 4}).Code != 200 {
		t.Fatal("receipt")
	}
	w := web("status", nil)
	if !strings.Contains(w.Body.String(), "succeeded") || strings.Contains(w.Body.String(), base.key) {
		t.Fatal("status")
	}
}

func TestNativeUpgradeReadiness(t *testing.T) {
	s := fixture(t)
	if _, err := s.build(request{Action: "upgrade"}); err == nil {
		t.Fatal("non-native upgrade")
	}
	busy := false
	s.nativeRead = func(path string, out any) error {
		if path != "upgrade-idle" {
			t.Fatalf("unexpected read %s", path)
		}
		if out != nil {
			*out.(*string) = "v1.2.0"
		}
		if busy {
			return errors.New("busy")
		}
		return nil
	}
	n := Native{s}
	ready := func(who, key string, code int, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/routeros/agent/ready", nil)
		r.TLS = &tls.ConnectionState{}
		r.Host = s.cfg.Proxy + ":18443"
		r.RemoteAddr = who + ":11223"
		r.Header.Set("X-DNS-Bridge-Token", key)
		w := httptest.NewRecorder()
		n.Serve(w, r, true)
		if w.Code != code || (body != "" && w.Body.String() != body) {
			t.Fatalf("readiness: %d %q", w.Code, w.Body.String())
		}
	}
	ready(s.cfg.Client, s.key, 403, "")
	ready(s.cfg.Router, "", 403, "")
	ready(s.cfg.Router, s.key, 200, "live v1.2.0")
	if _, err := s.build(request{Action: "upgrade", Hosts: []string{"any"}}); err == nil {
		t.Fatal("host accepted")
	}
	j, err := s.build(request{Action: "upgrade"})
	if err != nil || !j.Preview {
		t.Fatal("missing preview", err)
	}
	s.job = &j
	j.ID = "abc"
	j.State = "dispatched"
	j.Expires = time.Now().Add(time.Minute).UnixMilli()
	ready(s.cfg.Router, s.key, 409, "")
	j.Preview = false
	ready(s.cfg.Router, s.key, 200, "idle v1.2.0 abc")
	busy = true
	ready(s.cfg.Router, s.key, 409, "")
	if _, err = s.build(request{Action: "upgrade", Confirm: j.ID}); err == nil {
		t.Fatal("busy upgrade")
	}
	busy = false
	j.Expires = 1
	ready(s.cfg.Router, s.key, 409, "")
}
