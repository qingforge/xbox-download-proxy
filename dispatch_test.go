package main

import (
	"context"
	sel "github.com/qingforge/xbox-download-proxy/selector"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAsync(t *testing.T) {
	s := newRouter()
	cfg := cloneSettings(s.store.config())
	cfg.AutoTest = true
	if _, _, err := s.store.update(cfg, "save", "test", "admin", 0, false); err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Now()
	s.nowFn = func() time.Time { return fixedNow }
	s.memFn = func() memoryStats { return memoryStats{} }
	var calls atomic.Int32
	done := make(chan struct{})
	s.probe = func(context.Context) []sel.Candidate { calls.Add(1); <-done; return nil }
	s.cached = ranking{Order: []string{"line-3", "line-1", "line-2"}, At: fixedNow.Add(-2 * time.Minute)}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, b, g := s.refresh()
			if !b || v.Order[0] != "line-3" || g != 0 {
				t.Error(v, b, g)
			}
		}()
	}
	wg.Wait()
	s.mu.Lock()
	ch := s.scan
	s.mu.Unlock()
	close(done)
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("probe stalled")
	}
	if _, b, g := s.refresh(); calls.Load() != 1 || b || g != 1 {
		t.Fatal(calls.Load(), b, g)
	}
}

func TestRefreshMemoryPressureSkipAndRecover(t *testing.T) {
	s := newRouter()
	cfg := cloneSettings(s.store.config())
	cfg.AutoTest = true
	if _, _, err := s.store.update(cfg, "save", "test", "admin", 0, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var pressure atomic.Bool
	pressure.Store(true)
	s.nowFn = func() time.Time { return now }
	s.memFn = func() memoryStats {
		p := pressure.Load()
		return memoryStats{Warning: p, Pressure: p}
	}
	var calls atomic.Int32
	done := make(chan struct{})
	s.probe = func(context.Context) []sel.Candidate {
		calls.Add(1)
		<-done
		return nil
	}
	s.cached = ranking{Order: []string{"line-2", "line-1", "line-3"}, At: now.Add(-2 * time.Minute)}

	// 1. Under memory pressure (>= 192 MiB), refresh MUST skip background probe while still returning cached ranking
	v, measuring, gen := s.refresh()
	if measuring || calls.Load() != 0 || gen != 0 || v.Order[0] != "line-2" {
		t.Fatalf("expected refresh skipped under memory pressure: measuring=%t calls=%d gen=%d order=%v", measuring, calls.Load(), gen, v.Order)
	}

	// 2. Once memory pressure clears, refresh immediately recovers and starts single-flight scan
	pressure.Store(false)
	_, measuring2, _ := s.refresh()
	if !measuring2 {
		t.Fatal("expected refresh to recover and start scan once pressure cleared")
	}
	s.mu.Lock()
	ch := s.scan
	s.mu.Unlock()
	close(done)
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("recovered probe stalled")
	}
	if _, b, g := s.refresh(); calls.Load() != 1 || b || g != 1 {
		t.Fatalf("unexpected post-recovery state: calls=%d measuring=%t gen=%d", calls.Load(), b, g)
	}
}

func TestShare(t *testing.T) {
	s := newRouter()
	v := ranking{Order: names, Rates: map[string]float64{"line-1": 500, "line-2": 70, "line-3": 40}}
	for i := 1; i <= 16; i++ {
		w, _, n := s.take(v, nil)
		if n != i || w == "" {
			t.Fatal(i, w, n)
		}
		if i == 8 || i == 16 {
			for _, x := range names {
				if s.active[x] == 0 {
					t.Fatal(s.active)
				}
			}
			t.Log(i, s.active)
		}
	}
	s.fail("line-1")
	w, _, _ := s.take(v, map[string]bool{"line-2": true})
	if w != "line-3" {
		t.Fatal(w)
	}
}

func TestGate(t *testing.T) {
	g := gate{capacity: 1, maxWait: 3}
	ctx := context.Background()
	g.enter(ctx)
	delivered := make(chan int, 3)
	cancel := func() {}
	for i := 0; i < 3; i++ {
		sub, c := context.WithCancel(ctx)
		defer c()
		if i == 1 {
			cancel = c
		}
		go func(i int) {
			ok, _ := g.enter(sub)
			if ok {
				delivered <- i
				g.leave()
			} else {
				delivered <- -1
			}
		}(i)
		until := time.Now().Add(time.Second)
		for {
			g.mu.Lock()
			n := len(g.wait)
			g.mu.Unlock()
			if n == i+1 {
				break
			}
			if time.Now().After(until) {
				t.Fatal("wait")
			}
			time.Sleep(time.Millisecond)
		}
	}
	if ok, _ := g.enter(ctx); ok {
		t.Fatal("accepted overflow")
	}
	cancel()
	if <-delivered != -1 {
		t.Fatal("cancel")
	}
	g.leave()
	if <-delivered != 0 || <-delivered != 2 {
		t.Fatal("FIFO")
	}
}
