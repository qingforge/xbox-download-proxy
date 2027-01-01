package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const dnsAgentURL = "/api/v1/routeros/dns-agent"
const dnsControlURL = "/api/v1/routeros/dns-plan"

// This bridge has no shell, router password, general WAN commands or enable
// operation. The router pulls one typed job and independently checks its scope.
type dnsBridge struct {
	mu          sync.Mutex
	peer, token string
	last        time.Time
	job         *dnsJob
}
type dnsPlan struct {
	Action   string
	Endpoint string
	Revision int64
	Hosts    []string
}
type dnsJob struct {
	ID string
	dnsPlan
	Preview bool
	Bits    string
	Tag     string
	State   string
	Expires int64
	Count   int
	Stamp   string
	Message string
}
type dnsReceipt struct {
	Endpoint string
	ID       string
	OK       bool
	Count    int
	Stamp    string
	Message  string
}

func newDNSBridge() *dnsBridge {
	ip, err := netip.ParseAddr(os.Getenv("XBOX_DOWNLOAD_PROXY_ROS_DNS_PEER"))
	token := os.Getenv("XBOX_DOWNLOAD_PROXY_ROS_DNS_TOKEN")
	if err != nil || !ip.Is4() || !ip.IsPrivate() || len(token) < 32 || len(token) > 128 || strings.TrimSpace(token) != token || token == rosBridgeToken || token == os.Getenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN") || token == os.Getenv("XBOX_DOWNLOAD_PROXY_OPERATOR_TOKEN") || token == os.Getenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN") || strings.ContainsAny(token, ",\r\n") {
		return nil
	}
	return &dnsBridge{peer: ip.String(), token: token}
}
func decodeBridge(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(&struct{}{}) == io.EOF
}
func (b *dnsBridge) expire(now time.Time) {
	if j := b.job; j != nil && j.Expires <= now.UnixMilli() && (j.State == "pending" || j.State == "dispatched" || j.State == "ready") {
		j.State = "expired"
		j.Message = "操作已过期，请重新预览核对实际状态"
	}
}
func (s *server) checkedPlan(q dnsPlan) (dnsJob, error) {
	var j dnsJob
	bad := errors.New("请核对端点、已保存策略和完整域名")
	if s.picker == nil {
		return j, bad
	}
	p := s.picker
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.file.Policy
	endpoint, e := netip.ParseAddrPort(q.Endpoint)
	if e != nil || !endpoint.Addr().Is4() || !endpoint.Addr().IsPrivate() || endpoint.Port() < 1024 || q.Endpoint != p.bind || p.local || c.Revision != q.Revision {
		return j, bad
	}
	switch q.Action {
	case "install":
		if !c.Enabled || c.Mode != dnsConditional || p.addr != p.bind || p.problem != "" || p.path == "" {
			return j, bad
		}
	case "rollback":
	case "cleanup":
		if len(q.Hosts) != 0 {
			return j, bad
		}
	default:
		return j, bad
	}
	hosts := dnsHosts()
	slices.Sort(hosts)
	if len(hosts) != 17 || (q.Action != "cleanup" && len(q.Hosts) == 0) {
		return j, bad
	}
	q.Hosts = slices.Clone(q.Hosts)
	slices.Sort(q.Hosts)
	for i, h := range q.Hosts {
		if !slices.Contains(hosts, h) || i > 0 && h == q.Hosts[i-1] || q.Action == "install" && !slices.Contains(c.Domains, h) {
			return j, bad
		}
	}
	mask := 0
	for _, h := range hosts {
		mask *= 2
		if slices.Contains(q.Hosts, h) {
			mask++
			j.Bits += "1"
		} else {
			j.Bits += "0"
		}
	}
	j.dnsPlan = q
	j.Tag = fmt.Sprintf("xbox-download-proxy-dns-%s-%d-%x", endpoint.Addr(), endpoint.Port(), mask)
	if q.Action == "cleanup" {
		j.Tag = strings.TrimSuffix(j.Tag, "0") + "*"
	}
	return j, nil
}
func (s *server) dnsControl(w http.ResponseWriter, r *http.Request, role string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || role != "admin" || !s.dashboard.controls || r.Method != "GET" && (r.Method != "POST" || !sameOriginWriteAllowed(r)) {
		http.Error(w, "HTTPS admin only", 403)
		return
	}
	b := s.dnsBridge
	if b == nil || s.picker == nil {
		if r.Method == "GET" {
			writeJSON(w, 200, map[string]bool{"Configured": false})
			return
		}
		http.Error(w, "DNS bridge disabled", 503)
		return
	}
	var req struct {
		dnsPlan
		Confirm string
	}
	if r.Method == "POST" && !decodeBridge(w, r, &req) {
		http.Error(w, "invalid plan", 400)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.expire(now)
	online := now.Sub(b.last) < 35*time.Second
	if r.Method == "GET" {
		writeJSON(w, 200, map[string]any{"Configured": true, "Online": online, "Job": b.job})
		return
	}
	reject := func(msg string) { writeJSON(w, 409, map[string]string{"error": msg}) }
	if !online {
		reject("未收到路由器心跳")
		return
	}
	j, err := s.checkedPlan(req.dnsPlan)
	if err != nil {
		reject(err.Error())
		return
	}
	prior := b.job
	if prior != nil && (prior.State == "pending" || prior.State == "dispatched") {
		reject("已有任务在处理")
		return
	}
	j.Preview = req.Confirm == ""
	if !j.Preview {
		if prior == nil || !prior.Preview || prior.State != "ready" || prior.ID != req.Confirm || prior.Action != j.Action || prior.Tag != j.Tag || prior.Revision != j.Revision {
			reject("预览已失效或范围已变化")
			return
		}
		j.Count, j.Stamp = prior.Count, prior.Stamp
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		http.Error(w, "job id unavailable", 500)
		return
	}
	j.ID = hex.EncodeToString(id[:])
	j.State = "pending"
	j.Expires = now.Add(45 * time.Second).UnixMilli()
	b.job = &j
	st := s.activeStore()
	st.recordAudit(r.RemoteAddr, role, "dns_router_queue", st.version(), st.epoch(), fmt.Sprintf("%s %s %s preview=%t", j.ID, j.Action, j.Tag, j.Preview))
	writeJSON(w, 202, j)
}
func (s *server) dnsAgent(w http.ResponseWriter, r *http.Request, ip string) {
	b := s.dnsBridge
	w.Header().Set("Cache-Control", "no-store")
	if b == nil || s.picker == nil || s.dashboard == nil || !s.dashboard.controls || r.TLS == nil || r.Method != "POST" || ip != b.peer || !constantTimeTokenMatch(b.token, r.Header.Get("X-DNS-Bridge-Token")) {
		http.Error(w, "not authorized", 403)
		return
	}
	var q dnsReceipt
	if !decodeBridge(w, r, &q) || q.Endpoint != s.picker.bind || q.Count < 0 || q.Count > 4096 || len(q.Stamp) > 2048 {
		http.Error(w, "invalid report", 400)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.expire(now)
	b.last = now
	j := b.job
	if q.ID != "" {
		if j == nil || q.ID != j.ID || j.State != "dispatched" {
			http.Error(w, "stale report", 409)
			return
		}
		j.Message = sanitizeROSShort(q.Message, 180)
		j.Count = q.Count
		j.State = "failed"
		if q.OK {
			if j.Preview && q.Stamp != "" {
				j.State = "ready"
				j.Expires = now.Add(90 * time.Second).UnixMilli()
				j.Stamp = q.Stamp
			} else if !j.Preview {
				j.State = "succeeded"
			}
		}
		st := s.activeStore()
		st.recordAudit(ip, "routeros-agent", "dns_router_"+j.State, st.version(), st.epoch(), j.ID+" "+j.Action+" "+j.Tag)
	} else if j != nil && j.State == "pending" {
		if _, err := s.checkedPlan(j.dnsPlan); err == nil {
			j.State = "dispatched"
			writeJSON(w, 200, j)
			return
		}
		j.State = "failed"
		j.Message = "配置已变化，未下发"
	}
	writeJSON(w, 200, map[string]string{"ID": ""})
}
