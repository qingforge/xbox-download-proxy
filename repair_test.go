package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestResume(t *testing.T) {
	const end = 10 * block
	data := make([]byte, end)
	for i := range data {
		data[i] = byte(i % 251)
	}
	for _, scenario := range []string{"same", "wrong", "weak", "absent", "offset", "length", "encoding", "third", "ignored", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			s := fixture()
			s.dashboard = newDashboard()
			calls := 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.open = func(_ context.Context, wan, host, method, path string, h http.Header) (*http.Response, netip.Addr, error) {
				calls++
				tag := `"A"`
				start, total, code := 0, end, 206
				b := data[:block+100]
				if calls == 1 {
					if scenario == "weak" {
						tag = `W/"A"`
					}
					if scenario == "absent" {
						tag = ""
					}
					if scenario == "cancel" {
						cancel()
					}
				} else {
					if wan == "line-1" || h.Get("Range") != fmt.Sprintf("bytes=%d-%d", block, end-1) || h.Get("If-Match") != tag {
						t.Fatal("bad retry", wan, h)
					}
					start = block
					b = data[start:]
					if scenario == "wrong" || scenario == "third" && calls == 2 {
						tag = `"B"`
					}
					if scenario == "offset" {
						start++
					}
					if scenario == "length" {
						total++
					}
					if scenario == "ignored" {
						code = 200
					}
				}
				hdr := http.Header{}
				hdr.Set("ETag", tag)
				hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, total))
				if calls > 1 && scenario == "encoding" {
					hdr.Set("Content-Encoding", "gzip")
				}
				return &http.Response{Header: hdr, StatusCode: code, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(end - start)}, netip.Addr{}, nil
			}
			r := httptest.NewRequest("GET", "http://"+benchHost+"/other", nil).WithContext(ctx)
			r.RemoteAddr = clientIP + ":1"
			r.Header.Set("Range", fmt.Sprintf("bytes=0-%d", end-1))
			w := httptest.NewRecorder()
			var crash any
			func() { defer func() { crash = recover() }(); s.ServeHTTP(w, r) }()
			if scenario == "same" || scenario == "third" {
				snapshot := s.status()
				var sent uint64
				for _, l := range snapshot.Lines {
					sent += l.Sent
				}
				if snapshot.Handovers != 1 || sent != end || snapshot.Lines[0].Sent != block {
					t.Fatal("dashboard counted uncommitted data", snapshot)
				}
				if crash != nil || !bytes.Equal(w.Body.Bytes(), data) {
					t.Fatal("not recovered", crash, w.Body.Len())
				}
			} else if crash != http.ErrAbortHandler || w.Body.Len() > block {
				t.Fatal("unsafe splice", crash, w.Body.Len())
			}
			if (scenario == "weak" || scenario == "absent" || scenario == "cancel") && calls > 1 {
				t.Fatal("unsafe retry")
			}
			for _, n := range s.routes.active {
				if n != 0 {
					t.Fatal("leaked reservation")
				}
			}
		})
	}
}
func TestNodePriority(t *testing.T) {
	a := netip.MustParseAddr("1.1.1.1")
	b := netip.MustParseAddr("8.8.8.8")
	tb := nodeTable{entries: map[nodeKey]state{}}
	k := nodeKey{"line-1", benchHost, b}
	tb.note(k, block, 100*time.Millisecond, false)
	v := []netip.Addr{a, b}
	tb.rank("line-1", benchHost, v)
	if v[0] != b {
		t.Fatal(v)
	}
	tb.note(k, 0, 0, true)
	tb.rank("line-1", benchHost, v)
	if v[0] != a {
		t.Fatal(v)
	}
	tb.note(k, block, time.Millisecond, false)
	tb.rank("line-2", benchHost, v)
	if v[0] != a {
		t.Fatal("cross WAN")
	}
}
func TestWindow(t *testing.T) {
	var w window
	if w.slow(block, 500*time.Millisecond) || !w.slow(block, 500*time.Millisecond) || w.slow(block, 10*time.Millisecond) || w.slow(block, 100*time.Millisecond) || !w.slow(block, 2*time.Second) {
		t.Fatal(w)
	}
	if matches(0, make([]byte, block)) {
		t.Fatal("bad data")
	}
}
