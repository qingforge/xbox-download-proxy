package rosconsole

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type metrics struct {
	Links                                                                                                        string      `json:",omitempty"`
	WANs                                                                                                         []wanSample `json:",omitempty"`
	AppVersion, Upgrade, State, Auto, Version, Uptime, Seconds, CPU, Free, Memory, Kernel, Firewall, Test, Rules string
}
type request struct {
	Action  string
	Hosts   []string
	Confirm string
}
type job struct {
	ID, Action, Endpoint, Tag, Bits, State, Stamp, Message string
	Hosts, Targets                                         []string
	Revision                                               int64
	Preview                                                bool
	Expires                                                int64
	Count                                                  int
}
type receipt struct {
	ID, Endpoint, Stamp, Message string
	OK                           bool
	Count                        int
	Metrics                      metrics
}
type preference struct {
	Bind                    string
	Listen                  string
	Networks                []string
	Persistent, Local, Busy bool
	Problem                 string
	File                    struct {
		Policy struct {
			Enabled    bool
			Line, Mode string
			Domains    []string
			CrossPools map[string][]string
			Revision   int64
		}
	}
}

func (s *console) readPolicy() (preference, error) {
	var d preference
	if err := s.read("dns/preference", &d); err != nil {
		return d, err
	}
	if d.Bind != s.cfg.Proxy+":1053" || d.Local || !d.Persistent || !slices.Equal(d.Networks, []string{s.cfg.Client + "/32"}) {
		return d, errors.New("监听或可信来源与隔离配置不同")
	}
	return d, nil
}
func (s *console) policy(w http.ResponseWriter) {
	d, e := s.readPolicy()
	if e != nil {
		fail(w, 409, e.Error())
		return
	}
	c := d.File.Policy
	reply(w, map[string]any{"Domains": c.Domains, "Mode": c.Mode, "Line": c.Line, "Enabled": c.Enabled, "Busy": d.Busy, "Networks": d.Networks, "Cross": len(c.CrossPools)})
}
func (s *console) targets(d preference) ([]string, error) {
	var groups []struct {
		Key     string
		Entries []struct{ IP string }
	}
	if err := s.read("nodes/catalog", &groups); err != nil {
		return nil, err
	}
	out := []string{}
	allowed := map[string]bool{}
	for _, gs := range d.File.Policy.CrossPools {
		for _, g := range gs {
			allowed[g] = true
		}
	}
	for _, g := range groups {
		if !allowed[g.Key] || !slices.Contains([]string{"XboxCn1", "XboxCn2", "Akamai", "AkamaiV2"}, g.Key) {
			continue
		}
		var ips []string
		for _, v := range g.Entries {
			a, err := netip.ParseAddr(v.IP)
			if err != nil || !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() || slices.Contains(ips, v.IP) {
				continue
			}
			special := false
			for _, n := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
				if netip.MustParsePrefix(n).Contains(a) {
					special = true
					break
				}
			}
			if !special {
				ips = append(ips, v.IP)
			}
		}
		for i := 0; i < min(4, len(ips)); i++ {
			ip := ips[(int(time.Now().Unix()/86400)+i)%len(ips)]
			if !slices.Contains(out, ip) {
				out = append(out, ip)
			}
		}
	}
	if len(out) == 0 || len(out) > 16 {
		return nil, errors.New("请先在代理保存跨域名候选组")
	}
	return out, nil
}
func (s *console) build(q request) (job, error) {
	j := job{Action: q.Action, Endpoint: s.cfg.Proxy + ":1053", Hosts: slices.Clone(q.Hosts), Preview: q.Confirm == ""}
	bad := errors.New("不支持此操作或域名范围")
	if len(q.Hosts) > 0 && q.Action != "install" && q.Action != "rollback" {
		return j, bad
	}
	if s.nativeRead != nil && (q.Action == "start" || q.Action == "stop") {
		return j, errors.New("请在 RouterOS 中管理本容器进程")
	}
	switch q.Action {
	case "upgrade":
		if s.nativeRead == nil {
			return j, bad
		}
		if err := s.read("upgrade-idle", nil); err != nil {
			return j, err
		}
	case "install", "rollback", "cleanup":
		names := domains()
		if len(names) != 17 || len(j.Hosts) > 17 || q.Action != "cleanup" && len(j.Hosts) == 0 {
			return j, bad
		}
		slices.Sort(j.Hosts)
		for i, h := range j.Hosts {
			if !slices.Contains(names, h) || i > 0 && h == j.Hosts[i-1] {
				return j, bad
			}
		}
		mask := 0
		for _, h := range names {
			mask *= 2
			if slices.Contains(j.Hosts, h) {
				j.Bits += "1"
				mask++
			} else {
				j.Bits += "0"
			}
		}
		j.Tag = "xbox-download-proxy-dns-" + s.cfg.Proxy + "-1053-"
		if q.Action == "cleanup" {
			j.Tag += "*"
		} else {
			j.Tag += fmt.Sprintf("%x", mask)
		}
	case "start", "stop", "boot-on", "boot-off", "pause-test", "resume-test", "allow-tls", "clear-tls":
	default:
		return j, bad
	}
	if q.Action == "install" || q.Action == "allow-tls" || q.Action == "stop" {
		d, e := s.readPolicy()
		if e != nil {
			return j, e
		}
		c := d.File.Policy
		j.Revision = c.Revision
		if q.Action == "stop" {
			var a struct{ Active []any }
			var v struct {
				Trial struct{ Running, Applied, Verifying bool }
			}
			if d.Busy || s.read("downloads", &a) != nil || len(a.Active) > 0 || s.read("selection/status", &v) != nil || v.Trial.Running || v.Trial.Applied || v.Trial.Verifying {
				return j, errors.New("代理忙或无法确认空闲")
			}
		} else {
			if !c.Enabled || c.Mode != "conditional" || d.Listen != d.Bind || d.Problem != "" {
				return j, errors.New("需要已生效的条件转发模式")
			}
			for _, h := range j.Hosts {
				if !slices.Contains(c.Domains, h) {
					return j, bad
				}
			}
			if q.Action == "allow-tls" {
				if c.Line != "line-1" {
					return j, errors.New("仅限安装时指定的第一条线路")
				}
				j.Targets, e = s.targets(d)
				if e != nil {
					return j, e
				}
			}
		}
	}
	return j, nil
}
func (j *job) same(b job) bool {
	return j.Action == b.Action && j.Revision == b.Revision && j.Endpoint == b.Endpoint && j.Tag == b.Tag && slices.Equal(j.Hosts, b.Hosts) && slices.Equal(j.Targets, b.Targets)
}
func (s *console) audit(msg string) {
	line := time.Now().Format("2006-01-02 15:04:05") + "  " + msg
	s.log = append([]string{line}, s.log...)
	s.log = s.log[:min(len(s.log), 20)]
	f, e := os.OpenFile(filepath.Join(s.dir, "events.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		log.Print("cannot write events.log")
		return
	}
	fmt.Fprintln(f, line)
	f.Close()
}
func (s *console) expire() {
	j := s.job
	if j != nil && time.Now().UnixMilli() >= j.Expires && slices.Contains([]string{"ready", "pending", "dispatched"}, j.State) {
		j.State = "expired"
		j.Message = "回执或预览已过期，请重新核对路由器状态"
		s.audit(j.Action + " expired")
	}
}
func (s *console) online() bool { return !s.last.IsZero() && time.Since(s.last) < 35*time.Second }
func (s *console) status(w http.ResponseWriter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	c := s.cfg
	c.TokenFile = ""
	c.Certificate = ""
	reply(w, map[string]any{"Config": c, "Online": s.online(), "Last": s.last.UnixMilli(), "Metrics": s.stats, "Job": s.job, "Events": s.log, "Domains": domains(), "Fingerprint": s.fingerprint()})
}
func (s *console) plan(w http.ResponseWriter, r *http.Request) {
	var q request
	if !decode(w, r, &q) {
		fail(w, 400, "请求格式错误")
		return
	}
	j, err := s.build(q)
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	if !s.online() {
		fail(w, 409, "路由器离线，未排队")
		return
	}
	v := s.job
	if v != nil && (v.State == "pending" || v.State == "dispatched") {
		fail(w, 409, "已有操作进行中")
		return
	}
	if !j.Preview {
		if v == nil || v.State != "ready" || !v.Preview || v.ID != q.Confirm || !v.same(j) || v.Count < 1 {
			fail(w, 409, "预览已变化或失效")
			return
		}
		j.Stamp = v.Stamp
		j.Count = v.Count
	}
	j.ID = random(16)
	j.State = "pending"
	j.Expires = time.Now().Add(45 * time.Second).UnixMilli()
	if j.Action == "upgrade" && !j.Preview {
		j.Expires = time.Now().Add(5 * time.Minute).UnixMilli()
	}
	s.job = &j
	s.audit(fmt.Sprintf("%s %s preview=%v %s", j.ID[:8], j.Action, j.Preview, j.Tag))
	reply(w, j)
}
func (s *console) agent(w http.ResponseWriter, r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || ip != s.cfg.Router || r.Method != "POST" || r.URL.RawQuery != "" || r.URL.IsAbs() {
		fail(w, 403, "denied")
		return
	}
	if r.URL.Path == "/pair" {
		s.deliver(w, r)
		return
	}
	if r.URL.Path != "/agent" || !equal(r.Header.Get("X-DNS-Bridge-Token"), s.key) {
		fail(w, 403, "denied")
		return
	}
	var a receipt
	if !decode(w, r, &a) || a.Endpoint != s.cfg.Proxy+":1053" || a.Count < 0 || a.Count > 4096 || len(a.Stamp) > 2048 {
		fail(w, 400, "invalid")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	if a.Metrics.State != "" {
		prev, _ := strconv.ParseInt(s.stats.Seconds, 10, 64)
		now, e := strconv.ParseInt(a.Metrics.Seconds, 10, 64)
		if e == nil && prev > now && now >= 0 {
			s.audit("网关运行时长归零，请核对重启原因")
			if j := s.job; j != nil && slices.Contains([]string{"pending", "ready", "dispatched"}, j.State) {
				j.State = "failed"
				j.Message = "网关重启，原预览和待处理任务失效"
			}
		}
		if s.stats.Kernel != a.Metrics.Kernel && a.Metrics.Kernel != "0" && a.Metrics.Kernel != "" {
			s.audit("检测到网关上次启动发生内核故障")
		}
		if s.stats.State != "" && s.stats.State != a.Metrics.State {
			s.audit("容器状态 " + s.stats.State + " → " + a.Metrics.State)
		}
		a.Metrics.WANs = wanSamples(a.Metrics.Links, s.stats.WANs, now-prev)
		a.Metrics.Links = ""
		s.stats = a.Metrics
		s.last = time.Now()
	}
	j := s.job
	if a.ID == "" && a.Metrics.State == "" {
		fail(w, 400, "missing status")
		return
	}
	if a.ID != "" {
		if j == nil || j.ID != a.ID || j.State != "dispatched" {
			fail(w, 409, "stale")
			return
		}
		j.Message = strings.ReplaceAll(a.Message, "\n", " ")
		j.State = "failed"
		if a.OK && j.Preview && a.Stamp != "" {
			j.State = "ready"
			j.Stamp = a.Stamp
			j.Expires = time.Now().Add(90 * time.Second).UnixMilli()
		} else if a.OK && !j.Preview && a.Count == j.Count {
			j.State = "succeeded"
		}
		j.Count = a.Count
		s.audit(fmt.Sprintf("%s %s %s ×%d", j.ID[:8], j.Action, j.State, j.Count))
	} else if j != nil && j.State == "pending" {
		now, err := s.build(request{Action: j.Action, Hosts: j.Hosts})
		if err != nil || !j.same(now) || time.Now().UnixMilli() >= j.Expires {
			j.State = "failed"
			j.Message = "下发前检查未通过"
			s.audit(j.Action + " rejected")
		} else {
			j.State = "dispatched"
			reply(w, j)
			return
		}
	}
	reply(w, map[string]string{"ID": ""})
}
