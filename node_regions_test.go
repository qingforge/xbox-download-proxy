package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qingforge/xbox-download-proxy/internal/nodegeo"
)

func TestOfflineNodeRegions(t *testing.T) {
	t.Setenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN", "viewer-test")
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	const path = "/api/v1/nodes/regions"
	payload := map[string][]string{"ips": {"101.207.251.43", "183.220.151.41", "39.134.205.25", "183.220.151.41", "10.0.0.1", "::1", "2400:3200::1", "::ffff:101.207.251.43"}}
	for _, tc := range []struct {
		token, method string
		data          any
		want          int
	}{
		{"", "POST", payload, 401}, {"viewer-test", "GET", nil, 405}, {"viewer-test", "POST", map[string][]string{"ips": {"example.org"}}, 400},
		{"viewer-test", "POST", map[string][]string{"ips": make([]string, 129)}, 400},
		{"viewer-test", "POST", map[string][]string{"ips": {strings.Repeat("1", 8192)}}, 400},
	} {
		if resp := apiCall(s, tc.method, path, tc.token, tc.data); resp.Code != tc.want {
			t.Fatalf("got %d expected %d", resp.Code, tc.want)
		}
	}
	req := httptest.NewRequest("POST", path, nil)
	req.Header.Set("Origin", "https://other.invalid")
	rec := httptest.NewRecorder()
	serveNodeRegions(rec, req)
	if rec.Code != 403 {
		t.Fatal(rec.Code)
	}
	resp := apiCall(s, "POST", path, "viewer-test", payload)
	var rows map[string]nodegeo.Region
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &rows) != nil || len(rows) != 7 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	chengdu := rows["101.207.251.43"]
	if chengdu.Province != "四川省" || chengdu.City != "成都市" || chengdu.Carrier != "联通" || rows["183.220.151.41"].Carrier != "移动" || rows["39.134.205.25"].Province != "" || rows["39.134.205.25"].Code != "CN" || rows["::1"] != (nodegeo.Region{}) || rows["10.0.0.1"] != (nodegeo.Region{}) || rows["2400:3200::1"] != (nodegeo.Region{}) || rows["::ffff:101.207.251.43"] != chengdu {
		t.Fatal(rows)
	}
}

func TestNodeCatalogReadOnly(t *testing.T) {
	t.Setenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN", "catalog-fixture")
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	const path = "/api/v1/nodes/catalog"
	if apiCall(s, "GET", path, "", nil).Code != 401 || apiCall(s, "POST", path, "catalog-fixture", nil).Code != 405 {
		t.Fatal("catalog access")
	}
	r := apiCall(s, "GET", path, "catalog-fixture", nil)
	if r.Code != 200 || !json.Valid(r.Body.Bytes()) || r.Body.String() != string(offlineCatalog) {
		t.Fatal("catalog mismatch")
	}
}

func TestCatalogBatchScope(t *testing.T) {
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "a-catalog")
	t.Setenv("XBOX_DOWNLOAD_PROXY_OPERATOR_TOKEN", "o-catalog")
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	saved := offlineCatalog
	defer func() { offlineCatalog = saved }()
	offlineCatalog = []byte(`[{"key":"XboxCn1","entries":[{"ip":"8.8.8.8"},{"ip":"1.1.1.1"}]}]`)
	s.lookup = func(context.Context, string, string) []netip.Addr { t.Error("unnecessary DNS lookup"); return nil }
	var calls atomic.Int32
	s.dial = func(_ context.Context, wan, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		calls.Add(1)
		if wan != names[0] || host != benchHost || uri != testPath || h.Get("Range") != "bytes=0-1048575" {
			t.Error("incorrect target")
		}
		return nil, ip, errors.New("simulated failure")
	}
	post := func(tok, key, host string, ips []string) int {
		return apiCall(s, "POST", "/api/v1/nodes/test", tok, map[string]any{"catalog": key, "line": names[0], "host": host, "ips": ips}).Code
	}
	ips := []string{"8.8.8.8", "1.1.1.1", "8.8.8.8"}
	if post("o-catalog", "XboxCn1", benchHost, ips) != 403 || post("a-catalog", "XboxCn1", benchHost, []string{"9.9.9.9"}) != 403 || post("a-catalog", "XboxCn1", "dlassets.xboxlive.cn", ips) != 403 || post("a-catalog", "XboxCn1", benchHost, []string{"10.0.0.1"}) != 400 || calls.Load() != 0 {
		t.Fatal("catalog guard failed")
	}
	if post("a-catalog", "XboxCn1", benchHost, ips) != 200 || calls.Load() != 2 {
		t.Fatal("two explicit IPs expected")
	}
	for _, n := range nodes.snapshot() {
		if !n.DiagnosticOnly {
			t.Fatal("promoted diagnostic result")
		}
	}
}
