package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

// Issue 1 Regression: Single-line (direct, explicit single-source, and 3-line degraded to 1)
// retries alternate qualified nodes within the SAME client request while preserving source binding.
func TestSingleLineMultiNodeRetry(t *testing.T) {
	drainTestRouters()
	oldNames := names
	oldSource := source
	defer func() {
		drainTestRouters()
		names = oldNames
		source = oldSource
	}()

	ipA := netip.MustParseAddr("8.8.8.8")
	ipB := netip.MustParseAddr("8.8.4.4")

	for _, tc := range []struct {
		name       string
		allLines   []string
		sources    map[string]string
		enabledSet map[string]bool
		wantWAN    string
		wantSource string
	}{
		{
			name:       "default-direct",
			allLines:   []string{"direct"},
			sources:    map[string]string{"direct": "0.0.0.0"},
			enabledSet: map[string]bool{"direct": true},
			wantWAN:    "direct",
			wantSource: "0.0.0.0",
		},
		{
			name:       "explicit-single-line",
			allLines:   []string{"line-1"},
			sources:    map[string]string{"line-1": "172.24.8.3"},
			enabledSet: map[string]bool{"line-1": true},
			wantWAN:    "line-1",
			wantSource: "172.24.8.3",
		},
		{
			name:       "three-lines-degraded-to-one",
			allLines:   []string{"line-1", "line-2", "line-3"},
			sources:    map[string]string{"line-1": "172.24.8.3", "line-2": "172.24.8.4", "line-3": "172.24.8.5"},
			enabledSet: map[string]bool{"line-1": false, "line-2": true, "line-3": false},
			wantWAN:    "line-2",
			wantSource: "172.24.8.4",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names = tc.allLines
			source = tc.sources
			nodes.resetEpoch(nodes.currentEpoch() + 1)

			s := fixture()
			s.routes.cached = ranking{Order: names, At: time.Now()}
			cfg := defaults()
			for _, ln := range names {
				ls := cfg.Lines[ln]
				ls.Enabled = tc.enabledSet[ln]
				cfg.Lines[ln] = ls
			}
			if _, err := s.applySettingsUpdate(cfg, "test_setup", "test", "admin", 0, true); err != nil {
				t.Fatal(err)
			}

			s.lookup = func(_ context.Context, wan, _ string) []netip.Addr {
				if !tc.enabledSet[wan] {
					t.Errorf("borrowed disabled line %s", wan)
				}
				return []netip.Addr{ipA, ipB}
			}
			var dialedIPs []netip.Addr
			s.dial = func(_ context.Context, wan, host, method, uri string, _ http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
				if wan != tc.wantWAN || source[wan] != tc.wantSource {
					t.Fatalf("unexpected line/source: wan=%s src=%s", wan, source[wan])
				}
				dialedIPs = append(dialedIPs, ip)
				if ip == ipA {
					return nil, ip, errors.New("first node refused")
				}
				payload := bytes.Repeat([]byte{0x5A}, 131072)
				return &http.Response{
					StatusCode:    206,
					Header:        http.Header{"Content-Range": {"bytes 0-131071/309714493"}},
					ContentLength: int64(len(payload)),
					Body:          io.NopCloser(bytes.NewReader(payload)),
				}, ip, nil
			}

			first := get(s, benchHost)
			if first.Code != 206 {
				t.Fatalf("expected first request 206 via second node, got %d (attempts=%s)", first.Code, first.Header().Get("Xbox-Download-Proxy-Attempts"))
			}
			if first.Header().Get("Xbox-Download-Proxy-Connection") != tc.wantWAN {
				t.Fatalf("wrong line: %s", first.Header().Get("Xbox-Download-Proxy-Connection"))
			}
			if first.Header().Get("Xbox-Download-Proxy-Server") != ipB.String() {
				t.Fatalf("expected failover to %s, got %s", ipB, first.Header().Get("Xbox-Download-Proxy-Server"))
			}
			wantAttempts := tc.wantWAN + "-connect," + tc.wantWAN + "-ok"
			if first.Header().Get("Xbox-Download-Proxy-Attempts") != wantAttempts {
				t.Fatalf("want attempts %q, got %q", wantAttempts, first.Header().Get("Xbox-Download-Proxy-Attempts"))
			}
			if len(dialedIPs) != 2 || dialedIPs[0] != ipA || dialedIPs[1] != ipB {
				t.Fatalf("unexpected dial sequence: %v", dialedIPs)
			}

			// When only one candidate node exists and fails, terminate within budget (1 dial, 503).
			s.lookup = func(context.Context, string, string) []netip.Addr { return []netip.Addr{ipA} }
			dialedIPs = nil
			onlyOne := get(s, benchHost)
			if onlyOne.Code != 503 || len(dialedIPs) != 1 {
				t.Fatalf("single-node failure budget violated: code=%d dials=%d", onlyOne.Code, len(dialedIPs))
			}
		})
	}
}

// Mid-stream (> 8 MiB) single-line range recovery on a second node of the SAME line.
func TestSingleLineMidStreamNodeRepair(t *testing.T) {
	drainTestRouters()
	oldNames := names
	defer func() {
		drainTestRouters()
		names = oldNames
	}()
	names = []string{"line-1"}
	nodes.resetEpoch(nodes.currentEpoch() + 1)

	const total = 10 * block
	expected := make([]byte, total)
	for i := range expected {
		expected[i] = byte((i * 7) % 251)
	}
	ipA := netip.MustParseAddr("8.8.8.8")
	ipB := netip.MustParseAddr("1.1.1.1")

	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.routes.dashboard = s.dashboard
	s.lookup = func(context.Context, string, string) []netip.Addr { return []netip.Addr{ipA, ipB} }
	dials := 0
	s.dial = func(_ context.Context, wan, _, _, _ string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		dials++
		hdr := http.Header{}
		hdr.Set("ETag", `"strong-v1"`)
		if ip == ipA {
			// Truncates stream after 2 MiB + 17 bytes.
			hdr.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", total-1, total))
			return &http.Response{
				StatusCode:    206,
				Header:        hdr,
				ContentLength: total,
				Body:          io.NopCloser(bytes.NewReader(expected[:2*block+17])),
			}, ip, nil
		}
		if ip != ipB || h.Get("If-Match") != `"strong-v1"` || h.Get("Range") != fmt.Sprintf("bytes=%d-%d", 2*block, total-1) {
			t.Fatalf("unexpected repair request: ip=%s headers=%v", ip, h)
		}
		hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", 2*block, total-1, total))
		return &http.Response{
			StatusCode:    206,
			Header:        hdr,
			ContentLength: total - 2*block,
			Body:          io.NopCloser(bytes.NewReader(expected[2*block:])),
		}, ip, nil
	}

	req := httptest.NewRequest("GET", "http://"+benchHost+"/game.pkg", nil)
	req.RemoteAddr = clientIP + ":40001"
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", total-1))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 206 || !bytes.Equal(rec.Body.Bytes(), expected) || dials != 2 {
		t.Fatalf("single-line mid-stream repair failed: code=%d len=%d want=%d dials=%d", rec.Code, rec.Body.Len(), total, dials)
	}
	if s.status().Handovers != 1 {
		t.Fatalf("expected 1 handover, got %d", s.status().Handovers)
	}
}

// Issue 2 Regression: Hierarchical 4-tier fault isolation (Node -> Domain -> Resolver -> Line)
// plus half-open single-request recovery and non-fault HTTP status exemptions.
func TestFaultIsolationScope(t *testing.T) {
	nodes.resetEpoch(nodes.currentEpoch() + 1)
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.routes.dashboard = s.dashboard

	orig := s.open
	// Host A (benchHost) fails on line-1, while Host B (dlassets.xboxlive.cn) is healthy on line-1.
	s.open = func(c context.Context, w, h, m, u string, headers http.Header) (*http.Response, netip.Addr, error) {
		if h == benchHost && w == "line-1" {
			return nil, netip.Addr{}, errors.New("host A unavailable on line-1")
		}
		return orig(c, w, h, m, u, headers)
	}

	a := get(s, benchHost)
	b := get(s, "dlassets.xboxlive.cn")
	connKey := "Xbox-Download-Proxy-Connection"
	if a.Header().Get(connKey) != "line-3" {
		t.Fatalf("expected host A to fail over to line-3, got %s", a.Header().Get(connKey))
	}
	if b.Header().Get(connKey) != "line-1" {
		t.Fatalf("domain fault leaked to whole line: expected host B on line-1, got %s", b.Header().Get(connKey))
	}

	// Verify status marks line-1 as degraded (domain cooldown > 0, whole-line cooldown == 0).
	st := s.status()
	if st.Lines[0].Cooldown != 0 || st.Lines[0].DomainCooldowns != 1 || st.Lines[0].Health != "degraded" {
		t.Fatalf("unexpected line-1 health state after single-domain failure: %+v", st.Lines[0])
	}

	// Now simulate a SECOND independent domain ("dlassets.xboxlive.cn") ALSO failing on line-1 -> escalates to Line-level cooldown!
	s.open = func(c context.Context, w, h, m, u string, headers http.Header) (*http.Response, netip.Addr, error) {
		if w == "line-1" {
			return nil, netip.Addr{}, errors.New("wan link down")
		}
		return orig(c, w, h, m, u, headers)
	}
	b2 := get(s, "dlassets.xboxlive.cn")
	if b2.Header().Get(connKey) != "line-3" {
		t.Fatalf("expected host B failover to line-3, got %s", b2.Header().Get(connKey))
	}
	st2 := s.status()
	if st2.Lines[0].Cooldown == 0 || st2.Lines[0].Health != "cooldown" {
		t.Fatalf("expected line-1 to escalate to line cooldown after 2 failed domains, got %+v", st2.Lines[0])
	}
	// Third untouched domain ("d1.xboxlive.cn") now skips cooling line-1 without dialing it.
	line1Dialed := false
	s.open = func(c context.Context, w, h, m, u string, headers http.Header) (*http.Response, netip.Addr, error) {
		if w == "line-1" {
			line1Dialed = true
		}
		return orig(c, w, h, m, u, headers)
	}
	cResp := get(s, "d1.xboxlive.cn")
	if line1Dialed || cResp.Header().Get(connKey) != "line-3" {
		t.Fatalf("expected cooling line-1 to be skipped for third domain, dialed=%t conn=%s", line1Dialed, cResp.Header().Get(connKey))
	}

	// Expire cooldown -> line-1 enters half-open single-request recovery, then restores full health.
	s.routes.mu.Lock()
	s.routes.cool["line-1"] = time.Now().Add(-time.Millisecond)
	s.routes.mu.Unlock()
	recov := get(s, "d1.xboxlive.cn")
	if recov.Header().Get(connKey) != "line-1" {
		t.Fatalf("expected half-open probe on line-1, got %s", recov.Header().Get(connKey))
	}
	if s.status().Lines[0].Health != "healthy" {
		t.Fatalf("expected line-1 restored to healthy after trial, got %+v", s.status().Lines[0])
	}

	// Verify 404 Not Found and client cancellation do NOT degrade line or domain health.
	s.open = func(_ context.Context, _, _, _, _ string, _ http.Header) (*http.Response, netip.Addr, error) {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, netip.MustParseAddr("192.0.2.4"), nil
	}
	notFound := get(s, benchHost)
	if notFound.Code != 404 || s.status().Lines[0].Health != "healthy" || s.status().Lines[0].DomainCooldowns != 0 {
		t.Fatalf("404 should not degrade line health: code=%d line=%+v", notFound.Code, s.status().Lines[0])
	}
}

// Issue 3 Regression: ConfigStore & PolicyEpoch isolation prevent stale probes
// from polluting new config rankings, handle line-swap with equal enabled count,
// preserve samples on display-only edits, and load persisted settings without dashboard.
func TestStaleScanEpochIsolation(t *testing.T) {
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "test-admin-token")
	nodes.resetEpoch(nodes.currentEpoch() + 1)
	s := fixture()
	d := newDashboardWithStore(s.store)
	d.controls = true
	s.dashboard = d
	s.routes.dashboard = d

	start := make(chan struct{})
	release := make(chan struct{})
	s.routes.probe = func(ctx context.Context) []sel.Candidate {
		old := configFrom(ctx).Resolver
		close(start)
		<-release
		if old != "" {
			t.Error("unexpected initial resolver in scan context")
		}
		now := time.Now()
		c := sel.Candidate{Path: sel.Path{WAN: "line-3", IP: netip.MustParseAddr("8.8.8.8")}, Verified: true, Expires: now.Add(time.Minute)}
		for i := 3; i > 0; i-- {
			c.Samples = append(c.Samples, sel.Sample{At: now.Add(-time.Duration(i) * time.Second), Status: 206, RangeOK: true, SameObject: true, Bytes: 1000000, Elapsed: time.Second})
		}
		return []sel.Candidate{c}
	}
	if postCommand(s, "test", nil) != 202 {
		t.Fatal("failed to start scan")
	}
	<-start
	s.routes.mu.Lock()
	done := s.routes.scan
	s.routes.mu.Unlock()

	cfg := defaults()
	cfg.Resolver = resolvers[0]
	data, _ := json.Marshal(cfg)
	code := postCommand(s, "save", func(r *http.Request) {
		r.Header.Set("X-Dashboard-Settings", base64.StdEncoding.EncodeToString(data))
	})
	close(release)
	<-done

	st := s.status()
	if code != 200 || d.config().Resolver != resolvers[0] {
		t.Fatalf("save failed: code=%d resolver=%s", code, d.config().Resolver)
	}
	if s.routes.cached.Rates["line-3"] != 0 || st.StaleDrops != 1 || st.PolicyEpoch != 2 {
		t.Fatalf("stale scan polluted new epoch: rates=%v staleDrops=%d epoch=%d", s.routes.cached.Rates, st.StaleDrops, st.PolicyEpoch)
	}

	// Populate valid measurement on epoch 2, then test label-only edit (must preserve PolicyEpoch & rates)
	// vs swapping enabled lines with equal total count (must bump PolicyEpoch & clear rates).
	now := time.Now()
	cand := sel.Candidate{Path: sel.Path{WAN: "line-1", IP: netip.MustParseAddr("8.8.4.4")}, Verified: true, Expires: now.Add(time.Minute)}
	for i := 3; i > 0; i-- {
		cand.Samples = append(cand.Samples, sel.Sample{At: now.Add(-time.Duration(i) * time.Second), Status: 206, RangeOK: true, SameObject: true, Bytes: 2 * block, Elapsed: time.Second})
	}
	s.routes.mu.Lock()
	s.routes.update(now, []sel.Candidate{cand})
	s.routes.mu.Unlock()

	// 1) Label-only edit: Version bumps 2 -> 3, PolicyEpoch stays 2, line-1 rate preserved!
	labelCfg := cloneSettings(d.config())
	labelCfg.Lines["line-1"] = lineSetting{Label: "电信主线", Enabled: true}
	labelCfg.Lines["line-2"] = lineSetting{Label: "联通备线", Enabled: true}
	labelCfg.Lines["line-3"] = lineSetting{Label: "移动停用", Enabled: false}
	// First set 2 enabled lines (epoch 2 -> 3), re-populate rate, then test label-only and swap!
	raw1, _ := json.Marshal(labelCfg)
	if postCommand(s, "save", func(r *http.Request) { r.Header.Set("X-Dashboard-Settings", base64.StdEncoding.EncodeToString(raw1)) }) != 200 {
		t.Fatal("save 2-line setup")
	}
	epochBeforeLabel := s.store.epoch()
	s.routes.mu.Lock()
	s.routes.update(now, []sel.Candidate{cand})
	s.routes.mu.Unlock()
	if s.routes.cached.Rates["line-1"] == 0 {
		t.Fatal("expected line-1 rate populated")
	}

	onlyRename := cloneSettings(d.config())
	onlyRename.Lines["line-1"] = lineSetting{Label: "中国电信光纤", Enabled: true}
	rawRename, _ := json.Marshal(onlyRename)
	if postCommand(s, "save", func(r *http.Request) { r.Header.Set("X-Dashboard-Settings", base64.StdEncoding.EncodeToString(rawRename)) }) != 200 {
		t.Fatal("rename failed")
	}
	if s.store.epoch() != epochBeforeLabel || s.routes.cached.Rates["line-1"] == 0 {
		t.Fatalf("label-only edit unexpectedly reset epoch or rates: epoch=%d rates=%v", s.store.epoch(), s.routes.cached.Rates)
	}

	// 2) Swap enabled lines (line-2 OFF, line-3 ON -> enabled count stays 2!): MUST bump PolicyEpoch & clear stale ranking!
	swapped := cloneSettings(d.config())
	swapped.Lines["line-2"] = lineSetting{Label: "联通备线", Enabled: false}
	swapped.Lines["line-3"] = lineSetting{Label: "移动停用", Enabled: true}
	rawSwap, _ := json.Marshal(swapped)
	if postCommand(s, "save", func(r *http.Request) { r.Header.Set("X-Dashboard-Settings", base64.StdEncoding.EncodeToString(rawSwap)) }) != 200 {
		t.Fatal("swap failed")
	}
	if s.store.epoch() != epochBeforeLabel+1 || len(s.routes.cached.Rates) != 0 {
		t.Fatalf("swapping enabled lines with equal count failed to bump epoch: epoch=%d rates=%v", s.store.epoch(), s.routes.cached.Rates)
	}
}

// Verify headless mode (dashboard == nil), double-snapshot corruption recovery,
// storage failure rollback, API v1 preview/apply/rollback, and audit persistence across log clear.
func TestConfigStoreResilienceAndHeadlessMode(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "settings.json")

	// 1. Save valid config v1, then save config v2 (creating settings.json.prev), then corrupt settings.json.
	st := newConfigStore()
	if err := st.load(cfgFile); err != nil {
		t.Fatal(err)
	}
	c1 := defaults()
	c1.Parallel = 6
	c1.Lines["line-1"] = lineSetting{Label: "主线", Enabled: false}
	if _, _, err := st.update(c1, "save_v1", "local", "admin", 0, false); err != nil {
		t.Fatal(err)
	}
	c2 := cloneSettings(c1)
	c2.Parallel = 4
	c2.Paused = true
	if _, _, err := st.update(c2, "save_v2", "local", "admin", 0, false); err != nil {
		t.Fatal(err)
	}

	// Headless server (dashboard == nil, simulating XBOX_DOWNLOAD_PROXY_DASHBOARD=0) loads and enforces persisted policy!
	headless := fixture()
	headless.dashboard = nil
	headless.store = newConfigStore()
	headless.routes.store = headless.store
	if err := headless.store.load(cfgFile); err != nil {
		t.Fatal(err)
	}
	if get(headless, benchHost).Code != 503 {
		t.Fatal("headless server failed to enforce persisted Paused=true")
	}

	// Corrupt primary file -> load recovers automatically from settings.json.prev (where Parallel=6, Paused=false, line-1=false)!
	if err := os.WriteFile(cfgFile, []byte("{corrupted json"), 0600); err != nil {
		t.Fatal(err)
	}
	recovered := fixture()
	recovered.dashboard = nil
	recovered.store = newConfigStore()
	recovered.routes.store = recovered.store
	if err := recovered.store.load(cfgFile); err != nil {
		t.Fatalf("expected automatic recovery from .prev snapshot, got %v", err)
	}
	if recovered.store.config().Parallel != 6 || recovered.store.config().Paused {
		t.Fatalf("recovered wrong snapshot: %+v", recovered.store.config())
	}
	resp := get(recovered, benchHost)
	if resp.Code != 206 || resp.Header().Get("Xbox-Download-Proxy-Connection") == "line-1" {
		t.Fatalf("headless recovered server did not enforce disabled line-1: code=%d conn=%s", resp.Code, resp.Header().Get("Xbox-Download-Proxy-Connection"))
	}

	// Storage failure test: point store to non-existent directory -> returns 507 without mutating active config.
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "test-admin-token")
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	s.routes.dashboard = s.dashboard
	s.store.path = filepath.Join(dir, "missing-subdir", "settings.json")
	badCfg := defaults()
	badCfg.Parallel = 2
	rawBad, _ := json.Marshal(badCfg)
	if postCommand(s, "save", func(r *http.Request) { r.Header.Set("X-Dashboard-Settings", base64.StdEncoding.EncodeToString(rawBad)) }) != 507 {
		t.Fatal("expected 507 on storage write failure")
	}
	if s.store.config().Parallel != 16 {
		t.Fatalf("failed storage write mutated active config: %d", s.store.config().Parallel)
	}

	// API v1 preview -> apply -> optimistic conflict (409) -> rollback -> clear DNS logs preserves audit!
	s.store.path = filepath.Join(dir, "api-settings.json")
	callAPI := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Host = listener
		req.RemoteAddr = clientIP + ":19000"
		req.Header.Set("Origin", "http://"+listener)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Authorization", "Bearer test-admin-token")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}

	nextCfg := defaults()
	nextCfg.Parallel = 8
	nextCfg.Resolver = resolvers[1]
	prevRec := callAPI("POST", "/api/v1/config/preview", map[string]any{"settings": nextCfg})
	if prevRec.Code != 200 || !strings.Contains(prevRec.Body.String(), `"policyWillBump":true`) {
		t.Fatalf("preview failed: %d %s", prevRec.Code, prevRec.Body.String())
	}
	curVer := s.store.version()
	conflictRec := callAPI("POST", "/api/v1/config/apply", map[string]any{"expectedVersion": curVer + 99, "settings": nextCfg})
	if conflictRec.Code != 409 {
		t.Fatalf("expected 409 on version mismatch, got %d", conflictRec.Code)
	}
	applyRec := callAPI("POST", "/api/v1/config/apply", map[string]any{"expectedVersion": curVer, "settings": nextCfg})
	if applyRec.Code != 200 || s.store.config().Parallel != 8 {
		t.Fatalf("apply failed: %d %s", applyRec.Code, applyRec.Body.String())
	}
	epochAfterApply := s.store.epoch()
	rbRec := callAPI("POST", "/api/v1/config/rollback", map[string]any{"targetVersion": curVer})
	if rbRec.Code != 200 || s.store.config().Parallel != 16 || s.store.epoch() <= epochAfterApply {
		t.Fatalf("rollback failed: code=%d parallel=%d epoch=%d", rbRec.Code, s.store.config().Parallel, s.store.epoch())
	}
	if postCommand(s, "clear", nil) != 200 || len(s.store.auditSnapshot()) == 0 {
		t.Fatal("clearing ordinary lookup logs must not erase operation audit log")
	}
}

// Memory Regression: 64 concurrent 128 KiB requests use tiered exact buffers
// rather than allocating 8 x 8 MiB (64 MiB) buffers.
func TestMemoryTieredBuffering(t *testing.T) {
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.routes.dashboard = s.dashboard
	runtime.GC()
	runtime.GC()
	before := readMemoryStats()

	const reqs = 64
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < reqs/8; j++ {
				w := get(s, benchHost)
				if w.Code != 206 || w.Body.Len() != 131072 {
					t.Errorf("unexpected response: code=%d len=%d", w.Code, w.Body.Len())
				}
			}
		}()
	}
	wg.Wait()
	runtime.GC()
	runtime.GC()
	after := readMemoryStats()
	s.pool.mu.Lock()
	spares8M := len(s.pool.spare)
	s.pool.mu.Unlock()
	if spares8M != 0 {
		t.Fatalf("128 KiB requests must not populate 8 MiB buffer pool, got %d spares", spares8M)
	}
	var growth uint64
	if after.HeapAllocBytes > before.HeapAllocBytes {
		growth = after.HeapAllocBytes - before.HeapAllocBytes
	}
	// Previously retained ~64.3 MiB heap in s.pool for 128 KiB transfers; net growth must stay under 8 MiB.
	if growth > 8<<20 {
		t.Fatalf("excessive net heap retention after small transfers: +%d KiB (before=%d KiB after=%d KiB)",
			growth/1024, before.HeapAllocBytes/1024, after.HeapAllocBytes/1024)
	}
	st := s.status()
	if st.Active != 0 || st.Queued != 0 {
		t.Fatalf("leaked active/queued slots: active=%d queued=%d", st.Active, st.Queued)
	}
}
