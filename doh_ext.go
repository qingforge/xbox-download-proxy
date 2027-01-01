package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	dohTestMu     sync.RWMutex
	dohCustomHTTP *http.Client
)

func setDoHTestClient(c *http.Client) {
	dohTestMu.Lock()
	dohCustomHTTP = c
	dohTestMu.Unlock()
}

func dohClientForLine(wan string) *http.Client {
	dohTestMu.RLock()
	custom := dohCustomHTTP
	dohTestMu.RUnlock()
	if custom != nil {
		return custom
	}
	if wan == "direct" || source[wan] == "" || source[wan] == "0.0.0.0" {
		return dohClient
	}
	return &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                  nil,
			DisableCompression:     true,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 16384,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := dial(source[wan], "tcp").DialContext(ctx, "tcp4", addr)
				if err != nil {
					return nil, err
				}
				if c.LocalAddr().(*net.TCPAddr).IP.String() != source[wan] {
					c.Close()
					return nil, fmt.Errorf("doh source binding mismatch on %s", wan)
				}
				return c, nil
			},
		},
	}
}

// lookupFallbackEndpoint performs a strict IPv4 DoH JSON query, binding to the
// line's configured source IPv4 address in multi-line mode.
func lookupFallbackEndpoint(ctx context.Context, wan, host, endpoint string) []netip.Addr {
	dohTestMu.RLock()
	hasCustom := dohCustomHTTP != nil
	dohTestMu.RUnlock()
	if wan == "direct" && endpoint == "" && !hasCustom {
		return lookupFallback(ctx, host)
	}
	ips, _, _ := lookupDoHEndpointWithStatus(ctx, wan, host, "A", endpoint)
	return ips
}

func lookupDoHEndpointWithStatus(ctx context.Context, wan, host, qtype, endpoint string, ttl ...*int) ([]netip.Addr, int, error) {
	targetURL := "https://dns.alidns.com/resolve"
	if endpoint != "" {
		targetURL = endpoint
	}
	u, err := url.Parse(targetURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, 2, errors.New("invalid DoH URL")
	}
	q := u.Query()
	q.Set("type", "A")
	q.Set("name", host)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return nil, 2, err
	}
	req.Header.Set("Accept", "application/dns-json")
	req.Header.Set("User-Agent", "")
	resp, err := dohClientForLine(wan).Do(req)
	if err != nil {
		return nil, 2, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 2, fmt.Errorf("doh http %d", resp.StatusCode)
	}
	var ans struct {
		Status int `json:"Status"`
		Answer []struct {
			Type int    `json:"type"`
			TTL  int    `json:"TTL"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32768)).Decode(&ans); err != nil {
		return nil, 2, err
	}
	if ans.Status != 0 {
		return nil, ans.Status, nil
	}
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	minTTL := 0
	for _, a := range ans.Answer {
		if a.Type != 1 {
			continue
		}
		ip, err := netip.ParseAddr(strings.TrimSpace(a.Data))
		if err != nil || !public(ip) || seen[ip] {
			continue
		}
		seen[ip] = true
		out = append(out, ip)
		if a.TTL > 0 && (minTTL == 0 || a.TTL < minTTL) {
			minTTL = a.TTL
		}
	}
	if len(ttl) > 0 && ttl[0] != nil && minTTL > 0 {
		*ttl[0] = minTTL
	}
	return out, 0, nil
}
