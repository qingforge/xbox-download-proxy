package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"sync"
	"time"
)

type nodeKey struct {
	wan, host string
	ip        netip.Addr
}
type state struct {
	sample
	until time.Time
}
type nodeTable struct {
	sync.Mutex
	entries map[nodeKey]state
}

var nodes = nodeTable{entries: make(map[nodeKey]state)}

func (t *nodeTable) note(k nodeKey, n int64, dt time.Duration, bad bool) {
	if !public(k.ip) || (!bad && (n < block || dt <= 0)) {
		return
	}
	t.Lock()
	defer t.Unlock()
	now := time.Now()
	if len(t.entries) >= 256 {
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
	} else {
		speed := float64(n) * 8e-6 / dt.Seconds()
		if v.speed > 0 && now.Sub(v.at) < 2*time.Minute {
			speed = .55*v.speed + .45*speed
		}
		v.speed = speed
	}
	v.at = now
	t.entries[k] = v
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
		if now.Sub(v.at) > 2*time.Minute {
			return 12
		}
		return v.speed
	}
	sort.SliceStable(ips, func(i, j int) bool { return weight(ips[i]) > weight(ips[j]) })
}

func candidates(ctx context.Context, wan, host string) []netip.Addr {
	ctx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	answers := make(chan []netip.Addr, 2)
	for _, ns := range resolvers {
		go func() {
			r := net.Resolver{PreferGo: true, Dial: func(c context.Context, n, _ string) (net.Conn, error) {
				return dial(source[wan], n).DialContext(c, n, ns)
			}}
			ips, _ := r.LookupNetIP(ctx, "ip4", host+".")
			answers <- ips
		}()
	}
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	var grace <-chan time.Time
	for i := 0; i < 2; i++ {
		select {
		case ips := <-answers:
			for _, ip := range ips {
				ip = ip.Unmap()
				if public(ip) && !seen[ip] && len(out) < 16 {
					seen[ip] = true
					out = append(out, ip)
				}
			}
			if len(out) > 0 && i == 0 {
				grace = time.After(75 * time.Millisecond)
			}
		case <-grace:
			i = 2
		case <-ctx.Done():
			i = 2
		}
	}
	nodes.rank(wan, host, out)
	return out
}

// Compare up to two nodes per WAN using the same known 1 MiB block.
func pilot(ctx context.Context, wan string) netip.Addr {
	ips := candidates(ctx, wan, benchHost)
	if len(ips) == 0 {
		return netip.Addr{}
	}
	if len(ips) > 2 {
		ips = ips[:2]
	}
	for _, ip := range ips {
		sub, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		start := time.Now()
		rg := "bytes=0-1048575"
		res, _, e := dialHTTP(sub, wan, benchHost, "GET", testPath, http.Header{"Range": {rg}}, ip)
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
		nodes.note(nodeKey{wan, benchHost, ip}, block, dt, !ok)
		fmt.Printf("Xbox Download Proxy pilot %s %s valid=%t ms=%d\n", wan, ip, ok, dt.Milliseconds())
	}
	nodes.rank(wan, benchHost, ips)
	fmt.Printf("Xbox Download Proxy pick %s %v\n", wan, ips)
	return ips[0]
}
