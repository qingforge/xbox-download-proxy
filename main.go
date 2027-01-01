package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/qingforge/xbox-download-proxy/internal/rosconsole"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var buildVersion = "dev"

const limit = 8 << 20

var hosts = map[string]string{
	"assets1.xboxlive.com": "assets1.xboxlive.cn", "assets2.xboxlive.com": "assets2.xboxlive.cn",
	"xvcf1.xboxlive.com": "assets1.xboxlive.cn", "xvcf2.xboxlive.com": "assets2.xboxlive.cn",
	"d1.xboxlive.com": "d1.xboxlive.cn", "d2.xboxlive.com": "d2.xboxlive.cn",
	"dlassets.xboxlive.com": "dlassets.xboxlive.cn", "dlassets2.xboxlive.com": "dlassets2.xboxlive.cn",
}

func target(r *http.Request) string {
	if r == nil || r.URL == nil || (r.URL.Scheme != "" && r.URL.Scheme != "http") || r.URL.User != nil || !strings.HasPrefix(r.URL.Path, "/") {
		return ""
	}
	dec := evaluateRequestPolicy(configFrom(r.Context()), r.Method, r.Host, r.URL.RequestURI(), r.Header, time.Now())
	if dec.Allowed && dec.Action == "proxy" {
		return dec.TargetHost
	}
	return ""
}

var rangeRE = regexp.MustCompile(`^bytes=([0-9]*)-([0-9]*)$`)
var responseRE = regexp.MustCompile(`^bytes ([0-9]+)-([0-9]+)/([0-9]+)$`)

func validPartial(resp *http.Response, rg string) bool {
	req := rangeRE.FindStringSubmatch(rg)
	m := responseRE.FindStringSubmatch(resp.Header.Get("Content-Range"))
	if resp.StatusCode != 206 || req == nil || m == nil || len(resp.Header.Values("Content-Range")) != 1 {
		return false
	}
	num := func(s string) int64 {
		v, e := strconv.ParseInt(s, 10, 64)
		if e != nil {
			return -1
		}
		return v
	}
	a, b, total := num(m[1]), num(m[2]), num(m[3])
	if a < 0 || a > b || b >= total || resp.ContentLength != b-a+1 {
		return false
	}
	if req[1] == "" {
		n := num(req[2])
		return n > 0 && a == max(int64(0), total-n) && b == total-1
	}
	return a == num(req[1]) && ((req[2] == "" && b == total-1) || (req[2] != "" && b == min(num(req[2]), total-1)))
}

type fetchFunc func(context.Context, string, string, string, string, http.Header) (*http.Response, netip.Addr, error)
type lookupFunc func(context.Context, string, string) []netip.Addr
type dialFunc func(context.Context, string, string, string, string, http.Header, netip.Addr) (*http.Response, netip.Addr, error)

type server struct {
	nativeConsole   *rosconsole.Native
	tlsOnly         bool
	picker          *dnsPicker
	hub             speedHub
	ros             routerOSBridge
	dnsBridge       *dnsBridge
	store           *configStore
	routes          *router
	dashboard       *dashboard
	open            fetchFunc
	lookup          lookupFunc
	dial            dialFunc
	slots           gate
	buffered        gate
	pool            bufferPool
	segments        bufferPool
	handoverCount   atomic.Uint64
	deliveredBytes  atomic.Uint64
	probeBytes      atomic.Uint64
	retryBytes      atomic.Uint64
	manualProbe     atomic.Bool
	probeMu         sync.Mutex
	activeProbeID   uint64
	nodeProbeCancel context.CancelFunc
}

func newServer(routes *router, open fetchFunc) *server {
	if routes == nil {
		routes = newRouter()
	}
	if routes.store == nil {
		routes.store = newConfigStore()
	}
	s := &server{
		dnsBridge: newDNSBridge(),
		store:     routes.store,
		routes:    routes,
		open:      open,
		lookup:    resolve,
		dial:      dialHTTP,
		slots:     gate{capacity: 16, maxWait: 32},
		buffered:  gate{capacity: 8, maxWait: 16},
		pool:      bufferPool{maxSpare: 4},
		segments:  bufferPool{maxSpare: 8},
	}
	if dashboardEnabled {
		s.dashboard = newDashboardWithStore(s.store)
		routes.dashboard = s.dashboard
	}
	return s
}

// bootstrapState restores persisted configuration, resizes download gates, and
// starts any persisted DNS sandbox listener so container restarts restore full state.
func (s *server) bootstrapState(statePath string) error {
	st := s.activeStore()
	if st == nil {
		st = newConfigStore()
		s.store = st
	}
	if err := st.load(statePath); err != nil {
		return err
	}
	// The process starts with empty score tables at epoch 1. Align them with
	// the restored snapshot before accepting DNS, probe or download samples.
	nodes.resetEpoch(st.epoch())
	if statePath != "" {
		s.hub.restore(statePath)
	}
	c := st.config()
	if c != nil {
		s.slots.resize(c.Parallel, c.Queue)
	}
	return nil
}

func (s *server) serveHealthz(w http.ResponseWriter, r *http.Request) {
	st := s.activeStore()
	ver := uint64(1)
	epoch := uint64(1)
	if st != nil {
		if snap := st.snapshot(); snap != nil {
			ver = snap.Version
			epoch = snap.PolicyEpoch
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"reason":        "ok",
		"version":       buildVersion,
		"configVersion": ver,
		"policyEpoch":   epoch,
	})
}

func runHealthCheck(listenAddr string) error {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + listenAddr + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("healthcheck failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (s *server) resolveCandidates(ctx context.Context, wan, host string) []netip.Addr {
	if s.lookup != nil {
		return s.lookup(ctx, wan, host)
	}
	return []netip.Addr{netip.MustParseAddr("192.0.2.4")}
}

func (s *server) dialCandidate(ctx context.Context, wan, host, method, uri string, headers http.Header, ip netip.Addr, totalCandidates int) (*http.Response, netip.Addr, error) {
	s.routes.recordAttempt(wan)
	ensureCandidates := func(res *http.Response) {
		if res != nil {
			if res.Header == nil {
				res.Header = http.Header{}
			}
			if res.Header.Get("Xbox-Download-Proxy-Candidates") == "" {
				res.Header.Set("Xbox-Download-Proxy-Candidates", strconv.Itoa(totalCandidates))
			}
		}
	}
	if s.dial != nil && (s.open == nil || s.lookup != nil) {
		res, addr, err := s.dial(ctx, wan, host, method, uri, headers, ip)
		ensureCandidates(res)
		return res, addr, err
	}
	if s.open != nil {
		res, addr, err := s.open(withCandidateIP(ctx, ip), wan, host, method, uri, headers)
		if !addr.IsValid() && ip.IsValid() {
			addr = ip
		}
		ensureCandidates(res)
		return res, addr, err
	}
	return nil, ip, errors.New("no dialer configured")
}

func small(rg string) bool {
	m := rangeRE.FindStringSubmatch(rg)
	if m == nil || m[2] == "" {
		return false
	}
	hi, e := strconv.ParseInt(m[2], 10, 64)
	if e != nil {
		return false
	}
	if m[1] == "" {
		return hi <= limit
	}
	lo, e := strconv.ParseInt(m[1], 10, 64)
	return e == nil && hi >= lo && hi-lo < limit
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	listenIP, _, _ := net.SplitHostPort(listener)
	if !r.URL.IsAbs() && r.URL.Path == "/healthz" && (ip == clientIP || ip == "127.0.0.1" || (listenIP != "" && ip == listenIP)) {
		s.serveHealthz(w, r)
		return
	}
	if !r.URL.IsAbs() && strings.HasPrefix(r.URL.Path, "/routeros/") {
		if s.nativeConsole == nil {
			http.NotFound(w, r)
			return
		}
		s.nativeConsole.Serve(w, r, ip == clientIP && s.resolveRole(r) == "admin")
		return
	}
	if !r.URL.IsAbs() && r.URL.Path == dnsAgentURL {
		s.dnsAgent(w, r, ip)
		return
	}
	if s.isRouterOSAgentRequest(r) {
		s.serveRouterOSAgent(w, r, ip)
		return
	}
	if ip != clientIP {
		http.Error(w, "denied", 403)
		return
	}
	if s.tlsOnly && r.TLS == nil && !r.URL.IsAbs() && (strings.HasPrefix(r.URL.Path, "/dashboard") || strings.HasPrefix(r.URL.Path, "/api/")) {
		http.Error(w, "HTTPS management required", http.StatusForbidden)
		return
	}
	if s.dashboard != nil && s.serveDashboard(w, r) {
		return
	}
	if r.TLS != nil || s.picker.benchmarkOnly() {
		http.NotFound(w, r)
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "GET/HEAD only", 405)
		return
	}
	st := s.activeStore()
	if s.dashboard != nil {
		r = r.WithContext(s.dashboard.tracing(r.Context(), "download"))
	} else if st != nil {
		r = r.WithContext(st.withContext(r.Context()))
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Header.Values("Authorization")) > 0 || len(r.Header.Values("Cookie")) > 0 || len(r.Header.Values("Proxy-Authorization")) > 0 {
		http.Error(w, "public downloads only", 403)
		return
	}
	if r.URL.Scheme != "" && r.URL.Scheme != "http" || r.URL.User != nil || !strings.HasPrefix(r.URL.Path, "/") {
		http.Error(w, "host denied", 403)
		return
	}
	cfg := configFrom(r.Context())
	check, _ := r.Context().Value(replayContextKey{}).(*domainReplay)
	dec := evaluateDownloadPolicy(cfg, r.Method, r.Host, r.URL.RequestURI(), r.Header, time.Now(), check != nil)
	switch dec.Action {
	case "deny":
		http.Error(w, dec.Reason, dec.StatusCode)
		return
	case "observe", "direct":
		w.Header().Set("Xbox-Download-Proxy-Action", dec.Action)
		w.Header().Set("Xbox-Download-Proxy-Reason", dec.Reason)
		if dec.BypassHint != "" {
			w.Header().Set("Xbox-Download-Proxy-Bypass-Hint", dec.BypassHint)
		}
		http.Error(w, fmt.Sprintf("platform policy is %s (%s); configure client direct bypass for %s", dec.Action, dec.Reason, dec.OrigHost), dec.StatusCode)
		return
	case "redirect":
		w.Header().Set("Xbox-Download-Proxy-Action", "redirect")
		w.Header().Set("Location", dec.RedirectURL)
		w.WriteHeader(http.StatusFound)
		return
	}
	host := dec.TargetHost
	if host == "" {
		http.Error(w, "host denied", 403)
		return
	}
	if cfg != nil && cfg.Paused {
		http.Error(w, "downloads paused", 503)
		return
	}
	rg := r.Header.Get("Range")
	if len(r.Header.Values("Range")) > 1 || rg != "" && (!rangeRE.MatchString(rg) || rg == "bytes=-") {
		http.Error(w, "one byte range required", 416)
		return
	}
	for key := range r.Header {
		if strings.HasPrefix(strings.ToLower(key), "xbox-download-proxy-") {
			http.Error(w, "reserved header", 400)
			return
		}
	}
	if mem := readMemoryStats(); mem.Warning {
		s.pool.purge()
		s.segments.purge()
	}
	begin := time.Now()
	qctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	busy := func() { w.Header().Set("Retry-After", "2"); http.Error(w, "busy", 503) }
	admitted, queued := s.slots.enter(qctx)
	if !admitted {
		busy()
		return
	}
	defer s.slots.leave()

	origHost := dec.OrigHost
	taskID := downloads.begin(origHost, host, r.URL.RequestURI(), rg)
	taskDone := false
	defer func() {
		if !taskDone {
			downloads.finish(taskID, "failed", "", "", 503, 0, 0, 0, nil, 0, false, "unverified")
		}
	}()
	buffered := false
	var buf8M *[]byte
	var buf1M *[]byte
	defer func() {
		if buf8M != nil {
			s.pool.put(buf8M)
		}
		if buf1M != nil {
			s.segments.put(buf1M)
		}
		if buffered {
			s.buffered.leave()
		}
	}()
	if r.Method == "GET" && small(rg) {
		var waited bool
		buffered, waited = s.buffered.enter(qctx)
		if !buffered {
			busy()
			return
		}
		queued = queued || waited
	}
	if r.Context().Err() != nil {
		return
	}
	wait := time.Since(begin)
	epoch := epochFrom(r.Context(), st.epoch())
	cfgVersion := uint64(1)
	if snap := snapshotFrom(r.Context()); snap != nil {
		cfgVersion = snap.Version
	}

	var selection trialState
	var usingTrial bool
	if check != nil {
		target := check.result
		uri, _ := probeTarget(host)
		_, mapped := findBestDNSRule(cfg.DNSRules, host)
		if uri == "" || host != r.Host || host != target.Host || r.Method != "GET" || r.URL.RequestURI() != uri || rg != "bytes=0-1048575" || epoch != check.epoch || check.expires <= time.Now().UnixMilli() || mapped || !cfg.enabled(target.WAN) || (dec.StrictLine && dec.PreferredLine != target.WAN) {
			http.Error(w, "verification policy changed", 409)
			return
		}
		dec.PreferredLine = target.WAN
		dec.StrictLine = true
	} else {
		selection, usingTrial = s.claimTrial(r, host, epoch, dec.PreferredLine, dec.StrictLine)
	}
	var observed hitResult
	if usingTrial {
		defer func() { s.hub.finishHit(selection.ID, observed) }()
		dec.PreferredLine = selection.Winner.WAN
	} else if r.Context().Value(verificationID{}) != nil {
		http.Error(w, "selection expired", 409)
		return
	}
	rank, refreshing, gen := s.routes.refresh()
	w.Header().Set("Xbox-Download-Proxy-Version", buildVersion)
	w.Header().Set("Xbox-Download-Proxy-Config-Version", strconv.FormatUint(cfgVersion, 10))
	w.Header().Set("Xbox-Download-Proxy-Policy-Epoch", strconv.FormatUint(epoch, 10))
	w.Header().Set("Xbox-Download-Proxy-Queued", strconv.FormatBool(queued))
	w.Header().Set("Xbox-Download-Proxy-Wait-Microseconds", strconv.FormatInt(wait.Microseconds(), 10))
	w.Header().Set("Xbox-Download-Proxy-Refresh", strconv.FormatBool(refreshing))
	w.Header().Set("Xbox-Download-Proxy-Generation", strconv.FormatUint(gen, 10))
	w.Header().Set("Xbox-Download-Proxy-Base", strings.Join(rank.Order, ","))
	w.Header().Set("Cache-Control", "no-store")

	if len(names) > 1 {
		rates := make([]string, len(names))
		for i, name := range names {
			rates[i] = fmt.Sprintf("%s=%.2f", name, rank.Rates[name])
		}
		w.Header().Set("Xbox-Download-Proxy-Rate", strings.Join(rates, ","))
	}
	attempts := []string{}
	status := 503
	tried := map[string]bool{}
	triedNodes := map[nodeKey]bool{}
	held := ""
	defer func() {
		if held != "" {
			s.routes.finish(held, 0, 0)
		}
	}()
	maxDials := max(4, len(names)*maxNodesPerLine)
	totalDials := 0
	for len(tried) < len(names) && totalDials < maxDials {
		if r.Context().Err() != nil {
			return
		}
		wan, order, active, trial := s.routes.reserveWithPolicy(r.Context(), rank, host, dec.PreferredLine, dec.StrictLine, tried, false)
		if wan == "" {
			break
		}
		held = wan
		if trial != nil {
			defer s.routes.abandonTrial(trial)
		}
		tried[wan] = true
		if len(attempts) == 0 {
			w.Header().Set("Xbox-Download-Proxy-Order", strings.Join(order, ","))
			w.Header().Set("Xbox-Download-Proxy-Active", strconv.Itoa(active))
		}
		var cands []netip.Addr
		if check != nil {
			if wan != check.result.WAN || check.expires <= time.Now().UnixMilli() {
				break
			}
			cands = []netip.Addr{netip.MustParseAddr(check.result.IP)}
		} else {
			cands = s.resolveCandidates(r.Context(), wan, host)
		}
		var override *benchmarkChoice
		if usingTrial && wan == selection.Winner.WAN {
			override = &benchmarkChoice{netip.MustParseAddr(selection.Winner.IP), time.UnixMilli(selection.Expires), epoch}
		}
		var replayIP netip.Addr
		ranked := 0
		if check == nil {
			cands, replayIP = s.routes.replayCandidates(r, epoch, wan, host, cands, override)
			if !usingTrial {
				cands, ranked = s.streamCandidates(r, epoch, wan, host, cands)
			}
		}
		if len(cands) == 0 {
			if r.Context().Err() != nil {
				return
			}
			s.routes.recordDomainFault(epoch, wan, host, "dns")
			s.routes.finish(held, 0, 0)
			held = ""
			attempts = append(attempts, wan+"-dns")
			continue
		}
		limitNodes := min(len(cands), maxNodesPerLine)
		var lineSuccess bool
		var lastLineErrKind string
		var sawShort bool
		var exemptFault bool
		for nIdx := 0; nIdx < limitNodes && totalDials < maxDials; nIdx++ {
			if r.Context().Err() != nil {
				return
			}
			candIP := cands[nIdx]
			replay := usingTrial || replayIP.IsValid() && candIP == replayIP
			triedNodes[nodeKey{wan: wan, host: host, ip: candIP}] = true
			totalDials++
			start := time.Now()
			resp, addr, e := s.dialCandidate(r.Context(), wan, host, r.Method, r.URL.RequestURI(), r.Header, candIP, len(cands))
			ttfb := time.Since(start)
			kind := "connect"
			if e != nil && e.Error() == "binding" {
				kind = "binding"
			}
			var reader io.Reader
			if e == nil {
				reader = resp.Body
				switch {
				case nIdx < ranked && (addr != candIP || !validPartial(resp, rg) || !identify(resp, host, testPath).pinned || !identity(resp)):
					kind = "range"
					e = errors.New("invalid ranked stream")
				case check != nil && (addr != candIP || resp.StatusCode != 206 || resp.ContentLength != block || !validPartial(resp, rg) || !identity(resp)):
					kind = "invalid_range"
					if resp.StatusCode != 206 {
						kind = "http_status"
					}
					check.hit.Status = resp.StatusCode
					e = errors.New("invalid domain replay")
				case replay && (addr != candIP || !validPartial(resp, rg) || !identify(resp, host, testPath).pinned):
					kind = "range"
					e = errors.New("invalid benchmark replay")
				case resp.StatusCode == 304 || resp.StatusCode == 412 || resp.StatusCode == 416:
					if resp.StatusCode == 416 {
						w.Header().Set("Content-Range", resp.Header.Get("Content-Range"))
					}
					resp.Body.Close()
					s.routes.recordSuccess(epoch, wan, host, ttfb, trial)
					downloads.setTTFB(taskID, ttfb)
					attempts = append(attempts, fmt.Sprintf("%s-http%d", wan, resp.StatusCode))
					w.Header().Set("Xbox-Download-Proxy-Attempts", strings.Join(attempts, ","))
					w.Header().Set("Xbox-Download-Proxy-Connection", wan)
					w.Header().Set("Xbox-Download-Proxy-Server", addr.String())
					w.Header().Set("Xbox-Download-Proxy-Host", host)
					w.WriteHeader(resp.StatusCode)
					taskDone = true
					downloads.finish(taskID, "completed", wan, addr.String(), resp.StatusCode, 0, 0, ttfb, attempts, 0, false, "http_status")
					return
				case resp.StatusCode != 206 && resp.StatusCode != 200:
					kind = fmt.Sprintf("http%d", resp.StatusCode)
					e = errors.New("upstream")
					if resp.StatusCode == 403 || resp.StatusCode == 404 {
						status = resp.StatusCode
						exemptFault = true
					}
				case !identity(resp):
					kind = "encoding"
					e = errors.New("encoding")
				case resp.StatusCode == 206 && !validPartial(resp, rg) || resp.StatusCode == 200 && rg != "" && r.Header.Get("If-Range") == "":
					kind = "range"
					e = errors.New("bad range")
				case r.Method == "GET" && resp.ContentLength >= 0 && resp.ContentLength <= limit:
					if !buffered {
						var extra bool
						started := time.Now()
						buffered, extra = s.buffered.enter(qctx)
						if extra {
							wait += time.Since(started)
							w.Header().Set("Xbox-Download-Proxy-Queued", "true")
							w.Header().Set("Xbox-Download-Proxy-Wait-Microseconds", strconv.FormatInt(wait.Microseconds(), 10))
						}
						if !buffered {
							resp.Body.Close()
							busy()
							return
						}
					}
					var body []byte
					switch {
					case resp.ContentLength <= smallExactLimit:
						body = make([]byte, resp.ContentLength)
					case resp.ContentLength <= block:
						if buf1M == nil {
							buf1M = s.segments.get()
							if buf1M == nil {
								b := make([]byte, block)
								buf1M = &b
							}
						}
						body = (*buf1M)[:resp.ContentLength]
					default:
						if buf8M == nil {
							buf8M = s.pool.get()
							if buf8M == nil {
								b := make([]byte, limit)
								buf8M = &b
							}
						}
						body = (*buf8M)[:resp.ContentLength]
					}
					nRead, readErr := io.ReadFull(reader, body)
					if readErr != nil {
						s.retryBytes.Add(uint64(max(0, nRead)))
						e = io.ErrUnexpectedEOF
						kind = "short"
						sawShort = true
					} else if check != nil && sha256.Sum256(body) != check.result.digest {
						s.retryBytes.Add(uint64(nRead))
						kind = "content_changed"
						e = errors.New("domain block changed")
					} else if replay && !matches(0, body) {
						s.retryBytes.Add(uint64(nRead))
						kind = "hash"
						e = errors.New("benchmark replay checksum mismatch")
					}
					reader = bytes.NewReader(body)
				}
			}
			if e != nil {
				if resp != nil {
					resp.Body.Close()
				}
				if r.Context().Err() != nil {
					return
				}
				attempts = append(attempts, wan+"-"+kind)
				lastLineErrKind = kind
				if nIdx < ranked {
					s.demoteStreamNode(epoch, wan, host, candIP, kind)
				}
				if check != nil {
					check.hit.Failure = kind
					check.hit.Line = wan
					check.hit.IP = candIP.String()
					http.Error(w, "domain verification failed", 502)
					return
				}
				if exemptFault {
					// 403/404 from upstream object is not a node or WAN health fault.
					break
				}
				s.routes.recordNodeFault(epoch, wan, host, addr, time.Since(start))
				if kind == "binding" {
					// Source IP binding failure affects the whole line; skip remaining nodes on this line.
					break
				}
				continue
			}

			// Candidate node succeeded!
			if nIdx < ranked {
				w.Header().Set("Xbox-Download-Proxy-Benchmark-Reuse", "ranked-stream")
			}
			if replay && candIP == replayIP {
				w.Header().Set("Xbox-Download-Proxy-Benchmark-Reuse", "verified")
			}
			lineSuccess = true
			s.routes.recordSuccess(epoch, wan, host, ttfb, trial)
			stream := r.Method == "GET" && resp.StatusCode == 206 && resp.ContentLength > limit
			if !stream {
				defer resp.Body.Close()
			}
			verInfo := identify(resp, host, r.URL.RequestURI())
			integrityMode := "content_length"
			if check != nil && !check.result.VerifiedSHA256 {
				integrityMode = "sample_sha256"
			} else if verInfo.pinned {
				integrityMode = "sha256_manifest"
			} else if verInfo.tag != "" {
				integrityMode = "strong_etag"
			} else if resp.ContentLength < 0 {
				integrityMode = "unverified"
			}
			totalObjSize := resp.ContentLength
			if verInfo.total > 0 {
				totalObjSize = verInfo.total
			}
			downloads.activate(taskID, wan, addr.String(), queued, wait, totalObjSize, integrityMode)
			downloads.setTTFB(taskID, ttfb)
			w.Header().Set("Xbox-Download-Proxy-Candidates", resp.Header.Get("Xbox-Download-Proxy-Candidates"))
			attempts = append(attempts, wan+"-ok")
			w.Header().Set("Xbox-Download-Proxy-Attempts", strings.Join(attempts, ","))
			w.Header().Set("Xbox-Download-Proxy-Connection", wan)
			w.Header().Set("Xbox-Download-Proxy-Server", addr.String())
			w.Header().Set("Xbox-Download-Proxy-Host", host)
			for _, k := range []string{"Content-Length", "Content-Range", "Content-Type", "ETag", "Last-Modified", "Accept-Ranges", "Content-Disposition"} {
				if x := resp.Header.Get(k); x != "" {
					w.Header().Set(k, x)
				}
			}
			w.WriteHeader(resp.StatusCode)
			if r.Method == "HEAD" {
				taskDone = true
				downloads.finish(taskID, "completed", wan, addr.String(), resp.StatusCode, 0, totalObjSize, time.Since(start), attempts, 0, false, integrityMode)
				return
			}
			dst := &streamWriter{ResponseWriter: w, rc: http.NewResponseController(w)}
			if s.dashboard != nil {
				dst.sent = s.dashboard.sent[wan]
			}
			defer dst.rc.SetWriteDeadline(time.Time{})
			if stream {
				var pstats pumpStats
				if s.pump(dst, r, host, dec.PreferredLine, dec.StrictLine, resp, addr, rank, tried, triedNodes, &held, &pstats) != nil {
					s.deliveredBytes.Add(uint64(max(int64(0), pstats.Delivered)))
					taskDone = true
					downloads.finish(taskID, "failed", pstats.FinalWAN, pstats.FinalNode, resp.StatusCode, pstats.Delivered, totalObjSize, time.Since(begin), attempts, pstats.Handovers, pstats.Slow, integrityMode, time.Since(start))
					panic(http.ErrAbortHandler)
				}
				s.deliveredBytes.Add(uint64(max(int64(0), pstats.Delivered)))
				taskDone = true
				downloads.finish(taskID, "completed", pstats.FinalWAN, pstats.FinalNode, resp.StatusCode, resp.ContentLength, totalObjSize, time.Since(begin), attempts, pstats.Handovers, pstats.Slow, integrityMode, time.Since(start))
				platformMetrics.record(dec.PlatformID, resp.ContentLength, len(attempts) > 1 || pstats.Handovers > 0)
				return
			}
			n, err := io.Copy(dst, reader)
			if err != nil || (resp.ContentLength >= 0 && n != resp.ContentLength) {
				s.retryBytes.Add(uint64(max(int64(0), n)))
				if !dst.failed && r.Context().Err() == nil {
					s.routes.recordNodeFault(epoch, wan, host, addr, time.Since(start))
				}
				taskDone = true
				downloads.finish(taskID, "failed", wan, addr.String(), resp.StatusCode, n, totalObjSize, time.Since(begin), attempts, 0, false, integrityMode, time.Since(start))
				panic(http.ErrAbortHandler)
			}
			s.deliveredBytes.Add(uint64(max(int64(0), n)))
			end := time.Now()
			overall, transfer := end.Sub(begin), end.Sub(start)
			if usingTrial || check != nil {
				observed = hitResult{Line: wan, IP: addr.String(), Verified: n == block && resp.StatusCode == 206, Status: resp.StatusCode, Mbps: downloadRate(n, overall), TransferMbps: downloadRate(n, transfer), ElapsedMs: overall.Milliseconds(), SetupMs: start.Sub(begin).Milliseconds()}
				if check != nil {
					check.hit = observed
				}
			}
			nodes.noteEpoch(epoch, nodeKey{wan, host, addr}, n, time.Since(start), ttfb, false)
			s.routes.finish(held, n, time.Since(start))
			held = ""
			taskDone = true
			downloads.finish(taskID, "completed", wan, addr.String(), resp.StatusCode, n, totalObjSize, overall, attempts, 0, false, integrityMode, transfer)
			platformMetrics.record(dec.PlatformID, n, len(attempts) > 1)
			log.Printf("Xbox Download Proxy %s %s %d bytes=%d elapsed_ms=%d", host, strings.Join(attempts, ","), resp.StatusCode, n, time.Since(start).Milliseconds())
			return
		}
		if !lineSuccess {
			// A short body proves that at least one node was reachable.
			// A later connection error on a different node must not override it.
			if !exemptFault && lastLineErrKind != "" && (!sawShort || lastLineErrKind == "binding") {
				s.routes.recordDomainFault(epoch, wan, host, lastLineErrKind)
			} else if trial != nil {
				s.routes.abandonTrial(trial)
			}
			s.routes.finish(held, 0, 0)
			held = ""
		}
	}
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Xbox-Download-Proxy-Attempts", strings.Join(attempts, ","))
	taskDone = true
	downloads.finish(taskID, "failed", "", "", status, 0, 0, time.Since(begin), attempts, 0, false, "unverified")
	if status == 503 {
		w.Header().Set("Retry-After", "20")
	}
	http.Error(w, "no usable path", status)
}

func main() {
	if err := configure(); err != nil {
		log.Fatal(err)
	}
	if len(os.Args) == 2 && os.Args[1] == "-check" {
		if e := runHealthCheck(listener); e != nil {
			log.Fatal(e)
		}
		return
	}
	debug.SetMemoryLimit(86 << 20)
	svc := newServer(newRouter(), fetch)
	stateFile := strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_STATE"))
	if stateFile != "" {
		if info, err := os.Stat(stateFile); err == nil && info.IsDir() {
			stateFile = filepath.Join(stateFile, "settings.json")
		}
	}
	if stateFile == "" && os.Getenv("XBOX_DOWNLOAD_PROXY_PERSIST") == "1" {
		stateFile = "/state/settings.json"
	}
	if stateFile != "" {
		if err := svc.bootstrapState(stateFile); err != nil {
			log.Fatal(err)
		}
	}
	if err := svc.startPicker(context.Background(), stateFile); err != nil {
		log.Fatal(err)
	}
	if err := svc.startManagement(stateFile); err != nil {
		log.Fatal(err)
	}
	if err := svc.startCatalog(context.Background()); err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: listener, Handler: svc, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 16384}
	// Bound TCP queues as well as heap allocations inside the RouterOS cgroup.
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if tcp, ok := c.(*net.TCPConn); ok {
			if tcp.SetWriteBuffer(192<<10) != nil || tcp.SetReadBuffer(32<<10) != nil {
				tcp.Close()
			}
		}
		return ctx
	}
	log.Println("Xbox Download Proxy", buildVersion, "ready", listener, names)
	log.Fatal(srv.ListenAndServe())
}
