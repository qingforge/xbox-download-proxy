package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeCatalogAtomicAndOffline(t *testing.T) {
	s := newServer(newRouter(), fetch)
	h := &s.hub
	dir := t.TempDir()
	h.restore(filepath.Join(dir, "settings.json"))
	if err := h.change("schedule", selectionRequest{Hours: 24}); err != nil {
		t.Fatal(err)
	}
	count := 0
	bad := ""
	c := &http.Client{Transport: inProcRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		count++
		if r.URL.Scheme != "https" || r.URL.Host != catalogHost || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("unexpected request")
		}
		key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/skydevil88/XboxDownload/master/IP/IP."), ".txt")
		if key == bad {
			http.Error(w, "offline", 503)
			return
		}
		fmt.Fprintln(w, key)
		for i := 1; i <= 10; i++ {
			fmt.Fprintf(w, "1.1.1.%d\n", i)
		}
	})}
	s.catalogTick(context.Background(), c)
	if count != 6 || h.lists.Checked == 0 || h.lists.Error != "" || len(h.lists.Files) != 6 {
		t.Fatalf("initial sync failed %d %s", count, h.lists.Error)
	}
	saved := h.catalog()
	s.catalogTick(context.Background(), c)
	if count != 6 {
		t.Fatal("ignored schedule")
	}
	if err := h.change("request", selectionRequest{}); err != nil {
		t.Fatal(err)
	}
	bad = "Akamai"
	s.catalogTick(context.Background(), c)
	if h.lists.Error == "" || !bytes.Equal(saved, h.catalog()) {
		t.Fatal("partial sync replaced the last good catalog")
	}
	var restored speedHub
	restored.restore(filepath.Join(dir, "settings.json"))
	if !bytes.Equal(saved, restored.catalog()) || restored.lists.Hours != 24 {
		t.Fatal("lost catalog after restart")
	}
}
func TestNativeUpdateIntervals(t *testing.T) {
	now := time.Now().UnixMilli()
	tests := []struct {
		x    listState
		want bool
	}{
		{listState{}, false}, {listState{Requested: true}, true},
		{listState{Hours: 24, Checked: now - 86399999}, false}, {listState{Hours: 24, Checked: now - 86400000}, true},
		{listState{Hours: 24, Checked: now - 3599999, Error: "failed"}, false},
		{listState{Hours: 24, Checked: now - 3600000, Error: "failed"}, true},
	}
	for _, tc := range tests {
		if tc.x.due(now) != tc.want {
			t.Error(tc)
		}
	}
}
