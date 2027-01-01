package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"testing"
	"time"
)

func TestPenaltyScopeRecovery(t *testing.T) {
	c := coolingTable{}
	now := time.Unix(1800000000, 0)
	key := nodeKey{"one", "a", netip.MustParseAddr("1.1.1.1")}
	for i, span := range []time.Duration{30 * time.Second, 5 * time.Minute, 30 * time.Minute} {
		c.note(7, key, nodeProbeResult{Error: "reset"}, now)
		if c.items[key].Level != i+1 || !c.active(7, key, now) || c.active(8, key, now) || c.active(7, key, now.Add(span)) || c.active(7, nodeKey{"one", "b", key.ip}, now) || c.active(7, nodeKey{"two", "a", key.ip}, now) {
			t.Fatal(c.items)
		}
		now = now.Add(span)
	}
	c.note(7, key, nodeProbeResult{OK: true}, now)
	c.note(7, key, nodeProbeResult{Error: "http_status", StatusCode: 403}, now)
	if c.items[key].Level != 2 {
		t.Fatal(c.items)
	}
	c.note(7, key, nodeProbeResult{Error: "content_changed"}, now)
	if c.items[key].Level != 3 {
		t.Fatal(c.items)
	}
}
func TestRankDomainReplay(t *testing.T) {
	s := trialFixture(t)
	raw := make([]byte, block)
	count := 0
	s.dial = func(ctx context.Context, line, host, method, path string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		count++
		if host != "assets2.xboxlive.cn" || method != "GET" || path != testPath || h.Get("Range") != "bytes=0-1048575" {
			t.Error("unexpected request", host, method, path)
		}
		return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-1048575/309714493"}}, ContentLength: block, Body: io.NopCloser(bytes.NewReader(raw))}, ip, nil
	}
	q := selectionRequest{Domain: "assets2.xboxlive.cn", Groups: []string{"XboxCn1"}, Samples: 1, Lines: names, TopThree: true}
	p, err := s.planAll(q, s.store.config(), s.store.epoch())
	if err != nil || p.RetestMax != 9 || count != 0 {
		t.Fatal(err, p, count)
	}
	q.Fingerprint = p.Fingerprint
	off := q
	off.TopThree = false
	if s.beginAll(off) == nil {
		t.Fatal("changed budget accepted")
	}
	if err = s.beginAll(q); err != nil {
		t.Fatal(err)
	}
	r := waitSweep(t, s)
	d := r.All.Domains[0]
	if r.Problem != "" || r.Winner != nil || r.Done != 15 || count != 15 || r.All.Retested != 9 || len(d.Finalists) != 3 || d.Best == nil {
		t.Fatal(r.Problem, r.Done, count, d)
	}
	for i, f := range d.Finalists {
		if f.Median == nil || len(f.Rounds) != 3 || f.Median.SpeedMbps > d.Best.SpeedMbps || i > 0 && d.Finalists[i-1].Initial.SpeedMbps < f.Initial.SpeedMbps {
			t.Fatal(f)
		}
	}
	body := selectionRequest{ID: r.ID, Domain: q.Domain}
	check := func(role string, b selectionRequest, want int) {
		v := apiCall(s, "POST", "/api/v1/selection/verify-domain", role, b)
		if v.Code != want {
			t.Fatal(v.Code, v.Body.String())
		}
	}
	check("trial-view", body, 403)
	check("trial-admin", selectionRequest{ID: r.ID, Domain: benchHost}, 409)
	check("trial-admin", body, 200)
	check("trial-admin", body, 409)
	hit := trialStatus(t, s).All.Domains[0].Hit
	if count != 16 || hit == nil || !hit.Matched || hit.IP != d.Best.IP || hit.Line != d.Best.WAN || hit.Status != 206 {
		t.Fatal(count, hit)
	}
	var result struct{ Recent []downloadTask }
	if json.Unmarshal(apiCall(s, "GET", "/api/v1/downloads", "trial-admin", nil).Body.Bytes(), &result) != nil || len(result.Recent) == 0 || result.Recent[0].AvgMbps != hit.Mbps || result.Recent[0].TransferMbps != hit.TransferMbps || hit.Mbps > hit.TransferMbps {
		t.Fatal(hit, result.Recent)
	}
	raw[0] = 1
	q.Lines = names[:1]
	p, err = s.planAll(q, s.store.config(), s.store.epoch())
	if err != nil || p.RetestMax != 6 {
		t.Fatal(err)
	}
	q.Fingerprint = p.Fingerprint
	if err = s.beginAll(q); err != nil {
		t.Fatal(err)
	}
	r = waitSweep(t, s)
	body.ID = r.ID
	if r.Done != 8 || len(r.All.Domains[0].Finalists) != 2 {
		t.Fatal(r)
	}
	raw[0] = 2
	check("trial-admin", body, 409)
	hit = trialStatus(t, s).All.Domains[0].Hit
	if hit == nil || hit.Verified || hit.Failure != "content_changed" {
		t.Fatal(hit)
	}
	if err = s.beginAll(q); err != nil {
		t.Fatal(err)
	}
	r = waitSweep(t, s)
	if r.All.Domains[0].Skipped != 1 || r.All.Retested != 3 {
		t.Fatal(r.All)
	}
}

func TestNetworkObjectIsInternalOnly(t *testing.T) {
	cfg := defaults()
	cfg.Platforms = map[string]platformPolicy{"playstation": {Enabled: true, Action: "proxy"}}
	h := http.Header{"Range": {"bytes=0-1048575"}}
	uri, _ := probeTarget(psNetworkHost)
	eval := func(path string, internal bool) bool {
		return evaluateDownloadPolicy(cfg, "GET", psNetworkHost, path, h, time.Now(), internal).Allowed
	}
	if eval(uri, false) || eval(uri+"?signed", true) || !eval(uri, true) {
		t.Fatal("incorrect public test scope")
	}
	cfg.Platforms["playstation"] = platformPolicy{Enabled: false, Action: "proxy"}
	if eval(uri, true) {
		t.Fatal("platform disabled")
	}
}

func TestIndependentDomainWinnersSingleExit(t *testing.T) {
	s := trialFixture(t)
	raw := make([]byte, block)
	// Two hosts share a pool. Each accepts a different address on the same line.
	expected := map[string]string{"d1.xboxlive.cn": "1.1.1.1", "d2.xboxlive.cn": "8.8.8.8"}
	calls := 0
	s.dial = func(ctx context.Context, line, host, method, path string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		calls++
		if line != names[0] || path != testPath {
			t.Error(line, path)
		}
		if expected[host] != ip.String() {
			return &http.Response{StatusCode: 403, Body: http.NoBody}, ip, nil
		}
		return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-1048575/309714493"}}, ContentLength: block, Body: io.NopCloser(bytes.NewReader(raw))}, ip, nil
	}
	q := selectionRequest{Groups: []string{"XboxCn1"}, Samples: 1, Lines: names[:1], TopThree: true}
	p, err := s.planAll(q, s.store.config(), s.store.epoch())
	if err != nil {
		t.Fatal(err)
	}
	q.Fingerprint = p.Fingerprint
	if err = s.beginAll(q); err != nil {
		t.Fatal(err)
	}
	r := waitSweep(t, s)
	if calls != 14 || r.Winner != nil || r.All.Retested != 6 {
		t.Fatal(calls, r)
	}
	for _, d := range r.All.Domains {
		want, ok := expected[d.Host]
		if !ok {
			if d.Best != nil {
				t.Fatal(d.Host)
			}
			continue
		}
		if d.Best == nil || d.Best.IP != want || len(d.Finalists) != 1 {
			t.Fatal(d)
		}
		if err = s.verifyDomain(context.Background(), selectionRequest{ID: r.ID, Domain: d.Host}); err != nil {
			t.Fatal(err)
		}
	}
	r = trialStatus(t, s)
	for _, d := range r.All.Domains {
		if want, ok := expected[d.Host]; ok && (d.Hit == nil || !d.Hit.Matched || d.Hit.IP != want) {
			t.Fatal(d)
		}
	}
	if calls != 16 {
		t.Fatal("unexpected replay count", calls)
	}
	if err = s.beginAll(q); err != nil {
		t.Fatal(err)
	}
	r = waitSweep(t, s)
	if calls != 24 {
		t.Fatal("blocked combinations contacted", calls)
	}
	s.hub.mu.Lock()
	for k, v := range s.hub.cooling.items {
		v.Until = time.Now().Add(-time.Second).UnixMilli()
		s.hub.cooling.items[k] = v
	}
	s.hub.mu.Unlock()
	expected["assets2.xboxlive.cn"] = "8.8.8.8"
	if err = s.beginAll(q); err != nil {
		t.Fatal(err)
	}
	r = waitSweep(t, s)
	if calls != 41 || r.All.Retested != 9 {
		t.Fatal(calls, r.All.Retested)
	}
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	_, count := s.hub.cooling.summary(r.Epoch, time.Now())
	if count != 5 {
		t.Fatal("cooling count", count)
	}
}
