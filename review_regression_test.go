package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const reviewAdminToken = "review-admin-token-2026"

func setupReviewControlServer(t *testing.T) *server {
	t.Helper()
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", reviewAdminToken)
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	s.routes.dashboard = s.dashboard
	return s
}

// 1. TestReviewPlatform (P0-01):
// a) When xbox-global is set to "direct" with PreferredLine "line-2" and xbox-cn is disabled,
// explicit proxy MUST NOT swap to assets1.xboxlive.cn, MUST NOT dial upstream CN, and MUST NOT produce 206 proxy delivery.
// b) When xbox-global is switched to "proxy" with PreferredLine "line-2" and xbox-cn remains disabled,
// it MUST proxy to original assets1.xboxlive.com (respecting disabled xbox-cn) over preferred line-2.
func TestReviewPlatform(t *testing.T) {
	s := setupReviewControlServer(t)
	var dialedHosts []string
	origOpen := s.open
	s.open = func(ctx context.Context, wan, host, method, uri string, h http.Header) (*http.Response, netip.Addr, error) {
		dialedHosts = append(dialedHosts, host)
		return origOpen(ctx, wan, host, method, uri, h)
	}

	c := cloneSettings(s.store.config())
	c.AutoTest = false
	c.Platforms = map[string]platformPolicy{
		"xbox-global": {Enabled: true, Action: "direct", PreferredLine: "line-2"},
		"xbox-cn":     {Enabled: false},
	}
	if _, e := s.applySettingsUpdate(c, "test", "test", "admin", 0, false); e != nil {
		t.Fatal(e)
	}
	s.routes.cached = ranking{At: time.Now(), Order: names}
	wDirect := get(s, "assets1.xboxlive.com")
	if wDirect.Code == 206 || wDirect.Code == 200 {
		t.Fatalf("direct platform policy must not produce proxy delivery, got status=%d host=%s line=%s",
			wDirect.Code, wDirect.Header().Get("Xbox-Download-Proxy-Host"), wDirect.Header().Get("Xbox-Download-Proxy-Connection"))
	}
	if len(dialedHosts) != 0 {
		t.Fatalf("direct platform policy must not dial upstream, dialed=%v", dialedHosts)
	}
	if wDirect.Header().Get("Xbox-Download-Proxy-Action") != "direct" || wDirect.Header().Get("Xbox-Download-Proxy-Bypass-Hint") == "" {
		t.Fatalf("direct response must explain action and client bypass hint, headers=%v", wDirect.Header())
	}

	// Now switch action to "proxy" while keeping xbox-cn disabled and PreferredLine = "line-2"
	c2 := cloneSettings(s.store.config())
	c2.Platforms["xbox-global"] = platformPolicy{Enabled: true, Action: "proxy", PreferredLine: "line-2"}
	if _, e := s.applySettingsUpdate(c2, "test_proxy", "test", "admin", 0, false); e != nil {
		t.Fatal(e)
	}
	wProxy := get(s, "assets1.xboxlive.com")
	if wProxy.Code != 206 {
		t.Fatalf("expected 206 when action=proxy, got %d", wProxy.Code)
	}
	if gotHost := wProxy.Header().Get("Xbox-Download-Proxy-Host"); gotHost != "assets1.xboxlive.com" {
		t.Fatalf("disabled xbox-cn must never be selected as mapped target, got host=%s", gotHost)
	}
	if gotLine := wProxy.Header().Get("Xbox-Download-Proxy-Connection"); gotLine != "line-2" {
		t.Fatalf("original platform preferred line-2 lost, got line=%s", gotLine)
	}
}

// 3. TestReviewTasks (P1-02):
// Upstream 304, 412, and 416 responses MUST be recorded with their real HTTP status code, never 503 failed.
func TestReviewTasks(t *testing.T) {
	for _, code := range []int{304, 412, 416} {
		s := fixture()
		o := s.open
		s.open = func(ctx context.Context, wan, host, method, uri string, h http.Header) (*http.Response, netip.Addr, error) {
			r, a, e := o(ctx, wan, host, method, uri, h)
			r.StatusCode = code
			return r, a, e
		}
		w := get(s, benchHost)
		if w.Code != code {
			t.Fatalf("expected client status %d, got %d", code, w.Code)
		}
		_, rec := downloads.snapshot()
		if len(rec) == 0 || rec[0].StatusCode != code || rec[0].State == "failed" {
			t.Fatalf("task log recorded wrong status/state for HTTP %d: %+v", code, rec[0])
		}
	}
}

// 4. TestReviewStore (P0-02):
// - Boot with current=4, .prev=3 -> rollback(0) MUST yield 3 (never default 16).
// - Corrupt primary + valid .prev=3 -> recovers 3; subsequent save(5) MUST keep .prev valid JSON (=3).
// - Equal-count DNS rule address edit MUST produce a non-empty diff preview.
func TestReviewStore(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg")
	c := defaults()
	write := func(path string, n int) {
		c.Parallel = n
		b, _ := json.Marshal(c)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(p, 4)
	write(p+".prev", 3)
	st := newConfigStore()
	if err := st.load(p); err != nil {
		t.Fatal(err)
	}
	r, _, e := st.rollback(0, "test", "admin")
	if e != nil {
		t.Fatal(e)
	}
	if r.Settings.Parallel != 3 {
		t.Fatalf("boot=4 prev=3 rollback expected 3, got %d", r.Settings.Parallel)
	}

	write(p+".prev", 3)
	if err := os.WriteFile(p, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	st = newConfigStore()
	if err := st.load(p); err != nil {
		t.Fatal(err)
	}
	c = cloneSettings(st.config())
	if c.Parallel != 3 {
		t.Fatalf("expected recovered Parallel=3, got %d", c.Parallel)
	}
	c.Parallel = 5
	if _, _, e = st.update(c, "save", "test", "admin", 0, false); e != nil {
		t.Fatal(e)
	}
	b, err := os.ReadFile(p + ".prev")
	if err != nil || !json.Valid(b) {
		t.Fatalf("backup .prev corrupted after save following recovery: err=%v raw=%q", err, string(b))
	}
	prevDecoded, err := decodeSettingsBytes(b)
	if err != nil || prevDecoded.Parallel != 3 {
		t.Fatalf("expected .prev after saving 5 to decode as Parallel=3, got %+v err=%v", prevDecoded, err)
	}

	a := defaults()
	a.DNSRules = []dnsRule{{Pattern: "test.invalid", Mode: "static", Addresses: []string{"192.0.2.1"}, Enabled: true}}
	d := cloneSettings(a)
	d.DNSRules[0].Addresses = []string{"192.0.2.2"}
	diffs := diffSettings(a, d)
	if len(diffs) == 0 {
		t.Fatal("equal-count DNS rule address replacement must produce non-empty diff preview")
	}
}

// 5. TestReviewPauseDrain (#02 positive regression)
func TestReviewPauseDrain(t *testing.T) {
	s := fixture()
	o := s.open
	started := make(chan struct{})
	resume := make(chan struct{})
	done := make(chan int, 1)
	s.open = func(ctx context.Context, wan, host, method, uri string, h http.Header) (*http.Response, netip.Addr, error) {
		close(started)
		<-resume
		return o(ctx, wan, host, method, uri, h)
	}
	go func() { done <- get(s, benchHost).Code }()
	<-started
	cfg := cloneSettings(s.activeStore().config())
	cfg.Paused = true
	if _, e := s.applySettingsUpdate(cfg, "save", "test", "admin", 0, false); e != nil {
		t.Fatal(e)
	}
	if w := get(s, benchHost); w.Code != 503 {
		t.Fatal(w.Code)
	}
	close(resume)
	if c := <-done; c != 206 {
		t.Fatal(c)
	}
	cfg = cloneSettings(s.activeStore().config())
	cfg.Paused = false
	if _, e := s.applySettingsUpdate(cfg, "save", "test", "admin", 0, false); e != nil {
		t.Fatal(e)
	}
	s.open = o
	if w := get(s, benchHost); w.Code != 206 {
		t.Fatal(w.Code)
	}
}

// 6. TestReviewExpire (#37 positive regression)
func TestReviewExpire(t *testing.T) {
	s := fixture()
	s.routes.preferred = "line-2"
	s.routes.preferredUntil = time.Now().Add(time.Minute)
	if got := get(s, benchHost).Header().Get("Xbox-Download-Proxy-Connection"); got != "line-2" {
		t.Fatal(got)
	}
	s.routes.preferredUntil = time.Now().Add(-time.Minute)
	if got := get(s, benchHost).Header().Get("Xbox-Download-Proxy-Connection"); got != "line-1" || s.routes.preferred != "" {
		t.Fatal(got)
	}
}

// 7. TestReviewAuthority (#23 positive regression)
func TestReviewAuthority(t *testing.T) {
	for _, k := range []string{"", "If-Range", "If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
		r := httptest.NewRequest("GET", "http://assets1.xboxlive.com/file", nil)
		if k == "" {
			r.URL.RawQuery = "sample=1"
		} else {
			r.Header.Set(k, "test")
		}
		if h := target(r); h != "assets1.xboxlive.com" {
			t.Fatal(k, h)
		}
	}
}

// 8. TestReviewSuffix (#45 positive regression)
func TestReviewSuffix(t *testing.T) {
	rules := []dnsRule{{Pattern: "*.example.invalid", Enabled: true}, {Pattern: "a.example.invalid", Enabled: true}}
	for host, n := range map[string]int{"example.invalid": -1, "a.example.invalid": 1, "nest.b.example.invalid": 0, "badexample.invalid": -1, "b.example.invalid.net": -1} {
		actual, ok := findBestDNSRule(rules, host)
		if ok != (n >= 0) || ok && actual.Pattern != rules[n].Pattern {
			t.Fatal(host)
		}
	}
}

// 9. TestReviewLargeImport (P0-02):
// Legal 500 DNS rules (77,320 bytes) and 512 rules MUST save AND reload cleanly on restart,
// while 513 rules (or oversized payloads) MUST be rejected before writing without corrupting persisted config.
func TestReviewLargeImport(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	s := setupReviewControlServer(t)
	if err := s.store.load(p); err != nil {
		t.Fatal(err)
	}
	makeRules := func(n int) []dnsRule {
		out := make([]dnsRule, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, dnsRule{
				Pattern:   time.Unix(int64(i), 0).UTC().Format("150405") + "-" + string(rune('a'+(i%26))) + ".download.example.invalid",
				Mode:      "static",
				Addresses: []string{"192.0.2.50", "192.0.2.51"},
				Enabled:   true,
				Note:      "example static routing rule",
			})
		}
		return out
	}

	applyRules := func(n int) int {
		cfg := cloneSettings(s.store.config())
		cfg.DNSRules = makeRules(n)
		return apiCall(s, "POST", "/api/v1/config/apply", reviewAdminToken, map[string]any{
			"expectedVersion": s.store.version(),
			"settings":        cfg,
		}).Code
	}

	// 500 rules: must save and reload cleanly
	if code := applyRules(500); code != 200 {
		t.Fatalf("500 rules save failed: %d", code)
	}
	reloaded := newConfigStore()
	if err := reloaded.load(p); err != nil || len(reloaded.config().DNSRules) != 500 {
		t.Fatalf("restart after 500-rule save failed: err=%v count=%d", err, len(reloaded.config().DNSRules))
	}

	// 512 rules (exact boundary): must save and reload cleanly
	if code := applyRules(512); code != 200 {
		t.Fatalf("512 rules save failed: %d", code)
	}
	reloaded512 := newConfigStore()
	if err := reloaded512.load(p); err != nil || len(reloaded512.config().DNSRules) != 512 {
		t.Fatalf("restart after 512-rule save failed: err=%v", err)
	}

	// 513 rules (over limit): must be rejected with 400 and leave 512 rules intact on disk
	if code := applyRules(513); code != 400 {
		t.Fatalf("expected 400 for 513 rules, got %d", code)
	}
	still512 := newConfigStore()
	if err := still512.load(p); err != nil || len(still512.config().DNSRules) != 512 {
		t.Fatalf("failed import altered persisted state: err=%v count=%d", err, len(still512.config().DNSRules))
	}
}
