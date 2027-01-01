package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"time"
)

// Only the public benchmark has a trusted digest for every aligned block.
// Keep the ordinary lookup and its fallbacks. A stale or unrelated trial
// cannot override these results.
func (s *server) streamCandidates(req *http.Request, ep uint64, line, host string, resolved []netip.Addr) ([]netip.Addr, int) {
	cfg := configFrom(req.Context())
	if cfg == nil || cfg.count() != 1 || !cfg.enabled(line) || len(resolved) == 0 || req.Method != "GET" || host != benchHost || req.Host != benchHost || req.URL.RequestURI() != testPath || hasConditionalHeaders(req.Header) || len(req.Header.Values("Authorization")) > 0 || len(req.Header.Values("Cookie")) > 0 {
		return resolved, 0
	}
	if _, ok := findBestDNSRule(cfg.DNSRules, host); ok {
		return resolved, 0
	}
	match := rangeRE.FindStringSubmatch(req.Header.Get("Range"))
	if len(match) != 3 {
		return resolved, 0
	}
	lo, e1 := strconv.ParseInt(match[1], 10, 64)
	hi, e2 := strconv.ParseInt(match[2], 10, 64)
	if e1 != nil || e2 != nil || lo%block != 0 || hi >= testSize || hi+1-lo <= limit || ((hi+1)%block != 0 && hi+1 != testSize) {
		return resolved, 0
	}
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	t := &h.trial
	now := time.Now()
	if t.All == nil || !t.All.TopThree || t.Running || t.Problem != "" || t.Epoch != ep || s.activeStore().epoch() != ep || t.Expires <= now.UnixMilli() || t.Winner == nil || len(t.Lines) != 1 || t.Lines[0] != line || t.Winner.WAN != line || !t.Winner.VerifiedSHA256 {
		return resolved, 0
	}
	var best []nodeProbeResult
	for _, d := range t.All.Domains {
		if d.Host != host {
			continue
		}
		for _, f := range d.Finalists {
			if f.Median != nil && f.Median.WAN == line && f.Median.Host == host && f.Median.OK && f.Median.VerifiedSHA256 {
				best = append(best, *f.Median)
			}
		}
	}
	sort.SliceStable(best, func(i, j int) bool { return best[i].SpeedMbps > best[j].SpeedMbps })
	var result []netip.Addr
	for _, v := range best {
		ip, err := netip.ParseAddr(v.IP)
		if err == nil && public(ip) && !h.cooling.active(ep, nodeKey{line, host, ip}, now) {
			result = append(result, ip)
		}
	}
	n := len(result)
	if n == 0 {
		return resolved, 0
	}
	for _, ip := range resolved {
		if !slices.Contains(result, ip) && !h.cooling.active(ep, nodeKey{line, host, ip}, now) {
			result = append(result, ip)
		}
	}
	return result, n
}

type prefetchedBody struct {
	io.Reader
	io.Closer
	cancel context.CancelFunc
}

func (b *prefetchedBody) Close() error { b.cancel(); return b.Closer.Close() }

// Keep the original connection until the replacement has actually returned a
// faster block. The probe time budget includes opening the new connection.
func (s *server) fasterLeg(req *http.Request, wan, host string, ip netip.Addr, h http.Header, rg string, v version, off int64, observed time.Duration) (*http.Response, bool) {
	if observed <= 0 {
		return nil, false
	}
	ctx, cancel := context.WithCancel(req.Context())
	budget := min(1500*time.Millisecond, observed*9/10)
	started := time.Now()
	timer := time.AfterFunc(budget, cancel)
	defer timer.Stop()
	alt, addr, err := s.dialCandidate(ctx, wan, host, "GET", req.URL.RequestURI(), h, ip, 1)
	ok := false
	defer func() {
		if !ok {
			cancel()
			if alt != nil {
				alt.Body.Close()
			}
		}
	}()
	if err != nil || alt == nil || addr != ip || !v.accept(alt, rg) {
		return nil, false
	}
	buf := make([]byte, block)
	n, err := io.ReadFull(alt.Body, buf)
	if err != nil || time.Since(started) >= budget || v.pinned && !matches(off, buf) || !timer.Stop() || ctx.Err() != nil {
		s.retryBytes.Add(uint64(n))
		return nil, false
	}
	alt.Body = &prefetchedBody{io.MultiReader(bytes.NewReader(buf), alt.Body), alt.Body, cancel}
	ok = true
	return alt, true
}

func (s *server) demoteStreamNode(ep uint64, line, host string, ip netip.Addr, reason string) {
	if s.activeStore().epoch() != ep {
		return
	}
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.trial.Epoch == ep && !h.trial.Running && h.trial.All != nil && h.trial.All.TopThree {
		h.cooling.note(ep, nodeKey{line, host, ip}, nodeProbeResult{Error: reason}, time.Now())
	}
}
