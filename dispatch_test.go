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
	var calls atomic.Int32
	done := make(chan struct{})
	s.probe = func(context.Context) []sel.Candidate { calls.Add(1); <-done; return nil }
	s.cached = ranking{Order: []string{"china-mobile", "china-telecom", "china-unicom"}, At: time.Now().Add(-2 * time.Minute)}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, b, g := s.refresh()
			if !b || v.Order[0] != "china-mobile" || g != 0 {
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

func TestShare(t *testing.T) {
	s := newRouter()
	v := ranking{Order: names, Rates: map[string]float64{"china-telecom": 500, "china-unicom": 70, "china-mobile": 40}}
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
	s.fail("china-telecom")
	w, _, _ := s.take(v, map[string]bool{"china-unicom": true})
	if w != "china-mobile" {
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
