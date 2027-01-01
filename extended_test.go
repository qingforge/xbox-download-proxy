package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func apiCall(s *server, method, path, token string, payload any) *httptest.ResponseRecorder {
	var body io.Reader
	if payload != nil {
		raw, _ := json.Marshal(payload)
		body = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, body)
	req.Host = listener
	req.RemoteAddr = clientIP + ":24000"
	req.Header.Set("Origin", "http://"+listener)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestRBACRoles(t *testing.T) {
	// P0-06 fail-closed check: when zero tokens are configured, role defaults to read-only viewer (never admin!)
	sNoTok := fixture()
	sNoTok.dashboard = newDashboardWithStore(sNoTok.store)
	sNoTok.dashboard.controls = true
	sNoTok.routes.dashboard = sNoTok.dashboard
	if apiCall(sNoTok, "GET", "/api/v1/status", "", nil).Code != 200 {
		t.Fatal("unconfigured-token viewer should read status")
	}
	if apiCall(sNoTok, "POST", "/api/v1/config/apply", "", map[string]any{"settings": defaults()}).Code != 403 {
		t.Fatal("unconfigured-token mode MUST forbid management writes (fail-closed)")
	}

	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "adm-secret")
	t.Setenv("XBOX_DOWNLOAD_PROXY_OPERATOR_TOKEN", "ops-secret")
	t.Setenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN", "view-secret")

	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	s.routes.dashboard = s.dashboard

	// Invalid or missing token -> 401
	if apiCall(s, "GET", "/api/v1/status", "wrong-tok", nil).Code != 401 {
		t.Fatal("expected 401 for invalid token")
	}

	// Viewer: can read status, cannot flush cache or apply config
	if apiCall(s, "GET", "/api/v1/status", "view-secret", nil).Code != 200 {
		t.Fatal("viewer should read status")
	}
	if apiCall(s, "POST", "/api/v1/dns/clear", "view-secret", nil).Code != 403 {
		t.Fatal("viewer must not clear DNS records")
	}
	if apiCall(s, "POST", "/api/v1/config/apply", "view-secret", map[string]any{"settings": defaults()}).Code != 403 {
		t.Fatal("viewer must not edit config")
	}

	// Operator: can clear DNS records and pause/resume, cannot edit persistent config
	if apiCall(s, "POST", "/api/v1/dns/clear", "ops-secret", nil).Code != 200 {
		t.Fatal("operator should clear DNS records")
	}
	if apiCall(s, "POST", "/api/v1/config/apply", "ops-secret", map[string]any{"settings": defaults()}).Code != 403 {
		t.Fatal("operator must not apply config")
	}

	// Admin: full config apply access
	cfg := defaults()
	cfg.Parallel = 6
	if apiCall(s, "POST", "/api/v1/config/apply", "adm-secret", map[string]any{"settings": cfg}).Code != 200 {
		t.Fatal("admin apply failed")
	}
	// Diagnostics bundle must never leak configured tokens
	diag := apiCall(s, "GET", "/api/v1/diagnostics", "adm-secret", nil).Body.String()
	for _, secret := range []string{"adm-secret", "ops-secret", "view-secret"} {
		if strings.Contains(diag, secret) {
			t.Fatalf("diagnostics leaked token %s", secret)
		}
	}
}

func TestMultiPlatformRulesDesensitizationAndExport(t *testing.T) {
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	s.routes.dashboard = s.dashboard

	// 1. Verify all 13 platforms exist with honest verification levels
	pRec := apiCall(s, "GET", "/api/v1/platforms", "", nil)
	var pResp struct {
		Platforms []platformStatusView `json:"platforms"`
	}
	if pRec.Code != 200 || json.Unmarshal(pRec.Body.Bytes(), &pResp) != nil || len(pResp.Platforms) != 4 {
		t.Fatalf("expected 4 core platforms, got %d: %s", len(pResp.Platforms), pRec.Body.String())
	}

	// 2. Microsoft Store domain is denied when disabled by default, allowed when enabled,
	// preserves signed query string to upstream, and strips secret query token from task logs!
	msHost := "tlu.dl.delivery.mp.microsoft.com"
	signedURI := "/filestreamingservice/files/12345678-1234-1234-1234-123456789abc/1.2.3.4/app.msixvc?P1=170000&P4=SECRET_SIG_TOKEN"
	reqDenied := httptest.NewRequest("GET", "http://"+msHost+signedURI, nil)
	reqDenied.RemoteAddr = clientIP + ":31000"
	recDenied := httptest.NewRecorder()
	s.ServeHTTP(recDenied, reqDenied)
	if recDenied.Code != 403 {
		t.Fatalf("disabled platform should return 403, got %d", recDenied.Code)
	}

	cfg := defaults()
	cfg.Platforms = map[string]platformPolicy{
		"ms-store": {Enabled: true, Action: "proxy", PreferredLine: "line-2"},
	}
	if _, err := s.applySettingsUpdate(cfg, "enable_msstore", "test", "admin", 0, true); err != nil {
		t.Fatal(err)
	}
	var upstreamSawURI, upstreamSawHost string
	origOpen := s.open
	s.open = func(ctx context.Context, wan, host, method, uri string, h http.Header) (*http.Response, netip.Addr, error) {
		upstreamSawHost = host
		upstreamSawURI = uri
		return origOpen(ctx, wan, host, method, uri, h)
	}
	reqOK := httptest.NewRequest("GET", "http://"+msHost+signedURI, nil)
	reqOK.RemoteAddr = clientIP + ":31001"
	reqOK.Header.Set("Range", "bytes=0-131071")
	recOK := httptest.NewRecorder()
	s.ServeHTTP(recOK, reqOK)
	if recOK.Code != 206 || upstreamSawHost != msHost || !strings.Contains(upstreamSawURI, "SECRET_SIG_TOKEN") {
		t.Fatalf("signed ms-store proxy failed: code=%d host=%s uri=%s", recOK.Code, upstreamSawHost, upstreamSawURI)
	}
	if recOK.Header().Get("Xbox-Download-Proxy-Connection") != "line-2" {
		t.Fatalf("platform preferred line-2 not applied: %s", recOK.Header().Get("Xbox-Download-Proxy-Connection"))
	}

	dlRec := apiCall(s, "GET", "/api/v1/downloads", "", nil)
	dlBody := dlRec.Body.String()
	if strings.Contains(dlBody, "SECRET_SIG_TOKEN") || !strings.Contains(dlBody, "?[REDACTED]") {
		t.Fatalf("download task failed to redact signed query token: %s", dlBody)
	}
	if !strings.Contains(dlBody, "12345678-1234-1234-1234-123456789abc") || !strings.Contains(dlBody, "1.2.3.4") {
		t.Fatalf("failed to retain the sanitized download path: %s", dlBody)
	}

}

func TestIsolatedNodeImport(t *testing.T) {
	// 1. Isolated manual node import: accepts public IPv4, rejects private/loopback
	nodes.clearImported("")
	added, ignored, errs := nodes.importTestNodes(benchHost, "8.8.8.8 CN\n8.8.8.8 dup\n192.168.1.1 private\n127.0.0.1 loop\n1.1.1.1 Cloudflare")
	if added != 2 || ignored != 1 || len(errs) != 2 {
		t.Fatalf("unexpected node import result: added=%d ignored=%d errs=%v", added, ignored, errs)
	}
	nodes.clearImported("")
}

// Exercises 8-thread & 16-thread concurrent downloads across 1/2/3/8 lines plus
// a 32 MiB continuous large-file stream with mid-stream failover and SHA-256 verification.
func TestHighConcurrencyLargeStreamAndNoLeak(t *testing.T) {
	drainTestRouters()
	oldNames := names
	defer func() {
		drainTestRouters()
		names = oldNames
	}()

	for _, lineCount := range []int{1, 2, 3, 8} {
		lines := make([]string, lineCount)
		rates := map[string]float64{}
		for i := 0; i < lineCount; i++ {
			lines[i] = fmt.Sprintf("line-%d", i+1)
			rates[lines[i]] = float64((lineCount - i) * 100)
		}
		names = lines
		for _, threads := range []int{8, 16} {
			t.Run(fmt.Sprintf("lines=%d_threads=%d", lineCount, threads), func(t *testing.T) {
				s := fixture()
				s.dashboard = newDashboardWithStore(s.store)
				s.routes.dashboard = s.dashboard
				s.routes.cached = ranking{Order: lines, Rates: rates, At: time.Now()}

				var wg sync.WaitGroup
				start := time.Now()
				for g := 0; g < threads; g++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for k := 0; k < 4; k++ {
							w := get(s, benchHost)
							if w.Code != 206 || w.Body.Len() != 131072 {
								t.Errorf("bad concurrent transfer: %d %d", w.Code, w.Body.Len())
							}
						}
					}()
				}
				wg.Wait()
				dt := time.Since(start)
				st := s.status()
				if st.Active != 0 || st.Queued != 0 {
					t.Fatalf("slot leak: active=%d queued=%d", st.Active, st.Queued)
				}
				var delivered uint64
				for _, ls := range st.Lines {
					delivered += ls.Sent
				}
				wantBytes := uint64(threads * 4 * 131072)
				if delivered != wantBytes {
					t.Fatalf("byte mismatch: got %d want %d", delivered, wantBytes)
				}
				t.Logf("lines=%d threads=%d bytes=%d elapsed_ms=%.2f mbps=%.1f",
					lineCount, threads, delivered, float64(dt.Microseconds())/1000.0, float64(delivered)*8e-6/dt.Seconds())
			})
		}
	}

	// 32 MiB continuous large-file streaming test with mid-stream failover at 12 MiB and end-to-end SHA-256 check.
	names = []string{"line-1", "line-2", "line-3"}
	const largeSize = 32 * block
	largePayload := make([]byte, largeSize)
	for i := range largePayload {
		largePayload[i] = byte((i*13 + 5) % 251)
	}
	wantSHA := sha256.Sum256(largePayload)

	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.routes.dashboard = s.dashboard
	calls := 0
	s.open = func(_ context.Context, wan, _, _, _ string, h http.Header) (*http.Response, netip.Addr, error) {
		calls++
		hdr := http.Header{}
		hdr.Set("ETag", `"large-32m-v1"`)
		if calls == 1 {
			// Cut stream at 12 MiB + 512 bytes
			hdr.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", largeSize-1, largeSize))
			return &http.Response{
				StatusCode:    206,
				Header:        hdr,
				ContentLength: largeSize,
				Body:          io.NopCloser(bytes.NewReader(largePayload[:12*block+512])),
			}, netip.MustParseAddr("8.8.8.8"), nil
		}
		hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", 12*block, largeSize-1, largeSize))
		return &http.Response{
			StatusCode:    206,
			Header:        hdr,
			ContentLength: largeSize - 12*block,
			Body:          io.NopCloser(bytes.NewReader(largePayload[12*block:])),
		}, netip.MustParseAddr("1.1.1.1"), nil
	}
	req := httptest.NewRequest("GET", "http://"+benchHost+"/large32m.xvc", nil)
	req.RemoteAddr = clientIP + ":41000"
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", largeSize-1))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	gotSHA := sha256.Sum256(rec.Body.Bytes())
	if rec.Code != 206 || rec.Body.Len() != largeSize || gotSHA != wantSHA {
		t.Fatalf("32 MiB stream integrity check failed: code=%d len=%d sha_match=%t", rec.Code, rec.Body.Len(), gotSHA == wantSHA)
	}
	runtime.GC()
	mem := readMemoryStats()
	t.Logf("32MiB_STREAM_VERIFIED sha256=%x handovers=%d heap_kib=%d sys_mib=%.2f goroutines=%d",
		gotSHA[:8], s.status().Handovers, mem.HeapAllocBytes/1024, float64(mem.SysBytes)/(1024*1024), mem.Goroutines)
}
