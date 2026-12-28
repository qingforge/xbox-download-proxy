package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

// Optional in direct mode only. It never resolves arbitrary client-provided
// names, forwards request headers or follows redirects.
var dohClient = &http.Client{
	Timeout:       3 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{Proxy: nil, DisableCompression: true, MaxResponseHeaderBytes: 16384, IdleConnTimeout: 15 * time.Second},
}

func lookupFallback(ctx context.Context, host string) []netip.Addr {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://dns.alidns.com/resolve?type=A&name="+url.QueryEscape(host), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/dns-json")
	res, err := dohClient.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil
	}
	return parseDNSJSON(res.Body, host)
}
func parseDNSJSON(r io.Reader, host string) []netip.Addr {
	var data struct {
		Status   *int
		TC       bool
		Question struct {
			Name string
			Type int
		}
		Answer []struct {
			Type int
			Data string
		}
	}
	if json.NewDecoder(io.LimitReader(r, 65536)).Decode(&data) != nil || data.Status == nil || *data.Status != 0 || data.TC || data.Question.Name != host+"." || data.Question.Type != 1 {
		return nil
	}
	seen := map[netip.Addr]bool{}
	var out []netip.Addr
	for _, ans := range data.Answer {
		ip, err := netip.ParseAddr(ans.Data)
		if ans.Type == 1 && err == nil && public(ip) && !seen[ip] {
			out = append(out, ip)
			seen[ip] = true
			if len(out) >= 16 {
				break
			}
		}
	}
	return out
}
