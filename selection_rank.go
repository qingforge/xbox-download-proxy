package main

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"sort"
	"time"
)

// The sweep cache is deliberately separate from production routing health.
// All mutations hold speedHub.mu. A successful retry clears its own key only.
type penalty struct {
	Level  int
	Until  int64
	Reason string
	Status int
}
type cooldownRow struct {
	Host, Line, IP string
	penalty
}
type coolingTable struct {
	epoch  uint64
	items  map[nodeKey]penalty
	order  []nodeKey
	cursor int
}

const maxCooling = 8192

func (c *coolingTable) active(epoch uint64, k nodeKey, now time.Time) bool {
	return c.epoch == epoch && c.items[k].Until > now.UnixMilli()
}
func (c *coolingTable) note(epoch uint64, k nodeKey, r nodeProbeResult, now time.Time) {
	if c.epoch != epoch || c.items == nil {
		*c = coolingTable{epoch: epoch, items: make(map[nodeKey]penalty)}
	}
	prev, exists := c.items[k]
	if r.OK {
		if exists {
			c.items[k] = penalty{}
		}
		return
	}
	if r.Error == "cooldown" || r.Error == "canceled" || r.Error == "" {
		return
	}
	if !exists {
		if len(c.order) < maxCooling {
			c.order = append(c.order, k)
		} else {
			delete(c.items, c.order[c.cursor])
			c.order[c.cursor] = k
			c.cursor = (c.cursor + 1) % maxCooling
		}
	}
	level := 1
	if now.UnixMilli() < prev.Until+time.Hour.Milliseconds() {
		level = min(3, prev.Level+1)
	}
	if r.StatusCode == 403 || r.StatusCode == 404 {
		level = max(2, level)
	}
	if r.Error == "sha256_mismatch" || r.Error == "content_changed" {
		level = 3
	}
	span := [...]time.Duration{0, 30 * time.Second, 5 * time.Minute, 30 * time.Minute}
	c.items[k] = penalty{level, now.Add(span[level]).UnixMilli(), r.Error, r.StatusCode}
}
func (c *coolingTable) summary(epoch uint64, now time.Time) ([]cooldownRow, int) {
	var rows []cooldownRow
	count := 0
	if epoch == c.epoch {
		for _, k := range c.order {
			p := c.items[k]
			if p.Until > now.UnixMilli() {
				count++
				if len(rows) < 128 {
					rows = append(rows, cooldownRow{k.host, k.wan, k.ip.String(), p})
				}
			}
		}
	}
	return rows, count
}

type finalist struct {
	Initial nodeProbeResult
	Rounds  []nodeProbeResult
	Median  *nodeProbeResult
}

func keepThree(top []finalist, r nodeProbeResult) []finalist {
	if len(top) == 3 && top[2].Initial.SpeedMbps >= r.SpeedMbps {
		return top
	}
	top = append(top, finalist{Initial: r})
	sort.SliceStable(top, func(i, j int) bool { return top[i].Initial.SpeedMbps > top[j].Initial.SpeedMbps })
	return top[:min(3, len(top))]
}
func (s *server) runoff(ctx context.Context, t trialState, d *sweepDomain, top []finalist) bool {
	h := &s.hub
	h.mu.Lock()
	h.trial.Total += len(top) * 3
	t.All.Retesting = true
	d.Best = nil
	h.mu.Unlock()
	// Alternate candidates to avoid giving one endpoint three back-to-back reads.
	for round := 0; round < 3; round++ {
		for i := range top {
			if !s.waitForIdle(ctx, t.Epoch) {
				return false
			}
			f := &top[i]
			key := nodeKey{f.Initial.WAN, d.Host, netip.MustParseAddr(f.Initial.IP)}
			r := s.sweepSample(ctx, d, key.wan, key.ip)
			if r.OK && r.digest != f.Initial.digest {
				r.OK = false
				r.Error = "content_changed"
			}
			h.mu.Lock()
			t.All.Bytes += r.Bytes
			if ctx.Err() != nil || s.activeStore().epoch() != t.Epoch {
				h.mu.Unlock()
				return false
			}
			h.cooling.note(t.Epoch, key, r, time.Now())
			h.trial.Done++
			t.All.Retested++
			h.mu.Unlock()
			f.Rounds = append(f.Rounds, r)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range top {
		f := &top[i]
		samples := append([]nodeProbeResult(nil), f.Rounds...)
		med := medianProbe(samples, d.Host == benchHost)
		if med.OK && (d.Host != benchHost || med.VerifiedSHA256) {
			f.Median = &med
			if d.Best == nil || med.SpeedMbps > d.Best.SpeedMbps {
				d.Best = &med
			}
		}
	}
	d.Finalists = top // immutable after publication
	t.All.Retesting = false
	return true
}

// This value can only be installed by the authenticated verification action.
// Never accept a caller-supplied path, address, header or exit.
type domainReplay struct {
	result  nodeProbeResult
	epoch   uint64
	expires int64
	hit     hitResult
}
type replayContextKey struct{}

func (s *server) verifyDomain(ctx context.Context, q selectionRequest) error {
	h := &s.hub
	if s.manualProbe.Load() || !s.idleForTest() {
		return errors.New("请等待代理空闲")
	}
	h.mu.Lock()
	t := &h.trial
	if t.All == nil || q.ID == 0 || q.ID != t.ID || t.Running || t.Verifying || t.Applied || t.Problem != "" || t.Epoch != s.activeStore().epoch() {
		h.mu.Unlock()
		return errors.New("任务已变更或正在执行")
	}
	var d *sweepDomain
	for i := range t.All.Domains {
		if t.All.Domains[i].Host == q.Domain {
			d = &t.All.Domains[i]
			break
		}
	}
	uri, _ := probeTarget(q.Domain)
	now := time.Now()
	if d == nil || uri == "" || d.Best == nil || d.Hit != nil || d.Expires <= now.UnixMilli() || d.Best.digest == ([32]byte{}) {
		h.mu.Unlock()
		return errors.New("没有可验证的本域名推荐，请重新测速")
	}
	winner := *d.Best
	k := nodeKey{winner.WAN, d.Host, netip.MustParseAddr(winner.IP)}
	if h.cooling.active(t.Epoch, k, now) || !public(k.ip) {
		h.mu.Unlock()
		return errors.New("节点不可用或正在冷却")
	}
	replay := &domainReplay{result: winner, epoch: t.Epoch, expires: d.Expires}
	t.Verifying = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.trial.ID != q.ID {
			return
		}
		t.Verifying = false
		v := replay.hit
		v.At = time.Now().UnixMilli()
		v.Matched = v.Verified && v.IP == winner.IP && v.Line == winner.WAN
		d.Hit = &v
		if d.Host == benchHost {
			t.Hit = &v
		}
		if v.Failure != "" {
			h.cooling.note(t.Epoch, k, nodeProbeResult{Error: v.Failure, StatusCode: v.Status}, time.Now())
		}
	}()
	sub, cancel := context.WithTimeout(context.WithValue(ctx, replayContextKey{}, replay), 18*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sub, "GET", "http://"+q.Domain+uri, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-1048575")
	req.RemoteAddr = clientIP + ":0"
	sink := &verificationSink{headers: make(http.Header)}
	s.ServeHTTP(sink, req)
	if !replay.hit.Verified {
		if replay.hit.Status == 0 {
			replay.hit.Status = sink.code
		}
		return errors.New("该域名未通过代理策略或首块校验")
	}
	return nil
}
