package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

func TestBenchmarkReuseSurvivesRotation(t *testing.T) {
	s := fixture()
	fast := netip.MustParseAddr("1.1.1.1")
	next := netip.MustParseAddr("8.8.8.8")
	now := time.Now()
	c := sel.Candidate{Path: sel.Path{WAN: "line-1", IP: fast}, Verified: true, Expires: now.Add(100 * time.Second)}
	for i := 3; i > 0; i-- {
		c.Samples = append(c.Samples, sel.Sample{At: now.Add(-time.Duration(i) * time.Second), Status: 206, RangeOK: true, SameObject: true, Bytes: 2 * block, Elapsed: time.Second / 10})
	}
	s.routes.update(now, []sel.Candidate{c})
	makeReq := func(p string) *http.Request {
		r := httptest.NewRequest("GET", "http://"+benchHost+p, nil)
		r.Header.Set("Range", "bytes=0-1048575")
		r.RemoteAddr = clientIP + ":3001"
		return r
	}
	epoch := s.store.epoch()
	testPick := func(r *http.Request, ep uint64, w string, ips []netip.Addr, want bool) {
		t.Helper()
		ordered, ip := s.routes.benchmarkCandidates(r, ep, w, benchHost, ips)
		if ip.IsValid() != want || want && (ordered[0] != fast || len(ordered) != 2 || ordered[1] != next) {
			t.Fatal(r.URL, ordered, ip, want)
		}
	}
	dns := []netip.Addr{next}
	req := makeReq(testPath)
	testPick(req, epoch, "line-1", dns, true)
	testPick(req, epoch, "line-1", []netip.Addr{next, fast}, true)
	testPick(req, epoch, "line-2", dns, false)
	testPick(req, epoch+1, "line-1", dns, false)
	testPick(req, epoch, "line-1", nil, false)
	testPick(makeReq("/game.xvc"), epoch, "line-1", dns, false)
	testPick(makeReq(testPath+"?sig=test"), epoch, "line-1", dns, false)
	conditional := makeReq(testPath)
	conditional.Header.Set("If-Range", "a")
	testPick(conditional, epoch, "line-1", dns, false)
	s.routes.nowFn = func() time.Time { return now.Add(100 * time.Second) }
	testPick(req, epoch, "line-1", dns, false)
	s.routes.nowFn = nil
	body := bytes.Repeat([]byte("x"), block)
	prior := hashes[0]
	defer func() { hashes[0] = prior }()
	hashes[0] = fmt.Sprintf("%x", sha256.Sum256(body))
	s.lookup = func(context.Context, string, string) []netip.Addr { return dns }
	corrupt := false
	s.dial = func(_ context.Context, w, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		if w != "line-1" {
			t.Fatalf("wrong egress %s", w)
		}
		data := body
		if corrupt && ip == fast {
			data = make([]byte, block)
		}
		return &http.Response{StatusCode: 206, ContentLength: block, Header: http.Header{"Content-Range": {"bytes 0-1048575/309714493"}}, Body: io.NopCloser(bytes.NewReader(data))}, ip, nil
	}
	for i, want := range []netip.Addr{fast, next} {
		corrupt = i == 1
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, makeReq(testPath))
		if rec.Code != 206 || !bytes.Equal(body, rec.Body.Bytes()) || rec.Header().Get("Xbox-Download-Proxy-Server") != want.String() || (rec.Header().Get("Xbox-Download-Proxy-Benchmark-Reuse") == "verified") != (!corrupt) {
			t.Fatalf("%d, %v", rec.Code, rec.Header())
		}
	}
	testPick(req, epoch, "line-1", dns, false)
}
