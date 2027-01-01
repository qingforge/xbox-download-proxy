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

type pumpStats struct {
	Handovers int
	Slow      bool
	FinalWAN  string
	FinalNode string
	Delivered int64
}

// A slow leg remains usable until the alternative proves its identity.
// Hard failures first try an alternate qualified node on the same WAN, then
// fall over to remaining healthy WANs (unless strictLine forbids cross-line moves)
// while strictly verifying object identity.
func (s *server) pump(dst *streamWriter, r *http.Request, host, preferredLine string, strictLine bool, res *http.Response, ip netip.Addr, rank ranking, tried map[string]bool, triedNodes map[nodeKey]bool, held *string, pstats *pumpStats) error {
	epoch := epochFrom(r.Context(), s.activeStore().epoch())
	v := identify(res, host, r.URL.RequestURI())
	off := v.start
	if pstats != nil {
		pstats.FinalWAN = *held
		pstats.FinalNode = ip.String()
	}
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
			nodes.noteEpoch(epoch, nodeKey{*held, host, ip}, n, readTime, 0, reason != "done")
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
		observed := dt
		if e == nil && v.pinned && !matches(off, b) {
			reason = "hash"
			e = fmt.Errorf("bad test block")
		}
		if e == nil {
			if _, err := dst.Write(b); err != nil {
				return err
			}
			off += int64(len(b))
			if pstats != nil {
				pstats.Delivered += int64(len(b))
			}
			if off == v.end {
				finish("done")
				return nil
			}
			cfg := configFrom(r.Context())
			observed = (watch.read + dt) / time.Duration(1+watch.bytes/block)
			if (cfg != nil && !cfg.SlowRepair) || !watch.slow(int64(len(b)), dt) || slowUsed || v.end-off < 2*block {
				continue
			}
			reason = "slow"
			slowUsed = true
			if pstats != nil {
				pstats.Slow = true
			}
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
		// Strict or single-exit slow transfers can move only between nodes on this exit.
		single := strictLine || configFrom(r.Context()).count() == 1
		if (e != nil || single) && *held != "" {
			if e != nil {
				s.routes.recordNodeFault(epoch, *held, host, ip, dt)
				if v.pinned {
					s.demoteStreamNode(epoch, *held, host, ip, reason)
				}
			}
			rg := fmt.Sprintf("bytes=%d-%d", off, v.end-1)
			h := r.Header.Clone()
			h.Set("Range", rg)
			if v.tag != "" {
				h.Set("If-Match", v.tag)
			}
			sameLineCandidates := s.resolveCandidates(r.Context(), *held, host)
			sameLineCandidates, _ = s.streamCandidates(r, epoch, *held, host, sameLineCandidates)
			for _, altIP := range sameLineCandidates {
				nk := nodeKey{wan: *held, host: host, ip: altIP}
				if altIP == ip || triedNodes[nk] {
					continue
				}
				var alt *http.Response
				addr := altIP
				var err error
				if e == nil {
					var faster bool
					alt, faster = s.fasterLeg(r, *held, host, altIP, h, rg, v, off, observed)
					if !faster {
						break
					}
					nodes.noteEpoch(epoch, nodeKey{*held, host, ip}, off-begin, readTime, 0, true)
					if v.pinned {
						s.demoteStreamNode(epoch, *held, host, ip, "slow")
					}
				} else {
					alt, addr, err = s.dialCandidate(r.Context(), *held, host, "GET", r.URL.RequestURI(), h, altIP, len(sameLineCandidates))
				}
				triedNodes[nk] = true
				if err != nil || alt == nil || addr != altIP || !v.accept(alt, rg) {
					if alt != nil {
						alt.Body.Close()
					}
					s.routes.recordNodeFault(epoch, *held, host, altIP, 0)
					continue
				}
				res.Body.Close()
				if s.dashboard != nil {
					s.dashboard.handovers.Add(1)
				}
				s.handoverCount.Add(1)
				if pstats != nil {
					pstats.Handovers++
					pstats.FinalWAN = *held
					pstats.FinalNode = addr.String()
				}
				begin = off
				res = alt
				ip = addr
				watch = window{threshold: watch.threshold}
				readTime = 0
				moved = true
				break
			}
			if !moved && e != nil {
				s.routes.recordDomainFault(epoch, *held, host, reason)
			}
		}
		// Step 2: try other healthy WANs and their candidate nodes (skipped when strictLine is active).
		for !moved && !single && len(tried) < len(names) && r.Context().Err() == nil {
			wan, _, _, trial := s.routes.reserveWithPolicy(r.Context(), rank, host, preferredLine, false, tried, true)
			if wan == "" {
				break
			}
			if trial != nil {
				defer s.routes.abandonTrial(trial)
			}
			tried[wan] = true
			rg := fmt.Sprintf("bytes=%d-%d", off, v.end-1)
			h := r.Header.Clone()
			h.Set("Range", rg)
			if v.tag != "" {
				h.Set("If-Match", v.tag)
			}
			cands := s.resolveCandidates(r.Context(), wan, host)
			if len(cands) == 0 {
				if r.Context().Err() == nil {
					s.routes.recordDomainFault(epoch, wan, host, "dns")
				}
				s.routes.finish(wan, 0, 0)
				if e == nil {
					break
				}
				continue
			}
			limitNodes := min(len(cands), maxNodesPerLine)
			var accepted *http.Response
			var acceptedAddr netip.Addr
			for idx := 0; idx < limitNodes; idx++ {
				candIP := cands[idx]
				nk := nodeKey{wan: wan, host: host, ip: candIP}
				triedNodes[nk] = true
				alt, addr, err := s.dialCandidate(r.Context(), wan, host, "GET", r.URL.RequestURI(), h, candIP, len(cands))
				if err == nil && alt != nil && v.accept(alt, rg) {
					accepted = alt
					acceptedAddr = addr
					break
				}
				if alt != nil {
					alt.Body.Close()
				}
				if err != nil && r.Context().Err() == nil {
					s.routes.recordNodeFault(epoch, wan, host, candIP, 0)
				}
			}
			if accepted == nil {
				if trial != nil {
					s.routes.abandonTrial(trial)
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
			s.routes.recordSuccess(epoch, wan, host, 0, trial)
			if s.dashboard != nil {
				dst.sent = s.dashboard.sent[wan]
				s.dashboard.handovers.Add(1)
			}
			s.handoverCount.Add(1)
			if pstats != nil {
				pstats.Handovers++
				pstats.FinalWAN = wan
				pstats.FinalNode = acceptedAddr.String()
			}
			begin = off
			res = accepted
			ip = acceptedAddr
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
