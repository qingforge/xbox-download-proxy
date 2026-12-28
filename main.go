package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"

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
	h := strings.TrimSuffix(strings.ToLower(r.Host), ":80")
	if r.URL.Scheme != "" && r.URL.Scheme != "http" || r.URL.User != nil || !strings.HasPrefix(r.URL.Path, "/") {
		return ""
	}
	if mapped, ok := hosts[h]; ok {
		// A signed URL or a conditional request remains with its original authority.
		if r.URL.RawQuery != "" || r.Header.Get("If-Range") != "" || r.Header.Get("If-Match") != "" || r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Unmodified-Since") != "" || r.Header.Get("If-Modified-Since") != "" {
			return h
		}
		return mapped
	}
	for _, v := range hosts {
		if h == v {
			return h
		}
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
type server struct {
	routes    *router
	dashboard *dashboard
	open      fetchFunc
	slots     gate
	buffered  gate
	pool      bufferPool
	segments  bufferPool
}

func newServer(routes *router, open fetchFunc) *server {
	s := &server{routes: routes, open: open, slots: gate{capacity: 16, maxWait: 32}, buffered: gate{capacity: 8, maxWait: 16}}
	if dashboardEnabled {
		s.dashboard = newDashboard()
	}
	return s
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
	if ip != clientIP {
		http.Error(w, "denied", 403)
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "GET/HEAD only", 405)
		return
	}
	if s.dashboard != nil && r.ContentLength == 0 && len(r.TransferEncoding) == 0 && s.serveDashboard(w, r) {
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Header.Values("Authorization")) > 0 || len(r.Header.Values("Cookie")) > 0 || len(r.Header.Values("Proxy-Authorization")) > 0 {
		http.Error(w, "public downloads only", 403)
		return
	}
	host := target(r)
	if host == "" {
		http.Error(w, "host denied", 403)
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
	buffered := false
	var buf *[]byte
	defer func() {
		if buf != nil {
			s.pool.put(buf)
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
	rank, refreshing, gen := s.routes.refresh()
	w.Header().Set("Xbox-Download-Proxy-Version", buildVersion)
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
	held := ""
	defer func() {
		if held != "" {
			s.routes.finish(held, 0, 0)
		}
	}()
	for len(tried) < len(names) {
		if r.Context().Err() != nil {
			return
		}
		wan, order, active := s.routes.take(rank, tried)
		if wan == "" {
			break
		}
		held = wan
		tried[wan] = true
		if len(attempts) == 0 {
			w.Header().Set("Xbox-Download-Proxy-Order", strings.Join(order, ","))
			w.Header().Set("Xbox-Download-Proxy-Active", strconv.Itoa(active))
		}
		start := time.Now()
		resp, addr, e := s.open(r.Context(), wan, host, r.Method, r.URL.RequestURI(), r.Header)
		kind := "connect"
		var reader io.Reader
		if e == nil {
			reader = resp.Body
			switch {
			case resp.StatusCode == 304 || resp.StatusCode == 412 || resp.StatusCode == 416:
				if resp.StatusCode == 416 {
					w.Header().Set("Content-Range", resp.Header.Get("Content-Range"))
				}
				resp.Body.Close()
				w.WriteHeader(resp.StatusCode)
				return
			case resp.StatusCode != 206 && resp.StatusCode != 200:
				kind = fmt.Sprintf("http%d", resp.StatusCode)
				e = errors.New("upstream")
				if resp.StatusCode == 403 || resp.StatusCode == 404 {
					status = resp.StatusCode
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
				if buf == nil {
					buf = s.pool.get()
					if buf == nil {
						b := make([]byte, limit)
						buf = &b
					}
				}
				body := (*buf)[:resp.ContentLength]
				_, e = io.ReadFull(reader, body)
				if e != nil {
					e = io.ErrUnexpectedEOF
					kind = "short"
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
			if resp != nil && (kind == "short" || kind == "range" || strings.HasPrefix(kind, "http5")) {
				nodes.note(nodeKey{wan, host, addr}, 0, 0, true)
			}
			if kind == "connect" || kind == "short" || strings.HasPrefix(kind, "http5") {
				s.routes.fail(wan)
			}
			s.routes.finish(held, 0, 0)
			held = ""
			attempts = append(attempts, wan+"-"+kind)
			continue
		}
		stream := r.Method == "GET" && resp.StatusCode == 206 && resp.ContentLength > limit
		if !stream {
			defer resp.Body.Close()
		}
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
			return
		}
		dst := &streamWriter{ResponseWriter: w, rc: http.NewResponseController(w)}
		if s.dashboard != nil {
			dst.sent = s.dashboard.sent[wan]
		}
		defer dst.rc.SetWriteDeadline(time.Time{})
		if stream {
			if s.pump(dst, r, host, resp, addr, rank, tried, &held) != nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
		n, err := io.Copy(dst, reader)
		if err != nil || (resp.ContentLength >= 0 && n != resp.ContentLength) {
			if !dst.failed && r.Context().Err() == nil {
				s.routes.fail(wan)
			}
			panic(http.ErrAbortHandler)
		}
		nodes.note(nodeKey{wan, host, addr}, n, time.Since(start), false)
		s.routes.finish(held, n, time.Since(start))
		held = ""
		log.Printf("Xbox Download Proxy %s %s %d bytes=%d elapsed_ms=%d", host, strings.Join(attempts, ","), resp.StatusCode, n, time.Since(start).Milliseconds())
		return
	}
	w.Header().Set("Xbox-Download-Proxy-Attempts", strings.Join(attempts, ","))
	w.Header().Set("Retry-After", "20")
	http.Error(w, "no usable path", status)
}
func main() {
	if err := configure(); err != nil {
		log.Fatal(err)
	}
	if len(os.Args) == 2 && os.Args[1] == "-check" {
		c, e := net.DialTimeout("tcp4", listener, 2*time.Second)
		if e != nil {
			log.Fatal(e)
		}
		c.Close()
		return
	}
	debug.SetMemoryLimit(86 << 20)
	svc := newServer(newRouter(), fetch)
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
