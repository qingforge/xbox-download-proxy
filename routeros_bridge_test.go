package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRouterOSBridgeConfigValidation(t *testing.T) {
	base := map[string]string{
		"XBOX_DOWNLOAD_PROXY_LISTEN": "172.24.8.2:18080",
		"XBOX_DOWNLOAD_PROXY_CLIENT": "192.168.50.17",
	}
	getFrom := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	// Both empty -> valid (bridge disabled)
	if _, err := readConfig(getFrom(base)); err != nil {
		t.Fatalf("expected valid base config: %v", err)
	}

	// Peer without token -> rejected
	bad1 := map[string]string{
		"XBOX_DOWNLOAD_PROXY_LISTEN":   "172.24.8.2:18080",
		"XBOX_DOWNLOAD_PROXY_CLIENT":   "192.168.50.17",
		"XBOX_DOWNLOAD_PROXY_ROS_PEER": "172.24.8.1",
	}
	if _, err := readConfig(getFrom(bad1)); err == nil {
		t.Fatal("expected error when ROS_PEER is set without ROS_TOKEN")
	}

	// Public peer -> rejected
	bad2 := map[string]string{
		"XBOX_DOWNLOAD_PROXY_LISTEN":    "172.24.8.2:18080",
		"XBOX_DOWNLOAD_PROXY_CLIENT":    "192.168.50.17",
		"XBOX_DOWNLOAD_PROXY_ROS_PEER":  "8.8.8.8",
		"XBOX_DOWNLOAD_PROXY_ROS_TOKEN": "0123456789abcdef0123456789abcdef",
	}
	if _, err := readConfig(getFrom(bad2)); err == nil {
		t.Fatal("expected error for public ROS_PEER")
	}

	// Short token -> rejected
	bad3 := map[string]string{
		"XBOX_DOWNLOAD_PROXY_LISTEN":    "172.24.8.2:18080",
		"XBOX_DOWNLOAD_PROXY_CLIENT":    "192.168.50.17",
		"XBOX_DOWNLOAD_PROXY_ROS_PEER":  "172.24.8.1",
		"XBOX_DOWNLOAD_PROXY_ROS_TOKEN": "short-token",
	}
	if _, err := readConfig(getFrom(bad3)); err == nil {
		t.Fatal("expected error for short ROS_TOKEN")
	}

	// Valid pair -> accepted
	okMap := map[string]string{
		"XBOX_DOWNLOAD_PROXY_LISTEN":    "172.24.8.2:18080",
		"XBOX_DOWNLOAD_PROXY_CLIENT":    "192.168.50.17",
		"XBOX_DOWNLOAD_PROXY_ROS_PEER":  "172.24.8.1",
		"XBOX_DOWNLOAD_PROXY_ROS_TOKEN": "ros-bridge-secret-token-12345678",
	}
	cfg, err := readConfig(getFrom(okMap))
	if err != nil {
		t.Fatalf("expected valid ROS bridge config, got: %v", err)
	}
	if cfg.rosPeer.String() != "172.24.8.1" || cfg.rosToken != okMap["XBOX_DOWNLOAD_PROXY_ROS_TOKEN"] {
		t.Fatalf("unexpected parsed ROS bridge config: %+v", cfg)
	}
}

func TestRouterOSBridgeTelemetryIntentAndAntiLockout(t *testing.T) {
	oldClient, oldDash, oldCtrl := clientIP, dashboardEnabled, controlEnabled
	oldPeer, oldTok := rosPeerIP, rosBridgeToken
	oldSources := source
	t.Cleanup(func() {
		clientIP, dashboardEnabled, controlEnabled = oldClient, oldDash, oldCtrl
		rosPeerIP, rosBridgeToken = oldPeer, oldTok
		source = oldSources
	})

	clientIP = "192.168.50.17"
	dashboardEnabled = true
	controlEnabled = true
	rosPeerIP = "172.24.8.1"
	rosBridgeToken = "ros-bridge-secret-token-12345678"
	source = map[string]string{
		"line-1": "172.24.8.3",
		"line-2": "172.24.8.4",
	}
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "admin-test-token-123456")
	t.Setenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN", "viewer-test-token-123456")

	now := time.Unix(1700000000, 0)
	s := newServer(nil, nil)
	s.ros.now = func() time.Time { return now }

	// 1. Agent auth boundary: wrong peer IP -> 403, wrong token -> 401
	req := httptest.NewRequest("POST", "/api/v1/routeros/telemetry", strings.NewReader(`{"identity":"R1"}`))
	req.RemoteAddr = "192.168.50.99:54321"
	req.Header.Set("X-RouterOS-Token", rosBridgeToken)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("expected 403 for unauthorized peer IP, got %d", rec.Code)
	}

	req = httptest.NewRequest("POST", "/api/v1/routeros/telemetry", strings.NewReader(`{"identity":"R1"}`))
	req.RemoteAddr = "172.24.8.1:54321"
	req.Header.Set("X-RouterOS-Token", "wrong-token")
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("expected 401 for wrong bridge token, got %d", rec.Code)
	}

	// 2. Valid telemetry push maps sourceIp -> line-1 / line-2 automatically
	teleBody := `{
		"identity":"Chengdu-RB5009",
		"version":"7.18.2",
		"board":"RB5009UG+S+",
		"cpuLoad":12,
		"freeMemoryBytes":536870912,
		"totalMemoryBytes":1073741824,
		"containerName":"xbox-download-proxy",
		"containerStatus":"running",
		"wans":[
			{"name":"pppoe-ct","type":"pppoe-out","running":true,"disabled":false,"sourceIp":"172.24.8.3","routingTable":"to-ct","publicIp":"118.112.1.2","uptime":"2d5h","rxBps":120000000,"txBps":15000000},
			{"name":"pppoe-cu","type":"pppoe-out","running":false,"disabled":false,"sourceIp":"172.24.8.4","routingTable":"to-cu","publicIp":"","uptime":"","rxBps":0,"txBps":0}
		]
	}`
	req = httptest.NewRequest("POST", "/api/v1/routeros/telemetry", strings.NewReader(teleBody))
	req.RemoteAddr = "172.24.8.1:54321"
	req.Header.Set("X-RouterOS-Token", rosBridgeToken)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200 for telemetry push, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. WebUI viewer can read /api/v1/routeros/status but cannot queue intent
	req = httptest.NewRequest("GET", "/api/v1/routeros/status", nil)
	req.Host = listener
	req.RemoteAddr = clientIP + ":12345"
	req.Header.Set("Authorization", "Bearer viewer-test-token-123456")
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200 for status, got %d", rec.Code)
	}
	var stResp struct {
		Enabled   bool               `json:"enabled"`
		Online    bool               `json:"online"`
		Telemetry *routerOSTelemetry `json:"telemetry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stResp); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if !stResp.Enabled || !stResp.Online || stResp.Telemetry == nil || len(stResp.Telemetry.WANs) != 2 {
		t.Fatalf("unexpected status snapshot: %+v", stResp)
	}
	if stResp.Telemetry.WANs[0].LineName != "line-1" || stResp.Telemetry.WANs[1].LineName != "line-2" {
		t.Fatalf("expected auto-mapped line names, got %+v", stResp.Telemetry.WANs)
	}

	// 4. Anti-lockout guard: pppoe-ct is the ONLY running WAN, so redial_wan pppoe-ct must be rejected with 409!
	postIntent := func(token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/routeros/intent", strings.NewReader(body))
		r.RemoteAddr = clientIP + ":12345"
		r.Host = listener
		r.Header.Set("Origin", "http://"+listener)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := postIntent("viewer-test-token-123456", `{"action":"redial_wan","target":"pppoe-cu"}`); w.Code != 403 {
		t.Fatalf("viewer must not queue intent, got %d", w.Code)
	}
	if w := postIntent("admin-test-token-123456", `{"action":"exec_raw","target":"/system/reboot"}`); w.Code != 400 {
		t.Fatalf("arbitrary action must be rejected with 400, got %d", w.Code)
	}
	if w := postIntent("admin-test-token-123456", `{"action":"redial_wan","target":"pppoe-ct"}`); w.Code != 409 {
		t.Fatalf("expected 409 anti-lockout when redialing last active WAN, got %d: %s", w.Code, w.Body.String())
	}

	// 5. Redialing the offline WAN (pppoe-cu) is allowed -> 202 Accepted
	w := postIntent("admin-test-token-123456", `{"action":"redial_wan","target":"pppoe-cu"}`)
	if w.Code != 202 {
		t.Fatalf("expected 202 for valid redial_wan, got %d: %s", w.Code, w.Body.String())
	}

	// 6. RouterOS agent pulls intent in kv format (dispatched once, second pull returns none)
	pullKV := func() string {
		r := httptest.NewRequest("GET", "/api/v1/routeros/intent?format=kv", nil)
		r.RemoteAddr = "172.24.8.1:54322"
		r.Header.Set("X-RouterOS-Token", rosBridgeToken)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("expected 200 on intent pull, got %d", w.Code)
		}
		return w.Body.String()
	}
	kv := pullKV()
	if !strings.Contains(kv, "id=ros-1\naction=redial_wan\ntarget=pppoe-cu\n") {
		t.Fatalf("unexpected kv intent: %q", kv)
	}
	if kv2 := pullKV(); strings.TrimSpace(kv2) != "none" {
		t.Fatalf("expected second pull to return none while dispatched, got %q", kv2)
	}

	// 7. RouterOS posts completion result
	resReq := httptest.NewRequest("POST", "/api/v1/routeros/result", bytes.NewBufferString(`{"id":"ros-1","ok":true,"message":"redialed pppoe-cu"}`))
	resReq.RemoteAddr = "172.24.8.1:54323"
	resReq.Header.Set("X-RouterOS-Token", rosBridgeToken)
	resRec := httptest.NewRecorder()
	s.ServeHTTP(resRec, resReq)
	if resRec.Code != 200 {
		t.Fatalf("expected 200 on result post, got %d: %s", resRec.Code, resRec.Body.String())
	}

	// 8. Verify expiry after 30s TTL
	if w := postIntent("admin-test-token-123456", `{"action":"restart_proxy"}`); w.Code != 202 {
		t.Fatalf("expected 202 for restart_proxy, got %d", w.Code)
	}
	now = now.Add(35 * time.Second)
	if kv3 := pullKV(); strings.TrimSpace(kv3) != "none" {
		t.Fatalf("expected expired intent to return none, got %q", kv3)
	}
}

func TestRouterOSCLIPlanGenerator(t *testing.T) {
	script, err := buildRouterOSCLIPlan(rosCLIPlanReq{
		VethName:      "veth-xbox",
		Gateway:       "172.24.8.1",
		PrefixLen:     29,
		ListenIP:      "172.24.8.2",
		ContainerName: "xbox-proxy",
		Lines: []rosCLILineSpec{
			{SourceIP: "172.24.8.3", WANInterface: "pppoe-ct", RoutingTable: "to-ct", Label: "中国电信"},
			{SourceIP: "172.24.8.4", WANInterface: "pppoe-cu", RoutingTable: "to-cu", Label: "中国联通"},
		},
	})
	if err != nil {
		t.Fatalf("expected valid CLI plan, got error: %v", err)
	}
	for _, want := range []string{
		`/interface/veth/set [find name="veth-xbox"] address=172.24.8.2/29,172.24.8.3/29,172.24.8.4/29 gateway=172.24.8.1`,
		`/routing/table/add name="to-ct" fib`,
		`/routing/rule/add src-address=172.24.8.3/32 action=lookup-only-in-table table="to-ct"`,
		`XBOX_DOWNLOAD_PROXY_SOURCES" value="172.24.8.3,172.24.8.4"`,
		`XBOX_DOWNLOAD_PROXY_ROS_PEER`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("CLI plan missing %q:\n%s", want, script)
		}
	}

	// Reject command injection in interface name
	if _, err := buildRouterOSCLIPlan(rosCLIPlanReq{
		Gateway:  "172.24.8.1",
		ListenIP: "172.24.8.2",
		Lines:    []rosCLILineSpec{{SourceIP: "172.24.8.3", WANInterface: `ct";:put 1`}},
	}); err == nil {
		t.Fatal("expected injection attempt to be rejected")
	}
}
