package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

func TestLineCounts(t *testing.T) {
	drainTestRouters()
	old := names
	defer func() {
		drainTestRouters()
		names = old
	}()
	var ips []string
	for count := 0; count <= maxLines+1; count++ {
		if count > 0 {
			ips = append(ips, fmt.Sprintf("172.21.0.%d", count+2))
		}
		env := map[string]string{"XBOX_DOWNLOAD_PROXY_LISTEN": "172.21.0.2:18080", "XBOX_DOWNLOAD_PROXY_CLIENT": "172.21.0.1", "XBOX_DOWNLOAD_PROXY_SOURCES": strings.Join(ips, ",")}
		c, err := readConfig(func(k string) string { return env[k] })
		if count > maxLines {
			if err == nil {
				t.Fatal("too many lines accepted")
			}
			continue
		}
		if err != nil || len(c.sources) != count {
			t.Fatal(count, err)
		}
		var sources map[string]string
		names, sources = bindings(c.sources)
		if len(names) != max(1, count) {
			t.Fatal(names)
		}
		if count == 0 && sources["direct"] != "0.0.0.0" {
			t.Fatal(sources)
		}
		for i, addr := range ips {
			if sources[fmt.Sprintf("line-%d", i+1)] != addr {
				t.Fatal(sources)
			}
		}
		s := fixture()
		s.dashboard = newDashboard()
		s.routes.cached = ranking{At: time.Now(), Order: names}
		original := s.open
		attempts := 0
		s.open = func(ctx context.Context, line, h, m, u string, header http.Header) (*http.Response, netip.Addr, error) {
			attempts++
			if line != names[len(names)-1] || count <= 1 && attempts == 1 {
				return nil, netip.Addr{}, errors.New("offline")
			}
			return original(ctx, line, h, m, u, header)
		}
		if count <= 1 {
			s.routes.cached.At = time.Time{}
			s.routes.probe = func(context.Context) []sel.Candidate { t.Error("single-line probe"); return nil }
			if get(s, benchHost).Code != 503 {
				t.Fatal("failed upstream")
			}
		}
		w := get(s, benchHost)
		if w.Code != 206 || w.Header().Get("Xbox-Download-Proxy-Connection") != names[len(names)-1] || attempts != max(2, count) {
			t.Fatal(count, w.Code, w.Header(), attempts)
		}
		if count >= 2 && len(strings.Split(w.Header().Get("Xbox-Download-Proxy-Rate"), ",")) != count {
			t.Fatal(w.Header())
		}
		snapshot := s.status()
		if len(snapshot.Lines) != len(names) || snapshot.Lines[len(names)-1].Sent != 131072 || snapshot.Active != 0 {
			t.Fatal(snapshot)
		}
		for _, l := range snapshot.Lines {
			if l.Active != 0 {
				t.Fatal(l)
			}
		}
	}
}

func TestVariableRanking(t *testing.T) {
	drainTestRouters()
	old := names
	defer func() {
		drainTestRouters()
		names = old
	}()
	now := time.Now()
	names = []string{"line-1", "line-2", "line-3", "line-4"}
	s := newRouter()
	var candidates []sel.Candidate
	for i, name := range append(names, "unconfigured") {
		c := sel.Candidate{Path: sel.Path{WAN: name, IP: netip.MustParseAddr("192.0.2.5")}, Expires: now.Add(time.Minute), Verified: true}
		for j := 3; j > 0; j-- {
			c.Samples = append(c.Samples, sel.Sample{At: now.Add(-time.Duration(j) * time.Second), Status: 206, RangeOK: true, SameObject: true, Bytes: int64((i + 1) * block), Elapsed: time.Second})
		}
		candidates = append(candidates, c)
	}
	s.update(now, candidates)
	if s.current.WAN != "line-4" || s.cached.Order[0] != "line-4" || len(s.cached.Rates) != 4 {
		t.Fatal(s.cached)
	}
}

func TestOptionalDashboard(t *testing.T) {
	s := fixture()
	query := func(path, host, remote, site string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = host
		r.RemoteAddr = remote + ":2354"
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if query("/dashboard/", listener, clientIP, "").Code != 403 {
		t.Fatal("enabled by default")
	}
	s.dashboard = newDashboard()
	s.routes.cached = ranking{}
	for _, p := range []string{"/dashboard/", "/dashboard/status"} {
		if query(p, listener, "192.0.2.55", "").Code != 403 || query(p, "rebound.example:18080", clientIP, "").Code != 403 || query(p, listener, clientIP, "cross-site").Code != 403 {
			t.Fatal("access control", p)
		}
	}
	for path, want := range map[string]int{"/dashboard/": 200, "/dashboard/status": 403, "/api/v1/selection/status": 403} {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = listener
		r.RemoteAddr = clientIP + ":2354"
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatal("external link", path, rec.Code)
		}
	}
	w := query("/dashboard/", "127.0.0.1:29000", clientIP, "none")
	if w.Code != 200 || w.Header().Get("Content-Security-Policy") == "" || !strings.Contains(w.Body.String(), "线路监测") {
		t.Fatal("html not served")
	}
	w = query("/dashboard/status", listener, clientIP, "same-origin")
	var v status
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Lines) != 3 || v.Measuring || s.routes.scan != nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Body.String())
	}
}
