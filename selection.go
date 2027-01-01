package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	cat "github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
	"github.com/qingforge/xbox-download-proxy/internal/nodegeo"
)

type listState struct {
	Files     map[string]string `json:"files,omitempty"`
	Hours     int
	Updated   int64
	Checked   int64
	Error     string
	Requested bool
}
type speedHub struct {
	catalogRevision uint64
	cooling         coolingTable
	profileMu       sync.Mutex
	mu              sync.Mutex
	path            string
	lists           listState
	raw             []byte
	trial           trialState
	cancel          context.CancelFunc
	next            int64
	discovered      []lookup
}
type trialState struct {
	All                  *sweepState `json:",omitempty"`
	ID                   int64
	Epoch                uint64
	IPs, Lines           []string
	Samples, Total, Done int
	Running              bool
	Problem              string
	Cells                []nodeProbeResult
	Winner               *nodeProbeResult
	Expires              int64
	Applied              bool
	Verifying            bool
	Hit                  *hitResult
}
type hitResult struct {
	TransferMbps       float64
	SetupMs, ElapsedMs int64
	Status             int
	Failure            string
	Line, IP           string
	Verified, Matched  bool
	Mbps               float64
	At                 int64
}
type selectionRequest struct {
	TopThree          bool
	Fingerprint       string
	Groups, Selected  []string
	Regions, Carriers map[string][]string
	SkipEmpty         bool
	Domain            string
	ID                int64
	IPs, Lines        []string
	Samples, Hours    int
	Files             map[string]string
	Error             string
}
type sourceIP struct {
	cat.Entry
	Sources []string `json:"sources"`
}

func compileLists(files map[string]string) ([]byte, error) {
	if len(files) != len(cat.Keys) {
		return nil, errors.New("必须提供完整六组地址")
	}
	var groups []cat.Group
	for _, k := range cat.Keys {
		g, err := cat.Parse(k, []byte(files[k]))
		if err != nil || len(g.Entries) < 10 {
			return nil, fmt.Errorf("%s 地址组无效或不完整", k)
		}
		groups = append(groups, g)
	}
	return json.Marshal(groups)
}
func (h *speedHub) restore(path string) {
	h.path = filepath.Join(filepath.Dir(path), "node-sources.json")
	b, err := os.ReadFile(h.path)
	if err != nil {
		return
	}
	var x listState
	if len(b) > 2<<20 || json.Unmarshal(b, &x) != nil || !validHours(x.Hours) {
		return
	}
	if len(x.Files) > 0 {
		if h.raw, err = compileLists(x.Files); err != nil {
			return
		}
	}
	h.lists = x
}
func validHours(n int) bool { return n == 0 || n == 6 || n == 12 || n == 24 || n == 48 || n == 168 }
func (h *speedHub) catalog() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.raw != nil {
		return h.raw
	}
	return offlineCatalog
}
func (h *speedHub) change(action string, q selectionRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changeLocked(action, q)
}
func (h *speedHub) changeLocked(action string, q selectionRequest) error {
	x := h.lists
	raw := h.raw
	switch action {
	case "schedule":
		if !validHours(q.Hours) {
			return errors.New("更新周期无效")
		}
		x.Hours = q.Hours
		x.Requested = false
	case "request":
		x.Requested = true
	case "sync":
		if h.trial.Running || h.trial.Verifying || h.trial.Applied {
			return errors.New("请等待测速或应用结束")
		}
		if q.Error != "" {
			x.Requested = false
			x.Error = "同步失败，已保留上次地址库"
			x.Checked = time.Now().UnixMilli()
			break
		}
		data, err := compileLists(q.Files)
		if err != nil {
			return err
		}
		x.Checked = time.Now().UnixMilli()
		x.Requested = false
		x.Error = ""
		if raw == nil || sha256.Sum256(data) != sha256.Sum256(raw) {
			x.Updated = x.Checked
		}
		raw = data
		x.Files = q.Files
	default:
		return errors.New("未知操作")
	}
	if h.path == "" {
		return errors.New("需要配置持久化目录")
	}
	b, err := json.Marshal(x)
	if err != nil || len(b) > 2<<20 || atomicWriteBytes(h.path, b) != nil {
		return errors.New("地址库保存失败")
	}
	if action == "sync" && q.Error == "" && h.lists.Updated != x.Updated {
		h.trial.Winner = nil
		h.trial.Expires = 0
	}
	h.raw = raw
	h.lists = x
	h.catalogRevision++
	return nil
}
func (s *server) unifiedPool() []sourceIP {
	var groups []cat.Group
	json.Unmarshal(s.hub.catalog(), &groups)
	rows := map[string]*sourceIP{}
	for _, g := range groups {
		if g.Key == "XboxCn1" {
			for _, e := range g.Entries {
				rows[e.IP] = &sourceIP{e, []string{"地址库"}}
			}
		}
	}
	var db nodegeo.Reader
	add := func(ip, source string) {
		a, err := netip.ParseAddr(ip)
		if err != nil || !public(a) {
			return
		}
		p := rows[ip]
		if p == nil {
			p = &sourceIP{Entry: cat.Entry{IP: ip, Region: db.Lookup(a)}}
			rows[ip] = p
		}
		if !slices.Contains(p.Sources, source) {
			p.Sources = append(p.Sources, source)
		}
	}
	epoch := s.activeStore().epoch()
	now := time.Now()
	h := &s.hub
	h.mu.Lock()
	recs := slices.Clone(h.discovered)
	h.mu.Unlock()
	if s.dashboard != nil {
		recs = append(recs, s.dashboard.history.snapshot()...)
	}
	for _, r := range recs {
		if r.Host == benchHost && r.PolicyEpoch == epoch && r.At > now.Add(-10*time.Minute).UnixMilli() {
			for _, ip := range r.Addresses {
				add(ip, "解析 · "+r.Line)
			}
		}
	}
	nodes.Lock()
	imported := slices.Clone(nodes.imported[benchHost])
	var seen []string
	if nodes.epoch == epoch {
		for k, v := range nodes.entries {
			if k.host == benchHost && v.successes > 0 && now.Sub(v.at) < 10*time.Minute {
				seen = append(seen, k.ip.String())
			}
		}
	}
	nodes.Unlock()
	for _, ip := range imported {
		add(ip.String(), "手动导入")
	}
	for _, ip := range seen {
		add(ip, "近期下载")
	}
	out := make([]sourceIP, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		live := func(p sourceIP) bool { return len(p.Sources) > 1 || p.Sources[0] != "地址库" }
		if live(a) != live(b) {
			return live(a)
		}
		return a.IP < b.IP
	})
	return out
}
func (s *server) idleForTest() bool {
	s.slots.mu.Lock()
	idle := s.slots.active == 0 && len(s.slots.wait) == 0
	s.slots.mu.Unlock()
	s.routes.mu.Lock()
	idle = idle && s.routes.scan == nil && !s.routes.resolving
	s.routes.mu.Unlock()
	return idle && !readMemoryStats().Pressure
}
func (s *server) discover(ctx context.Context) error {
	st := s.activeStore()
	ctx = s.dashboard.tracing(ctx, "pool")
	ep := epochFrom(ctx, st.epoch())
	cfg := configFrom(ctx)
	if !isApprovedDiagnosticDomain(cfg, benchHost) || !s.idleForTest() {
		return errors.New("域名不可用或服务忙")
	}
	var rows []lookup
	for _, line := range names {
		if !cfg.enabled(line) {
			continue
		}
		r := lookup{Host: benchHost, Line: line, At: time.Now().UnixMilli(), PolicyEpoch: ep}
		for _, ip := range s.resolveCandidates(ctx, line, benchHost) {
			if public(ip) {
				r.Addresses = append(r.Addresses, ip.String())
			}
		}
		if len(r.Addresses) > 0 {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 || ep != st.epoch() {
		return errors.New("未发现可用节点或配置已变化")
	}
	s.hub.mu.Lock()
	s.hub.discovered = rows
	s.hub.mu.Unlock()
	return nil
}
func (s *server) beginTrial(q selectionRequest) error {
	st := s.activeStore()
	ctx := st.withContext(context.Background())
	ep := epochFrom(ctx, st.epoch())
	cfg := configFrom(ctx)
	if len(q.IPs) < 1 || len(q.IPs) > 32 || len(q.Lines) < 1 || len(q.Lines) > len(names) || (q.Samples != 1 && q.Samples != 3) || len(q.IPs)*len(q.Lines)*q.Samples > 96 {
		return errors.New("每批最多 32 个节点和 96 个样本")
	}
	if cfg.Paused || !isApprovedDiagnosticDomain(cfg, benchHost) || !s.idleForTest() {
		return errors.New("请等待空闲并检查域名策略")
	}
	for i, l := range q.Lines {
		if !slices.Contains(names, l) || !cfg.enabled(l) || slices.Contains(q.Lines[:i], l) {
			return errors.New("出口不可用或重复")
		}
	}
	h := &s.hub
	h.mu.Lock()
	updated := h.lists.Updated
	h.mu.Unlock()
	allowed := map[string]bool{}
	for _, row := range s.unifiedPool() {
		allowed[row.IP] = true
	}
	for i, v := range q.IPs {
		ip, err := netip.ParseAddr(v)
		if err != nil || !public(ip) || !allowed[v] || slices.Contains(q.IPs[:i], v) {
			return errors.New("地址重复、过期或不在当前节点池")
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.manualProbe.Load() || h.trial.Running || h.trial.Verifying || h.lists.Updated != updated || st.epoch() != ep {
		return errors.New("任务冲突，请刷新")
	}
	ctx, cancel := context.WithTimeout(ctx, 9*time.Minute)
	h.next = max(h.next+1, time.Now().UnixNano()/1000)
	h.trial = trialState{ID: h.next, Epoch: ep, IPs: q.IPs, Lines: q.Lines, Samples: q.Samples, Total: len(q.IPs) * len(q.Lines) * q.Samples, Running: true}
	h.cancel = cancel
	go s.executeTrial(ctx, cancel, h.trial)
	return nil
}

// Interleave exits for each address. Use the median only if all requested
// samples passed the pinned first-block checksum.
func (s *server) executeTrial(ctx context.Context, cancel context.CancelFunc, t trialState) {
	defer cancel()
	h := &s.hub
	problem := ""
	recorded := map[nodeKey]time.Time{}
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.cancel = nil
		h.trial.Running = false
		if ctx.Err() != nil {
			problem = "已停止"
		}
		if t.Epoch != s.activeStore().epoch() {
			problem = "策略已变更"
		}
		h.trial.Problem = problem
		if problem != "" {
			return
		}
		for _, c := range h.trial.Cells {
			if c.OK && c.VerifiedSHA256 && (h.trial.Winner == nil || c.SpeedMbps > h.trial.Winner.SpeedMbps) {
				v := c
				h.trial.Winner = &v
			}
		}
		if h.trial.Winner != nil {
			w := h.trial.Winner
			h.trial.Expires = recorded[nodeKey{w.WAN, benchHost, netip.MustParseAddr(w.IP)}].Add(100 * time.Second).UnixMilli()
		} else {
			h.trial.Problem = "无通过校验的组合"
		}
	}()
	measurements := map[nodeKey][]nodeProbeResult{}
	for i := 0; i < t.Samples; i++ {
		for _, v := range t.IPs {
			for _, l := range t.Lines {
				if ctx.Err() != nil || t.Epoch != s.activeStore().epoch() || !s.idleForTest() {
					problem = "任务中断，服务忙或配置已变更"
					return
				}
				ip := netip.MustParseAddr(v)
				k := nodeKey{l, benchHost, ip}
				result := s.runNodeProbes(ctx, l, benchHost, []netip.Addr{ip}, 5, true)[0]
				recorded[k] = time.Now()
				vals := append(measurements[k], result)
				measurements[k] = vals
				h.mu.Lock()
				h.trial.Done++
				if len(vals) == t.Samples {
					med := medianProbe(vals, true)
					h.trial.Cells = append(h.trial.Cells, med)
				}
				h.mu.Unlock()
			}
		}
	}
}

type verificationID struct{}

func (h *speedHub) expireLocked(epoch uint64) {
	t := &h.trial
	if t.Epoch != epoch || t.Expires <= time.Now().UnixMilli() {
		t.Applied = false
	}
}
func (s *server) claimTrial(req *http.Request, host string, epoch uint64, preferred string, strict bool) (trialState, bool) {
	if !exactBenchmark(req, host) {
		return trialState{}, false
	}
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	h.expireLocked(s.activeStore().epoch())
	t := &h.trial
	id, _ := req.Context().Value(verificationID{}).(int64)
	if !t.Applied || t.Verifying || t.Epoch != epoch || t.Winner == nil || (id != 0 && t.ID != id) || (strict && preferred != t.Winner.WAN) {
		return trialState{}, false
	}
	t.Applied = false
	t.Verifying = true
	return *t, true
}
func (h *speedHub) finishHit(id int64, result hitResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := &h.trial
	if id != t.ID || !t.Verifying {
		return
	}
	t.Verifying = false
	result.Matched = result.Verified && result.IP == t.Winner.IP && result.Line == t.Winner.WAN
	result.At = time.Now().UnixMilli()
	t.Hit = &result
}

// Only the fixed public object travels through the ordinary download handler.
// The browser cannot supply a URL, destination, proxy header or client address.
type verificationSink struct {
	headers http.Header
	code    int
}

func (v *verificationSink) Header() http.Header         { return v.headers }
func (v *verificationSink) WriteHeader(n int)           { v.code = n }
func (v *verificationSink) Write(b []byte) (int, error) { return len(b), nil }
func (s *server) verifyTrial(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, verificationID{}, id), 18*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", "http://"+benchHost+testPath, nil)
	if err != nil {
		return err
	}
	r.Header.Set("Range", "bytes=0-1048575")
	r.RemoteAddr = clientIP + ":0"
	w := &verificationSink{headers: make(http.Header)}
	s.ServeHTTP(w, r)
	if w.code != 206 {
		return fmt.Errorf("代理验证未完成，状态 %d", w.code)
	}
	return nil
}

func (s *server) selectionAction(ctx context.Context, action string, q selectionRequest) error {
	h := &s.hub
	switch action {
	case "discover":
		return s.discover(ctx)
	case "verify-domain":
		return s.verifyDomain(ctx, q)
	case "start-all":
		return s.beginAll(q)
	case "start":
		return s.beginTrial(q)
	case "schedule", "request", "sync":
		h.mu.Lock()
		h.expireLocked(s.activeStore().epoch())
		h.mu.Unlock()
		return h.change(action, q)
	case "apply", "undo", "cancel", "verify":
	default:
		return errors.New("未知操作")
	}
	h.mu.Lock()
	t := &h.trial
	h.expireLocked(s.activeStore().epoch())
	if q.ID == 0 || q.ID != t.ID || t.Verifying {
		h.mu.Unlock()
		return errors.New("任务已变化或正在验证")
	}
	switch action {
	case "cancel":
		if h.cancel != nil {
			h.cancel()
		}
	case "undo":
		t.Applied = false
	case "apply":
		if t.Running || t.Problem != "" || t.Hit != nil || t.Winner == nil || t.Epoch != s.activeStore().epoch() || t.Expires <= time.Now().UnixMilli() {
			h.mu.Unlock()
			return errors.New("没有可应用的新鲜测速结果")
		}
		cfg := s.activeStore().config()
		_, a := findBestDNSRule(cfg.DNSRules, benchHost)
		if a || !cfg.enabled(t.Winner.WAN) || cfg.Paused {
			h.mu.Unlock()
			return errors.New("当前域名规则或线路状态不允许应用")
		}
		t.Applied = true
	case "verify":
		if !t.Applied {
			h.mu.Unlock()
			return errors.New("请先应用本轮推荐")
		}
		h.mu.Unlock()
		if !s.idleForTest() {
			return errors.New("请等待空闲")
		}
		return s.verifyTrial(ctx, q.ID)
	}
	h.mu.Unlock()
	return nil
}
func (s *server) selectionAPI(w http.ResponseWriter, r *http.Request, role string) {
	action := strings.TrimPrefix(r.URL.Path, "/api/v1/selection/")
	h := &s.hub
	st := s.activeStore()
	if action == "profile" {
		s.profileAPI(w, r, role)
		return
	}
	if r.Method == http.MethodGet && action == "pool" {
		writeJSON(w, 200, s.unifiedPool())
		return
	}
	if action == "matrix" && r.Method == http.MethodGet {
		q := r.URL.Query()
		id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
		h.mu.Lock()
		t := h.trial
		if t.ID == id && t.All != nil && t.Epoch == st.epoch() {
			for i := range t.All.Domains {
				d := &t.All.Domains[i]
				if d.Host == q.Get("host") {
					cells := slices.Clone(d.matrix)
					details := slices.Clone(d.details)
					ips := d.addresses // immutable once published
					h.mu.Unlock()
					writeJSON(w, 200, map[string]any{"ips": ips, "lines": t.Lines, "cells": cells, "details": details, "samples": t.Samples})
					return
				}
			}
		}
		h.mu.Unlock()
		http.Error(w, "no current result", 404)
		return
	}
	if action == "status" {
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", 405)
			return
		}
	} else {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", 405)
			return
		}
		if role != "admin" || !s.dashboard.controls || !sameOriginWriteAllowed(r) {
			http.Error(w, "admin required", 403)
			return
		}
		var q selectionRequest
		size := int64(8192)
		if action == "plan-all" || action == "start-all" {
			size = profileLimit
		}
		if action == "sync" {
			size = 2 << 20
		}
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, size))
		if e != nil || json.Unmarshal(b, &q) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		if action == "plan-all" {
			ctx := st.withContext(r.Context())
			plan, err := s.planAll(q, configFrom(ctx), epochFrom(ctx, st.epoch()))
			if err != nil {
				writeJSON(w, 409, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, plan)
			return
		}
		if (q.Regions != nil || q.Carriers != nil || q.SkipEmpty) && action != "start-all" {
			http.Error(w, "regional scope requires plan-all and start-all", 400)
			return
		}
		if e = s.selectionAction(r.Context(), action, q); e != nil {
			writeJSON(w, 409, map[string]string{"error": e.Error()})
			return
		}
		st.recordAudit(r.RemoteAddr, role, "selection_"+action, st.version(), st.epoch(), "isolated node selection")
	}
	h.mu.Lock()
	h.expireLocked(st.epoch())
	x := h.lists
	x.Files = nil
	t := h.trial
	t.Cells = slices.Clone(t.Cells)
	if t.All != nil {
		p := *t.All
		p.Domains = slices.Clone(p.Domains)
		for i := range p.Domains {
			p.Domains[i].ByLine = maps.Clone(p.Domains[i].ByLine)
			p.Domains[i].Counts = maps.Clone(p.Domains[i].Counts)
		}
		t.All = &p
	}
	cooling, coolingCount := h.cooling.summary(st.epoch(), time.Now())
	h.mu.Unlock()
	hosts := map[string][]string{}
	var responseOnly []string
	for _, key := range cat.Keys {
		hosts[key] = sweepHosts(key)
		for _, host := range hosts[key] {
			if uri, _ := probeTarget(host); uri == "" && !slices.Contains(responseOnly, host) {
				responseOnly = append(responseOnly, host)
			}
		}
	}
	writeJSON(w, 200, map[string]any{"cooling": cooling, "coolingCount": coolingCount, "hosts": hosts, "responseOnly": responseOnly, "trial": t, "lists": x, "now": time.Now().UnixMilli(), "epoch": st.epoch()})
}
