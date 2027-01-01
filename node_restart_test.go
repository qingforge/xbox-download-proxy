package main

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBootstrapRestoresNodeRankingEpoch(t *testing.T) {
	s := fixture()
	old := nodes.currentEpoch()
	epoch := old + 2
	file := filepath.Join(t.TempDir(), "settings.json")
	data, err := encodeSnapshot(s.store.config(), epoch+3, epoch, s.store.byteLimit())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.bootstrapState(file); err != nil {
		t.Fatal(err)
	}
	if s.store.epoch() != epoch || nodes.currentEpoch() != epoch {
		t.Fatalf("node table epoch %d disagrees with loaded policy %d", nodes.currentEpoch(), s.store.epoch())
	}
	slow := netip.MustParseAddr("8.8.8.8")
	fast := netip.MustParseAddr("1.1.1.1")
	key := func(w string, ip netip.Addr) nodeKey { return nodeKey{w, benchHost, ip} }
	nodes.noteEpoch(epoch, key("line-1", slow), block, 300*time.Millisecond, 0, false)
	nodes.noteEpoch(epoch, key("line-1", fast), block, 50*time.Millisecond, 0, false)
	nodes.noteEpoch(old, key("line-1", fast), 0, 0, 0, true)
	nodes.noteEpoch(epoch, key("line-2", slow), block, 35*time.Millisecond, 0, false)
	nodes.noteEpoch(epoch, key("line-2", fast), block, 180*time.Millisecond, 0, false)
	for w, want := range map[string]netip.Addr{"line-1": fast, "line-2": slow} {
		ips := []netip.Addr{slow, fast}
		nodes.rank(w, benchHost, ips)
		if ips[0] != want {
			t.Fatalf("%s chose %v, expected %v", w, ips, want)
		}
	}
	if len(nodes.snapshot()) != 4 {
		t.Fatalf("missing per-IP scores: %v", nodes.snapshot())
	}
}
