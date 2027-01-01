package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCatalogProbeTargets(t *testing.T) {
	for _, h := range []string{"dlassets.xboxlive.cn", "dlassets2.xboxlive.cn", "dlassets.xboxlive.com", "dlassets2.xboxlive.com"} {
		if path, seconds := probeTarget(h); !strings.HasPrefix(path, "/public/content/") || seconds != 10 {
			t.Fatal(h, path)
		}
	}
	for h, p := range map[string]string{benchHost: testPath, "xvcf1.xboxlive.com": testPath, psNetworkHost: "/networktest/get_192m", "gs2.ww.prod.dl.playstation.net": "/gs2/appkgo/", "zeus.dl.playstation.net": "/cdn/"} {
		if path, _ := probeTarget(h); !strings.HasPrefix(path, p) || strings.ContainsAny(path, "?#") {
			t.Fatal(h, path)
		}
	}
	for _, h := range []string{"ares.dl.playstation.net", "poseidon.dl.playstation.net", "emdl.ws.microsoft.com", "unknown.example"} {
		if path, _ := probeTarget(h); path != "" {
			t.Fatal(h, path)
		}
	}
}

func TestDiagnosticReasons(t *testing.T) {
	for _, q := range []struct {
		err  error
		body bool
		want string
	}{
		{context.DeadlineExceeded, true, "body_timeout"}, {io.ErrUnexpectedEOF, true, "short_read"},
		{context.DeadlineExceeded, false, "response_timeout"}, {&net.OpError{Op: "dial", Err: context.DeadlineExceeded}, false, "connect_timeout"},
		{syscall.ECONNREFUSED, false, "refused"}, {syscall.ECONNRESET, true, "reset"}, {syscall.EHOSTUNREACH, false, "unreachable"},
		{context.Canceled, false, "canceled"}, {fmt.Errorf("private upstream"), false, "no_response"},
	} {
		if got := probeFailure(context.Background(), q.err, q.body); got != q.want {
			t.Fatal(q, got)
		}
	}
}

type timedBody struct{ io.Reader }

func (b timedBody) Read(p []byte) (int, error) {
	n, e := b.Reader.Read(p)
	if e == io.EOF {
		return n, context.DeadlineExceeded
	}
	return n, e
}

func TestSweepPerAttemptDetails(t *testing.T) {
	s := trialFixture(t)
	s.hub.raw = []byte(`[{"key":"Akamai","entries":[{"ip":"8.8.8.8"}]}]`)
	host := "xvcf1.xboxlive.com"
	calls := 0
	s.dial = func(ctx context.Context, line, domain, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		calls++
		if dl, _ := ctx.Deadline(); time.Until(dl) < 8*time.Second || uri != testPath || method != "GET" || domain != host || h.Get("Range") != "bytes=0-1048575" {
			t.Error("invalid probe")
		}
		r := &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-1048575/2097152"}}, ContentLength: block, Body: http.NoBody}
		switch calls {
		case 1:
			r.StatusCode = 404
		case 2:
			r.Body = io.NopCloser(timedBody{strings.NewReader("partial")})
		case 3:
			r.StatusCode = 200
		case 4:
			r.Body = io.NopCloser(strings.NewReader("cut"))
		case 5:
			r.Header.Set("Content-Range", "bad")
		case 6:
			r.Header.Set("Content-Encoding", "gzip")
		case 7, 8, 9:
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat("z", block)))
		}
		return r, ip, nil
	}
	q := selectionRequest{Lines: names, Domain: host, Samples: 3}
	p, e := s.planAll(q, s.store.config(), s.store.epoch())
	if e != nil {
		t.Fatal(e)
	}
	q.Fingerprint = p.Fingerprint
	if e := s.beginAll(q); e != nil {
		t.Fatal(e)
	}
	v := waitSweep(t, s)
	if v.Winner != nil || v.All.Domains[0].Failed != 3 || v.All.Domains[0].Counts[names[1]] != (lineSamples{Download: 1, Failed: 2}) || v.Done != 9 {
		t.Fatal(v)
	}
	w := apiCall(s, "GET", fmt.Sprintf("/api/v1/selection/matrix?id=%d&host=%s", v.ID, host), "trial-admin", nil)
	var result struct {
		Details []probeDetail
		Samples int
		Cells   []float64
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Samples != 3 || len(result.Details) != 9 || len(result.Cells) != 3 {
		t.Fatal(w.Code, w.Body.String())
	}
	for i, reason := range []string{"http_status", "short_read", "", "body_timeout", "invalid_range", "", "range_ignored", "content_encoding", ""} {
		if r := result.Details[i]; !r.Done || r.Error != reason {
			t.Fatal(i, r)
		}
	}
	if result.Details[0].Status != 404 || result.Details[3].Bytes != 7 || v.All.Bytes != 3*block+10 {
		t.Fatal(result)
	}
}
