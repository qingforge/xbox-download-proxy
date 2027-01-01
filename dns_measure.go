package main

import (
	"context"
	"net/netip"
	"slices"
	"time"
)

// Sampling always preserves the original authority, even on a donor address.
func (p *dnsPicker) sample(ctx context.Context, line, host string, ip netip.Addr) nodeProbeResult {
	_, seconds := probeTarget(host)
	return p.owner.runProbes(ctx, line, host, []netip.Addr{ip}, seconds, true, true)[0]
}

func (p *dnsPicker) idle() bool {
	h := &p.owner.hub
	h.mu.Lock()
	running := h.trial.Running
	h.mu.Unlock()
	return !running && p.owner.idleForTest()
}

// One domain per maintenance tick. Reserve its daily budget durably before
// the first byte so a restart or a failed test cannot create a retry storm.
func (p *dnsPicker) measureNext(parent context.Context) {
	p.mu.Lock()
	c := p.file.Policy
	if p.local || p.busy || !c.Enabled || !c.Measure || c.Mode == dnsBenchmark || p.problem != "" || p.path == "" || !p.idle() {
		p.mu.Unlock()
		return
	}
	now := time.Now().UnixMilli()
	var host string
	var candidates []dnsCandidate
	for _, h := range c.Domains {
		d := p.file.Choices[h]
		if d.NextSample > now || !p.permitted(c.Line, h) || d.Until-now < 120000 {
			continue
		}
		if candidates = d.ranked(now); len(candidates) > 0 {
			host = h
			break
		}
	}
	if host == "" {
		p.mu.Unlock()
		return
	}
	f := cloneChoices(p.file)
	d := f.Choices[host]
	d.NextSample = now + int64(24*time.Hour/time.Millisecond)
	f.Choices[host] = d
	if p.commit(f) != nil {
		p.mu.Unlock()
		return
	}
	epoch := p.owner.activeStore().epoch()
	ctx, cancel := context.WithTimeout(p.owner.activeStore().withContext(parent), 100*time.Second)
	p.busy = true
	p.cancelRefresh = cancel
	p.mu.Unlock()
	defer func() { cancel(); p.mu.Lock(); p.busy = false; p.cancelRefresh = nil; p.mu.Unlock() }()

	guests, note := p.challengers(ctx, c, host, d, epoch)
	candidates = candidates[:min(len(candidates), 3-len(guests))]
	native := len(candidates)
	for _, v := range guests {
		candidates = append(candidates, dnsCandidate{v.IP, v.Millis})
	}
	samples := make([][]nodeProbeResult, len(candidates))
	for round := 0; round < 3; round++ {
		for i, v := range candidates {
			if ctx.Err() != nil || !p.idle() || p.owner.activeStore().epoch() != epoch {
				return
			}
			if len(samples[i]) != round {
				continue
			}
			r := p.measure(ctx, c.Line, host, netip.MustParseAddr(v.IP))
			if !r.OK || r.Host != host || r.WAN != c.Line || r.IP != v.IP || r.SpeedMbps <= 0 || (host == benchHost && !r.VerifiedSHA256) || (round > 0 && r.digest != samples[i][0].digest) || (i >= native && (r.StatusCode != 206 || r.Bytes != block || r.digest == ([32]byte{}))) {
				if i >= native && ctx.Err() == nil {
					if r.OK || r.Error == "" {
						r.OK = false
						r.Error = "content_changed"
					}
					p.noteCross(epoch, c.Line, host, netip.MustParseAddr(v.IP), r)
					note = "跨组下载不兼容，已冷却失败节点"
				}
				continue
			}
			samples[i] = append(samples[i], r)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil || p.file.Policy.Revision != c.Revision || p.owner.activeStore().epoch() != epoch {
		return
	}
	f = cloneChoices(p.file)
	d = f.Choices[host]
	// A newer explicit sweep takes priority over this background job.
	if d.Sampled > now {
		return
	}
	d.Healthy = nil
	d.Cross = nil
	d.CrossNote = note
	var reference [32]byte
	d.Speeds = nil
	d.Sampled = time.Now().UnixMilli()
	for i, set := range samples {
		if len(set) != 3 {
			continue
		}
		m := medianProbe(set, host == benchHost)
		if i >= native {
			a := netip.MustParseAddr(m.IP)
			if reference == ([32]byte{}) || m.digest != reference {
				d.CrossNote = "原域名缺少可靠对照或首块不一致，未采用跨组成绩"
				if reference != ([32]byte{}) {
					p.noteCross(epoch, c.Line, host, a, nodeProbeResult{Error: "content_changed"})
				}
				continue
			}
			v := guests[i-native]
			v.Mbps = m.SpeedMbps
			v.Until = d.NextSample
			if p.allowedCross(c, host, v, d.Sampled) {
				d.Cross = append(d.Cross, v)
				p.noteCross(epoch, c.Line, host, a, m)
			}
			continue
		}
		if m.StatusCode == 206 && m.Bytes == block && reference == ([32]byte{}) {
			reference = m.digest
		}
		d.Speeds = append(d.Speeds, dnsSpeed{m.IP, m.SpeedMbps, d.NextSample})
		d.Healthy = append(d.Healthy, candidates[i])
	}
	if len(d.Healthy) == 0 {
		d.Reason = "下载复测未通过，使用上游"
	}
	f.Choices[host] = d
	p.commit(f)
}

func (d dnsChoice) publishable(now int64, measured bool) []dnsCandidate {
	result := d.ranked(now)
	if measured {
		result = slices.DeleteFunc(result, func(n dnsCandidate) bool { return d.speed(n.IP, now) <= 0 })
	}
	return result
}
