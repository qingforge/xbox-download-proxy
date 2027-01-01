package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

func postCommand(s *server, cmd string, mod func(*http.Request)) int {
	r := httptest.NewRequest("POST", "/dashboard/control", nil)
	r.Host = listener
	r.RemoteAddr = clientIP + ":1337"
	r.Header.Set("Origin", "http://"+listener)
	r.Header.Set("X-Dashboard-Action", "1")
	r.Header.Set("X-Dashboard-Command", cmd)
	if tok := strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN")); tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code
}
func TestDashboardControl(t *testing.T) {
	s := fixture()
	if postCommand(s, "line-2", nil) < 400 {
		t.Fatal("disabled")
	}
	s.dashboard = newDashboard()
	if postCommand(s, "line-2", nil) != 403 {
		t.Fatal("read only")
	}
	s.dashboard.controls = true
	if postCommand(s, "line-2", nil) != 403 {
		t.Fatal("fail-closed viewer role when no token configured")
	}
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "test-admin-token")
	for i, mod := range []func(*http.Request){
		func(r *http.Request) { r.Method = "GET" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.21:1337" },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.Header.Set("Origin", "http://example.org") },
		func(r *http.Request) { r.Header.Del("X-Dashboard-Action") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		func(r *http.Request) { r.URL.Scheme = "http"; r.URL.Host = listener },
		func(r *http.Request) { r.ContentLength = 2 },
		func(r *http.Request) { r.Host = "example.org:18080"; r.Header.Set("Origin", "http://"+r.Host) },
	} {
		if postCommand(s, "line-2", mod) < 400 || s.routes.preferred != "" {
			t.Fatal(i)
		}
	}
	if postCommand(s, "resolve", func(r *http.Request) { r.Header.Set("X-Dashboard-Domain", "other.example") }) != 400 || postCommand(s, "line-17", nil) != 400 {
		t.Fatal("allow list")
	}
	if postCommand(s, "line-2", nil) != 202 || s.status().Primary != "line-2" {
		t.Fatal("select")
	}
	chosen := func() string { return get(s, benchHost).Header().Get("Xbox-Download-Proxy-Connection") }
	if chosen() != "line-2" {
		t.Fatal("preference ignored")
	}
	s.routes.fail("line-2")
	if postCommand(s, "line-2", nil) != 409 || chosen() != "line-1" || s.status().Primary != "line-1" {
		t.Fatal("fallback")
	}
	s.routes.cool["line-2"] = time.Now().Add(-time.Second)
	if chosen() != "line-2" || postCommand(s, "auto", nil) != 202 || chosen() != "line-1" {
		t.Fatal("restore")
	}
}
func TestManualProbe(t *testing.T) {
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "test-admin-token")
	s := fixture()
	s.dashboard = newDashboard()
	s.dashboard.controls = true
	s.routes.dashboard = s.dashboard
	wait := make(chan struct{})
	s.routes.probe = func(ctx context.Context) []sel.Candidate {
		<-wait
		logLookup(ctx, time.Now(), "line-1", benchHost, "ns", []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil)
		return nil
	}
	if postCommand(s, "test", nil) != 202 || !s.status().Measuring || postCommand(s, "test", nil) != 429 {
		t.Fatal("single flight")
	}
	s.routes.mu.Lock()
	done := s.routes.scan
	s.routes.mu.Unlock()
	close(wait)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stuck")
	}
	v := s.status()
	if v.Measuring || v.Generation != 1 || len(v.Records) != 1 || v.Records[0].Purpose != "test" || postCommand(s, "test", nil) != 429 {
		t.Fatal("probe result")
	}
}
func TestBoundedHistory(t *testing.T) {
	d := newDashboard()
	ctx := d.tracing(context.Background(), "download")
	for i := 0; i < 117; i++ {
		logLookup(ctx, time.Now(), "line-1", benchHost, "ns", nil, context.DeadlineExceeded)
	}
	logLookup(ctx, time.Now(), "line-2", benchHost, "ns", []netip.Addr{netip.MustParseAddr("192.168.1.1"), netip.MustParseAddr("8.8.4.4")}, nil)
	records := d.history.snapshot()
	if len(records) != 100 || len(records[0].Addresses) != 1 || records[0].Addresses[0] != "8.8.4.4" || records[1].Result != "error" {
		t.Fatal("log bounds or filtering")
	}
}
