package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	cat "github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
	"io"
	"net/http"
	"net/netip"
	"path/filepath"
	"testing"
	"time"
)

func trialFixture(t *testing.T) *server {
	t.Helper()
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "trial-admin")
	t.Setenv("XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN", "trial-view")
	s := fixture()
	s.dashboard = newDashboardWithStore(s.store)
	s.dashboard.controls = true
	s.hub.path = filepath.Join(t.TempDir(), "node-sources.json")
	s.hub.raw = []byte(`[{"key":"XboxCn1","entries":[{"ip":"8.8.8.8"},{"ip":"1.1.1.1"}]}]`)
	s.lookup = func(context.Context, string, string) []netip.Addr {
		return []netip.Addr{netip.MustParseAddr("9.9.9.9")}
	}
	return s
}
func trialStatus(t *testing.T, s *server) trialState {
	t.Helper()
	w := apiCall(s, "GET", "/api/v1/selection/status", "trial-admin", nil)
	var res struct{ Trial trialState }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &res) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	return res.Trial
}
func TestSelectionRealHandler(t *testing.T) {
	s := trialFixture(t)
	raw := bytes.Repeat([]byte("u"), block)
	old := hashes[0]
	defer func() { hashes[0] = old }()
	hashes[0] = fmt.Sprintf("%x", sha256.Sum256(raw))
	s.dial = func(_ context.Context, wan, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		if host != benchHost || uri != testPath || h.Get("Range") != "bytes=0-1048575" {
			t.Error("scope changed")
		}
		body := raw
		if wan != names[1] || ip.String() != "1.1.1.1" {
			body = make([]byte, block)
		}
		return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-1048575/309714493"}}, ContentLength: block, Body: io.NopCloser(bytes.NewReader(body))}, ip, nil
	}
	post := func(a string, q any, want int) {
		t.Helper()
		r := apiCall(s, "POST", "/api/v1/selection/"+a, "trial-admin", q)
		if r.Code != want {
			t.Fatal(a, r.Code, r.Body.String())
		}
	}
	q := selectionRequest{IPs: []string{"1.1.1.1", "8.8.8.8"}, Lines: names, Samples: 3}
	if apiCall(s, "POST", "/api/v1/selection/start", "trial-view", q).Code != 403 {
		t.Fatal("viewer started job")
	}
	post("discover", map[string]any{}, 200)
	if len(s.unifiedPool()) != 3 {
		t.Fatal("pool merge")
	}
	post("start", selectionRequest{IPs: []string{"8.8.4.4"}, Lines: names, Samples: 1}, 409)
	post("start", q, 200)
	var result trialState
	for i := 0; i < 500; i++ {
		result = trialStatus(t, s)
		if !result.Running {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if result.Done != 18 || len(result.Cells) != 6 || result.Winner == nil || result.Winner.IP != "1.1.1.1" || result.Winner.WAN != names[1] {
		t.Fatalf("%+v", result)
	}
	post("apply", selectionRequest{ID: 1}, 409)
	q = selectionRequest{ID: result.ID}
	post("apply", q, 200)
	post("undo", q, 200)
	post("verify", q, 409)
	post("apply", q, 200)
	post("verify", q, 200)
	v := trialStatus(t, s)
	if v.Applied || v.Hit == nil || !v.Hit.Matched || s.deliveredBytes.Load() != block {
		t.Fatalf("%+v", v)
	}
	post("apply", q, 409)
	post("verify", q, 409)
}
func TestCatalogSyncAtomic(t *testing.T) {
	s := trialFixture(t)
	cfg := selectionRequest{Hours: 24, Files: map[string]string{}}
	for _, k := range cat.Keys {
		cfg.Files[k] = k + "\n"
		for i := 1; i < 12; i++ {
			cfg.Files[k] += fmt.Sprintf("1.1.1.%d\n", i)
		}
	}
	if s.hub.change("schedule", cfg) != nil || s.hub.change("sync", cfg) != nil {
		t.Fatal("sync failed")
	}
	b := s.hub.catalog()
	delete(cfg.Files, "Akamai")
	if s.hub.change("sync", cfg) == nil || !bytes.Equal(s.hub.catalog(), b) {
		t.Fatal("accepted partial update")
	}
	var h speedHub
	h.restore(filepath.Join(filepath.Dir(s.hub.path), "settings.json"))
	if h.lists.Hours != 24 || !bytes.Equal(h.catalog(), b) {
		t.Fatal("restart")
	}
}
func TestSelectionCancelAndExpire(t *testing.T) {
	s := trialFixture(t)
	s.dial = func(ctx context.Context, _ string, _ string, _ string, _ string, _ http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		<-ctx.Done()
		return nil, ip, ctx.Err()
	}
	q := selectionRequest{IPs: []string{"8.8.8.8"}, Lines: names, Samples: 1}
	if s.beginTrial(q) != nil || s.beginTrial(q) == nil {
		t.Fatal("overlap")
	}
	id := trialStatus(t, s).ID
	if s.selectionAction(context.Background(), "cancel", selectionRequest{ID: id}) != nil {
		t.Fatal("cancel")
	}
	for i := 0; i < 100; i++ {
		if !trialStatus(t, s).Running {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if v := trialStatus(t, s); v.Running || v.Winner != nil || v.Problem == "" {
		t.Fatal(v)
	}
	s.hub.mu.Lock()
	s.hub.trial = trialState{ID: id, Epoch: s.store.epoch(), Winner: &nodeProbeResult{WAN: names[0]}, Expires: time.Now().Add(-time.Second).UnixMilli(), Applied: true}
	s.hub.mu.Unlock()
	if trialStatus(t, s).Applied || s.selectionAction(context.Background(), "apply", selectionRequest{ID: id}) == nil {
		t.Fatal("expired")
	}
}
