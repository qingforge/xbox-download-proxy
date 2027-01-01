package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	rosMaxTelemetryBytes = 32 * 1024
	rosMaxWANs           = 16
	rosMaxIntentHistory  = 20
	rosIntentTTL         = 30 * time.Second
	rosStaleThreshold    = 60 * time.Second
)

var rosSafeIdentRE = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,32}$`)

type routerOSWAN struct {
	Name         string `json:"name"`
	Type         string `json:"type,omitempty"`
	Running      bool   `json:"running"`
	Disabled     bool   `json:"disabled"`
	SourceIP     string `json:"sourceIp,omitempty"`
	LineName     string `json:"lineName,omitempty"`
	RoutingTable string `json:"routingTable,omitempty"`
	PublicIP     string `json:"publicIp,omitempty"`
	Uptime       string `json:"uptime,omitempty"`
	RxBps        int64  `json:"rxBps"`
	TxBps        int64  `json:"txBps"`
}

type routerOSTelemetry struct {
	Identity         string        `json:"identity"`
	Version          string        `json:"version"`
	Board            string        `json:"board,omitempty"`
	Uptime           string        `json:"uptime,omitempty"`
	CPULoad          int           `json:"cpuLoad"`
	FreeMemoryBytes  int64         `json:"freeMemoryBytes"`
	TotalMemoryBytes int64         `json:"totalMemoryBytes"`
	ContainerName    string        `json:"containerName,omitempty"`
	ContainerStatus  string        `json:"containerStatus,omitempty"`
	VethName         string        `json:"vethName,omitempty"`
	VethAddresses    []string      `json:"vethAddresses,omitempty"`
	WANs             []routerOSWAN `json:"wans"`
	UpdatedAt        int64         `json:"updatedAt"`
}

type routerOSIntent struct {
	ID            string `json:"id"`
	Action        string `json:"action"`
	Target        string `json:"target,omitempty"`
	Enabled       *bool  `json:"enabled,omitempty"`
	CreatedAt     int64  `json:"createdAt"`
	ExpiresAt     int64  `json:"expiresAt"`
	Actor         string `json:"actor,omitempty"`
	State         string `json:"state"` // pending | dispatched | succeeded | failed | expired
	ResultMessage string `json:"resultMessage,omitempty"`
	CompletedAt   int64  `json:"completedAt,omitempty"`
}

type routerOSBridge struct {
	mu        sync.Mutex
	telemetry *routerOSTelemetry
	seq       uint64
	active    *routerOSIntent
	history   []routerOSIntent
	now       func() time.Time
}

func (b *routerOSBridge) clock() time.Time {
	if b != nil && b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (b *routerOSBridge) expireLocked(now time.Time) {
	if b.active == nil {
		return
	}
	if now.UnixMilli() > b.active.ExpiresAt {
		expired := *b.active
		expired.State = "expired"
		expired.ResultMessage = "RouterOS 未在有效期内拉取或回执该意向"
		expired.CompletedAt = now.UnixMilli()
		b.recordHistoryLocked(expired)
		b.active = nil
	}
}

func (b *routerOSBridge) recordHistoryLocked(item routerOSIntent) {
	if len(b.history) >= rosMaxIntentHistory {
		b.history = b.history[:rosMaxIntentHistory-1]
	}
	b.history = append([]routerOSIntent{item}, b.history...)
}

func sanitizeROSShort(s string, maxLen int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s))
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return s
}

func (b *routerOSBridge) updateTelemetry(in routerOSTelemetry) (*routerOSTelemetry, error) {
	if len(in.WANs) > rosMaxWANs {
		return nil, fmt.Errorf("too many WAN interfaces (max %d)", rosMaxWANs)
	}
	clean := routerOSTelemetry{
		Identity:         sanitizeROSShort(in.Identity, 64),
		Version:          sanitizeROSShort(in.Version, 32),
		Board:            sanitizeROSShort(in.Board, 64),
		Uptime:           sanitizeROSShort(in.Uptime, 32),
		CPULoad:          min(max(in.CPULoad, 0), 100),
		FreeMemoryBytes:  max(in.FreeMemoryBytes, int64(0)),
		TotalMemoryBytes: max(in.TotalMemoryBytes, int64(0)),
		ContainerName:    sanitizeROSShort(in.ContainerName, 64),
		ContainerStatus:  sanitizeROSShort(in.ContainerStatus, 32),
		VethName:         sanitizeROSShort(in.VethName, 64),
		UpdatedAt:        b.clock().UnixMilli(),
	}
	for i, addr := range in.VethAddresses {
		if i >= maxLines+2 {
			break
		}
		if a := sanitizeROSShort(addr, 32); a != "" {
			clean.VethAddresses = append(clean.VethAddresses, a)
		}
	}
	// Map source IP -> proxy line name automatically when RouterOS reports sourceIp.
	srcToLine := map[string]string{}
	for name, ip := range source {
		if ip != "" && ip != "0.0.0.0" {
			srcToLine[ip] = name
		}
	}
	clean.WANs = make([]routerOSWAN, 0, len(in.WANs))
	for _, w := range in.WANs {
		name := sanitizeROSShort(w.Name, 32)
		if name == "" {
			continue
		}
		srcIP := sanitizeROSShort(w.SourceIP, 32)
		if srcIP != "" {
			if a, err := netip.ParseAddr(srcIP); err != nil || !a.Is4() {
				srcIP = ""
			}
		}
		pubIP := sanitizeROSShort(w.PublicIP, 32)
		if pubIP != "" {
			if a, err := netip.ParseAddr(pubIP); err != nil || !a.Is4() {
				pubIP = ""
			}
		}
		lineName := sanitizeROSShort(w.LineName, 32)
		if lineName == "" && srcIP != "" {
			lineName = srcToLine[srcIP]
		}
		clean.WANs = append(clean.WANs, routerOSWAN{
			Name:         name,
			Type:         sanitizeROSShort(w.Type, 16),
			Running:      w.Running,
			Disabled:     w.Disabled,
			SourceIP:     srcIP,
			LineName:     lineName,
			RoutingTable: sanitizeROSShort(w.RoutingTable, 32),
			PublicIP:     pubIP,
			Uptime:       sanitizeROSShort(w.Uptime, 32),
			RxBps:        max(w.RxBps, int64(0)),
			TxBps:        max(w.TxBps, int64(0)),
		})
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.telemetry = &clean
	cp := clean
	return &cp, nil
}

func (b *routerOSBridge) enqueueIntent(action, target string, enabled *bool, actor string) (routerOSIntent, int, error) {
	action = strings.TrimSpace(action)
	target = strings.TrimSpace(target)
	switch action {
	case "redial_wan":
		if !rosSafeIdentRE.MatchString(target) {
			return routerOSIntent{}, http.StatusBadRequest, fmt.Errorf("redial_wan requires a valid WAN interface name")
		}
	case "toggle_wan_route":
		if !rosSafeIdentRE.MatchString(target) || enabled == nil {
			return routerOSIntent{}, http.StatusBadRequest, fmt.Errorf("toggle_wan_route requires a valid target and enabled flag")
		}
	case "restart_proxy":
		target = ""
		enabled = nil
	default:
		return routerOSIntent{}, http.StatusBadRequest, fmt.Errorf("unsupported action %q; allowed: redial_wan, toggle_wan_route, restart_proxy", action)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	b.expireLocked(now)
	if b.active != nil {
		return routerOSIntent{}, http.StatusConflict, fmt.Errorf("another RouterOS intent (%s: %s) is already in progress", b.active.ID, b.active.Action)
	}
	// Anti-lockout guard: never redial or disable the last active WAN reported by RouterOS.
	if b.telemetry != nil && len(b.telemetry.WANs) > 0 {
		if action == "redial_wan" || (action == "toggle_wan_route" && enabled != nil && !*enabled) {
			activeOther := 0
			matched := false
			for _, w := range b.telemetry.WANs {
				isTarget := w.Name == target || (w.RoutingTable != "" && w.RoutingTable == target)
				if isTarget {
					matched = true
					continue
				}
				if w.Running && !w.Disabled {
					activeOther++
				}
			}
			if matched && activeOther == 0 {
				return routerOSIntent{}, http.StatusConflict, fmt.Errorf("refusing to %s %q: it is the last active WAN (anti-lockout protection)", action, target)
			}
		}
	}

	b.seq++
	item := routerOSIntent{
		ID:        fmt.Sprintf("ros-%d", b.seq),
		Action:    action,
		Target:    target,
		Enabled:   enabled,
		CreatedAt: now.UnixMilli(),
		ExpiresAt: now.Add(rosIntentTTL).UnixMilli(),
		Actor:     actor,
		State:     "pending",
	}
	b.active = &item
	return item, http.StatusAccepted, nil
}

func (b *routerOSBridge) pullPendingIntent() *routerOSIntent {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	b.expireLocked(now)
	if b.active == nil || b.active.State != "pending" {
		return nil
	}
	b.active.State = "dispatched"
	cp := *b.active
	return &cp
}

func (b *routerOSBridge) completeIntent(id string, ok bool, message string) (routerOSIntent, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return routerOSIntent{}, fmt.Errorf("missing intent id")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	b.expireLocked(now)
	if b.active == nil || b.active.ID != id {
		return routerOSIntent{}, fmt.Errorf("no active intent matching %q", id)
	}
	done := *b.active
	if ok {
		done.State = "succeeded"
	} else {
		done.State = "failed"
	}
	done.ResultMessage = sanitizeROSShort(message, 200)
	done.CompletedAt = now.UnixMilli()
	b.recordHistoryLocked(done)
	b.active = nil
	return done, nil
}

func (b *routerOSBridge) statusSnapshot() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	b.expireLocked(now)
	enabled := rosPeerIP != "" && rosBridgeToken != ""
	online := false
	var ageSec int64 = -1
	var teleCopy *routerOSTelemetry
	if b.telemetry != nil {
		cp := *b.telemetry
		cp.WANs = append([]routerOSWAN(nil), b.telemetry.WANs...)
		cp.VethAddresses = append([]string(nil), b.telemetry.VethAddresses...)
		teleCopy = &cp
		age := now.Sub(time.UnixMilli(cp.UpdatedAt))
		if age < 0 {
			age = 0
		}
		ageSec = int64(age.Seconds())
		online = age <= rosStaleThreshold
	}
	var activeCopy *routerOSIntent
	if b.active != nil {
		cp := *b.active
		activeCopy = &cp
	}
	hist := append([]routerOSIntent(nil), b.history...)
	return map[string]any{
		"enabled":         enabled,
		"peer":            rosPeerIP,
		"online":          online,
		"staleSeconds":    ageSec,
		"telemetry":       teleCopy,
		"pendingIntent":   activeCopy,
		"recentIntents":   hist,
		"allowedActions":  []string{"redial_wan", "toggle_wan_route", "restart_proxy"},
		"zeroCredentials": true,
	}
}

func (s *server) isRouterOSAgentRequest(r *http.Request) bool {
	if r.URL.IsAbs() {
		return false
	}
	switch r.URL.Path {
	case "/api/v1/routeros/telemetry":
		return r.Method == "POST"
	case "/api/v1/routeros/intent":
		return r.Method == "GET"
	case "/api/v1/routeros/result":
		return r.Method == "POST"
	default:
		return false
	}
}

func (s *server) serveRouterOSAgent(w http.ResponseWriter, r *http.Request, peerIP string) {
	if rosPeerIP == "" || rosBridgeToken == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "RouterOS bridge is not configured"})
		return
	}
	if peerIP != rosPeerIP {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "peer IP not authorized for RouterOS bridge"})
		return
	}
	tok := strings.TrimSpace(r.Header.Get("X-RouterOS-Token"))
	if tok == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			tok = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if !constantTimeTokenMatch(tok, rosBridgeToken) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid RouterOS bridge token"})
		return
	}

	switch r.URL.Path {
	case "/api/v1/routeros/telemetry":
		var payload routerOSTelemetry
		if err := json.NewDecoder(io.LimitReader(r.Body, rosMaxTelemetryBytes)).Decode(&payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid telemetry JSON"})
			return
		}
		saved, err := s.ros.updateTelemetry(payload)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updatedAt": saved.UpdatedAt, "wans": len(saved.WANs)})

	case "/api/v1/routeros/intent":
		intent := s.ros.pullPendingIntent()
		if r.URL.Query().Get("format") == "kv" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if intent == nil {
				_, _ = io.WriteString(w, "none\n")
				return
			}
			en := ""
			if intent.Enabled != nil {
				en = strconv.FormatBool(*intent.Enabled)
			}
			_, _ = fmt.Fprintf(w, "id=%s\naction=%s\ntarget=%s\nenabled=%s\n", intent.ID, intent.Action, intent.Target, en)
			return
		}
		if intent == nil {
			writeJSON(w, http.StatusOK, map[string]any{"hasIntent": false})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"hasIntent": true, "intent": intent})

	case "/api/v1/routeros/result":
		var req struct {
			ID      string `json:"id"`
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid result JSON"})
			return
		}
		done, err := s.ros.completeIntent(req.ID, req.OK, req.Message)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		if st := s.activeStore(); st != nil {
			st.recordAudit(peerIP, "routeros-agent", "routeros_intent_"+done.State, st.version(), st.epoch(),
				fmt.Sprintf("%s %s (%s): %s", done.ID, done.Action, done.Target, done.ResultMessage))
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "intent": done})
	}
}

type rosCLILineSpec struct {
	SourceIP     string `json:"sourceIp"`
	WANInterface string `json:"wanInterface"`
	RoutingTable string `json:"routingTable"`
	Label        string `json:"label"`
}

type rosCLIPlanReq struct {
	VethName      string           `json:"vethName"`
	Gateway       string           `json:"gateway"`
	PrefixLen     int              `json:"prefixLen"`
	ListenIP      string           `json:"listenIp"`
	ContainerName string           `json:"containerName"`
	EnvListName   string           `json:"envListName"`
	Lines         []rosCLILineSpec `json:"lines"`
}

func buildRouterOSCLIPlan(req rosCLIPlanReq) (string, error) {
	veth := strings.TrimSpace(req.VethName)
	if veth == "" {
		veth = "veth-xbox-download-proxy"
	}
	if !rosSafeIdentRE.MatchString(veth) {
		return "", fmt.Errorf("invalid vethName")
	}
	cname := strings.TrimSpace(req.ContainerName)
	if cname == "" {
		cname = "xbox-download-proxy"
	}
	if !rosSafeIdentRE.MatchString(cname) {
		return "", fmt.Errorf("invalid containerName")
	}
	envName := strings.TrimSpace(req.EnvListName)
	if envName == "" {
		envName = cname
	}
	if !rosSafeIdentRE.MatchString(envName) {
		return "", fmt.Errorf("invalid envListName")
	}
	prefix := req.PrefixLen
	if prefix == 0 {
		prefix = 29
	}
	if prefix < 16 || prefix > 30 {
		return "", fmt.Errorf("prefixLen must be between 16 and 30")
	}
	gw, err := netip.ParseAddr(strings.TrimSpace(req.Gateway))
	if err != nil || !gw.Is4() || !gw.IsPrivate() {
		return "", fmt.Errorf("gateway must be a private IPv4 address")
	}
	listenAddr, err := netip.ParseAddr(strings.TrimSpace(req.ListenIP))
	if err != nil || !listenAddr.Is4() || !listenAddr.IsPrivate() {
		return "", fmt.Errorf("listenIp must be a private IPv4 address")
	}
	if len(req.Lines) == 0 || len(req.Lines) > maxLines {
		return "", fmt.Errorf("lines must contain 1 to %d entries", maxLines)
	}

	seenIP := map[netip.Addr]bool{gw: true, listenAddr: true}
	seenTable := map[string]bool{}
	vethAddrs := []string{fmt.Sprintf("%s/%d", listenAddr, prefix)}
	sources := make([]string, 0, len(req.Lines))
	labels := make([]string, 0, len(req.Lines))

	var b strings.Builder
	b.WriteString("# Xbox Download Proxy — RouterOS v7 多线策略路由与容器配置脚本（人工复核后粘贴到 WinBox Terminal）\n")
	b.WriteString("# 安全说明：不在容器内保存 RouterOS 管理员密码或 SSH 私钥。\n\n")

	for i, ln := range req.Lines {
		ip, err := netip.ParseAddr(strings.TrimSpace(ln.SourceIP))
		if err != nil || !ip.Is4() || !ip.IsPrivate() || seenIP[ip] {
			return "", fmt.Errorf("line %d: invalid or duplicate private IPv4 sourceIp", i+1)
		}
		seenIP[ip] = true
		wan := strings.TrimSpace(ln.WANInterface)
		if !rosSafeIdentRE.MatchString(wan) {
			return "", fmt.Errorf("line %d: invalid wanInterface", i+1)
		}
		tbl := strings.TrimSpace(ln.RoutingTable)
		if tbl == "" {
			tbl = fmt.Sprintf("to-xbox-%d", i+1)
		}
		if !rosSafeIdentRE.MatchString(tbl) || seenTable[tbl] {
			return "", fmt.Errorf("line %d: invalid or duplicate routingTable", i+1)
		}
		seenTable[tbl] = true
		lbl := sanitizeROSShort(ln.Label, 24)
		if lbl == "" {
			lbl = wan
		}
		lbl = strings.ReplaceAll(lbl, `"`, "")
		lbl = strings.ReplaceAll(lbl, ",", "")
		vethAddrs = append(vethAddrs, fmt.Sprintf("%s/%d", ip, prefix))
		sources = append(sources, ip.String())
		labels = append(labels, lbl)
	}

	b.WriteString("# 1. 配置容器 VETH 多源地址\n")
	fmt.Fprintf(&b, "/interface/veth/set [find name=\"%s\"] address=%s gateway=%s\n\n",
		veth, strings.Join(vethAddrs, ","), gw)

	b.WriteString("# 2. 配置每条线路独立路由表与源地址策略路由\n")
	for i, ln := range req.Lines {
		ip := strings.TrimSpace(ln.SourceIP)
		wan := strings.TrimSpace(ln.WANInterface)
		tbl := strings.TrimSpace(ln.RoutingTable)
		if tbl == "" {
			tbl = fmt.Sprintf("to-xbox-%d", i+1)
		}
		fmt.Fprintf(&b, ":if ([:len [/routing/table/find name=\"%s\"]] = 0) do={ /routing/table/add name=\"%s\" fib }\n", tbl, tbl)
		fmt.Fprintf(&b, "/ip/route/remove [find routing-table=\"%s\" comment=\"xbox-proxy-wan\"]\n", tbl)
		fmt.Fprintf(&b, "/ip/route/add dst-address=0.0.0.0/0 gateway=\"%s\" routing-table=\"%s\" comment=\"xbox-proxy-wan\"\n", wan, tbl)
		fmt.Fprintf(&b, "/routing/rule/remove [find src-address=\"%s/32\" comment=\"xbox-proxy-wan\"]\n", ip)
		fmt.Fprintf(&b, "/routing/rule/add src-address=%s/32 action=lookup-only-in-table table=\"%s\" comment=\"xbox-proxy-wan\"\n", ip, tbl)
	}

	b.WriteString("\n# 3. 更新容器多线环境变量（可选同时开启 RouterOS 遥测与白名单桥接）\n")
	fmt.Fprintf(&b, "/container/envs/remove [find name=\"%s\" key=\"XBOX_DOWNLOAD_PROXY_SOURCES\"]\n", envName)
	fmt.Fprintf(&b, "/container/envs/add name=\"%s\" key=\"XBOX_DOWNLOAD_PROXY_SOURCES\" value=\"%s\"\n", envName, strings.Join(sources, ","))
	fmt.Fprintf(&b, "/container/envs/remove [find name=\"%s\" key=\"XBOX_DOWNLOAD_PROXY_LINE_LABELS\"]\n", envName)
	fmt.Fprintf(&b, "/container/envs/add name=\"%s\" key=\"XBOX_DOWNLOAD_PROXY_LINE_LABELS\" value=\"%s\"\n", envName, strings.Join(labels, ","))
	fmt.Fprintf(&b, "# 若需启用 WebUI 实时读取 RouterOS 多线与白名单控制，请先取消以下两行注释并替换为 ≥16 位随机密钥：\n")
	fmt.Fprintf(&b, "# /container/envs/add name=\"%s\" key=\"XBOX_DOWNLOAD_PROXY_ROS_PEER\" value=\"%s\"\n", envName, gw)
	fmt.Fprintf(&b, "# /container/envs/add name=\"%s\" key=\"XBOX_DOWNLOAD_PROXY_ROS_TOKEN\" value=\"<REPLACE-WITH-32-CHAR-RANDOM-TOKEN>\"\n\n", envName)

	b.WriteString("# 4. 重启容器使新多线配置生效\n")
	fmt.Fprintf(&b, "/container/stop [find name=\"%s\"]\n", cname)
	b.WriteString(":delay 2s\n")
	fmt.Fprintf(&b, "/container/start [find name=\"%s\"]\n", cname)
	return b.String(), nil
}
