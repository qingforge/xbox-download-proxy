package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errDeploymentConflict = errors.New("deployment conflict")

type lineSetting struct {
	Label   string
	Enabled bool
}

type dnsRule struct {
	Pattern   string   `json:"pattern"`             // exact, "*.sub.example", or "*example"
	Mode      string   `json:"mode"`                // "static", "empty", "upstream", "doh"
	Addresses []string `json:"addresses,omitempty"` // IPv4/IPv6 literals for static mode
	Resolver  string   `json:"resolver,omitempty"`  // specific DNS/DoH server override
	Enabled   bool     `json:"enabled"`
	Note      string   `json:"note,omitempty"`
}

func equalDNSRule(a, b dnsRule) bool {
	return a.Pattern == b.Pattern && a.Mode == b.Mode && a.Resolver == b.Resolver &&
		a.Enabled == b.Enabled && a.Note == b.Note && slices.Equal(a.Addresses, b.Addresses)
}

type platformPolicy struct {
	Enabled       bool   `json:"enabled"`
	Action        string `json:"action,omitempty"`        // "proxy", "direct", "redirect", "observe"
	PreferredLine string `json:"preferredLine,omitempty"` // optional line ID
	FailPolicy    string `json:"failPolicy,omitempty"`    // "failover", "strict"
}

type proxyWhitelistRule struct {
	Pattern       string `json:"pattern"`
	Action        string `json:"action,omitempty"` // "proxy", "direct", "observe"
	PreferredLine string `json:"preferredLine,omitempty"`
	Priority      int    `json:"priority"`
	ExpiresAt     int64  `json:"expiresAt,omitempty"`
	Enabled       bool   `json:"enabled"`
	Note          string `json:"note,omitempty"`
}

func equalProxyRule(a, b proxyWhitelistRule) bool {
	return a.Pattern == b.Pattern && a.Action == b.Action && a.PreferredLine == b.PreferredLine &&
		a.Priority == b.Priority && a.ExpiresAt == b.ExpiresAt && a.Enabled == b.Enabled && a.Note == b.Note
}

type settings struct {
	Lines                               map[string]lineSetting
	Parallel, Queue, Interval, Cooldown int
	AutoTest, SlowRepair, Paused, Log   bool
	Resolver                            string
	Original                            map[string]bool
	// Extended modular settings (backward-compatible optional fields)
	LinePriorities map[string]int            `json:"LinePriorities,omitempty"`
	LineResolvers  map[string]string         `json:"LineResolvers,omitempty"`
	DoHMode        string                    `json:"DoHMode,omitempty"` // "", "off", "fallback", "prefer", "strict"
	DoHServer      string                    `json:"DoHServer,omitempty"`
	DNSRules       []dnsRule                 `json:"DNSRules,omitempty"`
	Platforms      map[string]platformPolicy `json:"Platforms,omitempty"`
	Theme          string                    `json:"Theme,omitempty"`    // "", "system", "light", "dark"
	Language       string                    `json:"Language,omitempty"` // "", "zh-Hans", "zh-Hant", "en-US"
	TelemetryOff   bool                      `json:"TelemetryOff,omitempty"`
}

type settingsKey struct{}

func defaults() *settings {
	c := &settings{
		Parallel:     16,
		Queue:        32,
		Interval:     90,
		Cooldown:     20,
		AutoTest:     false,
		SlowRepair:   true,
		Log:          true,
		Lines:        map[string]lineSetting{},
		Original:     map[string]bool{},
		TelemetryOff: true,
	}
	for i, n := range names {
		label := fmt.Sprintf("线路 %d", i+1)
		if n == "direct" {
			label = "默认出口"
		}
		if len(lineLabels) > i {
			label = lineLabels[i]
		}
		switch label {
		case "China Telecom":
			label = "中国电信"
		case "China Unicom":
			label = "中国联通"
		case "China Mobile":
			label = "中国移动"
		}
		c.Lines[n] = lineSetting{Label: label, Enabled: true}
	}
	return c
}

func (c *settings) normalize() {
	if c == nil {
		return
	}
	if c.Original == nil {
		c.Original = map[string]bool{}
	}
	if !c.TelemetryOff {
		c.TelemetryOff = true
	}
}

func (c *settings) enabled(n string) bool { return c == nil || c.Lines[n].Enabled }

func (c *settings) count() int {
	if c == nil {
		return len(names)
	}
	n := 0
	for _, name := range names {
		if c.Lines[name].Enabled {
			n++
		}
	}
	return n
}

func (c *settings) valid() bool {
	return c.validateReason() == nil
}

func normalizeRulePatternKey(p string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(p)), ".")
}

func (c *settings) validateReason() error {
	if c == nil || len(c.Lines) != len(names) || c.count() == 0 ||
		c.Parallel < 1 || c.Parallel > 16 || c.Queue < 0 || c.Queue > 32 ||
		c.Interval < 60 || c.Interval > 300 || c.Cooldown < 5 || c.Cooldown > 120 ||
		c.Original == nil || (c.Resolver != "" && !slices.Contains(resolvers, c.Resolver)) {
		return errors.New("core numeric, line count, or resolver setting out of bounds")
	}
	seen := map[string]bool{}
	for _, n := range names {
		l, ok := c.Lines[n]
		s := strings.TrimSpace(l.Label)
		if !ok || s == "" || s != l.Label || seen[s] || utf8.RuneCountInString(s) > 16 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return fmt.Errorf("invalid or duplicate line label on %s", n)
		}
		seen[s] = true
	}
	for h := range c.Original {
		if _, ok := hosts[h]; !ok {
			return fmt.Errorf("unknown Xbox global host %q in Original map", h)
		}
	}
	for line, prio := range c.LinePriorities {
		if !slices.Contains(names, line) || prio < -100 || prio > 100 {
			return fmt.Errorf("invalid line priority on %s", line)
		}
	}
	for line, ns := range c.LineResolvers {
		if !slices.Contains(names, line) || (ns != "" && !slices.Contains(resolvers, ns)) {
			return fmt.Errorf("invalid line resolver on %s", line)
		}
	}
	switch c.DoHMode {
	case "", "off", "fallback", "prefer", "strict":
	default:
		return fmt.Errorf("unsupported DoHMode %q", c.DoHMode)
	}
	if c.DoHServer != "" {
		u, err := url.Parse(strings.TrimSpace(c.DoHServer))
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return errors.New("DoHServer must be a valid https:// URL without credentials")
		}
	}
	if len(c.DNSRules) > 512 {
		return fmt.Errorf("DNSRules count %d exceeds 512 rule limit", len(c.DNSRules))
	}
	seenRuleKeys := map[string]bool{}
	for _, rule := range c.DNSRules {
		p := normalizeRulePatternKey(rule.Pattern)
		if p == "" || len(p) > 253 || strings.ContainsAny(p, " \t\r\n/") {
			return fmt.Errorf("invalid DNS rule pattern %q", rule.Pattern)
		}
		if seenRuleKeys[p] {
			return fmt.Errorf("conflicting duplicate DNS rule pattern %q", p)
		}
		seenRuleKeys[p] = true
		switch rule.Mode {
		case "static":
			if len(rule.Addresses) == 0 || len(rule.Addresses) > 16 {
				return fmt.Errorf("static DNS rule %q requires 1..16 IP addresses", p)
			}
			for _, raw := range rule.Addresses {
				if _, err := netip.ParseAddr(raw); err != nil {
					return fmt.Errorf("invalid IP %q in DNS rule %q", raw, p)
				}
			}
		case "empty":
		case "upstream":
			if c.DoHMode == "strict" && rule.Enabled {
				return fmt.Errorf("DNS rule %q mode=upstream conflicts with global DoHMode=strict (no plaintext DNS allowed)", p)
			}
			if ns := strings.TrimSpace(rule.Resolver); ns != "" {
				if normalizeResolverAddr(ns) == "" {
					return fmt.Errorf("invalid upstream resolver %q in DNS rule %q", ns, p)
				}
			}
		case "doh":
			if ep := strings.TrimSpace(rule.Resolver); ep != "" {
				u, err := url.Parse(ep)
				if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
					return fmt.Errorf("invalid DoH URL %q in DNS rule %q", ep, p)
				}
			}
		default:
			return fmt.Errorf("unsupported mode %q in DNS rule %q", rule.Mode, p)
		}
	}
	// Validate platform policies & reject illegal combinations
	for pid, pol := range c.Platforms {
		spec, ok := findPlatformSpec(pid)
		if !ok {
			return fmt.Errorf("unknown platform ID %q", pid)
		}
		switch pol.Action {
		case "", "proxy", "direct", "redirect", "observe":
		default:
			return fmt.Errorf("invalid action %q on platform %s", pol.Action, pid)
		}
		if pol.Action == "proxy" && !spec.HTTPProxiable {
			return fmt.Errorf("platform %s uses HTTPS-only transport and cannot be set to HTTP proxy", pid)
		}
		if pol.Action == "redirect" {
			if pid != "xbox-global" {
				return fmt.Errorf("platform %s does not support internal CDN redirect", pid)
			}
			cnSpec, _ := findPlatformSpec("xbox-cn")
			cnPol := effectivePlatformPolicy(c, cnSpec)
			if pol.Enabled && !cnPol.Enabled {
				return errors.New("xbox-global cannot use redirect action while xbox-cn is disabled")
			}
		}
		if pol.Enabled && pol.FailPolicy == "strict" && pol.PreferredLine == "" {
			return fmt.Errorf("strict policy requires a preferred line on %s", pid)
		}
		switch pol.FailPolicy {
		case "", "failover", "strict":
		default:
			return fmt.Errorf("invalid failPolicy %q on platform %s", pol.FailPolicy, pid)
		}
		if pol.PreferredLine != "" {
			if !slices.Contains(names, pol.PreferredLine) {
				return fmt.Errorf("platform %s preferredLine %q does not exist", pid, pol.PreferredLine)
			}
			if pol.Enabled && pol.FailPolicy == "strict" && !c.enabled(pol.PreferredLine) {
				return fmt.Errorf("platform %s strict preferredLine %q cannot point to a disabled line", pid, pol.PreferredLine)
			}
		}
	}
	return nil
}

func normalizeResolverAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if ap, err := netip.ParseAddrPort(s); err == nil && ap.Addr().Is4() && ap.Port() > 0 {
		return ap.String()
	}
	if ip, err := netip.ParseAddr(s); err == nil && ip.Is4() {
		return netip.AddrPortFrom(ip, 53).String()
	}
	return ""
}

func configFrom(ctx context.Context) *settings {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(settingsKey{}).(*settings)
	return c
}

func (d *dashboard) config() *settings {
	if d == nil || d.store == nil {
		return nil
	}
	return d.store.config()
}

func (d *dashboard) load(path string) error {
	if d == nil {
		return errors.New("dashboard unavailable")
	}
	if d.store == nil {
		d.store = newConfigStore()
	}
	return d.store.load(path)
}

func (s *server) activeStore() *configStore {
	if s != nil && s.dashboard != nil && s.dashboard.store != nil {
		return s.dashboard.store
	}
	if s != nil && s.store != nil {
		return s.store
	}
	if s != nil && s.routes != nil {
		return s.routes.activeStore()
	}
	return nil
}

// applySettingsUpdate atomically prepares resources (including DNS listener pre-binding),
// validates and persists the configuration, and commits hot-reloaded state.
// If any step fails, the existing configuration, version, and running DNS listener remain untouched.
func (s *server) applySettingsUpdate(next *settings, action, actor, role string, expectedVersion uint64, forceEpochBump bool) (*configSnapshot, error) {
	st := s.activeStore()
	if st == nil {
		st = newConfigStore()
		s.store = st
	}
	st.applyMu.Lock()
	defer st.applyMu.Unlock()
	if expectedVersion != 0 && expectedVersion != st.version() {
		return nil, errVersionConflict
	}
	if next == nil {
		return nil, errInvalidConfig
	}
	cp := cloneSettings(next)
	cp.normalize()
	if reason := cp.validateReason(); reason != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidConfig, reason)
	}
	snap, epochChanged, err := st.update(cp, action, actor, role, expectedVersion, forceEpochBump)
	if err != nil {
		return nil, err
	}
	s.routes.onConfigApplied(snap, action == "reset", epochChanged)
	s.slots.resize(snap.Settings.Parallel, snap.Settings.Queue)
	return snap, nil
}

// Serialize edits without holding the route lock while writing to storage.
func (s *server) changeSettings(w http.ResponseWriter, r *http.Request, cmd string) {
	st := s.activeStore()
	snapshot := st.snapshot()
	current := snapshot.Settings
	if current == nil {
		current = defaults()
	}
	var c settings
	forceEpoch := false
	switch cmd {
	case "save":
		encoded := r.Header.Get("X-Dashboard-Settings")
		data, err := base64.StdEncoding.DecodeString(encoded)
		if len(encoded) > 16384 || err != nil || json.Unmarshal(data, &c) != nil {
			http.Error(w, "invalid", 400)
			return
		}
	case "reset":
		c = *defaults()
		forceEpoch = true
	case "pause", "resume":
		c = *cloneSettings(current)
		c.Paused = cmd == "pause"
	default:
		http.Error(w, "invalid", 400)
		return
	}
	c.normalize()
	if !c.valid() {
		http.Error(w, "invalid", 400)
		return
	}
	if _, err := s.applySettingsUpdate(&c, cmd, r.RemoteAddr, "admin", snapshot.Version, forceEpoch); err != nil {
		if errors.Is(err, errInvalidConfig) {
			http.Error(w, "invalid", 400)
		} else if errors.Is(err, errVersionConflict) {
			http.Error(w, "conflict", 409)
		} else {
			http.Error(w, "storage", 507)
		}
		return
	}
	w.WriteHeader(200)
}
