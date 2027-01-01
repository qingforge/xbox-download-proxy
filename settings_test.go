package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestSettingsLifecycle(t *testing.T) {
	t.Setenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN", "test-admin-token")
	s := fixture()
	d := newDashboard()
	s.dashboard = d
	s.routes.dashboard = d
	d.controls = true
	file := filepath.Join(t.TempDir(), "settings.json")
	if err := d.load(file); err != nil {
		t.Fatal(err)
	}
	apply := func(c *settings) int {
		data, _ := json.Marshal(c)
		return postCommand(s, "save", func(r *http.Request) { r.Header.Set("X-Dashboard-Settings", base64.StdEncoding.EncodeToString(data)) })
	}
	c := defaults()
	c.Lines["line-1"] = lineSetting{"电信", false}
	c.Lines["line-3"] = lineSetting{"移动", false}
	c.Lines["line-2"] = lineSetting{"联通", true}
	c.Parallel = 3
	c.Queue = 6
	c.Resolver = resolvers[0]
	c.Original["assets1.xboxlive.com"] = true
	if apply(c) != 200 || s.slots.capacity != 3 || s.slots.maxWait != 6 || s.status().Primary != "line-2" || get(s, benchHost).Header().Get("Xbox-Download-Proxy-Connection") != "line-2" {
		t.Fatal("hot reload")
	}
	if postCommand(s, "line-3", nil) != 400 {
		t.Fatal("disabled")
	}
	d2 := newDashboard()
	if err := d2.load(file); err != nil || d2.config().Lines["line-1"].Enabled || d2.config().Parallel != 3 {
		t.Fatal("reload", err)
	}
	if postCommand(s, "pause", nil) != 200 || get(s, benchHost).Code != 503 || postCommand(s, "resume", nil) != 200 || get(s, benchHost).Code != 206 {
		t.Fatal("service")
	}
	c.Resolver = "10.0.0.1:53"
	if apply(c) != 400 {
		t.Fatal("foreign server")
	}
	c.Resolver = ""
	c.Lines["line-2"] = lineSetting{"联通", false}
	if apply(c) != 400 || s.status().Primary != "line-2" {
		t.Fatal("all disabled")
	}
	if postCommand(s, "reset", nil) != 200 || s.status().Primary != "line-1" || s.slots.capacity != 16 {
		t.Fatal("reset")
	}
}
func TestResizeQueue(t *testing.T) {
	g := gate{capacity: 2, maxWait: 2}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	g.enter(ctx)
	g.enter(ctx)
	g.resize(1, 2)
	done := make(chan bool, 1)
	go func() { ok, _ := g.enter(ctx); done <- ok }()
	g.leave()
	select {
	case <-done:
		t.Fatal("lower capacity")
	case <-time.After(time.Millisecond * 10):
	}
	g.resize(2, 1)
	if !<-done {
		t.Fatal("wake")
	}
	g.leave()
	g.leave()
}
