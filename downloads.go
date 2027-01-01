package main

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func downloadRate(n int64, d time.Duration) float64 {
	if n <= 0 || d <= 0 {
		return 0
	}
	return float64(n) * 8e-6 / d.Seconds()
}

type downloadTask struct {
	TransferMbps  float64  `json:"transferMbps"`
	SetupMs       int64    `json:"setupMs"`
	ElapsedMs     int64    `json:"elapsedMs"`
	ID            uint64   `json:"id"`
	StartedAt     int64    `json:"startedAt"`
	FinishedAt    int64    `json:"finishedAt,omitempty"`
	State         string   `json:"state"` // "queued", "active", "completed", "failed"
	Platform      string   `json:"platform"`
	OriginalHost  string   `json:"originalHost"`
	TargetHost    string   `json:"targetHost"`
	SanitizedURL  string   `json:"sanitizedUrl"`
	Range         string   `json:"range,omitempty"`
	TotalSize     int64    `json:"totalSize"`
	Delivered     int64    `json:"delivered"`
	TTFBMs        int64    `json:"ttfbMs"`
	SpeedMbps     float64  `json:"speedMbps"`
	AvgMbps       float64  `json:"avgMbps"`
	Line          string   `json:"line"`
	Node          string   `json:"node"`
	Queued        bool     `json:"queued"`
	QueueWaitMs   int64    `json:"queueWaitMs"`
	Attempts      []string `json:"attempts"`
	Handovers     int      `json:"handovers"`
	SlowDetected  bool     `json:"slowDetected"`
	IntegrityMode string   `json:"integrityMode"` // "sha256_manifest", "strong_etag", "content_length", "http_status", "unverified"
	StatusCode    int      `json:"statusCode"`
}

type taskRegistry struct {
	mu     sync.Mutex
	seq    atomic.Uint64
	active map[uint64]*downloadTask
	recent []downloadTask
}

var downloads = taskRegistry{
	active: map[uint64]*downloadTask{},
}

// sanitizeDownloadURL strips signed query tokens/credentials while preserving
// the host and clean path for safe display and clipboard copy.
func sanitizeDownloadURL(host, reqURI string) string {
	cleanPath := reqURI
	hasQuery := false
	if qIdx := strings.IndexByte(reqURI, '?'); qIdx >= 0 {
		cleanPath = reqURI[:qIdx]
		hasQuery = qIdx < len(reqURI)-1
	}
	if !strings.HasPrefix(cleanPath, "/") {
		cleanPath = "/" + cleanPath
	}
	if hasQuery {
		return "http://" + host + cleanPath + "?[REDACTED]"
	}
	return "http://" + host + cleanPath
}

func (tr *taskRegistry) begin(origHost, targetHost, reqURI, rg string) uint64 {
	id := tr.seq.Add(1)
	pid := platformIDForHost(origHost)
	if pid == "" {
		pid = platformIDForHost(targetHost)
	}
	task := &downloadTask{
		ID:           id,
		StartedAt:    time.Now().UnixMilli(),
		State:        "queued",
		Platform:     pid,
		OriginalHost: origHost,
		TargetHost:   targetHost,
		SanitizedURL: sanitizeDownloadURL(origHost, reqURI),
		Range:        rg,
	}
	tr.mu.Lock()
	tr.active[id] = task
	tr.mu.Unlock()
	return id
}

func (tr *taskRegistry) activate(id uint64, line, node string, queued bool, wait time.Duration, totalSize int64, integrity string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if t := tr.active[id]; t != nil {
		t.State = "active"
		t.Line = line
		t.Node = node
		t.Queued = queued
		t.QueueWaitMs = wait.Milliseconds()
		t.TotalSize = totalSize
		t.IntegrityMode = integrity
	}
}

func (tr *taskRegistry) finish(id uint64, state, line, node string, code int, delivered, totalSize int64, elapsed time.Duration, attempts []string, handovers int, slow bool, integrity string, transfer ...time.Duration) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	t := tr.active[id]
	if t == nil {
		return
	}
	delete(tr.active, id)
	now := time.Now().UnixMilli()
	t.FinishedAt = now
	t.State = state
	if line != "" {
		t.Line = line
	}
	if node != "" {
		t.Node = node
	}
	t.StatusCode = code
	t.Delivered = delivered
	if totalSize > 0 {
		t.TotalSize = totalSize
	}
	if len(attempts) > 0 {
		t.Attempts = slices.Clone(attempts)
	}
	t.Handovers = handovers
	t.SlowDetected = slow
	if integrity != "" {
		t.IntegrityMode = integrity
	}
	if delivered > 0 && elapsed > 0 {
		mbps := downloadRate(delivered, elapsed)
		t.ElapsedMs = elapsed.Milliseconds()
		if len(transfer) > 0 {
			t.TransferMbps = downloadRate(delivered, transfer[0])
			t.SetupMs = max(0, (elapsed - transfer[0]).Milliseconds())
		}
		t.AvgMbps = mbps
		t.SpeedMbps = mbps
	}
	const maxRecent = 120
	if len(tr.recent) < maxRecent {
		tr.recent = append(tr.recent, downloadTask{})
	}
	copy(tr.recent[1:], tr.recent)
	tr.recent[0] = *t
}

func (tr *taskRegistry) resetForTest() {
	tr.mu.Lock()
	clear(tr.active)
	tr.recent = nil
	tr.mu.Unlock()
}

func (tr *taskRegistry) setTTFB(id uint64, ttfb time.Duration) {
	tr.mu.Lock()
	if t := tr.active[id]; t != nil && ttfb > 0 {
		t.TTFBMs = ttfb.Milliseconds()
	}
	tr.mu.Unlock()
}

func (tr *taskRegistry) snapshot() (active []downloadTask, recent []downloadTask) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	active = make([]downloadTask, 0, len(tr.active))
	for _, t := range tr.active {
		active = append(active, *t)
	}
	slices.SortFunc(active, func(a, b downloadTask) int {
		if a.ID > b.ID {
			return -1
		}
		if a.ID < b.ID {
			return 1
		}
		return 0
	})
	recent = slices.Clone(tr.recent)
	return active, recent
}

// Manual candidate node import into isolated diagnostic pool (never bypasses public IPv4 validation).
func (t *nodeTable) importTestNodes(category, rawText string) (added int, ignored int, errs []string) {
	cat := strings.TrimSpace(category)
	if cat == "" {
		cat = benchHost
	}
	t.Lock()
	defer t.Unlock()
	if t.imported == nil {
		t.imported = map[string][]netip.Addr{}
	}
	list := t.imported[cat]
	for idx, line := range strings.Split(rawText, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		token := strings.FieldsFunc(s, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t'
		})
		if len(token) == 0 {
			continue
		}
		ip, err := netip.ParseAddr(strings.TrimSpace(token[0]))
		if err != nil || !public(ip) {
			errs = append(errs, fmt.Sprintf("line %d: %q is not a valid public IPv4 address", idx+1, token[0]))
			continue
		}
		if slices.Contains(list, ip) {
			ignored++
			continue
		}
		if len(list) >= 128 {
			errs = append(errs, "import pool quota (128 addresses) reached")
			break
		}
		list = append(list, ip)
		added++
	}
	t.imported[cat] = list
	return added, ignored, errs
}

func (t *nodeTable) importedSnapshot() map[string][]string {
	t.Lock()
	defer t.Unlock()
	out := map[string][]string{}
	for k, ips := range t.imported {
		strs := make([]string, len(ips))
		for i, ip := range ips {
			strs[i] = ip.String()
		}
		out[k] = strs
	}
	return out
}

func (t *nodeTable) clearImported(category string) {
	t.Lock()
	defer t.Unlock()
	if category == "" {
		clear(t.imported)
	} else {
		delete(t.imported, category)
	}
}
