package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

//go:embed dashboard.html
var dashboardPage []byte
var dashboardEnabled bool
var siteLabel string

type dashboard struct {
	store     *configStore
	history   history
	controls  bool
	started   time.Time
	sent      map[string]*atomic.Uint64
	handovers atomic.Uint64
}

func newDashboard() *dashboard {
	return newDashboardWithStore(newConfigStore())
}

func newDashboardWithStore(st *configStore) *dashboard {
	if st == nil {
		st = newConfigStore()
	}
	d := &dashboard{
		store:    st,
		controls: controlEnabled,
		started:  time.Now(),
		sent:     make(map[string]*atomic.Uint64),
	}
	for _, name := range names {
		d.sent[name] = new(atomic.Uint64)
	}
	return d
}

type lineStatus struct {
	Name, Label, Node, Source string
	Enabled                   bool
	Speed                     float64
	ObservedSpeed             float64
	Active                    int
	Sent                      uint64
	Benchmark                 float64
	Cooldown                  int
	Health                    string
	HalfOpen                  bool
	EgressVerified            bool
	TTFBMs                    int64
	SuccessRate               float64
	Attempts                  uint64
	NodeFaults                uint64
	DomainFaults              uint64
	LineFaults                uint64
	DomainCooldowns           int
	Resolver                  string
}

type status struct {
	SiteLabel               string `json:",omitempty"`
	NodeRegionSource        string
	Settings                *settings
	ConfigVersion           uint64
	PolicyEpoch             uint64
	StaleDrops              uint64
	Memory                  memoryStats
	Saving                  bool
	Mappings                map[string]string
	Resolvers               []string
	Listener, Client        string
	Controls, Resolving     bool
	Role                    string
	TokenConfigured         bool
	Preferred, Primary      string
	PreferredLeft           int
	Generation, LookupCount uint64
	MeasuredAt              int64
	TestWait, LookupWait    int
	Records                 []lookup
	Nodes                   []nodeSnapshot
	Audits                  []auditEntry
	Domains                 []string
	Version                 string
	BuiltinRulesVersion     string
	Uptime                  float64
	Active, Queued          int
	Measuring               bool
	Handovers               uint64
	DeliveredBytes          uint64
	ProbeBytes              uint64
	RetryBytes              uint64
	InterfaceCounters       map[string]any
	Lines                   []lineStatus
}

func (s *server) status() status {
	d := s.dashboard
	st := s.activeStore()
	var started time.Time
	var controls bool
	var records []lookup
	var handovers uint64
	if d != nil {
		started = d.started
		controls = d.controls
		records = d.history.snapshot()
		handovers = d.handovers.Load()
	} else {
		started = time.Now()
		handovers = s.handoverCount.Load()
	}
	v := status{
		SiteLabel:           siteLabel,
		NodeRegionSource:    "ip2region · e31db9f9",
		Version:             buildVersion,
		BuiltinRulesVersion: BuiltinRulesVersion,
		Uptime:              time.Since(started).Seconds(),
		Handovers:           handovers,
		Controls:            controls && s.hasConfiguredAuthTokens(),
		TokenConfigured:     s.hasConfiguredAuthTokens(),
		Records:             records,
		Nodes:               nodes.snapshot(),
		Domains:             domains(),
		Memory:              readMemoryStats(),
		DeliveredBytes:      s.deliveredBytes.Load(),
		ProbeBytes:          s.probeBytes.Load(),
		RetryBytes:          s.retryBytes.Load(),
		InterfaceCounters: map[string]any{
			"available": false,
			"reason":    "unavailable_in_isolated_container",
		},
	}
	if st != nil {
		if snap := st.snapshot(); snap != nil {
			v.Settings = snap.Settings
			v.ConfigVersion = snap.Version
			v.PolicyEpoch = snap.PolicyEpoch
		}
		v.Saving = st.saving()
		v.Audits = st.auditSnapshot()
	}
	if v.Settings == nil {
		v.Settings = defaults()
	}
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
	v.Resolvers = resolvers
	v.Mappings = hosts
	v.Listener = listener
	v.Client = clientIP
	v.Measuring = r.scan != nil
	if !r.preferredUntil.IsZero() && !time.Now().Before(r.preferredUntil) {
		r.preferred = ""
		r.preferredUntil = time.Time{}
	}
	v.Preferred = r.preferred
	if !r.preferredUntil.IsZero() {
		v.PreferredLeft = secondsUntil(r.preferredUntil)
	}
	v.MeasuredAt = r.measuredAt
	v.Generation = r.generation
	v.StaleDrops = r.staleDrops
	v.LookupCount = r.lookupCount
	v.Resolving = r.resolving
	v.TestWait = secondsUntil(r.nextTest)
	v.LookupWait = secondsUntil(r.nextLookup)
	order := r.cached.Order
	if len(order) == 0 || time.Since(r.cached.At) > 5*time.Minute {
		order = names
	}
	for _, n := range order {
		if v.Settings.enabled(n) && secondsUntil(r.cool[n]) == 0 && (v.Primary == "" || r.preferred == n) {
			v.Primary = n
		}
	}
	now := r.now()
	for _, name := range names {
		var sentBytes uint64
		if d != nil && d.sent[name] != nil {
			sentBytes = d.sent[name].Load()
		}
		line := lineStatus{Name: name, Active: r.active[name], Sent: sentBytes}
		line.Speed = r.measured[name]
		if obs := r.observed[name]; obs.speed > 0 && now.Sub(obs.at) < 2*time.Minute {
			line.ObservedSpeed = obs.speed
		}
		line.Node = r.nodes[name]
		line.Label = v.Settings.Lines[name].Label
		line.Enabled = v.Settings.enabled(name)
		line.Source = source[name]
		if v.Settings.LineResolvers != nil && v.Settings.LineResolvers[name] != "" {
			line.Resolver = v.Settings.LineResolvers[name]
		} else {
			line.Resolver = v.Settings.Resolver
		}
		if time.Since(r.goodAt) < 5*time.Minute {
			line.Benchmark = r.cached.Rates[name]
		}
		if left := time.Until(r.cool[name]); left > 0 {
			line.Cooldown = int((left + time.Second - 1) / time.Second)
		}
		line.HalfOpen = r.halfOpen != nil && r.halfOpen[name]
		domCoolCount := 0
		for dk, backoff := range r.domainCool {
			if dk.wan == name && (now.Before(backoff.until) || backoff.trial != nil) {
				domCoolCount++
			}
		}
		line.DomainCooldowns = domCoolCount
		if st := r.stats[name]; st != nil {
			line.EgressVerified = st.egressVerified
			line.TTFBMs = st.ttfbMs
			line.Attempts = st.attempts
			line.NodeFaults = st.nodeFaults
			line.DomainFaults = st.domainFaults
			line.LineFaults = st.lineFaults
			if st.attempts > 0 {
				line.SuccessRate = float64(st.successes) * 100 / float64(st.attempts)
			}
		}
		switch {
		case !line.Enabled:
			line.Health = "disabled"
		case line.Cooldown > 0:
			line.Health = "cooldown"
		case line.HalfOpen:
			line.Health = "half_open"
		case line.DomainCooldowns > 0:
			line.Health = "degraded"
		default:
			line.Health = "healthy"
		}
		v.Lines = append(v.Lines, line)
	}
	return v
}

// Handle only direct connections on the local listener after the client ACL.
// An absolute-form proxy request for the same path must reach the upstream.
func (s *server) serveDashboard(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.IsAbs() || r.URL.Host != "" {
		return false
	}
	isLegacyDash := r.URL.Path == "/dashboard/control" || r.URL.Path == "/dashboard" || r.URL.Path == "/dashboard/" || r.URL.Path == "/dashboard/status"
	isAPIV1 := strings.HasPrefix(r.URL.Path, "/api/v1/")
	if !isLegacyDash && !isAPIV1 {
		return false
	}
	if isLegacyDash && (r.ContentLength != 0 || len(r.TransferEncoding) != 0) {
		return false
	}
	host, _, err := net.SplitHostPort(r.Host)
	ip, _, _ := net.SplitHostPort(listener)
	if err != nil || host != ip && host != "127.0.0.1" && host != "localhost" {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "none" && site != "same-origin" {
		// External links may open the static shell, never an API or a frame.
		if r.Method == http.MethodGet && r.URL.Path == "/dashboard/" && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(s.dashboardHTML())
			return true
		}
		http.Error(w, "denied", 403)
		return true
	}
	if isAPIV1 {
		s.serveAPIV1(w, r)
		return true
	}
	if r.URL.Path == "/dashboard/control" {
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return true
		}
		s.control(w, r)
		return true
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "GET/HEAD only", 405)
		return true
	}
	if strings.HasSuffix(r.URL.Path, "/status") {
		role := s.resolveRole(r)
		if role == "" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return true
		}
		st := s.status()
		st.Role = role
		if role == "viewer" {
			st.Controls = false
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	} else {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(s.dashboardHTML())
	}
	return true
}

func localDashboardHost(authority string) bool {
	host, _, err := net.SplitHostPort(authority)
	return err == nil && (host == "127.0.0.1" || host == "localhost")
}

func (s *server) dashboardHTML() []byte {
	if s.nativeConsole != nil {
		page := dashboardPage
		if os.Getenv("XBOX_DOWNLOAD_PROXY_NATIVE_CATALOG") == "1" {
			page = bytes.Replace(page, []byte("配对电脑上的更新程序每 15 分钟检查任务。"), []byte("容器自动同步六组地址，每 30 秒检查任务。"), 1)
		}
		return bytes.Replace(page, []byte(`data-native="0"`), []byte(`data-native="1"`), 1)
	}
	return dashboardPage
}
