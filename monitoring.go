package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A bounded, in-memory log of proxy lookups only. Never store URLs or headers.
type lookup struct {
	At                                    int64
	Line, Host, Resolver, Purpose, Result string
	Addresses                             []string
	Millis                                int64
	PolicyEpoch                           uint64
}

type history struct {
	mu   sync.Mutex
	rows []lookup
}

type traceKey struct{}

type trace struct {
	history *history
	purpose string
}

func (d *dashboard) tracing(ctx context.Context, purpose string) context.Context {
	if d == nil {
		return ctx
	}
	if d.store != nil {
		ctx = d.store.withContext(ctx)
	}
	return context.WithValue(ctx, traceKey{}, trace{&d.history, purpose})
}

func logLookup(ctx context.Context, start time.Time, line, host, ns string, ips []netip.Addr, err error) {
	t, ok := ctx.Value(traceKey{}).(trace)
	if c := configFrom(ctx); !ok || c != nil && !c.Log {
		return
	}
	row := lookup{
		At:          time.Now().UnixMilli(),
		Line:        line,
		Host:        host,
		Resolver:    ns,
		Purpose:     t.purpose,
		Millis:      time.Since(start).Milliseconds(),
		Result:      "empty",
		PolicyEpoch: epochFrom(ctx, 1),
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if public(ip) && !slices.Contains(row.Addresses, ip.String()) {
			row.Addresses = append(row.Addresses, ip.String())
		}
		if len(row.Addresses) == 16 {
			break
		}
	}
	switch {
	case len(row.Addresses) > 0:
		row.Result = "ok"
	case err != nil && ctx.Err() == context.DeadlineExceeded:
		row.Result = "timeout"
	case err != nil && ctx.Err() == context.Canceled:
		row.Result = "canceled"
	case err != nil:
		row.Result = "error"
	case len(ips) > 0:
		row.Result = "filtered"
	}
	h := t.history
	h.mu.Lock()
	if len(h.rows) < 100 {
		h.rows = append(h.rows, lookup{})
	}
	copy(h.rows[1:], h.rows)
	h.rows[0] = row
	h.mu.Unlock()

	dnsSvc.addRecord(dnsRecord{
		At:          row.At,
		SourceKind:  "proxy",
		Client:      "proxy-internal (" + t.purpose + ")",
		Domain:      host,
		QType:       "A",
		Line:        line,
		Resolver:    ns,
		Answers:     slices.Clone(row.Addresses),
		Millis:      row.Millis,
		CacheHit:    false,
		TTLSeconds:  100,
		MatchedRule: "proxy_lookup",
		Action:      "upstream",
		RCode:       "NOERROR",
		Reason:      row.Result,
	})
}

func (h *history) snapshot() []lookup {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.rows)
}

func domains() []string {
	out := make([]string, 0, 2*len(hosts))
	for from, to := range hosts {
		out = append(out, from, to)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func secondsUntil(t time.Time) int {
	return max(0, int((time.Until(t)+time.Second-1)/time.Second))
}

func (s *server) hasConfiguredAuthTokens() bool {
	return strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN")) != "" ||
		strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_OPERATOR_TOKEN")) != "" ||
		strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN")) != ""
}

func extractSuppliedToken(r *http.Request) string {
	supplied := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if supplied == "" {
		supplied = strings.TrimSpace(r.Header.Get("X-Management-Token"))
	}
	return supplied
}

func constantTimeTokenMatch(expected, supplied string) bool {
	if expected == "" || supplied == "" || len(expected) != len(supplied) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(supplied)) == 1
}

// resolveRole evaluates strict token-based RBAC (viewer / operator / admin).
// Fail-closed security invariant: when NO identity credentials are configured,
// management writes are FORBIDDEN — callers receive at most read-only "viewer" access.
func (s *server) resolveRole(r *http.Request) string {
	adminTok := strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN"))
	operTok := strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_OPERATOR_TOKEN"))
	viewTok := strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN"))
	supplied := extractSuppliedToken(r)
	if adminTok == "" && operTok == "" && viewTok == "" {
		return "viewer"
	}
	if supplied == "" {
		return ""
	}
	controlsOn := s.dashboard != nil && s.dashboard.controls
	switch {
	case constantTimeTokenMatch(adminTok, supplied):
		if controlsOn {
			return "admin"
		}
		return "viewer"
	case constantTimeTokenMatch(operTok, supplied):
		if controlsOn {
			return "operator"
		}
		return "viewer"
	case constantTimeTokenMatch(viewTok, supplied):
		return "viewer"
	default:
		return ""
	}
}

func sameOriginWriteAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if r.TLS == nil {
		return origin == "http://"+r.Host && (r.Host == listener || localDashboardHost(r.Host))
	}
	// HTTPS management has a separate port. Bind the authority to the
	// accepted socket, never to a port supplied by the request alone.
	local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok || local == nil || origin != "https://"+r.Host {
		return false
	}
	return r.Host == local.String() ||
		(local.IP.IsLoopback() && r.Host == "localhost:"+strconv.Itoa(local.Port))
}

// All legacy control calls are local, same-origin, bodyless POSTs.
func (s *server) control(w http.ResponseWriter, r *http.Request) {
	role := s.resolveRole(r)
	if (role != "admin" && role != "operator") || !s.dashboard.controls ||
		!sameOriginWriteAllowed(r) || r.Header.Get("X-Dashboard-Action") != "1" || r.URL.RawQuery != "" {
		http.Error(w, "denied", 403)
		return
	}
	action := r.Header.Get("X-Dashboard-Command")
	switch action {
	case "save", "reset":
		if role != "admin" {
			http.Error(w, "admin required", 403)
			return
		}
		s.changeSettings(w, r, action)
		return
	case "pause", "resume":
		s.changeSettings(w, r, action)
		return
	case "clear":
		// Clear ordinary DNS lookup logs only; operation audit entries remain intact.
		s.dashboard.history.mu.Lock()
		s.dashboard.history.rows = nil
		s.dashboard.history.mu.Unlock()
		if st := s.activeStore(); st != nil {
			st.recordAudit(r.RemoteAddr, role, "clear_lookup_logs", st.version(), st.epoch(), "cleared in-memory DNS lookup history")
		}
		w.WriteHeader(200)
		return
	}
	rt := s.routes
	rt.mu.Lock()
	defer rt.mu.Unlock()
	cfg := s.activeStore().config()
	switch action {
	case "test":
		if rt.scan != nil || rt.resolving || secondsUntil(rt.nextTest) > 0 {
			http.Error(w, "busy", 429)
			return
		}
		rt.nextTest = time.Now().Add(time.Minute)
		rt.beginScan()
	case "resolve":
		host := r.Header.Get("X-Dashboard-Domain")
		if !slices.Contains(domains(), host) {
			http.Error(w, "domain", 400)
			return
		}
		if rt.resolving || rt.scan != nil || secondsUntil(rt.nextLookup) > 0 {
			http.Error(w, "busy", 429)
			return
		}
		rt.resolving = true
		rt.nextLookup = time.Now().Add(5 * time.Second)
		traceCtx := s.dashboard.tracing(context.Background(), "check")
		snapCfg := configFrom(traceCtx)
		go func() {
			var group sync.WaitGroup
			for _, line := range names {
				line := line
				if !snapCfg.enabled(line) {
					continue
				}
				group.Add(1)
				go func() {
					defer group.Done()
					resolve(traceCtx, line, host)
				}()
			}
			group.Wait()
			rt.mu.Lock()
			rt.resolving = false
			rt.lookupCount++
			rt.mu.Unlock()
		}()
	case "auto":
		rt.preferred = ""
		rt.preferredUntil = time.Time{}
	default:
		if !cfg.enabled(action) || !slices.Contains(names, action) || len(names) < 2 {
			http.Error(w, "line", 400)
			return
		}
		if time.Now().Before(rt.cool[action]) {
			http.Error(w, "cooldown", 409)
			return
		}
		rt.preferred = action
		rt.preferredUntil = time.Time{}
		if ttlStr := r.Header.Get("X-Dashboard-TTL"); ttlStr != "" {
			if sec, err := strconv.Atoi(ttlStr); err == nil && sec >= 10 && sec <= 86400 {
				rt.preferredUntil = time.Now().Add(time.Duration(sec) * time.Second)
			}
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

// serveAPIV1 implements structured management endpoints (/api/v1/*) with RBAC,
// config preview/diff, optimistic-lock apply, historical rollback, and audit inspection.
func writeConfigError(w http.ResponseWriter, err error) {
	code := http.StatusInsufficientStorage
	switch {
	case errors.Is(err, errInvalidConfig):
		code = 400
	case errors.Is(err, errRollbackUnavailable):
		code = 404
	case errors.Is(err, errVersionConflict), errors.Is(err, errListenerConflict):
		code = 409
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (s *server) serveAPIV1(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/auth/session" {
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		role := s.resolveRole(r)
		writeJSON(w, 200, map[string]any{
			"authenticated":   role != "",
			"role":            role,
			"tokenConfigured": s.hasConfiguredAuthTokens(),
			"controls":        s.dashboard != nil && s.dashboard.controls && s.hasConfiguredAuthTokens(),
		})
		return
	}
	role := s.resolveRole(r)
	if role == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	st := s.activeStore()
	if r.URL.Path == dnsControlURL {
		s.dnsControl(w, r, role)
		return
	}
	if r.URL.Path == "/api/v1/dns/preference" && s.picker != nil {
		s.picker.api(w, r, role)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/selection/") {
		s.selectionAPI(w, r, role)
		return
	}
	switch r.URL.Path {
	case "/api/v1/nodes/catalog":
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", 405)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(s.hub.catalog())
	case "/api/v1/nodes/regions":
		serveNodeRegions(w, r)
	case "/api/v1/capabilities":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		writeJSON(w, 200, map[string]any{
			"version":             buildVersion,
			"builtinRulesVersion": BuiltinRulesVersion,
			"role":                role,
			"tokenConfigured":     s.hasConfiguredAuthTokens(),
			"controls":            s.dashboard != nil && s.dashboard.controls && s.hasConfiguredAuthTokens() && (role == "admin" || role == "operator"),
			"persisting":          st.saving(),
			"lines":               len(names),
			"mode":                deploymentModeLabel(st.config()),
			"core":                map[string]any{"online": true},
			"webLocal":            map[string]any{"online": true},
			"telemetryDefault":    "disabled",
		})
	case "/api/v1/status":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		writeJSON(w, 200, s.status())
	case "/api/v1/audit":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		writeJSON(w, 200, map[string]any{"entries": st.auditSnapshot()})
	case "/api/v1/config/history":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		snaps := st.historySnapshots()
		items := make([]map[string]any, 0, len(snaps))
		for i := len(snaps) - 1; i >= 0; i-- {
			items = append(items, map[string]any{
				"version":     snaps[i].Version,
				"policyEpoch": snaps[i].PolicyEpoch,
				"updatedAt":   snaps[i].UpdatedAt,
				"action":      snaps[i].Action,
			})
		}
		writeJSON(w, 200, map[string]any{"currentVersion": st.version(), "policyEpoch": st.epoch(), "snapshots": items})
	case "/api/v1/config/preview", "/api/v1/config/apply":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if role != "admin" || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "admin control permission required"})
			return
		}
		var req struct {
			ExpectedVersion uint64    `json:"expectedVersion"`
			Settings        *settings `json:"settings"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, maxSettingsBytes+16384)).Decode(&req) != nil || req.Settings == nil {
			writeJSON(w, 400, map[string]string{"error": "invalid JSON payload"})
			return
		}
		req.Settings.normalize()
		if _, encErr := encodeVerifiedSettings(req.Settings, st.byteLimit()); encErr != nil {
			writeJSON(w, 400, map[string]string{"error": encErr.Error()})
			return
		}
		curSnap := st.snapshot()
		if req.ExpectedVersion != 0 && req.ExpectedVersion != curSnap.Version {
			writeConfigError(w, errVersionConflict)
			return
		}
		if _, err := encodeSnapshot(req.Settings, curSnap.Version+1, curSnap.PolicyEpoch+1, st.byteLimit()); err != nil {
			writeConfigError(w, err)
			return
		}
		diffs := diffSettings(curSnap.Settings, req.Settings)
		policyWillBump := !sameRoutingPolicy(curSnap.Settings, req.Settings)
		if r.URL.Path == "/api/v1/config/preview" {
			writeJSON(w, 200, map[string]any{
				"valid":          true,
				"currentVersion": curSnap.Version,
				"policyEpoch":    curSnap.PolicyEpoch,
				"policyWillBump": policyWillBump,
				"diffs":          diffs,
			})
			return
		}
		applied, err := s.applySettingsUpdate(req.Settings, "api_apply", r.RemoteAddr, role, req.ExpectedVersion, false)
		if err != nil {
			writeConfigError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"version":     applied.Version,
			"policyEpoch": applied.PolicyEpoch,
			"diffs":       diffs,
		})
	case "/api/v1/config/rollback":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if role != "admin" || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "admin control permission required"})
			return
		}
		var req struct {
			TargetVersion   uint64 `json:"targetVersion"`
			ExpectedVersion uint64 `json:"expectedVersion"`
		}
		if r.ContentLength != 0 && json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req) != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid rollback request"})
			return
		}
		chosen, base, err := st.rollbackTarget(req.TargetVersion)
		if err != nil {
			writeConfigError(w, err)
			return
		}
		if req.ExpectedVersion != 0 && req.ExpectedVersion != base {
			writeConfigError(w, errVersionConflict)
			return
		}
		snap, err := s.applySettingsUpdate(chosen, "rollback", r.RemoteAddr, role, base, true)
		if err != nil {
			writeConfigError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"version":     snap.Version,
			"policyEpoch": snap.PolicyEpoch,
			"settings":    snap.Settings,
		})
	case "/api/v1/platforms":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		writeJSON(w, 200, map[string]any{"platforms": listPlatformViews(st.config())})
	case "/api/v1/dns/records":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		writeJSON(w, 200, map[string]any{
			"records": dnsSvc.snapshotRecords(),
		})
	case "/api/v1/dns/clear":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if (role != "admin" && role != "operator") || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "operator permission required"})
			return
		}
		dnsSvc.clearRecords()
		s.dashboard.history.mu.Lock()
		s.dashboard.history.rows = nil
		s.dashboard.history.mu.Unlock()
		st.recordAudit(r.RemoteAddr, role, "clear_dns_records", st.version(), st.epoch(), "cleared DNS query records")
		writeJSON(w, 200, map[string]any{"ok": true})
	case "/api/v1/downloads":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		activeTasks, recentTasks := downloads.snapshot()
		writeJSON(w, 200, map[string]any{
			"active": activeTasks,
			"recent": recentTasks,
		})
	case "/api/v1/nodes":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		writeJSON(w, 200, map[string]any{
			"nodes":    nodes.snapshot(),
			"imported": nodes.importedSnapshot(),
		})
	case "/api/v1/nodes/import":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if role != "admin" || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "admin permission required"})
			return
		}
		var req struct {
			Category string `json:"category"`
			Text     string `json:"text"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 65536)).Decode(&req) != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid request"})
			return
		}
		added, ignored, errs := nodes.importTestNodes(req.Category, req.Text)
		st.recordAudit(r.RemoteAddr, role, "import_test_nodes", st.version(), st.epoch(), "imported isolated test nodes")
		writeJSON(w, 200, map[string]any{"added": added, "ignored": ignored, "errors": errs, "imported": nodes.importedSnapshot()})
	case "/api/v1/nodes/clear":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if role != "admin" || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "admin permission required"})
			return
		}
		var req struct {
			Category string `json:"category"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		nodes.clearImported(req.Category)
		st.recordAudit(r.RemoteAddr, role, "clear_imported_nodes", st.version(), st.epoch(), "cleared imported test nodes")
		writeJSON(w, 200, map[string]any{"ok": true})
	case "/api/v1/nodes/test":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if (role != "admin" && role != "operator") || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "operator permission required"})
			return
		}
		var req struct {
			Catalog    string   `json:"catalog"`
			Line       string   `json:"line"`
			Host       string   `json:"host"`
			IPs        []string `json:"ips"`
			TimeoutSec int      `json:"timeoutSec"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&req) != nil || len(req.IPs) == 0 || len(req.IPs) > 32 {
			writeJSON(w, 400, map[string]string{"error": "1..32 candidate IPs required"})
			return
		}
		cfg := st.config()
		line := req.Line
		if line == "" {
			line = names[0]
		}
		if !slices.Contains(names, line) || !cfg.enabled(line) {
			writeJSON(w, 400, map[string]string{"error": "selected line is invalid or disabled"})
			return
		}
		host := strings.TrimSpace(strings.ToLower(req.Host))
		if host == "" {
			host = benchHost
		}
		if !isApprovedDiagnosticDomain(cfg, host) {
			writeJSON(w, 400, map[string]string{"error": "host outside approved platform domains"})
			return
		}
		var ips []netip.Addr
		for _, raw := range req.IPs {
			ip, err := netip.ParseAddr(strings.TrimSpace(raw))
			if err != nil || !public(ip) {
				writeJSON(w, 400, map[string]string{"error": "all tested nodes must be valid public IPv4 addresses"})
				return
			}
			if !slices.Contains(ips, ip) {
				ips = append(ips, ip)
			}
		}
		catalog := req.Catalog != ""
		if catalog && (role != "admin" || !catalogPermits(s.hub.catalog(), req.Catalog, host, ips)) {
			writeJSON(w, 403, map[string]string{"error": "catalog selection not permitted"})
			return
		}
		s.hub.mu.Lock()
		busy := s.hub.trial.Running || s.hub.trial.Verifying || !s.manualProbe.CompareAndSwap(false, true)
		s.hub.mu.Unlock()
		if busy {
			writeJSON(w, 409, map[string]string{"error": "已有测速任务"})
			return
		}
		defer s.manualProbe.Store(false)
		results := s.runNodeProbes(r.Context(), line, host, ips, req.TimeoutSec, catalog)
		st.recordAudit(r.RemoteAddr, role, "test_nodes", st.version(), st.epoch(), "tested "+strconv.Itoa(len(ips))+" candidate nodes on "+line)
		writeJSON(w, 200, map[string]any{"line": line, "host": host, "results": results})
	case "/api/v1/jobs/cancel":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if (role != "admin" && role != "operator") || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "operator permission required"})
			return
		}
		s.routes.mu.Lock()
		canceled := false
		if s.routes.scanCancel != nil {
			s.routes.scanCancel()
			canceled = true
		}
		s.routes.nextTest = time.Time{}
		s.routes.mu.Unlock()
		s.hub.mu.Lock()
		if s.hub.cancel != nil {
			s.hub.cancel()
			canceled = true
		}
		s.hub.mu.Unlock()
		s.probeMu.Lock()
		if s.nodeProbeCancel != nil {
			s.nodeProbeCancel()
			canceled = true
		}
		s.probeMu.Unlock()
		st.recordAudit(r.RemoteAddr, role, "cancel_probe", st.version(), st.epoch(), "canceled running speed test")
		writeJSON(w, 200, map[string]any{"canceled": canceled})
	case "/api/v1/routeros/status":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		writeJSON(w, 200, s.ros.statusSnapshot())
	case "/api/v1/routeros/intent":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if role != "admin" || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "admin control permission required"})
			return
		}
		if rosPeerIP == "" || rosBridgeToken == "" {
			writeJSON(w, 503, map[string]string{"error": "RouterOS bridge is not configured on this container"})
			return
		}
		var req struct {
			Action  string `json:"action"`
			Target  string `json:"target"`
			Enabled *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid JSON payload"})
			return
		}
		intent, status, err := s.ros.enqueueIntent(req.Action, req.Target, req.Enabled, r.RemoteAddr)
		if err != nil {
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		st.recordAudit(r.RemoteAddr, role, "routeros_intent_queue", st.version(), st.epoch(),
			fmt.Sprintf("%s %s target=%s", intent.ID, intent.Action, intent.Target))
		writeJSON(w, status, map[string]any{"ok": true, "intent": intent})
	case "/api/v1/routeros/cli-plan":
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		if !sameOriginWriteAllowed(r) {
			writeJSON(w, 403, map[string]string{"error": "same-origin required"})
			return
		}
		var req rosCLIPlanReq
		if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid CLI plan request"})
			return
		}
		script, err := buildRouterOSCLIPlan(req)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"script": script})
	case "/api/v1/diagnostics":
		if r.Method != "GET" {
			http.Error(w, "GET only", 405)
			return
		}
		stSnap := s.status()
		writeJSON(w, 200, map[string]any{
			"exportedAt":          time.Now().UnixMilli(),
			"version":             buildVersion,
			"builtinRulesVersion": BuiltinRulesVersion,
			"configVersion":       stSnap.ConfigVersion,
			"policyEpoch":         stSnap.PolicyEpoch,
			"staleDrops":          stSnap.StaleDrops,
			"memory":              stSnap.Memory,
			"lines":               stSnap.Lines,
			"audits":              redactAuditEntries(stSnap.Audits),
			"platforms":           listPlatformViews(st.config()),
			"components": map[string]any{
				"core":  map[string]any{"name": "Xbox Download Proxy Core", "version": buildVersion, "online": true},
				"webUI": map[string]any{"name": "Xbox Download Proxy Web Platform", "version": buildVersion, "embedded": true},
			},
			"note": "Desensitized diagnostic bundle. No tokens, router credentials, or signed query strings are included.",
		})
	default:
		http.NotFound(w, r)
	}
}

func redactAuditEntries(in []auditEntry) []auditEntry {
	out := make([]auditEntry, len(in))
	for i, a := range in {
		if qIdx := strings.IndexByte(a.Summary, '?'); qIdx >= 0 {
			a.Summary = a.Summary[:qIdx] + "?[REDACTED]"
		}
		out[i] = a
	}
	return out
}

func isApprovedDiagnosticDomain(cfg *settings, dom string) bool {
	if slices.Contains(domains(), dom) {
		return true
	}
	for _, spec := range builtinPlatforms {
		for _, d := range spec.Domains {
			if strings.TrimSpace(d) == dom {
				return true
			}
		}
	}
	if cfg != nil {
		if _, ok := findBestDNSRule(cfg.DNSRules, dom); ok {
			return true
		}
	}
	return false
}

func deploymentModeLabel(c *settings) string {
	if len(names) == 1 && names[0] == "direct" {
		return "default_single"
	}
	if len(names) == 1 {
		return "bound_single"
	}
	if c != nil && c.count() == 1 {
		return "degraded_single"
	}
	switch len(names) {
	case 2:
		return "dual_line"
	case 3:
		return "triple_line"
	default:
		return "multi_line"
	}
}
