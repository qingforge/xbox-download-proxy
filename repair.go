package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"

	"time"
)

const block = 1 << 20
const testSize = 309714493

//go:embed blocks.json
var manifest []byte
var hashes map[int64]string

func init() {
	if json.Unmarshal(manifest, &hashes) != nil || len(hashes) != 296 {
		panic("invalid test reference")
	}
}
func matches(offset int64, b []byte) bool {
	return fmt.Sprintf("%x", sha256.Sum256(b)) == hashes[offset]
}
func identity(r *http.Response) bool {
	v := r.Header.Values("Content-Encoding")
	return len(v) == 0 || len(v) == 1 && v[0] == "identity"
}

var strongTag = regexp.MustCompile(`^"[!#-~]*"$`)

type version struct {
	start, end, total int64
	tag               string
	pinned            bool
}

func identify(res *http.Response, host, path string) version {
	m := responseRE.FindStringSubmatch(res.Header.Get("Content-Range"))
	if len(m) != 4 {
		return version{}
	}
	num := func(s string) int64 { x, _ := strconv.ParseInt(s, 10, 64); return x }
	v := version{start: num(m[1]), end: num(m[2]) + 1, total: num(m[3])}
	v.pinned = host == benchHost && path == testPath && v.total == testSize && v.start%block == 0 && (v.end%block == 0 || v.end == testSize)
	if !v.pinned && len(res.Header.Values("ETag")) == 1 && strongTag.MatchString(res.Header.Get("ETag")) {
		v.tag = res.Header.Get("ETag")
	}
	return v
}
func (v version) accept(res *http.Response, rg string) bool {
	if !identity(res) || !validPartial(res, rg) {
		return false
	}
	next := identify(res, "", "")
	return next.total == v.total && next.end == v.end && (v.pinned || v.tag != "" && next.tag == v.tag)
}

type window struct {
	bytes     int64
	read      time.Duration
	threshold float64
}

func (a *window) slow(n int64, d time.Duration) bool {
	a.bytes += n
	a.read += d
	if a.bytes < 2*block && a.read < 1300*time.Millisecond {
		return false
	}
	bad := a.read > 600*time.Millisecond && float64(a.bytes)*8e-6 < max(18.0, a.threshold)*a.read.Seconds()
	*a = window{threshold: a.threshold}
	return bad
}

var handovers = make(chan struct{}, 2)

// A slow leg remains usable until the alternative proves its identity.
// Hard failures may consume the remaining untried WANs.
func (s *server) pump(dst *streamWriter, r *http.Request, host string, res *http.Response, ip netip.Addr, rank ranking, tried map[string]bool, held *string) error {
	v := identify(res, host, r.URL.RequestURI())
	off := v.start
	storage := s.segments.get()
	if storage == nil {
		b := make([]byte, block)
		storage = &b
	}
	defer s.segments.put(storage)
	buf := *storage
	defer func() { res.Body.Close() }()
	var watch window
	for _, rate := range rank.Rates {
		watch.threshold = max(watch.threshold, min(27.0, rate*0.42))
	}
	var readTime time.Duration
	begin := off
	slowUsed := false
	finish := func(reason string) {
		n := off - begin
		if r.Context().Err() == nil {
			nodes.note(nodeKey{*held, host, ip}, n, readTime, reason != "done")
		}
		s.routes.finish(*held, n, readTime)
		*held = ""
	}
	for off < v.end {
		if err := r.Context().Err(); err != nil {
			return err
		}
		b := buf[:min(int64(block), v.end-off)]
		now := time.Now()
		// Bound trickle reads even when no single TCP read hits its idle timeout.
		body := res.Body
		timer := time.AfterFunc(5*time.Second, func() { body.Close() })
		_, e := io.ReadFull(body, b)
		timer.Stop()
		dt := time.Since(now)
		readTime += dt
		reason := "short"
		if e == nil && v.pinned && !matches(off, b) {
			reason = "hash"
			e = fmt.Errorf("bad test block")
		}
		if e == nil {
			if _, err := dst.Write(b); err != nil {
				return err
			}
			off += int64(len(b))
			if off == v.end {
				finish("done")
				return nil
			}
			if len(names) == 1 || !watch.slow(int64(len(b)), dt) || slowUsed || v.end-off < 2*block {
				continue
			}
			reason = "slow"
			slowUsed = true
		}
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		if !v.pinned && v.tag == "" {
			if e == nil {
				continue
			}
			finish(reason)
			return e
		}
		if e == nil {
			select {
			case handovers <- struct{}{}:
			default:
				slowUsed = false
				continue
			}
		} else {
			res.Body.Close()
		}
		moved := false
		for len(tried) < len(names) && r.Context().Err() == nil {
			wan, _, _ := s.routes.reserve(rank, tried, true)
			if wan == "" {
				break
			}
			tried[wan] = true
			rg := fmt.Sprintf("bytes=%d-%d", off, v.end-1)
			h := r.Header.Clone()
			h.Set("Range", rg)
			if v.tag != "" {
				h.Set("If-Match", v.tag)
			}
			alt, addr, err := s.open(r.Context(), wan, host, "GET", r.URL.RequestURI(), h)
			if err != nil || alt == nil || !v.accept(alt, rg) {
				if alt != nil {
					alt.Body.Close()
				}
				s.routes.finish(wan, 0, 0)
				if e == nil {
					break
				}
				continue
			}
			res.Body.Close()
			finish(reason)
			*held = wan
			if s.dashboard != nil {
				dst.sent = s.dashboard.sent[wan]
				s.dashboard.handovers.Add(1)
			}
			begin = off
			res = alt
			ip = addr
			watch = window{threshold: watch.threshold}
			readTime = 0
			moved = true
			break
		}
		if e == nil {
			<-handovers
		} else if !moved {
			finish(reason)
			return e
		}
	}
	return nil
}
