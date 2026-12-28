package main

import (
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

//go:embed dashboard.html
var dashboardPage []byte
var dashboardEnabled bool

type dashboard struct {
	started   time.Time
	sent      map[string]*atomic.Uint64
	handovers atomic.Uint64
}

func newDashboard() *dashboard {
	d := &dashboard{started: time.Now(), sent: make(map[string]*atomic.Uint64)}
	for _, name := range names {
		d.sent[name] = new(atomic.Uint64)
	}
	return d
}

type lineStatus struct {
	Name      string
	Active    int
	Sent      uint64
	Benchmark float64
	Cooldown  int
}
type status struct {
	Version        string
	Uptime         float64
	Active, Queued int
	Measuring      bool
	Handovers      uint64
	Lines          []lineStatus
}

func (s *server) status() status {
	d := s.dashboard
	v := status{Version: buildVersion, Uptime: time.Since(d.started).Seconds(), Handovers: d.handovers.Load()}
	s.slots.mu.Lock()
	v.Active = s.slots.active
	v.Queued = len(s.slots.wait)
	s.slots.mu.Unlock()
	s.buffered.mu.Lock()
	v.Queued += len(s.buffered.wait)
	v.Active -= len(s.buffered.wait)
	s.buffered.mu.Unlock()
	v.Active = max(0, v.Active)
	r := s.routes
	r.mu.Lock()
	defer r.mu.Unlock()
	v.Measuring = r.scan != nil
	for _, name := range names {
		line := lineStatus{Name: name, Active: r.active[name], Sent: d.sent[name].Load()}
		if time.Since(r.goodAt) < 5*time.Minute {
			line.Benchmark = r.cached.Rates[name]
		}
		if left := time.Until(r.cool[name]); left > 0 {
			line.Cooldown = int((left + time.Second - 1) / time.Second)
		}
		v.Lines = append(v.Lines, line)
	}
	return v
}

// Handle only direct connections on the local listener after the client ACL.
// An absolute-form proxy request for the same path must reach the upstream.
func (s *server) serveDashboard(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.IsAbs() || (r.URL.Path != "/dashboard" && r.URL.Path != "/dashboard/" && r.URL.Path != "/dashboard/status") {
		return false
	}
	host, _, err := net.SplitHostPort(r.Host)
	ip, _, _ := net.SplitHostPort(listener)
	if err != nil || host != ip && host != "127.0.0.1" && host != "localhost" {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "none" && site != "same-origin" {
		http.Error(w, "denied", 403)
		return true
	}
	if strings.HasSuffix(r.URL.Path, "/status") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.status())
	} else {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(dashboardPage)
	}
	return true
}
