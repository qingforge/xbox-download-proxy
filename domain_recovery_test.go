package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func domainGet(s *server, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://"+benchHost+path, nil)
	r.RemoteAddr = clientIP + ":54321"
	r.Header.Set("Range", "bytes=0-131071")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func domainBurst(t *testing.T, s *server, n int, prefix string) {
	t.Helper()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			w := domainGet(s, fmt.Sprintf("/%s/%d", prefix, i))
			if w.Code != 206 || w.Header().Get("Content-Range") != "bytes 0-131071/309714493" || !bytes.Equal(w.Body.Bytes(), bytes.Repeat([]byte{'i'}, 131072)) {
				t.Errorf("worker %d: status=%d size=%d attempts=%s", i, w.Code, w.Body.Len(), w.Header().Get("Xbox-Download-Proxy-Attempts"))
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if st := s.status(); st.Active != 0 || st.Queued != 0 {
		t.Fatalf("leaked slots: active=%d queued=%d", st.Active, st.Queued)
	}
}

// A single truncated object used to quarantine every line for the whole host.
func TestShortReadDomainIsolation(t *testing.T) {
	for _, n := range []int{8, 16} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := fixture()
			orig := s.open
			var calls atomic.Int32
			s.open = func(ctx context.Context, w, h, m, u string, hdr http.Header) (*http.Response, netip.Addr, error) {
				calls.Add(1)
				r, ip, e := orig(ctx, w, h, m, u, hdr)
				if u == "/bad" || (u == "/retry" && w == "line-1") {
					r.Body = io.NopCloser(bytes.NewReader([]byte("partial")))
				}
				return r, ip, e
			}
			bad := domainGet(s, "/bad")
			if bad.Code != 503 || calls.Load() != 3 || bad.Header().Get("Content-Range") != "" || bytes.Contains(bad.Body.Bytes(), []byte("partial")) {
				t.Fatalf("bad block leaked or retries unbounded: %d after %d calls", bad.Code, calls.Load())
			}
			domainBurst(t, s, n, "other")
			if calls.Load() != int32(n+3) {
				t.Fatalf("healthy files: want %d upstream requests, got %d", n, calls.Load()-3)
			}
			for _, l := range s.status().Lines {
				if l.NodeFaults != 1 || l.DomainFaults != 0 || l.DomainCooldowns != 0 || l.LineFaults != 0 {
					t.Errorf("wrong fault scope: %+v", l)
				}
			}
			retry := domainGet(s, "/retry")
			if retry.Code != 206 || retry.Header().Get("Xbox-Download-Proxy-Attempts") != "line-1-short,line-3-ok" || retry.Body.Len() != 131072 {
				t.Fatalf("retry: status=%d headers=%v", retry.Code, retry.Header())
			}
		})
	}
}

// While real connection failures are cooling, no request may bypass the
// hold-down. At expiry, one request per WAN can establish recovery. Block
// all three trials to ensure that followers actually contend, then only
// release the lowest-ranked WAN. Its success must wake all eligible work.
func TestDomainCooldownRecovery(t *testing.T) {
	for _, n := range []int{8, 16} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := fixture()
			now := time.Now()
			s.routes.nowFn = func() time.Time { return now }
			var calls atomic.Int32
			orig := s.open
			s.open = func(context.Context, string, string, string, string, http.Header) (*http.Response, netip.Addr, error) {
				calls.Add(1)
				return nil, netip.Addr{}, errors.New("offline")
			}
			if w := get(s, benchHost); w.Code != 503 || calls.Load() != 3 {
				t.Fatalf("did not try all lines: %d / %d", w.Code, calls.Load())
			}
			now = now.Add(time.Duration(s.routes.currentConfig().Cooldown)*time.Second - time.Millisecond)
			for range n {
				if w := get(s, benchHost); w.Code != 503 || calls.Load() != 3 {
					t.Fatalf("cooldown bypassed: %d / %d", w.Code, calls.Load())
				}
			}
			for _, l := range s.status().Lines {
				if l.DomainCooldowns != 1 || l.Health != "degraded" || l.LineFaults != 0 {
					t.Fatal(l)
				}
			}
			now = now.Add(time.Millisecond)
			ready := make(chan string, n)
			slow, fast := make(chan struct{}), make(chan struct{})
			var slowOnce, fastOnce sync.Once
			releaseSlow := func() { slowOnce.Do(func() { close(slow) }) }
			releaseFast := func() { fastOnce.Do(func() { close(fast) }) }
			s.open = func(ctx context.Context, w, h, m, u string, hdr http.Header) (*http.Response, netip.Addr, error) {
				ready <- w
				if w == "line-2" {
					<-fast
				} else {
					<-slow
				}
				return orig(ctx, w, h, m, u, hdr)
			}
			var wg sync.WaitGroup
			start := make(chan struct{})
			for range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if r := get(s, benchHost); r.Code != 206 || r.Body.Len() != 131072 {
						t.Errorf("failed recovery: %d", r.Code)
					}
				}()
			}
			defer func() { releaseSlow(); releaseFast(); wg.Wait() }()
			close(start)
			deadline := time.After(1500 * time.Millisecond)
			next := func() string {
				t.Helper()
				select {
				case w := <-ready:
					return w
				case <-deadline:
					t.Fatal("blocked recovery")
					return ""
				}
			}
			seen := map[string]bool{}
			for range 3 {
				w := next()
				if seen[w] {
					t.Fatalf("duplicate recovery on %s", w)
				}
				seen[w] = true
			}
			waitForDomainFollower(t, s.routes)
			if len(ready) != 0 {
				t.Fatal("concurrent probe storm")
			}
			releaseFast()
			for i := 3; i < n; i++ {
				if w := next(); w != "line-2" {
					t.Fatalf("borrowed busy trial %q", w)
				}
			}
			releaseSlow()
			wg.Wait()
			for _, l := range s.status().Lines {
				if l.DomainCooldowns != 0 || l.Active != 0 || l.Health != "healthy" {
					t.Fatal(l)
				}
			}
		})
	}
}

func waitForDomainFollower(t *testing.T, r *router) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		pending := r.trialChanged != nil
		r.mu.Unlock()
		if pending {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no follower waited for an in-flight trial")
}

func TestDomainTrialOwnership(t *testing.T) {
	s := fixture()
	r := s.routes
	now := time.Now()
	r.nowFn = func() time.Time { return now }
	key := domainKey{"line-1", benchHost}
	fault := func() { r.recordDomainFault(0, key.wan, key.host, "dns") }
	advance := func() { now = now.Add(time.Duration(r.currentConfig().Cooldown) * time.Second) }
	reserve := func(ctx context.Context) *domainKey {
		w, _, _, ticket := r.reserveWithPolicy(ctx, r.cached, benchHost, key.wan, true, nil, false)
		if w != "" && (w != key.wan || ticket == nil) {
			t.Errorf("strict reservation escaped: %s ticket=%v", w, ticket)
		}
		return ticket
	}
	fault()
	r.recordSuccess(0, key.wan, key.host, 0, nil)
	if _, ok := r.domainCool[key]; !ok {
		t.Fatal("a stale success erased the fault")
	}
	advance()
	first := reserve(context.Background())
	if first == nil {
		t.Fatal("missing first trial")
	}
	// A cancelled follower must not reserve a second line or the trial.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *domainKey, 1)
	go func() { done <- reserve(ctx) }()
	waitForDomainFollower(t, r)
	cancel()
	select {
	case got := <-done:
		if got != nil {
			t.Fatal("cancelled follower acquired trial")
		}
	case <-time.After(time.Second):
		t.Fatal("wait ignored cancellation")
	}
	r.abandonTrial(first)
	r.finish(key.wan, 0, 0)
	second := reserve(context.Background())
	if second == nil || second == first {
		t.Fatal("cancelled trial was not handed off")
	}
	r.recordSuccess(0, key.wan, key.host, 0, first)
	r.abandonTrial(first)
	if r.domainCool[key].trial != second {
		t.Fatal("old owner released new trial")
	}
	fault()
	r.finish(key.wan, 0, 0)
	if got := reserve(context.Background()); got != nil {
		t.Fatal("failed trial bypassed renewed hold-down")
	}
	advance()
	third := reserve(context.Background())
	if third == nil {
		t.Fatal("renewed hold-down did not expire")
	}
	r.recordSuccess(0, key.wan, key.host, 0, third)
	r.finish(key.wan, 0, 0)
	if len(r.domainCool) != 0 || r.active[key.wan] != 0 {
		t.Fatal("leaked trial or slot")
	}
}

func TestShortReadStrictAndSingleLine(t *testing.T) {
	for _, mode := range []string{"strict", "single"} {
		t.Run(mode, func(t *testing.T) {
			s := fixture()
			cfg := defaults()
			if mode == "strict" {
				cfg.Platforms = map[string]platformPolicy{"xbox-cn": {Enabled: true, Action: "proxy", PreferredLine: "line-2", FailPolicy: "strict"}}
			} else {
				for name, l := range cfg.Lines {
					l.Enabled = name == "line-2"
					cfg.Lines[name] = l
				}
			}
			if _, err := s.applySettingsUpdate(cfg, "setup", "test", "admin", 0, true); err != nil {
				t.Fatal(err)
			}
			orig := s.open
			calls := 0
			s.open = func(ctx context.Context, w, h, m, u string, hdr http.Header) (*http.Response, netip.Addr, error) {
				calls++
				if w != "line-2" {
					t.Fatalf("borrowed %s", w)
				}
				r, ip, e := orig(ctx, w, h, m, u, hdr)
				if u == "/bad" {
					r.Body = io.NopCloser(bytes.NewReader(nil))
				}
				return r, ip, e
			}
			if got := domainGet(s, "/bad"); got.Code != 503 || calls != 1 {
				t.Fatalf("bad object: %d after %d calls", got.Code, calls)
			}
			if got := domainGet(s, "/ok"); got.Code != 206 || calls != 2 {
				t.Fatalf("healthy object: %d after %d calls", got.Code, calls)
			}
		})
	}
}

// Failure classification must not depend on the ordering of a reachable
// (truncated) node and an unreachable alternate on the same line.
func TestShortReadMixedCandidates(t *testing.T) {
	for _, shortFirst := range []bool{true, false} {
		t.Run(fmt.Sprint(shortFirst), func(t *testing.T) {
			s := fixture()
			a, b := netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("192.0.2.11")
			s.lookup = func(context.Context, string, string) []netip.Addr { return []netip.Addr{a, b} }
			orig := s.open
			s.dial = func(ctx context.Context, w, h, m, u string, hdr http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
				if u == "/bad" && (ip == a) != shortFirst {
					return nil, ip, errors.New("offline")
				}
				r, _, err := orig(ctx, w, h, m, u, hdr)
				if u == "/bad" {
					r.Body = io.NopCloser(bytes.NewReader(nil))
				}
				return r, ip, err
			}
			if got := domainGet(s, "/bad"); got.Code != 503 {
				t.Fatal(got.Code)
			}
			if got := domainGet(s, "/ok"); got.Code != 206 {
				t.Fatal("mixed node failures blocked unrelated file")
			}
			for _, l := range s.status().Lines {
				if l.DomainFaults != 0 || l.NodeFaults != 2 || l.DomainCooldowns != 0 {
					t.Fatal(l)
				}
			}
		})
	}
}

func TestDomainTrialClientCancellation(t *testing.T) {
	s := fixture()
	cfg := defaults()
	cfg.Platforms = map[string]platformPolicy{"xbox-cn": {Enabled: true, Action: "proxy", PreferredLine: "line-1", FailPolicy: "strict"}}
	if _, err := s.applySettingsUpdate(cfg, "setup", "test", "admin", 0, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.routes.nowFn = func() time.Time { return now }
	s.routes.recordDomainFault(0, "line-1", benchHost, "connect")
	now = now.Add(time.Duration(cfg.Cooldown) * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := false
	orig := s.open
	s.open = func(ctx context.Context, w, h, m, u string, hdr http.Header) (*http.Response, netip.Addr, error) {
		called = true
		cancel()
		return nil, netip.Addr{}, ctx.Err()
	}
	r := httptest.NewRequest("GET", "http://"+benchHost+"/cancel", nil).WithContext(ctx)
	r.RemoteAddr = clientIP + ":12345"
	r.Header.Set("Range", "bytes=0-131071")
	s.ServeHTTP(httptest.NewRecorder(), r)
	if !called || s.status().Lines[0].Active != 0 {
		t.Fatal("trial did not exit after cancellation")
	}
	s.open = orig
	w := domainGet(s, "/retry")
	if w.Code != 206 || w.Header().Get("Xbox-Download-Proxy-Connection") != "line-1" {
		t.Fatal("strict trial stuck after client cancellation")
	}
	if l := s.status().Lines[0]; l.NodeFaults != 0 || l.DomainFaults != 1 || l.DomainCooldowns != 0 {
		t.Fatal(l)
	}
}
