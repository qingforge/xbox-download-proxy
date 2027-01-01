package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	cat "github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
)

// Only the draft is serializable. A fingerprint, completed task, applied
// winner or verification can never be restored as an executable action.
type sweepProfile struct {
	Revision                int64
	Mode                    int
	Groups, Lines, Selected []string
	Samples                 int
	Domain                  string
	Regions, Carriers       map[string][]string
}

const profileLimit = 128 << 10

func cityKey(e cat.Entry) string {
	c := strings.TrimSpace(e.City)
	if e.Country == "中国" {
		c = strings.TrimSuffix(c, "市")
	}
	if c == "" {
		return ""
	}
	return regionKey(e) + " / " + c
}
func nodeCarriers(e cat.Entry) []string {
	var out []string
	for _, s := range strings.Split(e.Carrier, "/") {
		s = strings.TrimSpace(s)
		switch s {
		case "中国电信", "中国联通", "中国移动":
			s = strings.TrimPrefix(s, "中国")
		case "阿卡迈", "Akamai Technologies, Inc.", "Akamai International B.V.":
			s = "Akamai"
		}
		if s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{"未标注"}
	}
	return out
}

func validFilters(m map[string][]string) bool {
	for k, values := range m {
		if !slices.Contains(cat.Keys, k) || len(values) == 0 || len(values) > 256 {
			return false
		}
		seen := make(map[string]bool)
		for _, v := range values {
			if seen[v] || strings.TrimSpace(v) == "" || len(v) > 384 || strings.ContainsAny(v, "\x00\r\n") {
				return false
			}
			seen[v] = true
		}
	}
	return true
}

func (p sweepProfile) request() (selectionRequest, error) {
	q := selectionRequest{Groups: p.Groups, Lines: p.Lines, Samples: p.Samples, Selected: p.Selected, Domain: p.Domain}
	if p.Mode < 0 || p.Mode > 2 || len(p.Lines) == 0 || len(p.Groups) == 0 || !validFilters(p.Regions) || !validFilters(p.Carriers) ||
		(p.Mode == 2) != (len(p.Selected) > 0) || (p.Mode != 1 && (len(p.Regions) > 0 || len(p.Carriers) > 0)) ||
		(p.Mode == 0 && (p.Domain != "" || len(p.Groups) != len(cat.Keys))) {
		return q, errors.New("测速配置与测试范围不匹配")
	}
	q.SkipEmpty = true
	q.Regions = map[string][]string{}
	q.Carriers = map[string][]string{}
	for _, key := range p.Groups {
		if v, ok := p.Regions[key]; ok {
			q.Regions[key] = v
		}
		if v, ok := p.Carriers[key]; ok {
			q.Carriers[key] = v
		}
	}
	return q, nil
}

func (h *speedHub) profilePath() string {
	return filepath.Join(filepath.Dir(h.path), "sweep-profile.json")
}

// Caller holds profileMu. Keep disk IO off the sampling mutex.
func (h *speedHub) readProfile() (sweepProfile, error) {
	var p sweepProfile
	if h.path == "" {
		return p, nil
	}
	f, err := os.Open(h.profilePath())
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, profileLimit+1))
	if err != nil || len(b) > profileLimit || json.Unmarshal(b, &p) != nil || p.Revision <= 0 {
		return p, errors.New("测速配置损坏")
	}
	_, err = p.request()
	return p, err
}

func (s *server) profileAPI(w http.ResponseWriter, r *http.Request, role string) {
	if role != "admin" || !s.dashboard.controls {
		http.Error(w, "admin required", 403)
		return
	}
	h := &s.hub
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET/POST only", 405)
		return
	}
	var p sweepProfile
	fail := func(code int, msg string) { writeJSON(w, code, map[string]string{"error": msg}) }
	if r.Method == "POST" {
		if !sameOriginWriteAllowed(r) {
			http.Error(w, "denied", 403)
			return
		}
		if h.path == "" {
			fail(409, "未配置持久化目录")
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, profileLimit))
		dec.DisallowUnknownFields()
		if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
			fail(400, "测速配置格式无效")
			return
		}
		q, err := p.request()
		if err != nil {
			fail(409, err.Error())
			return
		}
		st := s.activeStore()
		ctx := st.withContext(r.Context())
		if _, err = s.planAll(q, configFrom(ctx), epochFrom(ctx, st.epoch())); err != nil {
			fail(409, err.Error())
			return
		}
	}
	h.profileMu.Lock()
	current, err := h.readProfile()
	if err != nil {
		h.profileMu.Unlock()
		fail(500, "无法读取已保存的测速配置，请检查状态目录")
		return
	}
	if r.Method == "GET" {
		h.profileMu.Unlock()
		writeJSON(w, 200, current)
		return
	}
	if p.Revision != current.Revision {
		h.profileMu.Unlock()
		fail(409, "其他页面已更新测速配置，请重新加载")
		return
	}
	p.Revision = max(time.Now().UnixMilli(), current.Revision+1)
	b, err := json.Marshal(p)
	if err != nil || len(b) > profileLimit || atomicWriteBytes(h.profilePath(), b) != nil {
		h.profileMu.Unlock()
		fail(500, "测速配置保存失败")
		return
	}
	h.profileMu.Unlock()
	st := s.activeStore()
	st.recordAudit(r.RemoteAddr, role, "selection_profile", st.version(), st.epoch(), "saved test preferences")
	writeJSON(w, 200, p)
}
