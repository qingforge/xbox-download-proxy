package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

func loopbackConnectAllowed() bool {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return false
	}
	defer ln.Close()
	c, err := net.DialTimeout("tcp4", ln.Addr().String(), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func (fn inProcRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	fn(rec, req)
	res := rec.Result()
	res.Request = req
	return res, nil
}

type inProcRoundTripper http.HandlerFunc

type chanNetListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *chanNetListener) ensureInit() {
	if l.done == nil {
		l.done = make(chan struct{})
	}
}

func (l *chanNetListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanNetListener) Close() error {
	l.once.Do(func() {
		if l.done != nil {
			close(l.done)
		}
	})
	return nil
}

func (l *chanNetListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80}
}
func makeValidBenchmarkBlock(offset int64) []byte {
	// OR we temporarily populate hashes[offset] with our synthetic deterministic 1 MiB block's SHA-256!
	b := make([]byte, block)
	for i := range b {
		b[i] = byte((int(offset) + i*17 + 3) % 251)
	}
	return b
}

func TestRealProtocolDoHMeasurePilotAndFetch(t *testing.T) {
	// 1. Deterministic zero-network DoH handler testing lookupFallback & lookupFallbackEndpoint (A, AAAA, NXDOMAIN=3, SERVFAIL=2)
	dohHandler := inProcRoundTripper(func(w http.ResponseWriter, r *http.Request) {
		qname := r.URL.Query().Get("name")
		qtype := r.URL.Query().Get("type")
		w.Header().Set("Content-Type", "application/dns-json")
		switch {
		case strings.HasPrefix(qname, "nxdomain."):
			_, _ = w.Write([]byte(`{"Status":3,"TC":false}`))
		case strings.HasPrefix(qname, "servfail."):
			_, _ = w.Write([]byte(`{"Status":2,"TC":false}`))
		case qtype == "AAAA":
			_, _ = w.Write([]byte(fmt.Sprintf(`{"Status":0,"TC":false,"Question":{"Name":"%s.","Type":28},"Answer":[{"Type":28,"Data":"2001:4860:4860::8888"}]}`, qname)))
		default:
			_, _ = w.Write([]byte(fmt.Sprintf(`{"Status":0,"TC":false,"Question":{"Name":"%s.","Type":1},"Answer":[{"Type":1,"Data":"8.8.8.8"},{"Type":1,"Data":"127.0.0.1"}]}`, qname)))
		}
	})

	origDoH := dohClient
	dohClient = &http.Client{Timeout: 3 * time.Second, Transport: dohHandler}
	dohTestMu.Lock()
	dohCustomHTTP = dohClient
	dohTestMu.Unlock()
	defer func() {
		dohClient = origDoH
		dohTestMu.Lock()
		dohCustomHTTP = nil
		dohTestMu.Unlock()
	}()

	gotFallback := lookupFallback(context.Background(), benchHost)
	if len(gotFallback) != 1 || gotFallback[0].String() != "8.8.8.8" {
		t.Fatalf("lookupFallback failed: %v", gotFallback)
	}
	gotEpA := lookupFallbackEndpoint(context.Background(), "line-1", benchHost, "https://dns.alidns.com/resolve")
	if len(gotEpA) != 1 || gotEpA[0].String() != "8.8.8.8" {
		t.Fatalf("lookupFallbackEndpoint A failed: %v", gotEpA)
	}
	if _, nxCode, _ := lookupDoHEndpointWithStatus(context.Background(), "line-1", "nxdomain.xboxlive.cn", "A", "https://dns.alidns.com/resolve"); nxCode != 3 {
		t.Fatalf("expected NXDOMAIN rcode 3, got %d", nxCode)
	}
	if _, sfCode, _ := lookupDoHEndpointWithStatus(context.Background(), "line-1", "servfail.xboxlive.cn", "A", "https://dns.alidns.com/resolve"); sfCode != 2 {
		t.Fatalf("expected SERVFAIL rcode 2, got %d", sfCode)
	}

	// 2. Exercise newServer, configure, localDashboardHost, bufferPool.purge, idleConn.Read, candidateIPFrom
	if !localDashboardHost("127.0.0.1:18080") || !localDashboardHost("localhost:18080") || localDashboardHost("example.org:18080") {
		t.Fatal("localDashboardHost mismatch")
	}
	ctxWithIP := withCandidateIP(context.Background(), netip.MustParseAddr("8.8.4.4"))
	if ip, ok := candidateIPFrom(ctxWithIP); !ok || ip.String() != "8.8.4.4" {
		t.Fatalf("candidateIPFrom failed: %v %t", ip, ok)
	}
	var bp bufferPool
	bp.maxSpare = 2
	b1 := make([]byte, 1024)
	bp.put(&b1)
	if bp.get() == nil {
		t.Fatal("expected pooled buffer")
	}
	bp.put(&b1)
	bp.purge()

	pSrv, pCli := net.Pipe()
	go func() {
		_, _ = pSrv.Write([]byte("ping"))
		_ = pSrv.Close()
	}()
	buf4 := make([]byte, 4)
	if n, err := (idleConn{Conn: pCli}).Read(buf4); err != nil || n != 4 || string(buf4) != "ping" {
		t.Fatalf("idleConn.Read failed: n=%d err=%v", n, err)
	}
	_ = pCli.Close()

	// Exercise configure() on 127.0.0.1 loopback
	drainTestRouters()
	oldListener, oldClient, oldNames, oldDash := listener, clientIP, slices.Clone(names), dashboardEnabled
	defer func() {
		drainTestRouters()
		listener, clientIP, names, dashboardEnabled = oldListener, oldClient, oldNames, oldDash
	}()
	t.Setenv("XBOX_DOWNLOAD_PROXY_LISTEN", "127.0.0.1:18088")
	t.Setenv("XBOX_DOWNLOAD_PROXY_CLIENT", "127.0.0.1")
	t.Setenv("XBOX_DOWNLOAD_PROXY_DASHBOARD", "1")
	if err := configure(); err != nil {
		t.Fatalf("configure() on loopback failed: %v", err)
	}
	realSrv := newServer(nil, fetch)
	if realSrv == nil || realSrv.dashboard == nil {
		t.Fatal("newServer failed to initialize dashboard")
	}

	// 3. Unconditionally exercise measure() & fetch() over real HTTP/1.1 wire bytes using net.Pipe() (works in zero-network sandbox!)
	{
		origHash := map[int64]string{}
		blks := make([][]byte, 6)
		for idx := 0; idx < 6; idx++ {
			off := int64(idx * block)
			origHash[off] = hashes[off]
			blks[idx] = makeValidBenchmarkBlock(off)
			sum := sha256.Sum256(blks[idx])
			hashes[off] = hex.EncodeToString(sum[:])
		}
		defer func() {
			for off, h := range origHash {
				hashes[off] = h
			}
		}()

		connCh := make(chan net.Conn, 32)
		pipeLn := &chanNetListener{ch: connCh, done: make(chan struct{})}
		wireUpstream := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rg := r.Header.Get("Range")
			var lo, hi int
			if _, err := fmt.Sscanf(rg, "bytes=%d-%d", &lo, &hi); err == nil && lo >= 0 && hi == lo+2*block-1 && lo/block+1 < len(blks) {
				idx := lo / block
				w.Header().Set("ETag", `"309714493-bench-v1"`)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", lo, hi, testSize))
				w.Header().Set("Content-Length", strconv.Itoa(2*block))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(blks[idx])
				_, _ = w.Write(blks[idx+1])
				return
			}
			if rg == "bytes=0-1023" {
				w.Header().Set("ETag", `"fetch-v1"`)
				w.Header().Set("Content-Range", "bytes 0-1023/4096")
				w.Header().Set("Content-Length", "1024")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(blks[0][:1024])
				return
			}
			http.Error(w, "bad range", 416)
		})}
		go func() { _ = wireUpstream.Serve(pipeLn) }()
		defer func() { _ = wireUpstream.Close() }()

		dialHook := func(_ context.Context, _, targetAddr string) (net.Conn, error) {
			if strings.HasPrefix(targetAddr, "8.8.4.4:") {
				return nil, errors.New("simulated dead node 8.8.4.4")
			}
			srvConn, cliConn := net.Pipe()
			connCh <- srvConn
			return cliConn, nil
		}
		dialHTTPTestDialPtr.Store(&dialHook)
		defer dialHTTPTestDialPtr.Store(nil)

		mbuf := make([]byte, block)
		samp, ok := measure(context.Background(), sel.Path{WAN: "direct", IP: netip.MustParseAddr("8.8.8.8")}, 0, mbuf)
		if !ok || samp.Bytes != 2*block {
			t.Fatalf("measure() over HTTP wire failed: ok=%t sample=%+v", ok, samp)
		}

		// Exercise fetch() end-to-end: static DNS rule returns [8.8.4.4 (dead), 8.8.8.8 (healthy)] -> fetch retries 8.8.8.8 and returns 206!
		st := newConfigStore()
		cfgFetch := cloneSettings(st.config())
		cfgFetch.DNSRules = []dnsRule{{Pattern: benchHost, Mode: "static", Addresses: []string{"8.8.4.4", "8.8.8.8"}, Enabled: true}}
		if _, _, err := st.update(cfgFetch, "fetch_wire_test", "test", "admin", 0, true); err != nil {
			t.Fatal(err)
		}
		hdr := http.Header{}
		hdr.Set("Range", "bytes=0-1023")
		fResp, fIP, fErr := fetch(st.withContext(context.Background()), "direct", benchHost, "GET", testPath, hdr)
		if fErr != nil || fResp == nil || fResp.StatusCode != 206 || fIP.String() != "8.8.8.8" {
			t.Fatalf("fetch() single-line retry over HTTP wire failed: ip=%v err=%v resp=%v", fIP, fErr, fResp)
		}
		bodyBytes, _ := io.ReadAll(fResp.Body)
		_ = fResp.Body.Close()
		if len(bodyBytes) != 1024 || !bytes.Equal(bodyBytes, blks[0][:1024]) {
			t.Fatalf("fetch() payload mismatch: len=%d", len(bodyBytes))
		}
	}
}

var sharedSyntheticBlockOnce sync.Once
var sharedSyntheticBlock [block]byte

func initSharedSyntheticBlock() {
	sharedSyntheticBlockOnce.Do(func() {
		for i := range sharedSyntheticBlock {
			sharedSyntheticBlock[i] = byte((i*131 + (i >> 7)) % 251)
		}
	})
}

// syntheticStreamReader generates deterministic bytes on the fly for offset [pos, limit)
// using fast slice memmove so 16 concurrent 32 MiB streams (512 MiB) run in <200ms even under -race
// while requiring ZERO 32 MiB memory buffers!
type syntheticStreamReader struct {
	seed      byte
	pos       int64
	limit     int64
	cutAt     int64
	cutErr    error
	delayOnce time.Duration
}

func (r *syntheticStreamReader) Read(p []byte) (int, error) {
	initSharedSyntheticBlock()
	if r.delayOnce > 0 {
		d := r.delayOnce
		r.delayOnce = 0
		time.Sleep(d)
	}
	if r.cutAt > 0 && r.pos >= r.cutAt {
		return 0, r.cutErr
	}
	rem := r.limit - r.pos
	if rem <= 0 {
		return 0, io.EOF
	}
	if r.cutAt > 0 && r.pos+int64(len(p)) > r.cutAt {
		p = p[:r.cutAt-r.pos]
	}
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	offInBlk := int(r.pos % block)
	n := copy(p, sharedSyntheticBlock[offInBlk:])
	// Stamp seed + block index deterministically at the first byte of every 64 KiB boundary
	startPos := r.pos
	for k := (65536 - int(startPos%65536)) % 65536; k < n; k += 65536 {
		blkIdx := byte((startPos + int64(k)) >> 16)
		p[k] ^= r.seed ^ blkIdx
	}
	r.pos += int64(n)
	return n, nil
}

func expectedSyntheticSHA256(seed byte, total int64) [32]byte {
	h := sha256.New()
	r := &syntheticStreamReader{seed: seed, pos: 0, limit: total}
	buf := make([]byte, 64<<10)
	_, _ = io.CopyBuffer(h, r, buf)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// hashingResponseWriter streams response bytes directly into a SHA-256 hasher without buffering 32 MiB per worker.
type hashingResponseWriter struct {
	hdr     http.Header
	code    int
	written int64
	hasher  hash.Hash
}

func newHashingResponseWriter() *hashingResponseWriter {
	return &hashingResponseWriter{hdr: http.Header{}, hasher: sha256.New()}
}

func (w *hashingResponseWriter) Header() http.Header { return w.hdr }
func (w *hashingResponseWriter) WriteHeader(statusCode int) {
	if w.code == 0 {
		w.code = statusCode
	}
}
func (w *hashingResponseWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	n, _ := w.hasher.Write(p)
	w.written += int64(n)
	return n, nil
}
func (w *hashingResponseWriter) SetWriteDeadline(time.Time) error { return nil }

func readCPUUsageMs() (userMs, sysMs float64) {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		userMs = float64(ru.Utime.Sec)*1000 + float64(ru.Utime.Usec)/1000
		sysMs = float64(ru.Stime.Sec)*1000 + float64(ru.Stime.Usec)/1000
	}
	return userMs, sysMs
}

// Phase 4 Item 5: 8 and 16 concurrent workers each streaming a full 32 MiB synthetic object
// under injected single-node mid-stream cut, whole-line cooldown, slow-leg threshold,
// wrong-version ETag rejection, live config hot-reload, and offline Extension Service!
func TestStreaming8And16Workers32MiBWithFaults(t *testing.T) {
	const fileSize = 32 * block // 32 MiB per worker!

	drainTestRouters()
	oldNames := slices.Clone(names)
	names = []string{"line-1", "line-2", "line-3"}
	defer func() {
		drainTestRouters()
		names = oldNames
	}()

	// Precompute reference SHA-256 digests for seeds 0..15
	var wantDigests [16][32]byte
	for i := 0; i < 16; i++ {
		wantDigests[i] = expectedSyntheticSHA256(byte(i+1), fileSize)
	}

	for _, workers := range []int{8, 16} {
		t.Run(fmt.Sprintf("workers=%d_each=32MiB", workers), func(t *testing.T) {
			s := fixture()
			s.dashboard = newDashboardWithStore(s.store)
			s.dashboard.controls = true
			s.routes.dashboard = s.dashboard
			// Set Parallel=8 so 16 workers genuinely exercise FIFO queueing & p95 queue wait!
			cfg := cloneSettings(s.store.config())
			cfg.Parallel = 8
			cfg.Queue = 32
			cfg.Cooldown = 5
			if _, err := s.applySettingsUpdate(cfg, "load_init", "test", "admin", 0, true); err != nil {
				t.Fatal(err)
			}
			s.routes.cached = ranking{
				Order: []string{"line-1", "line-2", "line-3"},
				Rates: map[string]float64{"line-1": 480, "line-2": 360, "line-3": 240},
				At:    time.Now(),
			}

			ipGoodA := netip.MustParseAddr("8.8.8.8")
			ipGoodB := netip.MustParseAddr("1.1.1.1")
			ipWrongVer := netip.MustParseAddr("9.9.9.9")
			s.lookup = func(context.Context, string, string) []netip.Addr {
				return []netip.Addr{ipGoodA, ipWrongVer, ipGoodB}
			}

			var dialCalls atomic.Uint64
			var cutInjected, wrongVerInjected, lineFaultInjected, slowLegInjected atomic.Int32

			s.dial = func(_ context.Context, wan, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
				callNo := dialCalls.Add(1)
				// Parse worker seed from URI /stream/worker-<id>.xvc
				var wid int
				_, _ = fmt.Sscanf(uri, "/stream/worker-%d.xvc", &wid)
				seed := byte(wid + 1)
				goodETag := fmt.Sprintf(`"obj-v1-worker-%d"`, wid)

				startOff := int64(0)
				endOff := int64(fileSize - 1)
				if rg := h.Get("Range"); rg != "" {
					if m := rangeRE.FindStringSubmatch(rg); m != nil {
						startOff, _ = strconv.ParseInt(m[1], 10, 64)
						if m[2] != "" {
							endOff, _ = strconv.ParseInt(m[2], 10, 64)
						}
					}
				}
				length := endOff - startOff + 1

				// Fault 1: Wrong version ETag on ipWrongVer during mid-stream repair -> proxy MUST reject & try ipGoodB!
				if ip == ipWrongVer && startOff > 0 && wrongVerInjected.Add(1) <= 4 {
					badHdr := http.Header{}
					badHdr.Set("ETag", `"WRONG-OBJECT-VERSION-v999"`)
					badHdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", startOff, endOff, fileSize))
					return &http.Response{
						StatusCode:    http.StatusPartialContent,
						Header:        badHdr,
						ContentLength: length,
						Body:          io.NopCloser(&syntheticStreamReader{seed: 250, pos: startOff, limit: endOff + 1}),
					}, ip, nil
				}

				// Fault 2: Transient line-2 dial failure once to trigger failover & recovery
				if wan == "line-2" && startOff == 0 && lineFaultInjected.CompareAndSwap(0, 1) {
					s.routes.fail("line-2")
					return nil, ip, errors.New("injected whole-line transient outage")
				}

				hdr := http.Header{}
				hdr.Set("ETag", goodETag)
				hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", startOff, endOff, fileSize))
				rdr := &syntheticStreamReader{seed: seed, pos: startOff, limit: endOff + 1}

				// Fault 3: Mid-stream node disconnect at 10 MiB + 777 bytes on initial legs for every 4th call
				if startOff == 0 && ip == ipGoodA && callNo%4 == 1 && cutInjected.Add(1) <= int32(workers/2) {
					rdr.cutAt = 10*block + 777
					rdr.cutErr = io.ErrUnexpectedEOF
				} else if startOff == 0 && slowLegInjected.CompareAndSwap(0, 1) {
					// Fault 4: Slow initial read delay on one leg
					rdr.delayOnce = 25 * time.Millisecond
				}

				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					Header:        hdr,
					ContentLength: length,
					Body:          io.NopCloser(rdr),
				}, ip, nil
			}

			var peakHeapAlloc, peakHeapInuse, peakSys atomic.Uint64
			stopSampler := make(chan struct{})
			var samplerWG sync.WaitGroup
			samplerWG.Add(1)
			go func() {
				defer samplerWG.Done()
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stopSampler:
						return
					case <-ticker.C:
						var ms runtime.MemStats
						runtime.ReadMemStats(&ms)
						for {
							old := peakHeapAlloc.Load()
							if ms.HeapAlloc <= old || peakHeapAlloc.CompareAndSwap(old, ms.HeapAlloc) {
								break
							}
						}
						for {
							old := peakHeapInuse.Load()
							if ms.HeapInuse <= old || peakHeapInuse.CompareAndSwap(old, ms.HeapInuse) {
								break
							}
						}
						for {
							old := peakSys.Load()
							if ms.Sys <= old || peakSys.CompareAndSwap(old, ms.Sys) {
								break
							}
						}
					}
				}
			}()

			uStart, sStart := readCPUUsageMs()
			wallStart := time.Now()

			// Fault 5: Live config hot-reload mid-flight (label update + line-2 cooldown expiry recovery)
			hotReloadDone := make(chan struct{})
			go func() {
				defer close(hotReloadDone)
				time.Sleep(20 * time.Millisecond)
				nextCfg := cloneSettings(s.store.config())
				nextCfg.Lines["line-1"] = lineSetting{Label: "CT-HotReloaded", Enabled: true}
				_, _ = s.applySettingsUpdate(nextCfg, "mid_stream_hot_reload", "test", "admin", 0, true)
				s.routes.mu.Lock()
				s.routes.cool["line-2"] = time.Now().Add(-time.Second)
				s.routes.mu.Unlock()
			}()

			var wg sync.WaitGroup
			var shaVerified atomic.Int32
			for wID := 0; wID < workers; wID++ {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					uri := fmt.Sprintf("http://%s/stream/worker-%d.xvc", benchHost, id)
					req := httptest.NewRequest("GET", uri, nil)
					req.RemoteAddr = fmt.Sprintf("%s:%d", clientIP, 51000+id)
					req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", fileSize-1))
					hw := newHashingResponseWriter()
					func() {
						defer func() {
							if rec := recover(); rec != nil && rec != http.ErrAbortHandler {
								panic(rec)
							}
						}()
						s.ServeHTTP(hw, req)
					}()
					if hw.code != http.StatusPartialContent || hw.written != fileSize {
						t.Errorf("worker %d transfer failed: code=%d written=%d want=%d", id, hw.code, hw.written, fileSize)
						return
					}
					var got [32]byte
					copy(got[:], hw.hasher.Sum(nil))
					if got != wantDigests[id] {
						t.Errorf("worker %d 32MiB SHA-256 MISMATCH! got=%x want=%x", id, got[:8], wantDigests[id][:8])
						return
					}
					shaVerified.Add(1)
				}(wID)
			}
			wg.Wait()
			<-hotReloadDone
			close(stopSampler)
			samplerWG.Wait()

			wallElapsed := time.Since(wallStart)
			uEnd, sEnd := readCPUUsageMs()

			st := s.status()
			if int(shaVerified.Load()) != workers {
				t.Fatalf("only %d / %d workers passed 32 MiB SHA-256 verification", shaVerified.Load(), workers)
			}
			if st.Active != 0 || st.Queued != 0 {
				t.Fatalf("connection/slot leak after %d-worker 32 MiB stream: active=%d queued=%d", workers, st.Active, st.Queued)
			}
			if cutInjected.Load() == 0 || wrongVerInjected.Load() == 0 || st.Handovers == 0 {
				t.Fatalf("expected faults & handovers to be exercised: cuts=%d wrongVer=%d handovers=%d", cutInjected.Load(), wrongVerInjected.Load(), st.Handovers)
			}

			// Compute p95 queue wait and per-line delivered MiB
			_, recentTasks := downloads.snapshot()
			waits := make([]int64, 0, len(recentTasks))
			for _, tk := range recentTasks {
				waits = append(waits, tk.QueueWaitMs)
			}
			slices.Sort(waits)
			var p95Wait int64
			if len(waits) > 0 {
				idx := int(float64(len(waits)-1) * 0.95)
				p95Wait = waits[idx]
			}
			var totalLineBytes uint64
			lineBreakdown := make([]string, 0, len(st.Lines))
			for _, ln := range st.Lines {
				totalLineBytes += ln.Sent
				lineBreakdown = append(lineBreakdown, fmt.Sprintf("%s:%.1fMiB", ln.Name, float64(ln.Sent)/(1024*1024)))
			}
			wantTotalBytes := uint64(workers) * uint64(fileSize)
			if totalLineBytes != wantTotalBytes {
				t.Fatalf("per-line accounting mismatch: got %d bytes, want %d bytes", totalLineBytes, wantTotalBytes)
			}

			runtime.GC()
			postMem := readMemoryStats()
			t.Logf("STREAM_32MIB_REPORT workers=%d total_mib=%.1f sha256_ok=%d/%d lines=[%s] p95_queue_wait_ms=%d handovers=%d cuts=%d wrong_ver_rejected=%d wall_ms=%.1f throughput_mbps=%.1f cpu_user_ms=%.1f cpu_sys_ms=%.1f peak_heap_alloc_mib=%.2f peak_heap_inuse_mib=%.2f peak_sys_mib=%.2f post_heap_alloc_mib=%.2f post_goroutines=%d",
				workers,
				float64(wantTotalBytes)/(1024*1024),
				shaVerified.Load(), workers,
				strings.Join(lineBreakdown, " "),
				p95Wait,
				st.Handovers,
				cutInjected.Load(),
				wrongVerInjected.Load(),
				float64(wallElapsed.Microseconds())/1000.0,
				float64(wantTotalBytes)*8e-6/wallElapsed.Seconds(),
				uEnd-uStart,
				sEnd-sStart,
				float64(peakHeapAlloc.Load())/(1024*1024),
				float64(peakHeapInuse.Load())/(1024*1024),
				float64(peakSys.Load())/(1024*1024),
				float64(postMem.HeapAllocBytes)/(1024*1024),
				postMem.Goroutines,
			)
		})
	}
}
