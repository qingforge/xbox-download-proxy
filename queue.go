package main

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Transfer a slot directly to the oldest live waiter. No unbounded wait list.
type gate struct {
	mu                        sync.Mutex
	active, capacity, maxWait int
	wait                      []chan struct{}
}

func (g *gate) enter(ctx context.Context) (bool, bool) {
	g.mu.Lock()
	if g.active < g.capacity {
		g.active++
		g.mu.Unlock()
		return true, false
	}
	if len(g.wait) >= g.maxWait {
		g.mu.Unlock()
		return false, false
	}
	ready := make(chan struct{})
	g.wait = append(g.wait, ready)
	g.mu.Unlock()
	select {
	case <-ready:
		return true, true
	case <-ctx.Done():
		g.mu.Lock()
		for i, c := range g.wait {
			if c == ready {
				g.wait = append(g.wait[:i], g.wait[i+1:]...)
				g.mu.Unlock()
				return false, true
			}
		}
		g.mu.Unlock()
		// A concurrent leave already granted this caller a slot.
		g.leave()
		return false, true
	}
}
func (g *gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.wait) == 0 {
		g.active--
		return
	}
	ready := g.wait[0]
	g.wait = g.wait[1:]
	close(ready)
}

// Renew a downstream stall deadline without cutting off healthy long streams.
type streamWriter struct {
	http.ResponseWriter
	rc     *http.ResponseController
	last   time.Time
	failed bool
	sent   *atomic.Uint64
}

func (w *streamWriter) Write(p []byte) (int, error) {
	if time.Since(w.last) > time.Second {
		w.last = time.Now()
		_ = w.rc.SetWriteDeadline(w.last.Add(15 * time.Second))
	}
	n, err := w.ResponseWriter.Write(p)
	if w.sent != nil {
		w.sent.Add(uint64(n))
	}
	if err != nil || n != len(p) {
		w.failed = true
		if err == nil {
			err = io.ErrShortWrite
		}
	}
	return n, err
}

// Central reuse avoids per-P retention of 8 MiB buffers. Release the
// references after a quiet minute, without keeping a periodic worker alive.
type bufferPool struct {
	mu    sync.Mutex
	spare []*[]byte
	timer *time.Timer
}

func (p *bufferPool) get() *[]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.spare) == 0 {
		return nil
	}
	i := len(p.spare) - 1
	b := p.spare[i]
	p.spare[i] = nil
	p.spare = p.spare[:i]
	return b
}
func (p *bufferPool) put(b *[]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.spare = append(p.spare, b)
	if p.timer == nil {
		p.timer = time.AfterFunc(time.Minute, func() { p.mu.Lock(); p.spare = nil; p.timer = nil; p.mu.Unlock() })
	} else {
		p.timer.Reset(time.Minute)
	}
}
