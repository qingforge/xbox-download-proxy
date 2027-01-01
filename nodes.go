package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type nodeKey struct {
	wan, host string
	ip        netip.Addr
}

type state struct {
	sample
	ttfbMs    int64
	successes uint64
	failures  uint64
	until     time.Time
}

type resolverKey struct {
	wan, resolver string
}

type resolverStat struct {
	queries   uint64
	failures  uint64
	consecBad int
	lastMs    int64
	until     time.Time
}

type nodeSnapshot struct {
	WAN            string  `json:"wan"`
	Host           string  `json:"host"`
	IP             string  `json:"ip"`
	AddressFamily  string  `json:"addressFamily"`
	RegionCode     string  `json:"regionCode"`
	Source         string  `json:"source"` // "verified_schedule" or "diagnostic_only"
	DiagnosticOnly bool    `json:"diagnosticOnly"`
	SpeedMbps      float64 `json:"speedMbps"`
	TTFBMs         int64   `json:"ttfbMs"`
	Successes      uint64  `json:"successes"`
	Failures       uint64  `json:"failures"`
	Cooldown       int     `json:"cooldown"`
	ExpiresInSec   int     `json:"expiresInSec"`
	UpdatedAt      int64   `json:"updatedAt"`
}

type nodeTable struct {
	sync.Mutex
	epoch     uint64
	entries   map[nodeKey]state // verified content-checked schedulable scores ONLY
	diag      map[nodeKey]state // unverified / imported diagnostic-only scores (never alter rank)
	resolvers map[resolverKey]resolverStat
	imported  map[string][]netip.Addr // isolated test-only imported nodes keyed by category/host
}

var nodes = nodeTable{
	epoch:     1,
	entries:   make(map[nodeKey]state),
	diag:      make(map[nodeKey]state),
	resolvers: make(map[resolverKey]resolverStat),
	imported:  make(map[string][]netip.Addr),
}

func (t *nodeTable) resetEpoch(epoch uint64) {
	t.Lock()
	defer t.Unlock()
	if epoch > t.epoch {
		t.epoch = epoch
	}
	clear(t.entries)
	clear(t.diag)
	clear(t.resolvers)
}

func (t *nodeTable) currentEpoch() uint64 {
	t.Lock()
	defer t.Unlock()
	if t.epoch == 0 {
		t.epoch = 1
	}
	return t.epoch
}

// note records a node performance observation for the current policy epoch.
// Calling note without an explicit epoch uses the table's active epoch.
func (t *nodeTable) note(k nodeKey, n int64, dt time.Duration, bad bool) {
	t.noteEpoch(0, k, n, dt, 0, bad)
}

func (t *nodeTable) noteEpoch(epoch uint64, k nodeKey, n int64, dt, ttfb time.Duration, bad bool) {
	if !public(k.ip) || (!bad && (n < block || dt <= 0)) {
		return
	}
	t.Lock()
	defer t.Unlock()
	if t.entries == nil {
		t.entries = make(map[nodeKey]state)
	}
	if epoch > 0 && t.epoch > 0 && epoch != t.epoch {
		// Stale observation from an outdated configuration epoch; ignore cleanly.
		return
	}
	now := time.Now()
	if _, exists := t.entries[k]; !exists && len(t.entries) >= 256 {
		var eldest nodeKey
		var when time.Time
		for key, v := range t.entries {
			if when.IsZero() || v.at.Before(when) {
				eldest, when = key, v.at
			}
		}
		delete(t.entries, eldest)
	}
	v := t.entries[k]
	if bad {
		v.until = now.Add(25 * time.Second)
		v.speed = 0
		v.failures++
	} else {
		speed := float64(n) * 8e-6 / dt.Seconds()
		if v.speed > 0 && now.Sub(v.at) < 2*time.Minute {
			speed = .55*v.speed + .45*speed
		}
		v.speed = speed
		v.until = time.Time{}
		v.successes++
		if ttfb > 0 {
			v.ttfbMs = ttfb.Milliseconds()
		}
	}
	v.at = now
	t.entries[k] = v
}

func (t *nodeTable) noteResolver(epoch uint64, wan, ns string, dt time.Duration, failed bool) {
	t.Lock()
	defer t.Unlock()
	if epoch > 0 && t.epoch > 0 && epoch != t.epoch {
		return
	}
	if t.resolvers == nil {
		t.resolvers = make(map[resolverKey]resolverStat)
	}
	k := resolverKey{wan: wan, resolver: ns}
	st := t.resolvers[k]
	st.queries++
	st.lastMs = dt.Milliseconds()
	if failed {
		st.failures++
		st.consecBad++
		if st.consecBad >= 2 {
			st.until = time.Now().Add(20 * time.Second)
		}
	} else {
		st.consecBad = 0
		st.until = time.Time{}
	}
	t.resolvers[k] = st
}

func (t *nodeTable) resolverCooling(wan, ns string) bool {
	t.Lock()
	defer t.Unlock()
	if t.resolvers == nil {
		return false
	}
	return time.Now().Before(t.resolvers[resolverKey{wan: wan, resolver: ns}].until)
}

// A node can be selected only from this lookup, never from cached IPs.
func (t *nodeTable) rank(wan, host string, ips []netip.Addr) {
	t.Lock()
	defer t.Unlock()
	now := time.Now()
	weight := func(ip netip.Addr) float64 {
		v := t.entries[nodeKey{wan, host, ip}]
		if now.Before(v.until) {
			return -1
		}
		if v.at.IsZero() || now.Sub(v.at) > 2*time.Minute {
			return 12
		}
		return v.speed
	}
	sort.SliceStable(ips, func(i, j int) bool { return weight(ips[i]) > weight(ips[j]) })
}

// noteDiagnostic records an unverified diagnostic probe result without ever
// promoting the node or altering official schedulable rank().
func (t *nodeTable) noteDiagnostic(epoch uint64, k nodeKey, n int64, dt, ttfb time.Duration, bad bool) {
	if !public(k.ip) {
		return
	}
	t.Lock()
	defer t.Unlock()
	if epoch > 0 && t.epoch > 0 && epoch != t.epoch {
		return
	}
	if t.diag == nil {
		t.diag = make(map[nodeKey]state)
	}
	if _, exists := t.diag[k]; !exists && len(t.diag) >= 256 {
		clear(t.diag)
	}
	now := time.Now()
	v := t.diag[k]
	if bad {
		v.failures++
		v.speed = 0
		v.until = now.Add(25 * time.Second)
	} else {
		if dt > 0 && n > 0 {
			v.speed = float64(n) * 8e-6 / dt.Seconds()
		}
		v.successes++
		v.until = time.Time{}
		if ttfb > 0 {
			v.ttfbMs = ttfb.Milliseconds()
		}
	}
	v.at = now
	t.diag[k] = v
}

func inferRegionCode(host string, ip netip.Addr) string {
	if strings.HasSuffix(host, ".cn") {
		return "CN"
	}
	if !ip.IsValid() {
		return "UN"
	}
	b := ip.As4()
	switch b[0] {
	case 23, 104, 184:
		return "GLOBAL-CDN"
	case 119, 123, 180, 220, 223:
		return "CN"
	default:
		return "INTL"
	}
}

func (t *nodeTable) snapshot() []nodeSnapshot {
	t.Lock()
	defer t.Unlock()
	now := time.Now()
	out := make([]nodeSnapshot, 0, len(t.entries)+len(t.diag))
	appendMap := func(m map[nodeKey]state, diagOnly bool) {
		for k, v := range m {
			if diagOnly {
				if _, hasOfficial := t.entries[k]; hasOfficial {
					continue
				}
			}
			cool := 0
			if left := time.Until(v.until); left > 0 {
				cool = int((left + time.Second - 1) / time.Second)
			}
			exp := max(0, int((2*time.Minute-now.Sub(v.at))/time.Second))
			fam := "IPv4"
			if k.ip.Is6() {
				fam = "IPv6"
			}
			src := "verified_schedule"
			if diagOnly {
				src = "diagnostic_only"
			}
			out = append(out, nodeSnapshot{
				WAN:            k.wan,
				Host:           k.host,
				IP:             k.ip.String(),
				AddressFamily:  fam,
				RegionCode:     inferRegionCode(k.host, k.ip),
				Source:         src,
				DiagnosticOnly: diagOnly,
				SpeedMbps:      v.speed,
				TTFBMs:         v.ttfbMs,
				Successes:      v.successes,
				Failures:       v.failures,
				Cooldown:       cool,
				ExpiresInSec:   exp,
				UpdatedAt:      v.at.UnixMilli(),
			})
		}
	}
	appendMap(t.entries, false)
	appendMap(t.diag, true)
	sort.Slice(out, func(i, j int) bool {
		if out[i].DiagnosticOnly != out[j].DiagnosticOnly {
			return !out[i].DiagnosticOnly
		}
		if out[i].WAN != out[j].WAN {
			return out[i].WAN < out[j].WAN
		}
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].SpeedMbps > out[j].SpeedMbps
	})
	return out
}

func serversForLine(c *settings, wan string) []string {
	if c != nil {
		if ns := c.LineResolvers[wan]; ns != "" && slices.Contains(resolvers, ns) {
			return []string{ns}
		}
		if c.Resolver != "" {
			return []string{c.Resolver}
		}
	}
	// Put healthy resolvers ahead of any resolver currently in short penalty.
	ordered := slices.Clone(resolvers)
	sort.SliceStable(ordered, func(i, j int) bool {
		ci := nodes.resolverCooling(wan, ordered[i])
		cj := nodes.resolverCooling(wan, ordered[j])
		return !ci && cj
	})
	return ordered
}

func candidates(ctx context.Context, wan, host string) []netip.Addr {
	epoch := epochFrom(ctx, nodes.currentEpoch())
	cfg := configFrom(ctx)
	if cfg != nil && len(cfg.DNSRules) > 0 {
		if ips, handled := matchStaticDNSRules(cfg.DNSRules, host); handled {
			nodes.rank(wan, host, ips)
			return ips
		}
	}
	out := lookupSpecificServers(ctx, epoch, wan, host, serversForLine(cfg, wan))
	nodes.rank(wan, host, out)
	return out
}

func lookupSpecificServers(ctx context.Context, epoch uint64, wan, host string, servers []string) []netip.Addr {
	return lookupSpecificServersFamily(ctx, epoch, wan, host, "ip4", servers)
}

func lookupSpecificServersFamily(ctx context.Context, epoch uint64, wan, host, networkFamily string, servers []string) []netip.Addr {
	if len(servers) == 0 {
		return nil
	}
	if networkFamily == "" {
		networkFamily = "ip4"
	}
	ctx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	answers := make(chan []netip.Addr, len(servers))
	for _, ns := range servers {
		ns := ns
		go func() {
			dnsSvc.plainUpstreamCount.Add(1)
			r := net.Resolver{PreferGo: true, Dial: func(c context.Context, n, _ string) (net.Conn, error) {
				return dial(source[wan], n).DialContext(c, n, ns)
			}}
			start := time.Now()
			ips, err := r.LookupNetIP(ctx, networkFamily, host+".")
			dt := time.Since(start)
			nodes.noteResolver(epoch, wan, ns, dt, err != nil || len(ips) == 0)
			if networkFamily == "ip4" {
				logLookup(ctx, start, wan, host, ns, ips, err)
			}
			answers <- ips
		}()
	}
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	var grace <-chan time.Time
	for i := 0; i < len(servers); i++ {
		select {
		case ips := <-answers:
			for _, ip := range ips {
				ip = ip.Unmap()
				okAddr := false
				if networkFamily == "ip6" {
					okAddr = ip.Is6() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback()
				} else {
					okAddr = public(ip)
				}
				if okAddr && !seen[ip] && len(out) < 16 {
					seen[ip] = true
					out = append(out, ip)
				}
			}
			t, _ := ctx.Value(traceKey{}).(trace)
			if len(out) > 0 && i == 0 && t.purpose != "check" && len(servers) > 1 {
				grace = time.After(75 * time.Millisecond)
			}
		case <-grace:
			i = len(servers)
		case <-ctx.Done():
			i = len(servers)
		}
	}
	return out
}

func matchStaticDNSRules(rules []dnsRule, host string) ([]netip.Addr, bool) {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	var best *dnsRule
	bestScore := -1
	for i := range rules {
		r := &rules[i]
		if !r.Enabled {
			continue
		}
		p := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(r.Pattern)), ".")
		score := -1
		switch {
		case p == h && !strings.HasPrefix(p, "*"):
			score = 10000 + len(p)
		case strings.HasPrefix(p, "*."):
			suffix := p[1:] // ".example.com"
			if strings.HasSuffix(h, suffix) && len(h) > len(suffix) {
				score = 5000 + len(suffix)
			}
		case strings.HasPrefix(p, "*"):
			root := p[1:] // "example.com"
			if h == root || strings.HasSuffix(h, "."+root) {
				score = 2000 + len(root)
			}
		}
		if score > bestScore {
			bestScore = score
			best = r
		}
	}
	if best == nil {
		return nil, false
	}
	switch best.Mode {
	case "empty":
		return nil, true
	case "static":
		var out []netip.Addr
		seen := map[netip.Addr]bool{}
		for _, raw := range best.Addresses {
			if ip, err := netip.ParseAddr(raw); err == nil && public(ip) && !seen[ip] {
				seen[ip] = true
				out = append(out, ip)
			}
		}
		return out, true
	default:
		return nil, false
	}
}

// Compare up to two nodes per WAN using the same known 1 MiB block.
func pilot(ctx context.Context, wan string) netip.Addr {
	epoch := epochFrom(ctx, nodes.currentEpoch())
	ips := resolve(ctx, wan, benchHost)
	if len(ips) == 0 {
		return netip.Addr{}
	}
	if len(ips) > 2 {
		ips = ips[:2]
	}
	var good []netip.Addr
	for _, ip := range ips {
		sub, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		start := time.Now()
		rg := "bytes=0-1048575"
		res, _, e := dialHTTP(sub, wan, benchHost, "GET", testPath, http.Header{"Range": {rg}}, ip)
		ttfb := time.Since(start)
		ok := false
		if e == nil {
			if validPartial(res, rg) && identity(res) {
				buf := make([]byte, block)
				_, e = io.ReadFull(res.Body, buf)
				ok = e == nil && matches(0, buf)
			}
			res.Body.Close()
		}
		cancel()
		dt := time.Since(start)
		nodes.noteEpoch(epoch, nodeKey{wan, benchHost, ip}, block, dt, ttfb, !ok)
		if ok {
			good = append(good, ip)
		}
		fmt.Printf("Xbox Download Proxy pilot %s %s valid=%t ms=%d\n", wan, ip, ok, dt.Milliseconds())
	}
	if len(good) == 0 {
		return netip.Addr{}
	}
	nodes.rank(wan, benchHost, good)
	fmt.Printf("Xbox Download Proxy pick %s %v\n", wan, good)
	return good[0]
}

var probeSlots = make(chan struct{}, 4)

type nodeProbeResult struct {
	digest         [32]byte
	WAN            string  `json:"wan"`
	Host           string  `json:"host"`
	IP             string  `json:"ip"`
	OK             bool    `json:"ok"`
	DiagnosticOnly bool    `json:"diagnosticOnly"`
	StatusCode     int     `json:"statusCode"`
	Bytes          int64   `json:"bytes"`
	TTFBMs         int64   `json:"ttfbMs"`
	ElapsedMs      int64   `json:"elapsedMs"`
	SpeedMbps      float64 `json:"speedMbps"`
	VerifiedSHA256 bool    `json:"verifiedSha256"`
	Error          string  `json:"error,omitempty"`
}

func (t *nodeTable) isImportedForHost(host string, ip netip.Addr) bool {
	t.Lock()
	defer t.Unlock()
	return slices.Contains(t.imported[host], ip)
}

// probeSelectedNodes executes an on-demand 1 MiB Range speed & integrity test
// against 1..32 approved public IPv4 candidate nodes with a 3..10s per-node timeout.
// Unverified samples (hosts without cryptographic content digest) are strictly recorded
// as diagnostic-only and NEVER alter official download scheduling scores.
func (s *server) probeSelectedNodes(ctx context.Context, wan, host string, ips []netip.Addr, timeoutSec int) []nodeProbeResult {
	return s.runNodeProbes(ctx, wan, host, ips, timeoutSec, false)
}
func (s *server) runNodeProbes(ctx context.Context, wan, host string, ips []netip.Addr, timeoutSec int, catalog bool) []nodeProbeResult {
	return s.runProbes(ctx, wan, host, ips, timeoutSec, catalog, false)
}

func (s *server) runProbes(ctx context.Context, wan, host string, ips []netip.Addr, timeoutSec int, catalog, background bool) []nodeProbeResult {
	if timeoutSec < 3 {
		timeoutSec = 3
	} else if timeoutSec > 10 {
		timeoutSec = 10
	}
	if host == "" {
		host = benchHost
	}
	// Deduplicate IPs while preserving caller order
	uniqueIPs := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		if !slices.Contains(uniqueIPs, ip) {
			uniqueIPs = append(uniqueIPs, ip)
		}
	}
	ips = uniqueIPs

	uri := testPath
	if catalog {
		uri, _ = probeTarget(host)
	}
	epoch := uint64(1)
	if st := s.activeStore(); st != nil {
		epoch = epochFrom(ctx, st.epoch())
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Background DNS probes share the concurrency cap, never cancel a user's sweep.
	if !background {
		// Task-ID bound cancellation handle so an exiting older task never clears a newer task's cancel handle!
		s.probeMu.Lock()
		if s.nodeProbeCancel != nil {
			s.nodeProbeCancel()
		}
		s.activeProbeID++
		myProbeID := s.activeProbeID

		s.nodeProbeCancel = cancel
		s.probeMu.Unlock()
		defer func() {

			s.probeMu.Lock()
			if s.activeProbeID == myProbeID {
				s.nodeProbeCancel = nil
			}
			s.probeMu.Unlock()
		}()

	}
	// Build approved candidate set for (wan, host): resolved candidates U imported[host]
	approvedSet := map[netip.Addr]bool{}
	if !catalog {
		for _, cIP := range s.resolveCandidates(runCtx, wan, host) {
			approvedSet[cIP] = true
		}
	}
	for _, ip := range ips {
		if catalog || nodes.isImportedForHost(host, ip) {
			approvedSet[ip] = true
		}
	}

	hasContentManifest := host == benchHost && uri == testPath
	results := make([]nodeProbeResult, len(ips))
	sem := probeSlots
	var wg sync.WaitGroup
	for i, ip := range ips {
		i, ip := i, ip
		wg.Add(1)
		go func() {
			defer wg.Done()
			resItem := nodeProbeResult{
				WAN:            wan,
				Host:           host,
				IP:             ip.String(),
				DiagnosticOnly: catalog || !hasContentManifest || nodes.isImportedForHost(host, ip),
			}
			if uri == "" || !approvedSet[ip] {
				resItem.Error = "node_not_approved_for_domain"
				results[i] = resItem
				return
			}
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-runCtx.Done():
				resItem.Error = "canceled"
				results[i] = resItem
				return
			}
			sub, subCancel := context.WithTimeout(runCtx, time.Duration(timeoutSec)*time.Second)
			defer subCancel()
			rg := fmt.Sprintf("bytes=0-%d", block-1)
			start := time.Now()
			resp, _, err := s.dialCandidate(sub, wan, host, "GET", uri, http.Header{"Range": {rg}}, ip, len(ips))
			ttfb := time.Since(start)
			resItem.TTFBMs = ttfb.Milliseconds()
			if err != nil {
				resItem.ElapsedMs = time.Since(start).Milliseconds()
				resItem.Error = probeFailure(sub, err, false)
				if runCtx.Err() == nil {
					if resItem.DiagnosticOnly {
						nodes.noteDiagnostic(epoch, nodeKey{wan: wan, host: host, ip: ip}, 0, time.Since(start), ttfb, true)
					} else {
						nodes.noteEpoch(epoch, nodeKey{wan: wan, host: host, ip: ip}, 0, time.Since(start), ttfb, true)
					}
				}
				results[i] = resItem
				return
			}
			defer resp.Body.Close()
			resItem.StatusCode = resp.StatusCode
			if !validPartial(resp, rg) || !identity(resp) {
				resItem.ElapsedMs = time.Since(start).Milliseconds()
				switch {
				case resp.StatusCode == 200:
					resItem.Error = "range_ignored"
				case resp.StatusCode != 206:
					resItem.Error = "http_status"
				case !identity(resp):
					resItem.Error = "content_encoding"
				default:
					resItem.Error = "invalid_range"
				}
				nodes.noteDiagnostic(epoch, nodeKey{wan: wan, host: host, ip: ip}, 0, time.Since(start), ttfb, true)
				results[i] = resItem
				return
			}
			buf := make([]byte, block)
			n, readErr := io.ReadFull(resp.Body, buf)
			s.probeBytes.Add(uint64(max(0, n)))
			dt := time.Since(start)
			resItem.Bytes = int64(n)
			resItem.ElapsedMs = dt.Milliseconds()
			if readErr != nil {
				resItem.Error = probeFailure(sub, readErr, true)
				if runCtx.Err() == nil {
					nodes.noteDiagnostic(epoch, nodeKey{wan: wan, host: host, ip: ip}, 0, dt, ttfb, true)
				}
				results[i] = resItem
				return
			}
			resItem.digest = sha256.Sum256(buf)
			if hasContentManifest {
				if !matches(0, buf) {
					resItem.Error = "sha256_mismatch"
					if !resItem.DiagnosticOnly {
						nodes.noteEpoch(epoch, nodeKey{wan: wan, host: host, ip: ip}, 0, dt, ttfb, true)
					} else {
						nodes.noteDiagnostic(epoch, nodeKey{wan: wan, host: host, ip: ip}, 0, dt, ttfb, true)
					}
					results[i] = resItem
					return
				}
				resItem.VerifiedSHA256 = true
			}
			resItem.OK = true
			if dt > 0 {
				resItem.SpeedMbps = float64(n) * 8e-6 / dt.Seconds()
			}
			// Only verified, non-imported manifest checks enter official schedulable entries!
			if resItem.VerifiedSHA256 && !resItem.DiagnosticOnly {
				nodes.noteEpoch(epoch, nodeKey{wan: wan, host: host, ip: ip}, int64(n), dt, ttfb, false)
			} else {
				nodes.noteDiagnostic(epoch, nodeKey{wan: wan, host: host, ip: ip}, int64(n), dt, ttfb, false)
			}
			results[i] = resItem
		}()
	}
	wg.Wait()
	return results
}
