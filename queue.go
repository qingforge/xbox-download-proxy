package main

import (
	"context"
	"io"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

const (
	memWarnBytes     = 160 << 20 // 160 MiB warning watermark
	memPressureBytes = 192 << 20 // 192 MiB pressure protection watermark
	memHardCapBytes  = 256 << 20 // 256 MiB container hard ceiling
	smallExactLimit  = 256 << 10 // <= 256 KiB allocated at exact size instead of 8 MiB
)

type memoryStats struct {
	HeapAllocBytes uint64 `json:"heapAllocBytes"`
	HeapInuseBytes uint64 `json:"heapInuseBytes"`
	SysBytes       uint64 `json:"sysBytes"`
	Goroutines     int    `json:"goroutines"`
	Warning        bool   `json:"warning"`
	Pressure       bool   `json:"pressure"`
}

var lastPressureGCTotalAlloc atomic.Uint64

func readMemoryStats() memoryStats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	// Before declaring memory warning/pressure, sweep uncollected garbage if >= 4 MiB
	// has been allocated since the last pressure-check GC. Runtime HeapAlloc/HeapInuse
	// include unreachable objects until a GC cycle completes.
	if m.HeapInuse >= memWarnBytes || m.HeapAlloc >= memWarnBytes {
		prevTotal := lastPressureGCTotalAlloc.Load()
		if m.TotalAlloc-prevTotal >= 4<<20 && lastPressureGCTotalAlloc.CompareAndSwap(prevTotal, m.TotalAlloc) {
			runtime.GC()
			runtime.ReadMemStats(&m)
			lastPressureGCTotalAlloc.Store(m.TotalAlloc)
		}
	}
	inuse := m.HeapInuse
	if m.HeapAlloc > inuse {
		inuse = m.HeapAlloc
	}
	return memoryStats{
		HeapAllocBytes: m.HeapAlloc,
		HeapInuseBytes: m.HeapInuse,
		SysBytes:       m.Sys,
		Goroutines:     runtime.NumGoroutine(),
		Warning:        inuse >= memWarnBytes,
		Pressure:       inuse >= memPressureBytes,
	}
}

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
	if len(g.wait) == 0 || g.active > g.capacity {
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

// Central reuse avoids per-P retention of large buffers. Release references
// after a quiet minute or immediately under memory pressure.
type bufferPool struct {
	mu       sync.Mutex
	spare    []*[]byte
	maxSpare int
	timer    *time.Timer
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
	if b == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	capLimit := p.maxSpare
	if capLimit <= 0 {
		capLimit = 4
	}
	if len(p.spare) >= capLimit {
		return
	}
	p.spare = append(p.spare, b)
	if p.timer == nil {
		p.timer = time.AfterFunc(time.Minute, func() {
			p.mu.Lock()
			p.spare = nil
			p.timer = nil
			p.mu.Unlock()
		})
	} else {
		p.timer.Reset(time.Minute)
	}
}

func (p *bufferPool) purge() {
	p.mu.Lock()
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.spare = nil
	p.mu.Unlock()
}

// Existing transfers keep their slots. New work respects the lower limit.
func (g *gate) resize(capacity, maxWait int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.capacity, g.maxWait = capacity, maxWait
	for g.active < g.capacity && len(g.wait) > 0 {
		g.active++
		close(g.wait[0])
		g.wait = g.wait[1:]
	}
}
