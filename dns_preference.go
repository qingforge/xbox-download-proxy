package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"
)

// A performance observation is not permission to publish an address. Only
// native addresses or separately validated cross-pool results may be served.
type dnsSpeed struct {
	IP    string
	Mbps  float64
	Until int64
}
type dnsCandidate struct {
	IP     string
	Millis int64
}
type dnsChoice struct {
	Cross               []dnsCrossResult
	CrossNote           string
	Sampled, NextSample int64
	Speeds              []dnsSpeed
	Healthy             []dnsCandidate
	Checked, Until      int64
	Reason              string
}
type dnsPolicy struct {
	CrossPools map[string][]string
	Revision   int64
	Enabled    bool
	Line       string
	Minutes    int
	Mode       string
	Measure    bool
	Domains    []string
}
type dnsFile struct {
	Policy  dnsPolicy
	Source  string
	Choices map[string]dnsChoice
}
type dnsPicker struct {
	pools               crossCache
	verifyTLS           func(context.Context, string, string, netip.Addr) bool
	mu                  sync.Mutex
	file                dnsFile
	path, addr, problem string
	local, busy         bool
	networks            []netip.Prefix
	bind, initialMode   string
	ctx                 context.Context
	stop, cancelRefresh context.CancelFunc
	measure             func(context.Context, string, string, netip.Addr) nodeProbeResult
	refused, failed     uint64
	upstream            []string
	owner               *server
	lookup              func(context.Context, string, string) []netip.Addr
	check               func(context.Context, string, netip.Addr) (int64, bool)
	wake                chan struct{}
	hits, fallback      uint64
}

func dnsHosts() []string {
	var list []string
	for _, key := range []string{"XboxCn1", "XboxCn2", "Akamai", "Ps"} {
		for _, h := range sweepHosts(key) {
			if path, _ := probeTarget(h); path != "" && !slices.Contains(list, h) {
				list = append(list, h)
			}
		}
	}
	return list
}
func (p *dnsPicker) permitted(line, h string) bool {
	c := p.owner.activeStore().config()
	if !c.enabled(line) || c.DoHMode == "strict" {
		return false
	}
	if _, found := findBestDNSRule(c.DNSRules, h); found {
		return false
	}
	spec, ok, _ := matchPlatformForAuthority(h)
	pol := effectivePlatformPolicy(c, spec)
	return ok && pol.Enabled && pol.Action == "proxy"
}
func (p *dnsPicker) valid(c dnsPolicy) bool {
	if !slices.Contains(names, c.Line) || !slices.Contains([]int{5, 15, 30, 60}, c.Minutes) || len(c.Domains) > len(dnsHosts()) {
		return false
	}
	for i, h := range c.Domains {
		if !slices.Contains(dnsHosts(), h) || slices.Contains(c.Domains[:i], h) {
			return false
		}
	}
	return validDNSMode(c.Mode) && validCross(c)
}

const dnsGrace = 2 * time.Minute

func dnsDeadline(checked int64, minutes int) int64 {
	return checked + (time.Duration(minutes)*time.Minute + dnsGrace).Milliseconds()
}

// The last successful check anchors the lifetime. Repeated saves cannot
// postpone revalidation, and a longer period cannot resurrect expired data.
func (d dnsChoice) withPeriod(now int64, minutes int) dnsChoice {
	if len(d.Healthy) == 0 {
		return d
	}
	if !d.live(now) || d.Reason != "" {
		d.Healthy = nil
		d.Until = 0
		return d
	}
	d.Until = dnsDeadline(d.Checked, minutes)
	if d.Until <= now {
		d.Healthy = nil
	}
	return d
}
func (d dnsChoice) live(now int64) bool {
	return d.Checked > 0 && d.Checked <= now && d.Until > now && d.Until <= dnsDeadline(d.Checked, 60)
}

func (p *dnsPicker) restore(state string) error {
	line := names[0]
	for _, l := range names {
		if p.owner.activeStore().config().enabled(l) {
			line = l
			break
		}
	}
	mode := p.initialMode
	if mode == "" {
		mode = dnsStandalone
	}
	p.file = dnsFile{Policy: dnsPolicy{Revision: time.Now().UnixMilli(), Enabled: true, Line: line, Minutes: 15, Mode: mode, Domains: sweepHosts("XboxCn1")}, Source: source[line], Choices: map[string]dnsChoice{}}
	if state == "" {
		return nil
	}
	p.path = filepath.Join(filepath.Dir(state), "dns-preference.json")
	raw, err := os.ReadFile(p.path)
	if os.IsNotExist(err) {
		return nil
	}
	var f dnsFile
	if err != nil || len(raw) > 128<<10 || json.Unmarshal(raw, &f) != nil || f.Policy.Revision <= 0 || f.Choices == nil {
		return errors.New("invalid DNS preference file")
	}
	// Do not widen an old opt-in policy during a network-wide upgrade.
	if f.Policy.Mode == "" {
		f.Policy.Mode = mode
		f.Policy.Enabled = false
		f.Choices = map[string]dnsChoice{}
	}
	if !p.valid(f.Policy) {
		return errors.New("invalid DNS policy")
	}
	if f.Source != source[f.Policy.Line] {
		f.Source = source[f.Policy.Line]
		f.Choices = map[string]dnsChoice{}
		f.Policy.Enabled = false
	}
	now := time.Now().UnixMilli()
	for h, d := range f.Choices {
		if !slices.Contains(f.Policy.Domains, h) || len(d.Speeds) > 3 || len(d.Healthy) > 3 || len(d.Cross) > 2 {
			return errors.New("invalid persisted candidates")
		}
		for _, v := range d.Healthy {
			a, _ := netip.ParseAddr(v.IP)
			if !public(a) {
				return errors.New("invalid candidate")
			}
		}
		for _, v := range d.Cross {
			a, err := netip.ParseAddr(v.IP)
			if err != nil || !public(a) || !slices.Contains(f.Policy.CrossPools[h], v.Group) || v.Mbps <= 0 || v.Until > d.Sampled+86400000 || d.Sampled <= 0 || d.Sampled > now {
				return errors.New("invalid cross pool result")
			}
		}
		f.Choices[h] = d.withPeriod(now, f.Policy.Minutes)
	}
	p.file = f
	return nil
}

// Caller holds mu. Never acknowledge an unsaved policy.
func (p *dnsPicker) commit(f dnsFile) error {
	b, err := json.Marshal(f)
	if err != nil || len(b) > 128<<10 || p.path == "" || atomicWriteBytes(p.path, b) != nil {
		p.problem = "无法保存优选状态，已回退上游"
		return errors.New(p.problem)
	}
	p.problem = ""
	p.file = f
	return nil
}
func (p *dnsPicker) update(c dnsPolicy) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file.Policy.Revision != c.Revision {
		return errors.New("配置已变化，请刷新")
	}
	if c.Mode != dnsBenchmark && p.owner.activeStore().config().DoHMode == "strict" {
		return errors.New("严格加密解析模式下不允许明文解析")
	}
	if c.Mode == dnsConditional && len(c.Domains) == 0 {
		return errors.New("条件转发至少需要一个域名")
	}
	if !p.valid(c) || !p.owner.activeStore().config().enabled(c.Line) {
		return errors.New("请检查运行模式、出口与下载域名")
	}
	now := time.Now().UnixMilli()
	c.Revision = max(c.Revision+1, now)
	f := dnsFile{Policy: c, Source: source[c.Line], Choices: map[string]dnsChoice{}}
	if p.file.Policy.Line == c.Line {
		for _, h := range c.Domains {
			d := p.file.Choices[h].withPeriod(now, c.Minutes)
			if !slices.Equal(c.CrossPools[h], p.file.Policy.CrossPools[h]) {
				d.Cross = nil
				d.CrossNote = ""
			}
			f.Choices[h] = d
		}
	}
	if err := p.switchLocked(f); err != nil {
		return err
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
	return nil
}
func cloneChoices(f dnsFile) dnsFile {
	old := f.Choices
	f.Choices = map[string]dnsChoice{}
	for h, d := range old {
		f.Choices[h] = d
	}
	return f
}
func (d dnsChoice) ranked(now int64) []dnsCandidate {
	if !d.live(now) || d.Reason != "" {
		return nil
	}
	list := slices.Clone(d.Healthy)
	sort.SliceStable(list, func(i, j int) bool {
		a, b := d.speed(list[i].IP, now), d.speed(list[j].IP, now)
		if a == b {
			return list[i].Millis < list[j].Millis
		}
		return a > b
	})
	return list
}
func (d dnsChoice) speed(ip string, now int64) float64 {
	for _, r := range d.Speeds {
		if r.IP == ip && r.Until > now {
			return r.Mbps
		}
	}
	return 0
}

// Only consume completed single-line runs, never restore a runnable job.
func (p *dnsPicker) learn(t trialState) {
	if p == nil || t.All == nil || !t.All.TopThree || len(t.Lines) != 1 || t.Problem != "" || t.Running || t.Done != t.Total {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.path == "" || p.file.Policy.Mode == dnsBenchmark || p.file.Policy.Line != t.Lines[0] || p.owner.activeStore().epoch() != t.Epoch {
		return
	}
	f := cloneChoices(p.file)
	dirty := false
	for _, d := range t.All.Domains {
		if !slices.Contains(f.Policy.Domains, d.Host) || d.ResponseOnly || d.Done == 0 {
			continue
		}
		v := f.Choices[d.Host]
		v.Speeds = nil
		v.Cross = nil
		v.CrossNote = ""
		v.Sampled = time.Now().UnixMilli()
		v.NextSample = v.Sampled + int64(24*time.Hour/time.Millisecond)
		for _, a := range d.Finalists {
			m := a.Median
			if m != nil && m.OK && m.Host == d.Host && m.WAN == f.Policy.Line && m.SpeedMbps > 0 && (d.Host != benchHost || m.VerifiedSHA256) {
				v.Speeds = append(v.Speeds, dnsSpeed{m.IP, m.SpeedMbps, time.Now().Add(24 * time.Hour).UnixMilli()})
			}
		}
		f.Choices[d.Host] = v
		dirty = true
	}
	if dirty {
		p.commit(f)
	}
}
func (p *dnsPicker) resolve(ctx context.Context, l, h string) []netip.Addr {
	var candidates []netip.Addr
	for _, ns := range p.upstream {
		r := net.Resolver{PreferGo: true, Dial: func(c context.Context, n, _ string) (net.Conn, error) {
			return dial(source[l], n).DialContext(c, n, ns)
		}}
		sub, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
		ips, err := r.LookupNetIP(sub, "ip4", h+".")
		cancel()
		if err == nil {
			for _, ip := range ips {
				if public(ip) && !slices.Contains(candidates, ip) {
					candidates = append(candidates, ip)
				}
				if len(candidates) >= 64 {
					break
				}
			}
		}
	}
	return candidates
}
func checkNode(ctx context.Context, l string, a netip.Addr) (int64, bool) {
	ctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	start := time.Now()
	conn, err := dial(source[l], "tcp4").DialContext(ctx, "tcp4", net.JoinHostPort(a.String(), "80"))
	if err != nil {
		return 0, false
	}
	conn.Close()
	return max(1, time.Since(start).Milliseconds()), true
}
func (p *dnsPicker) refresh(ctx context.Context, only string, forced bool) error {
	p.mu.Lock()
	c := p.file.Policy
	if p.busy || c.Mode == dnsBenchmark || !c.Enabled || p.path == "" || !slices.Contains(c.Domains, only) && only != "" {
		p.mu.Unlock()
		return errors.New("未启用、任务忙或域名未选中")
	}
	if !forced && p.local {
		p.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	p.cancelRefresh = cancel
	p.busy = true
	p.mu.Unlock()
	defer func() { cancel(); p.mu.Lock(); p.busy = false; p.cancelRefresh = nil; p.mu.Unlock() }()
	pending := map[string]dnsChoice{}
	for _, h := range c.Domains {
		if only != "" && only != h {
			continue
		}
		p.mu.Lock()
		d := p.file.Choices[h]
		same := p.file.Policy.Revision == c.Revision
		p.mu.Unlock()
		if !same {
			return errors.New("配置已变更")
		}
		// A stale legacy deadline must not wait out a newly enlarged period.
		checkedAt := time.Now().UnixMilli()
		if !forced && d.live(checkedAt) && checkedAt-d.Checked < (time.Duration(c.Minutes)*time.Minute).Milliseconds() {
			continue
		}
		if !p.permitted(c.Line, h) {
			continue
		}
		ips := p.lookup(ctx, c.Line, h)
		now := time.Now().UnixMilli()
		sort.SliceStable(ips, func(i, j int) bool { return d.speed(ips[i].String(), now) > d.speed(ips[j].String(), now) })
		var ok []dnsCandidate
		seen := map[netip.Addr]bool{}
		for _, a := range ips {
			if !public(a) || seen[a] {
				continue
			}
			seen[a] = true
			if ms, good := p.check(ctx, c.Line, a); good {
				ok = append(ok, dnsCandidate{a.String(), ms})
			}
			if len(seen) == 5 || len(ok) == 3 {
				break
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		d.Checked = time.Now().UnixMilli()
		d.Until = dnsDeadline(d.Checked, c.Minutes)
		d.Healthy = ok
		d.Reason = ""
		if len(ok) == 0 {
			d.Reason = "无可连接节点"
			if len(ips) == 0 {
				d.Reason = "上游无 IPv4 结果"
			}
		}
		p.recheckCross(ctx, c, h, &d)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		pending[h] = d
	}
	if len(pending) == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file.Policy.Revision != c.Revision {
		return errors.New("配置已变更")
	}
	f := cloneChoices(p.file)
	for h, d := range pending {
		if f.Choices[h].Sampled > d.Sampled {
			d.Cross = nil
			d.CrossNote = ""
		}
		d.Speeds = f.Choices[h].Speeds
		d.Sampled = f.Choices[h].Sampled
		d.NextSample = f.Choices[h].NextSample
		f.Choices[h] = d
	}
	return p.commit(f)
}
func (p *dnsPicker) run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		p.refresh(ctx, "", false)
		p.measureNext(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-p.wake:
		}
	}
}
func (p *dnsPicker) api(w http.ResponseWriter, r *http.Request, role string) {
	if role != "admin" || !p.owner.dashboard.controls {
		http.Error(w, "admin required", 403)
		return
	}
	var proof any
	if r.Method == "POST" {
		if !sameOriginWriteAllowed(r) {
			http.Error(w, "origin", 403)
			return
		}
		var q struct {
			Action, Host string
			Policy       dnsPolicy
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
		dec.DisallowUnknownFields()
		if dec.Decode(&q) != nil {
			http.Error(w, "invalid", 400)
			return
		}
		var err error
		switch q.Action {
		case "save":
			err = p.update(q.Policy)
		case "refresh":
			if q.Host == "" {
				err = errors.New("请选择一个域名")
			} else {
				err = p.refresh(r.Context(), q.Host, true)
			}
		case "query":
			proof, err = p.prove(r.Context(), q.Host)
		default:
			err = errors.New("操作无效")
		}
		if err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		st := p.owner.activeStore()
		st.recordAudit(r.RemoteAddr, role, "dns_"+q.Action, st.version(), st.epoch(), "DNS preference")
	} else if r.Method != "GET" {
		http.Error(w, "GET/POST", 405)
		return
	}
	p.mu.Lock()
	lines := map[string]string{}
	for _, l := range names {
		if c := p.owner.activeStore().config(); c.enabled(l) {
			lines[l] = c.Lines[l].Label
		}
	}
	f := cloneChoices(p.file)
	for h, d := range f.Choices {
		now := time.Now().UnixMilli()
		d = p.merged(f.Policy, h, d, now)
		d.Healthy = d.publishable(now, f.Policy.Measure)
		if f.Policy.Measure && len(d.Healthy) == 0 && d.Reason == "" {
			d.Reason = "等待有效下载成绩"
		}
		if !f.Policy.Enabled || f.Policy.Mode == dnsBenchmark || !p.permitted(f.Policy.Line, h) || p.problem != "" {
			d.Healthy = nil
			d.Reason = "策略暂停或状态异常"
		}
		f.Choices[h] = d
	}
	response := map[string]any{"File": f, "Persistent": p.path != "", "Listen": p.addr, "Local": p.local, "Networks": p.networkNames(), "Bind": p.bind, "Upstreams": p.upstream, "Refused": p.refused, "Failed": p.failed, "Hosts": dnsHosts(), "Lines": lines, "Busy": p.busy, "Problem": p.problem, "Hits": p.hits, "Fallback": p.fallback, "Proof": proof}
	p.mu.Unlock()
	response["Catalog"] = p.domainCatalog(f.Policy.Line)
	writeJSON(w, 200, response)
}
