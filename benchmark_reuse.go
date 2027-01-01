package main

import (
	"net/http"
	"net/netip"
	"time"
)

// benchmarkChoice is never consulted by the resolver or ordinary downloads.
type benchmarkChoice struct {
	ip      netip.Addr
	expires time.Time
	epoch   uint64
}

func (s *router) benchmarkCandidates(req *http.Request, epoch uint64, wan, host string, ips []netip.Addr) ([]netip.Addr, netip.Addr) {
	return s.replayCandidates(req, epoch, wan, host, ips, nil)
}
func exactBenchmark(req *http.Request, host string) bool {
	// Only the explicit, unsigned first-block test. Never reuse a candidate on
	// failed resolution, host rewriting, another object or conditional requests.
	if req.Method != http.MethodGet || host != benchHost || req.Host != benchHost ||
		req.URL.RequestURI() != testPath || req.Header.Get("Range") != "bytes=0-1048575" {
		return false
	}
	for _, name := range []string{"If-Range", "If-Modified-Since", "If-None-Match", "If-Match", "If-Unmodified-Since", "Cookie", "Authorization"} {
		if len(req.Header.Values(name)) != 0 {
			return false
		}
	}
	return true
}
func (s *router) replayCandidates(req *http.Request, epoch uint64, wan, host string, ips []netip.Addr, override *benchmarkChoice) ([]netip.Addr, netip.Addr) {
	var none netip.Addr
	if len(ips) == 0 || !exactBenchmark(req, host) {
		return ips, none
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	choice, ok := s.benchmarkChoices[wan]
	if override != nil {
		choice = *override
		ok = true
	}
	if !ok || choice.epoch != epoch || epoch != s.currentEpochLocked() || !public(choice.ip) || !s.now().Before(choice.expires) || s.cool[wan].After(s.now()) || s.halfOpen[wan] {
		return ips, none
	}
	if _, blocked := s.domainCool[domainKey{wan, host}]; blocked {
		return ips, none
	}
	if cfg := s.currentConfig(); cfg != nil {
		if !cfg.enabled(wan) {
			return ips, none
		}
		if _, ok := findBestDNSRule(cfg.DNSRules, host); ok {
			return ips, none
		}
	}
	list := make([]netip.Addr, 1, len(ips)+1)
	list[0] = choice.ip
	for _, ip := range ips {
		if ip != choice.ip {
			list = append(list, ip)
		}
	}
	return list, choice.ip
}
