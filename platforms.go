package main

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

const BuiltinRulesVersion = "2026.12.2"

const (
	VerifyProxiable = "proxiable" // 可代理（支持显式 HTTP Range 代理与调度）
)

type platformSpec struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	DefaultEnabled    bool     `json:"defaultEnabled"`
	VerificationLevel string   `json:"verificationLevel"`
	ProtocolNote      string   `json:"protocolNote"`
	CoverageBoundary  string   `json:"coverageBoundary"`
	Domains           []string `json:"domains"`
	ExcludedDomains   []string `json:"excludedDomains,omitempty"`
	HTTPProxiable     bool     `json:"httpProxiable"`
	PreserveAuthority bool     `json:"preserveAuthority"`
	TestURL           string   `json:"testUrl,omitempty"`
}

type platformTraffic struct {
	Requests  uint64 `json:"requests"`
	Bytes     uint64 `json:"bytes"`
	Failovers uint64 `json:"failovers"`
}

type platformStatusView struct {
	platformSpec
	GroupID       string          `json:"groupId"`
	Enabled       bool            `json:"enabled"`
	Action        string          `json:"action"`
	PreferredLine string          `json:"preferredLine"`
	FailPolicy    string          `json:"failPolicy"`
	Stats         platformTraffic `json:"stats"`
}

// Converged to the 4 verified HTTP-proxiable core game download platforms.
var builtinPlatforms = []platformSpec{
	{
		ID:                "xbox-global",
		Name:              "Xbox 全球下载",
		DefaultEnabled:    true,
		VerificationLevel: VerifyProxiable,
		ProtocolNote:      "HTTP 明文分段下载（签名链接与条件请求保留原域名，普通请求可按规则映射至国内 CDN）",
		CoverageBoundary:  "覆盖 8 个 Xbox 全球下载主机，排除 4 个更新与发现控制域名",
		Domains: []string{
			"assets1.xboxlive.com", "assets2.xboxlive.com",
			"xvcf1.xboxlive.com", "xvcf2.xboxlive.com",
			"d1.xboxlive.com", "d2.xboxlive.com",
			"dlassets.xboxlive.com", "dlassets2.xboxlive.com",
		},
		ExcludedDomains: []string{
			"xnotify.xboxlive.com", "title.mgt.xboxlive.com",
			"ctldl.windowsupdate.com", "wustat.windows.com",
		},
		HTTPProxiable:     true,
		PreserveAuthority: false,
		TestURL:           "http://assets1.xboxlive.com/Z/routing/extraextralarge.txt",
	},
	{
		ID:                "xbox-cn",
		Name:              "Xbox 中国大陆下载",
		DefaultEnabled:    true,
		VerificationLevel: VerifyProxiable,
		ProtocolNote:      "HTTP 明文分段下载 + 内置 296 块 SHA-256 完整性基准测速",
		CoverageBoundary:  "覆盖 6 个 Xbox 中国大陆内容分发主机",
		Domains: []string{
			"assets1.xboxlive.cn", "assets2.xboxlive.cn",
			"d1.xboxlive.cn", "d2.xboxlive.cn",
			"dlassets.xboxlive.cn", "dlassets2.xboxlive.cn",
		},
		HTTPProxiable:     true,
		PreserveAuthority: true,
		TestURL:           "http://assets1.xboxlive.cn/Z/routing/extraextralarge.txt",
	},
	{
		ID:                "ms-store",
		Name:              "Microsoft Store",
		DefaultEnabled:    false,
		VerificationLevel: VerifyProxiable,
		ProtocolNote:      "HTTP 明文带动态签名参数分段下载（保留原始域名与完整查询串）",
		CoverageBoundary:  "覆盖 3 个微软商店应用交付域名；不代理商店登录与凭据接口",
		Domains: []string{
			"tlu.dl.delivery.mp.microsoft.com",
			"dl.delivery.mp.microsoft.com",
			"emdl.ws.microsoft.com",
		},
		HTTPProxiable:     true,
		PreserveAuthority: true,
	},
	{
		ID:                "playstation",
		Name:              "PlayStation",
		DefaultEnabled:    false,
		VerificationLevel: VerifyProxiable,
		ProtocolNote:      "PKG 明文 HTTP 分段请求显式代理，PSN 账号与 HTTPS 接口保持直连",
		CoverageBoundary:  "覆盖 4 个 PlayStation 下载 CDN 主机",
		Domains: []string{
			"gs2.ww.prod.dl.playstation.net",
			"zeus.dl.playstation.net",
			"ares.dl.playstation.net",
			"poseidon.dl.playstation.net",
		},
		HTTPProxiable:     true,
		PreserveAuthority: true,
	},
}

type platformStatsStore struct {
	mu    sync.Mutex
	items map[string]*platformTraffic
}

var platformMetrics = platformStatsStore{
	items: map[string]*platformTraffic{},
}

func (ps *platformStatsStore) record(id string, bytes int64, failover bool) {
	if id == "" {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	t := ps.items[id]
	if t == nil {
		t = &platformTraffic{}
		ps.items[id] = t
	}
	t.Requests++
	if bytes > 0 {
		t.Bytes += uint64(bytes)
	}
	if failover {
		t.Failovers++
	}
}

func (ps *platformStatsStore) snapshot(id string) platformTraffic {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if t := ps.items[id]; t != nil {
		return *t
	}
	return platformTraffic{}
}

func effectivePlatformPolicy(cfg *settings, spec platformSpec) platformPolicy {
	pol := platformPolicy{
		Enabled:    spec.DefaultEnabled,
		Action:     "proxy",
		FailPolicy: "failover",
	}
	if cfg != nil && cfg.Platforms != nil {
		if user, ok := cfg.Platforms[spec.ID]; ok {
			pol = user
			if pol.Action == "" {
				pol.Action = "proxy"
			}
			if pol.FailPolicy == "" {
				pol.FailPolicy = "failover"
			}
		}
	}
	return pol
}

func platformGroupLabel(id string) string {
	switch id {
	case "xbox-global":
		return "group-1-xbox-global"
	case "xbox-cn":
		return "group-2-xbox-cn"
	case "ms-store":
		return "group-3-ms-store"
	case "playstation":
		return "group-4-playstation"
	default:
		return id
	}
}

func listPlatformViews(cfg *settings) []platformStatusView {
	out := make([]platformStatusView, 0, len(builtinPlatforms))
	for _, spec := range builtinPlatforms {
		pol := effectivePlatformPolicy(cfg, spec)
		out = append(out, platformStatusView{
			platformSpec:  spec,
			GroupID:       platformGroupLabel(spec.ID),
			Enabled:       pol.Enabled,
			Action:        pol.Action,
			PreferredLine: pol.PreferredLine,
			FailPolicy:    pol.FailPolicy,
			Stats:         platformMetrics.snapshot(spec.ID),
		})
	}
	return out
}

func findPlatformSpec(id string) (platformSpec, bool) {
	for _, p := range builtinPlatforms {
		if p.ID == id {
			return p, true
		}
	}
	return platformSpec{}, false
}

func matchPlatformForAuthority(cleanHost string) (spec platformSpec, matched bool, excluded bool) {
	h := strings.ToLower(strings.TrimSpace(cleanHost))
	if h == "" {
		return platformSpec{}, false, false
	}
	for _, p := range builtinPlatforms {
		for _, ex := range p.ExcludedDomains {
			if h == ex {
				return p, false, true
			}
		}
		for _, d := range p.Domains {
			if h == d {
				return p, true, false
			}
		}
	}
	return platformSpec{}, false, false
}

type routeDecision struct {
	Allowed          bool   `json:"allowed"`
	Action           string `json:"action"` // "proxy", "direct", "redirect", "observe", "deny"
	StatusCode       int    `json:"statusCode"`
	OrigHost         string `json:"origHost"`
	TargetHost       string `json:"targetHost,omitempty"`
	PlatformID       string `json:"platformId,omitempty"`
	TargetPlatformID string `json:"targetPlatformId,omitempty"`
	PreferredLine    string `json:"preferredLine,omitempty"`
	StrictLine       bool   `json:"strictLine"`
	PreserveSigned   bool   `json:"preserveSigned"`
	RedirectURL      string `json:"redirectUrl,omitempty"`
	BypassHint       string `json:"bypassHint,omitempty"`
	MatchedRule      string `json:"matchedRule,omitempty"`
	Reason           string `json:"reason"`
}

func hasConditionalHeaders(hdr http.Header) bool {
	if hdr == nil {
		return false
	}
	for _, k := range []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "If-Range"} {
		if hdr.Get(k) != "" {
			return true
		}
	}
	return false
}

// evaluateRequestPolicy is the single source of truth for request admission,
// platform action, domain mapping, and preferred/strict line policy.
func evaluateRequestPolicy(cfg *settings, method, rawAuthority, rawURI string, hdr http.Header, now time.Time) routeDecision {
	return evaluateDownloadPolicy(cfg, method, rawAuthority, rawURI, hdr, now, false)
}

// internalProbe is only set by the in-process domain verification handler.
// The public speed object inherits the PlayStation platform policy without
// adding its authority to the client-facing proxy allowlist.
func evaluateDownloadPolicy(cfg *settings, method, rawAuthority, rawURI string, hdr http.Header, now time.Time, internalProbe bool) routeDecision {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = "GET"
	}
	if m != "GET" && m != "HEAD" {
		return routeDecision{Action: "deny", StatusCode: http.StatusMethodNotAllowed, Reason: "method_not_allowed"}
	}
	auth := strings.ToLower(strings.TrimSpace(rawAuthority))
	if strings.Contains(auth, "@") || auth == "" {
		return routeDecision{Action: "deny", StatusCode: http.StatusForbidden, Reason: "invalid_authority"}
	}
	cleanHost := auth
	if strings.Contains(auth, ":") {
		if strings.HasSuffix(auth, ":80") {
			cleanHost = strings.TrimSuffix(auth, ":80")
		} else {
			return routeDecision{Action: "deny", StatusCode: http.StatusForbidden, OrigHost: auth, Reason: "non_http_port_denied"}
		}
	}
	cleanPath := rawURI
	rawQuery := ""
	if qIdx := strings.IndexByte(rawURI, '?'); qIdx >= 0 {
		cleanPath = rawURI[:qIdx]
		rawQuery = rawURI[qIdx+1:]
	}
	if cleanPath == "" {
		cleanPath = "/"
	}
	if !strings.HasPrefix(cleanPath, "/") {
		return routeDecision{Action: "deny", StatusCode: http.StatusForbidden, OrigHost: cleanHost, Reason: "invalid_request_path"}
	}

	preserveOrig := rawQuery != "" || hasConditionalHeaders(hdr)

	origSpec, found, isExcluded := matchPlatformForAuthority(cleanHost)
	if internalProbe && cleanHost == psNetworkHost && !found && !isExcluded && m == "GET" && hdr.Get("Range") == "bytes=0-1048575" {
		if uri, _ := probeTarget(cleanHost); uri == rawURI {
			origSpec, found = findPlatformSpec("playstation")
		}
	}
	if !found || isExcluded {
		reason := "host_not_in_allowlist"
		if isExcluded {
			reason = "excluded_control_domain"
		}
		return routeDecision{
			Action:     "deny",
			StatusCode: http.StatusForbidden,
			OrigHost:   cleanHost,
			PlatformID: origSpec.ID,
			Reason:     reason,
		}
	}

	origPol := effectivePlatformPolicy(cfg, origSpec)
	dec := routeDecision{
		OrigHost:       cleanHost,
		PlatformID:     origSpec.ID,
		PreferredLine:  origPol.PreferredLine,
		StrictLine:     origPol.FailPolicy == "strict" && origPol.PreferredLine != "",
		PreserveSigned: preserveOrig,
		MatchedRule:    "platform:" + origSpec.ID,
	}

	if !origPol.Enabled {
		dec.Action = "deny"
		dec.StatusCode = http.StatusForbidden
		dec.Reason = "platform_disabled"
		return dec
	}

	switch origPol.Action {
	case "observe":
		dec.Action = "observe"
		dec.StatusCode = http.StatusMisdirectedRequest
		dec.Reason = "observe_only_mode"
		dec.BypassHint = "direct://" + cleanHost
		return dec
	case "direct":
		dec.Action = "direct"
		dec.StatusCode = http.StatusMisdirectedRequest
		dec.Reason = "client_direct_policy"
		dec.BypassHint = "direct://" + cleanHost
		return dec
	case "redirect":
		mapped, hasMap := hosts[cleanHost]
		cnSpec, hasCN := findPlatformSpec("xbox-cn")
		cnPol := effectivePlatformPolicy(cfg, cnSpec)
		if !hasMap || preserveOrig || (cfg != nil && cfg.Original[cleanHost]) || !hasCN || !cnPol.Enabled || cnPol.Action == "redirect" {
			dec.Action = "direct"
			dec.StatusCode = http.StatusMisdirectedRequest
			dec.Reason = "redirect_target_unavailable_or_signed"
			dec.BypassHint = "direct://" + cleanHost
			return dec
		}
		dec.Action = "redirect"
		dec.StatusCode = http.StatusFound
		dec.TargetHost = mapped
		dec.TargetPlatformID = "xbox-cn"
		dec.RedirectURL = "http://" + mapped + cleanPath
		dec.Reason = "redirect_to_enabled_cn_cdn"
		return dec
	case "proxy":
		targetHost := cleanHost
		targetPlat := origSpec.ID
		if mapped, hasMap := hosts[cleanHost]; hasMap && !preserveOrig && (cfg == nil || !cfg.Original[cleanHost]) {
			if cnSpec, ok := findPlatformSpec("xbox-cn"); ok {
				cnPol := effectivePlatformPolicy(cfg, cnSpec)
				if cnPol.Enabled && cnPol.Action == "proxy" {
					targetHost = mapped
					targetPlat = "xbox-cn"
				}
			}
		}
		if dec.PreferredLine != "" && cfg != nil && !cfg.enabled(dec.PreferredLine) {
			if dec.StrictLine {
				dec.Action = "deny"
				dec.StatusCode = http.StatusServiceUnavailable
				dec.Reason = "strict_preferred_line_disabled"
				return dec
			}
			dec.PreferredLine = ""
		}
		dec.Allowed = true
		dec.Action = "proxy"
		dec.StatusCode = http.StatusOK
		dec.TargetHost = targetHost
		dec.TargetPlatformID = targetPlat
		dec.Reason = "ok_proxy"
		return dec
	default:
		dec.Action = "deny"
		dec.StatusCode = http.StatusForbidden
		dec.Reason = "unknown_platform_action"
		return dec
	}
}
