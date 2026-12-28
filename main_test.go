package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func init() { names = []string{"line-1", "line-2", "line-3"} }

func fixture() *server {
	routes := newRouter()
	routes.cached = ranking{Order: []string{"line-1", "line-3", "line-2"}, At: time.Now()}
	return &server{routes: routes, slots: gate{capacity: 16, maxWait: 32}, buffered: gate{capacity: 8, maxWait: 16}, open: func(_ context.Context, wan, host, method, uri string, h http.Header) (*http.Response, netip.Addr, error) {
		b := bytes.Repeat([]byte{wan[1]}, 131072)
		return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-131071/309714493"}}, ContentLength: int64(len(b)), Body: io.NopCloser(bytes.NewReader(b))}, netip.MustParseAddr("192.0.2.4"), nil
	}}
}
func get(s *server, host string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://"+host+testPath, nil)
	r.RemoteAddr = clientIP + ":54321"
	r.Header.Set("Range", "bytes=0-131071")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func TestNaturalFailureAndRecovery(t *testing.T) {
	s := fixture()
	o := s.open
	s.open = func(ctx context.Context, wan, host, method, uri string, h http.Header) (*http.Response, netip.Addr, error) {
		if wan == "line-1" {
			return nil, netip.Addr{}, errors.New("timeout")
		}
		return o(ctx, wan, host, method, uri, h)
	}
	if get(s, benchHost).Header().Get("Xbox-Download-Proxy-Connection") != "line-3" {
		t.Fatal("failure")
	}
	s.open = o
	if get(s, benchHost).Header().Get("Xbox-Download-Proxy-Connection") != "line-3" {
		t.Fatal("hold-down")
	}
	s.routes.cool["line-1"] = time.Now().Add(-time.Second)
	if get(s, benchHost).Header().Get("Xbox-Download-Proxy-Connection") != "line-1" {
		t.Fatal("recovery")
	}
}
func TestPolicy(t *testing.T) {
	for _, host := range []string{"172.20.0.1", "example.org", "assets1.xboxlive.cn:443", "assets1.xboxlive.cn.invalid"} {
		if get(fixture(), host).Code != 403 {
			t.Fatal(host)
		}
	}
	for _, ip := range []string{"172.20.0.1", "198.18.2.3", "192.168.1.1", "127.0.0.1", "169.254.1.1", "100.64.0.1"} {
		if public(netip.MustParseAddr(ip)) {
			t.Fatal(ip)
		}
	}
	for _, method := range []string{"CONNECT", "POST", "GET"} {
		req := httptest.NewRequest(method, "http://"+benchHost+testPath, nil)
		if method != "GET" {
			req.RemoteAddr = clientIP + ":2"
		}
		w := httptest.NewRecorder()
		fixture().ServeHTTP(w, req)
		if w.Code != 405 && w.Code != 403 {
			t.Fatal(method)
		}
	}
}
func TestRanges(t *testing.T) {
	resp := &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 12-18/19"}}, ContentLength: 7}
	for rg, ok := range map[string]bool{"bytes=12-": true, "bytes=12-99": true, "bytes=-7": true, "bytes=13-18": false, "bytes=12-17": false, "bytes=-8": false, "bytes=-": false} {
		if validPartial(resp, rg) != ok {
			t.Fatal(rg)
		}
	}
}
