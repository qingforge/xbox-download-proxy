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
	"sync"
	"testing"
	"time"
)

type delayedTestReader struct {
	once sync.Once
	r    io.Reader
}

func (d *delayedTestReader) Read(b []byte) (int, error) {
	d.once.Do(func() { time.Sleep(1100 * time.Millisecond) })
	return d.r.Read(b)
}

func TestSingleExitRankedStream(t *testing.T) {
	const total = 10 * block
	data := bytes.Repeat([]byte("b"), total)
	old := hashes
	hashes = map[int64]string{}
	defer func() { hashes = old }()
	for i := int64(0); i < total; i += block {
		data[i] = byte(i / block)
		hashes[i] = fmt.Sprintf("%x", sha256.Sum256(data[i:i+block]))
	}
	for _, bad := range []bool{false, true} {
		s := trialFixture(t)
		cfg := defaults()
		for k, v := range cfg.Lines {
			v.Enabled = k == names[0]
			cfg.Lines[k] = v
		}
		if _, e := s.applySettingsUpdate(cfg, "test", "test", "admin", s.store.version(), false); e != nil {
			t.Fatal(e)
		}
		epoch := s.store.epoch()
		w := nodeProbeResult{IP: "1.1.1.1", Host: benchHost, WAN: names[0], OK: true, VerifiedSHA256: true, SpeedMbps: 200}
		alt := w
		alt.IP = "8.8.8.8"
		alt.SpeedMbps = 150
		s.hub.trial = trialState{Lines: names[:1], Winner: &w, Epoch: epoch, Expires: time.Now().Add(time.Minute).UnixMilli(), All: &sweepState{TopThree: true, Domains: []sweepDomain{{Host: benchHost, Finalists: []finalist{{Median: &alt}, {Median: &w}}}}}}
		calls := 0
		s.dial = func(ctx context.Context, line, host, method, path string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
			calls++
			if line != names[0] || host != benchHost || path != testPath {
				t.Fatal(line, host, path)
			}
			var body io.Reader
			offset := 0
			if calls == 1 {
				if ip.String() != w.IP {
					t.Fatal(ip)
				}
				body = &delayedTestReader{r: bytes.NewReader(data)}
			} else {
				offset = 2 * block
				if ip.String() != alt.IP || h.Get("Range") != fmt.Sprintf("bytes=%d-%d", offset, total-1) {
					t.Fatal(ip, h)
				}
				copyData := bytes.Clone(data[offset:])
				if bad {
					copyData[0]++
				}
				body = bytes.NewReader(copyData)
			}
			return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", offset, total-1, testSize)}}, ContentLength: int64(total - offset), Body: io.NopCloser(body)}, ip, nil
		}
		req := httptest.NewRequest("GET", "http://"+benchHost+testPath, nil)
		req.RemoteAddr = clientIP + ":2000"
		req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", total-1))
		ctx := s.store.withContext(context.Background())
		lookup := []netip.Addr{netip.MustParseAddr("9.9.9.9")}
		for _, variant := range []string{"query", "conditional", "unaligned", "epoch", "empty"} {
			r := req.Clone(ctx)
			ep := epoch
			in := lookup
			switch variant {
			case "query":
				r.URL.RawQuery = "x=1"
			case "conditional":
				r.Header.Set("If-Range", "etag")
			case "unaligned":
				r.Header.Set("Range", "bytes=1-10485759")
			case "epoch":
				ep++
			case "empty":
				in = nil
			}
			if _, n := s.streamCandidates(r, ep, names[0], benchHost, in); n != 0 {
				t.Fatal(variant)
			}
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != 206 || calls != 2 || !bytes.Equal(rec.Body.Bytes(), data) || rec.Header().Get("Xbox-Download-Proxy-Benchmark-Reuse") != "ranked-stream" {
			t.Fatalf("status %d calls %d length %d", rec.Code, calls, rec.Body.Len())
		}
		if (s.handoverCount.Load() == 1) == bad {
			t.Fatalf("bad=%v count=%d", bad, s.handoverCount.Load())
		}
	}
}
