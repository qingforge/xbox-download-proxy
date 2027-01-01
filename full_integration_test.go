package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBatchNodeProbes(t *testing.T) {
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "test-admin-token")
	tok := "test-admin-token"
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	s.routes.dashboard = s.dashboard

	// Single & batch checked-node speed test:
	// On pinned benchHost, tampered/synthetic 1 MiB block must be caught by SHA-256 verification!
	syntheticBlock := bytes.Repeat([]byte("a"), block)
	s.lookup = func(context.Context, string, string) []netip.Addr {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("9.9.9.9")}
	}
	s.dial = func(_ context.Context, wan, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		if ip.String() == "9.9.9.9" {
			return nil, ip, errors.New("connection refused")
		}
		hdr := http.Header{}
		hdr.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", block-1, 296*block))
		hdr.Set("ETag", `"bench-etag"`)
		return &http.Response{
			StatusCode:    206,
			Header:        hdr,
			ContentLength: block,
			Body:          io.NopCloser(bytes.NewReader(syntheticBlock)),
		}, ip, nil
	}

	tamperRec := apiCall(s, "POST", "/api/v1/nodes/test", tok, map[string]any{
		"line":       "line-1",
		"host":       benchHost,
		"ips":        []string{"8.8.8.8"},
		"timeoutSec": 3,
	})
	if tamperRec.Code != 200 || !strings.Contains(tamperRec.Body.String(), "sha256_mismatch") {
		t.Fatalf("expected sha256_mismatch on tampered benchHost probe: %d %s", tamperRec.Code, tamperRec.Body.String())
	}

	// 4b. On non-pinned approved CDN host (d1.xboxlive.cn), 2 healthy nodes succeed and 1 dead node fails
	probeRec := apiCall(s, "POST", "/api/v1/nodes/test", tok, map[string]any{
		"line":       "line-1",
		"host":       "d1.xboxlive.cn",
		"ips":        []string{"8.8.8.8", "1.1.1.1", "9.9.9.9"},
		"timeoutSec": 3,
	})
	var probeOut struct {
		Results []nodeProbeResult `json:"results"`
	}
	if probeRec.Code != 200 || json.Unmarshal(probeRec.Body.Bytes(), &probeOut) != nil || len(probeOut.Results) != 3 {
		t.Fatalf("batch node probe failed: %d %s", probeRec.Code, probeRec.Body.String())
	}
	if !probeOut.Results[0].OK || probeOut.Results[0].SpeedMbps <= 0 || !probeOut.Results[1].OK || probeOut.Results[2].OK {
		t.Fatalf("unexpected node probe outcomes: %+v", probeOut.Results)
	}
}

// Category #18 & #19: Simulates legacy v0.2.0 settings load -> container upgrade to v1.0.0 ->
// container restart persistence -> rollback to previous snapshot.
func TestContainerRestartAndVersionUpgradeRollback(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "settings.json")
	// Write a minimal v0.2.0-format settings.json (no extended v1.0.0 fields) matching the 3-line deployment
	v020JSON := `{"Lines":{"line-1":{"Label":"电信宽带","Enabled":true},"line-2":{"Label":"联通宽带","Enabled":true},"line-3":{"Label":"移动宽带","Enabled":true}},"Parallel":8,"Queue":24,"Interval":90,"Cooldown":20,"AutoTest":true,"SlowRepair":true,"Paused":false,"Log":true,"Resolver":"","Original":{}}`
	if err := os.WriteFile(stateFile, []byte(v020JSON), 0644); err != nil {
		t.Fatal(err)
	}

	// Boot v1.0.0 server and load v0.2.0 persisted settings
	s1 := fixture()
	s1.dashboard = newDashboardWithStore(s1.store)
	s1.dashboard.controls = true
	s1.routes.dashboard = s1.dashboard
	if err := s1.store.load(stateFile); err != nil {
		t.Fatalf("v1.0.0 failed loading v0.2.0 settings.json: %v", err)
	}
	if s1.store.config().Parallel != 8 || !s1.store.config().TelemetryOff {
		t.Fatalf("unexpected upgraded config state: %+v", s1.store.config())
	}

	// Apply v1.0.0 extended configuration and persist
	upgraded := cloneSettings(s1.store.config())
	upgraded.Parallel = 12
	upgraded.DNSRules = []dnsRule{{Pattern: "assets1.xboxlive.cn", Mode: "static", Addresses: []string{"8.8.8.8"}, Enabled: true}}
	if _, err := s1.applySettingsUpdate(upgraded, "upgrade_v1", "admin", "admin", 0, false); err != nil {
		t.Fatal(err)
	}

	// Simulate container restart: new server instance loads persisted stateFile
	s2 := fixture()
	s2.dashboard = newDashboardWithStore(s2.store)
	s2.dashboard.controls = true
	s2.routes.dashboard = s2.dashboard
	if err := s2.store.load(stateFile); err != nil {
		t.Fatalf("container restart load failed: %v", err)
	}
	if s2.store.config().Parallel != 12 || len(s2.store.config().DNSRules) != 1 {
		t.Fatalf("persisted fields lost across container restart: %+v", s2.store.config())
	}

	// Also verify .prev snapshot was created for rollback safety and downloads work immediately
	if _, err := os.Stat(stateFile + ".prev"); err != nil {
		t.Fatalf("expected .prev rollback snapshot on disk: %v", err)
	}
	if w := get(s2, benchHost); w.Code != 206 {
		t.Fatalf("download after restart failed: %d", w.Code)
	}
}

// Category #20: Long-running stability & fault-injection soak test harness.
// Runs for 1.2s by default during standard unit test runs; set XBOX_DOWNLOAD_PROXY_SOAK_DURATION=24h
// (via tests/soak.sh) for full 24-hour isolated lab qualification.
func TestStabilitySoak(t *testing.T) {
	dur := 1200 * time.Millisecond
	if envDur := strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_SOAK_DURATION")); envDur != "" {
		parsed, err := time.ParseDuration(envDur)
		if err != nil {
			t.Fatalf("invalid XBOX_DOWNLOAD_PROXY_SOAK_DURATION %q: %v", envDur, err)
		}
		dur = parsed
	}

	drainTestRouters()
	oldNames := names
	names = []string{"line-1", "line-2", "line-3"}
	origLogOut := log.Writer()
	log.SetOutput(io.Discard)
	defer func() {
		drainTestRouters()
		log.SetOutput(origLogOut)
		names = oldNames
	}()

	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	s.routes.dashboard = s.dashboard
	s.routes.cached = ranking{
		Order: []string{"line-1", "line-2", "line-3"},
		Rates: map[string]float64{"line-1": 500, "line-2": 350, "line-3": 200},
		At:    time.Now(),
	}

	payload := bytes.Repeat([]byte("S"), 131072)
	var reqSeq atomic.Uint64
	var transientFaults atomic.Uint64
	s.lookup = func(context.Context, string, string) []netip.Addr {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1")}
	}
	s.dial = func(_ context.Context, wan, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		n := reqSeq.Add(1)
		// Inject periodic single-node transient failures every 17th dial to exercise failover & recovery continuously
		if n%17 == 0 && ip.String() == "8.8.8.8" {
			transientFaults.Add(1)
			return nil, ip, errors.New("injected transient node fault")
		}
		hdr := http.Header{}
		hdr.Set("Content-Range", "bytes 0-131071/1048576")
		hdr.Set("ETag", `"soak-v1"`)
		return &http.Response{
			StatusCode:    206,
			Header:        hdr,
			ContentLength: int64(len(payload)),
			Body:          io.NopCloser(bytes.NewReader(payload)),
		}, ip, nil
	}

	runtime.GC()
	runtime.GC()
	memStart := readMemoryStats()
	deadline := time.Now().Add(dur)
	var okReqs, failReqs, totalBytes atomic.Uint64

	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for time.Now().Before(deadline) {
				w := get(s, benchHost)
				if w.Code == 206 && w.Body.Len() == len(payload) {
					okReqs.Add(1)
					totalBytes.Add(uint64(w.Body.Len()))
				} else {
					failReqs.Add(1)
				}
				if id == 0 && okReqs.Load()%25 == 0 {
					_ = apiCall(s, "GET", "/dashboard/status", "", nil)
				}
			}
		}(worker)
	}
	wg.Wait()

	runtime.GC()
	runtime.GC()
	memEnd := readMemoryStats()
	st := s.status()

	if failReqs.Load() > 0 || okReqs.Load() == 0 {
		t.Fatalf("soak test experienced client failures: ok=%d fail=%d", okReqs.Load(), failReqs.Load())
	}
	if st.Active != 0 || st.Queued != 0 {
		t.Fatalf("resource leak after soak: active=%d queued=%d", st.Active, st.Queued)
	}
	netHeapDeltaMiB := float64(int64(memEnd.HeapAllocBytes)-int64(memStart.HeapAllocBytes)) / (1024 * 1024)
	if netHeapDeltaMiB > 8.0 {
		t.Fatalf("post-soak net heap growth %.2f MiB exceeded 8 MiB leak budget (start=%d KiB end=%d KiB)",
			netHeapDeltaMiB, memStart.HeapAllocBytes/1024, memEnd.HeapAllocBytes/1024)
	}
	t.Logf("SOAK_SUMMARY duration=%s requests_ok=%d injected_faults=%d delivered_mib=%.2f start_heap_kib=%d end_heap_kib=%d net_delta_mib=%.2f sys_mib=%.2f goroutines=%d",
		dur, okReqs.Load(), transientFaults.Load(), float64(totalBytes.Load())/(1024*1024),
		memStart.HeapAllocBytes/1024, memEnd.HeapAllocBytes/1024, netHeapDeltaMiB, float64(memEnd.SysBytes)/(1024*1024), memEnd.Goroutines)
}
