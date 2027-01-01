//go:build go1.25

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

// Advance a long, serial sweep without external traffic or a real 50 s sleep.
func TestSweepRecheckExtendsTotal(t *testing.T) {
	s := trialFixture(t)
	b := bytes.Repeat([]byte("f"), block)
	old := hashes[0]
	defer func() { hashes[0] = old }()
	hashes[0] = fmt.Sprintf("%x", sha256.Sum256(b))
	synctest.Test(t, func(t *testing.T) {
		entries := []byte(`[{"key":"XboxCn1","entries":[`)
		for i := 1; i <= 15; i++ {
			if i > 1 {
				entries = append(entries, ',')
			}
			entries = fmt.Appendf(entries, `{"ip":"8.8.8.%d"}`, i)
		}
		s.hub.raw = append(entries, ']', '}', ']')
		count := 0
		s.dial = func(ctx context.Context, wan, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
			count++
			if ip.String() == "8.8.8.1" {
				time.Sleep(100 * time.Millisecond)
			} else {
				time.Sleep(4 * time.Second)
			}
			return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-1048575/309714493"}}, ContentLength: block, Body: io.NopCloser(bytes.NewReader(b))}, ip, nil
		}
		q := selectionRequest{Samples: 1, Domain: benchHost, Lines: names[:1]}
		p, err := s.planAll(q, s.store.config(), s.store.epoch())
		if err != nil {
			t.Fatal(err)
		}
		q.Fingerprint = p.Fingerprint
		if err := s.beginAll(q); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Second)
		synctest.Wait()
		v := trialStatus(t, s)
		if v.Running || v.Problem != "" || v.Winner == nil || v.Winner.IP != "8.8.8.1" || v.Total != 16 || v.Done != 16 || count != 16 || v.All.Rechecking {
			t.Fatalf("recheck failed: %+v", v)
		}
	})
}
