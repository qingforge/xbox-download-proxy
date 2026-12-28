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
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

const (
	testPath  = "/Z/routing/extraextralarge.txt"
	benchHost = "assets1.xboxlive.cn"
)

var names []string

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
func fetch(ctx context.Context, wan, host, method, uri string, headers http.Header) (*http.Response, netip.Addr, error) {
	ips := candidates(ctx, wan, host)
	if wan == "direct" && len(ips) == 0 && fallbackEnabled {
		ips = lookupFallback(ctx, host)
		nodes.rank(wan, host, ips)
	}
	if len(ips) == 0 {
		return nil, netip.Addr{}, errors.New("dns")
	}
	ip := ips[0]
	res, _, e := dialHTTP(ctx, wan, host, method, uri, headers, ip)
	if res != nil {
		res.Header.Set("Xbox-Download-Proxy-Candidates", fmt.Sprint(len(ips)))
	}
	if e != nil && ctx.Err() == nil {
		nodes.note(nodeKey{wan, host, ip}, 0, 0, true)
	}
	return res, ip, e
}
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
	tr := &http.Transport{DisableCompression: true, DisableKeepAlives: true, ResponseHeaderTimeout: 5 * time.Second, MaxResponseHeaderBytes: 32768,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, e := dial(source[wan], "tcp").DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), "80"))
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
		}}
	resp, err := tr.RoundTrip(req)
	return resp, ip, err
}

type ranking struct {
	Order []string
	Rates map[string]float64
	At    time.Time
}
type router struct {
	goodAt     time.Time
	mu         sync.Mutex
	cached     ranking
	since      time.Time
	current    sel.Path
	cool       map[string]time.Time
	scan       chan struct{}
	generation uint64
	active     map[string]int
	observed   map[string]sample
	probe      func(context.Context) []sel.Candidate
}

// Keep the WAN ranking separate from the target IP. Each client request uses
// fresh per-WAN DNS; benchmark addresses are diagnostic, never pinned for data.
func (s *router) update(now time.Time, cs []sel.Candidate) {
	v := ranking{At: now, Rates: map[string]float64{}}
	cs = slices.DeleteFunc(slices.Clone(cs), func(c sel.Candidate) bool { return !slices.Contains(names, c.Path.WAN) })
	for _, c := range cs {
		d := sel.Pick(now, sel.Path{}, time.Time{}, []sel.Candidate{c})
		if d.Mbps > 0 {
			v.Rates[c.Path.WAN] = d.Mbps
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
	sub, stop := context.WithTimeout(ctx, 6*time.Second)
	defer stop()
	rg := fmt.Sprintf("bytes=%d-%d", lo, lo+2*block-1)
	start := time.Now()
	resp, _, err := dialHTTP(sub, path.WAN, benchHost, "GET", testPath, http.Header{"Range": {rg}}, path.IP)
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
	nodes.note(nodeKey{path.WAN, benchHost, path.IP}, 2*block, dt, false)
	return sel.Sample{At: time.Now(), Status: 206, RangeOK: true, SameObject: true, Bytes: 2 * block, Elapsed: dt}, true
}
