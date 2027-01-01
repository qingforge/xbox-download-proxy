package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDNSBridgeActions(t *testing.T) {
	p := pickerTest(t)
	p.local = false
	p.bind = "10.0.2.100:1053"
	p.addr = p.bind
	p.file.Policy.Mode = dnsConditional
	s := p.owner
	s.picker = p
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	const agentIP = "10.0.2.1"
	key := strings.Repeat("z", 40)
	t.Setenv("XBOX_DOWNLOAD_PROXY_ROS_DNS_PEER", agentIP)
	t.Setenv("XBOX_DOWNLOAD_PROXY_ROS_DNS_TOKEN", key)
	s.dnsBridge = newDNSBridge()
	type request struct {
		dnsPlan
		Confirm string
	}
	q := request{dnsPlan{"install", p.bind, p.file.Policy.Revision, p.file.Policy.Domains}, ""}
	post := func(agent bool, obj any, role string, status int) dnsJob {
		t.Helper()
		raw, _ := json.Marshal(obj)
		r := httptest.NewRequest("POST", dnsControlURL, bytes.NewReader(raw))
		r.Host = "127.0.0.1:59443"
		r.Header.Set("Origin", "https://"+r.Host)
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 59443}))
		if role != "insecure" {
			r.TLS = &tls.ConnectionState{}
		}
		w := httptest.NewRecorder()
		if agent {
			r.Header.Set("X-DNS-Bridge-Token", key)
			s.dnsAgent(w, r, role)
		} else {
			s.dnsControl(w, r, role)
		}
		if w.Code != status || strings.Contains(w.Body.String(), key) {
			t.Fatalf("status=%d want=%d %s", w.Code, status, w.Body)
		}
		var j dnsJob
		_ = json.Unmarshal(w.Body.Bytes(), &j)
		return j
	}
	hello := dnsReceipt{Endpoint: p.bind}
	post(false, q, "viewer", 403)
	post(false, q, "insecure", 403)
	post(false, q, "admin", 409)
	post(true, hello, "10.0.2.2", 403)
	post(true, hello, agentIP, 200)
	post(false, map[string]any{"Action": "install", "Script": "/system/reboot"}, "admin", 400)
	for _, h := range []string{"*.xboxlive.com", "assets1.xboxlive.com", "example.org", "1.1.1.1"} {
		bad := q
		bad.Hosts = []string{h}
		post(false, bad, "admin", 409)
	}
	for _, a := range []string{"enable", "activate", "/system/reboot"} {
		bad := q
		bad.Action = a
		post(false, bad, "admin", 409)
	}
	bad := q
	bad.Endpoint = "10.0.2.101:1053"
	post(false, bad, "admin", 409)
	j := post(false, q, "admin", 202)
	if !j.Preview || j.Tag != "xbox-download-proxy-dns-10.0.2.100-1053-15400" || j.Bits != "10101010000000000" {
		t.Fatal(j)
	}
	post(false, q, "admin", 409)
	if j.ID != post(true, hello, agentIP, 200).ID || post(true, hello, agentIP, 200).ID != "" {
		t.Fatal("dispatch count")
	}
	receipt := dnsReceipt{p.bind, j.ID, true, 7, "v1", "ok"}
	post(true, receipt, agentIP, 200)
	post(true, receipt, agentIP, 409)
	q.Confirm = j.ID
	bad = q
	bad.Hosts = q.Hosts[:1]
	post(false, bad, "admin", 409)
	j = post(false, q, "admin", 202)
	if j.Preview || j.Count != 7 || j.Stamp != "v1" {
		t.Fatal(j)
	}
	p.file.Policy.Revision++
	if post(true, hello, agentIP, 200).ID != "" {
		t.Fatal("stale policy")
	}
	p.file.Policy.Revision--
	post(false, q, "admin", 409)
	q.Confirm = ""
	q.Hosts = nil
	q.Action = "cleanup"
	j = post(false, q, "admin", 202)
	if !strings.HasSuffix(j.Tag, "-*") {
		t.Fatal(j.Tag)
	}
	s.dnsBridge.job.Expires = time.Now().Add(-time.Second).UnixMilli()
	if post(true, hello, agentIP, 200).ID != "" {
		t.Fatal("expired")
	}
}

func TestAgentAllowlist(t *testing.T) {
	b, e := os.ReadFile("deploy/routeros-dns-bridge.rsc")
	if e != nil {
		t.Fatal(e)
	}
	hosts := dnsHosts()
	slices.Sort(hosts)
	script := string(b)
	if !strings.Contains(script, `{"`+strings.Join(hosts, `";"`)+`"}`) {
		t.Fatal("RouterOS bit mask host order differs from DNS hosts")
	}
	for _, s := range []string{":parse", "check-certificate=no", "/ip/dns/set", "/ip/firewall/filter", "/routing/", "/container/"} {
		if strings.Contains(script, s) {
			t.Fatal(s)
		}
	}
	if strings.Count(script, "check-certificate=yes http-max-redirect-count=0") != 2 {
		t.Fatal("bridge transport")
	}
}
