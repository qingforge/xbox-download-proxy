package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

const (
	testPath        = "/Z/routing/extraextralarge.txt"
	benchHost       = "assets1.xboxlive.cn"
	maxNodesPerLine = 2
)

var names []string

type candidateIPKey struct{}

func withCandidateIP(ctx context.Context, ip netip.Addr) context.Context {
	return context.WithValue(ctx, candidateIPKey{}, ip)
}

func candidateIPFrom(ctx context.Context) (netip.Addr, bool) {
	if ctx == nil {
		return netip.Addr{}, false
	}
	ip, ok := ctx.Value(candidateIPKey{}).(netip.Addr)
	return ip, ok && ip.IsValid()
}

func public(a netip.Addr) bool {
	if !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(s).Contains(a) {
			return false
		}
	}
	return true
}

func dial(src, network string) *net.Dialer {
	ip := net.ParseIP(src)
	d := &net.Dialer{Timeout: 3 * time.Second, LocalAddr: &net.TCPAddr{IP: ip}}
	if strings.HasPrefix(network, "udp") {
		d.LocalAddr = &net.UDPAddr{IP: ip}
	}
	return d
}

type idleConn struct{ net.Conn }

func (c idleConn) Read(b []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(4 * time.Second))
	return c.Conn.Read(b)
}

func resolve(ctx context.Context, wan, host string) []netip.Addr {
	cfg := configFrom(ctx)
	epoch := epochFrom(ctx, nodes.currentEpoch())
	doHMode := ""
	if cfg != nil {
		doHMode = cfg.DoHMode
	}
	// 1. Local static / empty rules.
	if cfg != nil && len(cfg.DNSRules) > 0 {
		if ips, handled := matchStaticDNSRules(cfg.DNSRules, host); handled {
			nodes.rank(wan, host, ips)
			return ips
		}
	}
	// 2. Global strict DoH mode: NEVER leak any plaintext UDP/TCP DNS query even on per-domain rules or errors.
	if doHMode == "strict" {
		ep := ""
		if cfg != nil {
			ep = cfg.DoHServer
			if rule, ok := findBestDNSRule(cfg.DNSRules, host); ok && rule.Mode == "doh" && strings.TrimSpace(rule.Resolver) != "" {
				ep = strings.TrimSpace(rule.Resolver)
			}
		}
		start := time.Now()
		ips := lookupFallbackEndpoint(ctx, wan, host, ep)
		logLookup(ctx, start, wan, host, dohLabel(ep), ips, nil)
		nodes.rank(wan, host, ips)
		return ips
	}
	// 3. Per-domain DoH or specific upstream resolver rule (when not in global strict DoH mode).
	if cfg != nil && len(cfg.DNSRules) > 0 {
		if rule, ok := findBestDNSRule(cfg.DNSRules, host); ok {
			switch rule.Mode {
			case "doh":
				ep := strings.TrimSpace(rule.Resolver)
				if ep == "" {
					ep = cfg.DoHServer
				}
				start := time.Now()
				ips := lookupFallbackEndpoint(ctx, wan, host, ep)
				logLookup(ctx, start, wan, host, dohLabel(ep), ips, nil)
				nodes.rank(wan, host, ips)
				return ips
			case "upstream":
				if ns := normalizeResolverAddr(rule.Resolver); ns != "" {
					ips := lookupSpecificServers(ctx, epoch, wan, host, []string{ns})
					nodes.rank(wan, host, ips)
					return ips
				}
			}
		}
	}
	if doHMode == "prefer" {
		start := time.Now()
		ips := lookupFallbackEndpoint(ctx, wan, host, cfg.DoHServer)
		logLookup(ctx, start, wan, host, dohLabel(cfg.DoHServer), ips, nil)
		if len(ips) > 0 {
			nodes.rank(wan, host, ips)
			return ips
		}
	}
	ips := candidates(ctx, wan, host)
	if len(ips) == 0 && ((wan == "direct" && fallbackEnabled && doHMode != "off") || doHMode == "fallback") {
		var ns string
		if cfg != nil {
			ns = cfg.DoHServer
		}
		start := time.Now()
		ips = lookupFallbackEndpoint(ctx, wan, host, ns)
		logLookup(ctx, start, wan, host, dohLabel(ns), ips, nil)
		nodes.rank(wan, host, ips)
	}
	return ips
}

func dohLabel(endpoint string) string {
	if endpoint == "" {
		return "dns.alidns.com"
	}
	return endpoint
}

// fetch dials up to maxNodesPerLine distinct public candidate nodes on the same
// WAN before returning an error, ensuring single-line and per-line resilience.
func fetch(ctx context.Context, wan, host, method, uri string, headers http.Header) (*http.Response, netip.Addr, error) {
	epoch := epochFrom(ctx, nodes.currentEpoch())
	ips := resolve(ctx, wan, host)
	if len(ips) == 0 {
		return nil, netip.Addr{}, errors.New("dns")
	}
	limitNodes := min(len(ips), maxNodesPerLine)
	var lastErr error
	var lastIP netip.Addr
	for i := 0; i < limitNodes; i++ {
		if ctx.Err() != nil {
			return nil, lastIP, ctx.Err()
		}
		ip := ips[i]
		lastIP = ip
		start := time.Now()
		res, _, e := dialHTTP(ctx, wan, host, method, uri, headers, ip)
		if res != nil {
			res.Header.Set("Xbox-Download-Proxy-Candidates", fmt.Sprint(len(ips)))
		}
		if e == nil {
			return res, ip, nil
		}
		lastErr = e
		if ctx.Err() == nil {
			nodes.noteEpoch(epoch, nodeKey{wan, host, ip}, 0, time.Since(start), 0, true)
		}
	}
	return nil, lastIP, lastErr
}

var (
	dialHTTPTestPortOverride int
	dialHTTPTestDialPtr      atomic.Pointer[func(ctx context.Context, wan, addr string) (net.Conn, error)]
)

func dialHTTP(ctx context.Context, wan, host, method, uri string, headers http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+host+uri, nil)
	if err != nil || req.URL.Host != host || req.URL.User != nil {
		return nil, ip, errors.New("url")
	}
	req.Header.Set("User-Agent", "")
	for _, k := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match", "If-Match", "If-Unmodified-Since"} {
		if s := headers.Get(k); s != "" {
			req.Header.Set(k, s)
		}
	}
	portStr := "80"
	if dialHTTPTestPortOverride > 0 {
		portStr = fmt.Sprintf("%d", dialHTTPTestPortOverride)
	}
	tr := &http.Transport{
		DisableCompression:     true,
		DisableKeepAlives:      true,
		ResponseHeaderTimeout:  5 * time.Second,
		MaxResponseHeaderBytes: 32768,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			targetAddr := net.JoinHostPort(ip.String(), portStr)
			if fnPtr := dialHTTPTestDialPtr.Load(); fnPtr != nil && *fnPtr != nil {
				c, e := (*fnPtr)(ctx, wan, targetAddr)
				if e != nil {
					return nil, e
				}
				return idleConn{c}, nil
			}
			c, e := dial(source[wan], "tcp").DialContext(ctx, "tcp4", targetAddr)
			if e != nil {
				return nil, e
			}
			if wan != "direct" && c.LocalAddr().(*net.TCPAddr).IP.String() != source[wan] {
				c.Close()
				return nil, errors.New("binding")
			}
			tcp := c.(*net.TCPConn)
			if e = tcp.SetReadBuffer(448 << 10); e != nil {
				c.Close()
				return nil, e
			}
			if e = tcp.SetWriteBuffer(32 << 10); e != nil {
				c.Close()
				return nil, e
			}
			return idleConn{c}, nil
		},
	}
	resp, err := tr.RoundTrip(req)
	return resp, ip, err
}

type ranking struct {
	Order []string
	Rates map[string]float64
	At    time.Time
}

type domainKey struct {
	wan, host string
}

// A trial is owned by one ordinary request, never a synthetic download.
type domainBackoff struct {
	until time.Time
	trial *domainKey
}

type lineTelemetry struct {
	attempts       uint64
	successes      uint64
	nodeFaults     uint64
	domainFaults   uint64
	lineFaults     uint64
	ttfbMs         int64
	egressVerified bool
	verifiedAt     int64
}

type router struct {
	store                *configStore
	dashboard            *dashboard
	preferred            string
	preferredUntil       time.Time
	resolving            bool
	nextTest, nextLookup time.Time
	lookupCount          uint64
	benchmarkChoices     map[string]benchmarkChoice
	measuredAt           int64
	measured             map[string]float64
	nodes                map[string]string
	goodAt               time.Time
	mu                   sync.Mutex
	cached               ranking
	since                time.Time
	current              sel.Path
	cool                 map[string]time.Time
	halfOpen             map[string]bool
	domainCool           map[domainKey]domainBackoff
	trialChanged         chan struct{} // allocated only while requests are waiting
	domainFailures       map[string]map[string]time.Time
	stats                map[string]*lineTelemetry
	staleDrops           uint64
	scan                 chan struct{}
	scanCancel           context.CancelFunc
	generation           uint64
	active               map[string]int
	observed             map[string]sample
	probe                func(context.Context) []sel.Candidate
	nowFn                func() time.Time
	memFn                func() memoryStats
}

func (s *router) activeStore() *configStore {
	if s.dashboard != nil && s.dashboard.store != nil {
		return s.dashboard.store
	}
	return s.store
}

func (s *router) currentConfig() *settings {
	if st := s.activeStore(); st != nil {
		return st.config()
	}
	return nil
}

func (s *router) lineStatLocked(wan string) *lineTelemetry {
	if s.stats == nil {
		s.stats = map[string]*lineTelemetry{}
	}
	st := s.stats[wan]
	if st == nil {
		st = &lineTelemetry{}
		s.stats[wan] = st
	}
	return st
}

// Keep the WAN ranking separate from the target IP. Each client request uses
// fresh per-WAN DNS. Only an explicit, hash-checked benchmark replay can
// reuse a recent verified winner for its own object.
func (s *router) update(now time.Time, cs []sel.Candidate) {
	cfg := s.currentConfig()
	v := ranking{At: now, Rates: map[string]float64{}}
	s.benchmarkChoices = make(map[string]benchmarkChoice)
	cs = slices.DeleteFunc(slices.Clone(cs), func(c sel.Candidate) bool {
		return !slices.Contains(names, c.Path.WAN) || (cfg != nil && !cfg.enabled(c.Path.WAN))
	})
	for _, c := range cs {
		d := sel.Pick(now, sel.Path{}, time.Time{}, []sel.Candidate{c})
		if d.Mbps > 0 {
			v.Rates[c.Path.WAN] = d.Mbps
			if public(c.Path.IP) {
				expiry := c.Expires
				if capTime := now.Add(100 * time.Second); expiry.After(capTime) {
					expiry = capTime
				}
				s.benchmarkChoices[c.Path.WAN] = benchmarkChoice{c.Path.IP, expiry, s.currentEpochLocked()}
			}
			st := s.lineStatLocked(c.Path.WAN)
			st.egressVerified = true
			st.verifiedAt = now.UnixMilli()
		}
	}
	s.measuredAt = now.UnixMilli()
	s.measured = v.Rates
	s.nodes = map[string]string{}
	for _, c := range cs {
		if c.Path.IP.IsValid() {
			s.nodes[c.Path.WAN] = c.Path.IP.String()
		}
	}
	v.Order = append(v.Order, names...)
	sort.SliceStable(v.Order, func(i, j int) bool { return v.Rates[v.Order[i]] > v.Rates[v.Order[j]] })
	d := sel.Pick(now, s.current, s.since, cs)
	if d.Path.WAN != "" {
		if d.Path != s.current {
			s.since = now
			s.current = d.Path
		}
		for i, w := range v.Order {
			if w == d.Path.WAN {
				copy(v.Order[1:i+1], v.Order[:i])
				v.Order[0] = w
				break
			}
		}
	}
	if len(v.Rates) == 0 && len(s.cached.Rates) > 0 && now.Sub(s.goodAt) < 5*time.Minute {
		s.cached.At = now
		fmt.Println("Xbox Download Proxy retaining previous ranking after failed probe")
		return
	}
	if len(v.Rates) > 0 {
		s.goodAt = now
	}
	s.cached = v
	fmt.Printf("Xbox Download Proxy benchmark Mbps=%v order=%v\n", v.Rates, v.Order)
}

// Each line has its own time budget. A slow connection must not starve
// later connections. At most two 1 MiB pilots and three 2 MiB samples per line.
func bench(ctx context.Context) []sel.Candidate {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cs := make([]sel.Candidate, len(names))
	var wg sync.WaitGroup
	for i, w := range names {
		i, w := i, w
		if !configFrom(ctx).enabled(w) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := &cs[i]
			c.Path = sel.Path{WAN: w, IP: pilot(ctx, w)}
			if !c.Path.IP.IsValid() {
				return
			}
			buf := make([]byte, block)
			for r := 0; r < 3; r++ {
				if ctx.Err() != nil {
					return
				}
				sample, ok := measure(ctx, c.Path, 2*r*block, buf)
				if !ok {
					return
				}
				c.Samples = append(c.Samples, sample)
			}
			c.Expires = time.Now().Add(100 * time.Second)
			c.Verified = true
		}()
	}
	wg.Wait()
	return cs
}

func measure(ctx context.Context, path sel.Path, lo int, buf []byte) (sel.Sample, bool) {
	epoch := epochFrom(ctx, nodes.currentEpoch())
	sub, stop := context.WithTimeout(ctx, 6*time.Second)
	defer stop()
	rg := fmt.Sprintf("bytes=%d-%d", lo, lo+2*block-1)
	start := time.Now()
	resp, _, err := dialHTTP(sub, path.WAN, benchHost, "GET", testPath, http.Header{"Range": {rg}}, path.IP)
	ttfb := time.Since(start)
	if err != nil {
		return sel.Sample{}, false
	}
	defer resp.Body.Close()
	if !validPartial(resp, rg) || !identity(resp) || !identify(resp, benchHost, testPath).pinned {
		return sel.Sample{}, false
	}
	for j := 0; j < 2; j++ {
		if _, err = io.ReadFull(resp.Body, buf); err != nil || !matches(int64(lo+j*block), buf) {
			return sel.Sample{}, false
		}
	}
	dt := time.Since(start)
	nodes.noteEpoch(epoch, nodeKey{path.WAN, benchHost, path.IP}, 2*block, dt, ttfb, false)
	return sel.Sample{At: time.Now(), Status: 206, RangeOK: true, SameObject: true, Bytes: 2 * block, Elapsed: dt}, true
}
