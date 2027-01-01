package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	cat "github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
)

// A donor group supplies addresses only. Never reuse the donor's authority,
// URL, health or throughput. Keep these observations out of native Healthy
// and Speeds so older readers and policies cannot accidentally publish them.
type dnsCrossResult struct {
	Group, IP string
	Millis    int64
	Mbps      float64
	Until     int64
}

func crossGroups(host string) []string {
	switch {
	case slices.Contains(sweepHosts("Akamai"), host):
		if slices.Contains([]string{"dlassets.xboxlive.com", "dlassets2.xboxlive.com"}, host) {
			return []string{"XboxCn2"}
		}
		return []string{"XboxCn1"}
	case slices.Contains(sweepHosts("XboxCn1"), host), slices.Contains(sweepHosts("XboxCn2"), host):
		return []string{"Akamai", "AkamaiV2"}
	}
	return nil
}

func validCross(c dnsPolicy) bool {
	for host, groups := range c.CrossPools {
		if !c.Measure || !slices.Contains(c.Domains, host) || len(groups) == 0 || len(groups) > 2 {
			return false
		}
		for i, g := range groups {
			if !slices.Contains(crossGroups(host), g) || slices.Contains(groups[:i], g) {
				return false
			}
		}
	}
	return true
}

type crossIndex struct {
	members   map[string]map[netip.Addr]bool
	addresses map[string][]netip.Addr
}
type crossCache struct {
	mu    sync.Mutex
	raw   []byte
	index *crossIndex
}

// Hub snapshots are immutable and replaced atomically on sync. Index at most
// once per snapshot, not for every DNS request. Never index arbitrary imports.
func (p *dnsPicker) poolIndex() *crossIndex {
	cache := &p.pools
	cache.mu.Lock()
	defer cache.mu.Unlock()
	raw := p.owner.hub.catalog()
	if cache.index != nil && len(raw) > 0 && len(raw) == len(cache.raw) && &raw[0] == &cache.raw[0] {
		return cache.index
	}
	idx := &crossIndex{map[string]map[netip.Addr]bool{}, map[string][]netip.Addr{}}
	var groups []cat.Group
	if json.Unmarshal(raw, &groups) == nil {
		for _, g := range groups {
			if g.Key != "XboxCn1" && g.Key != "XboxCn2" && g.Key != "Akamai" && g.Key != "AkamaiV2" {
				continue
			}
			set := map[netip.Addr]bool{}
			for _, entry := range g.Entries {
				addr, err := netip.ParseAddr(entry.IP)
				if err != nil || !public(addr) || set[addr] {
					continue
				}
				set[addr] = true
				idx.addresses[g.Key] = append(idx.addresses[g.Key], addr)
			}
			idx.members[g.Key] = set
		}
	}
	cache.raw, cache.index = raw, idx
	return idx
}

func (p *dnsPicker) crossTLS(ctx context.Context, line, host string, ip netip.Addr) bool {
	if p.verifyTLS != nil {
		return p.verifyTLS(ctx, line, host, ip)
	}
	return checkPoolTLS(ctx, line, host, net.JoinHostPort(ip.String(), "443"), nil)
}
func checkPoolTLS(ctx context.Context, line, host, endpoint string, roots *x509.CertPool) bool {
	sub, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	d := tls.Dialer{NetDialer: dial(source[line], "tcp4"), Config: &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(sub, "tcp4", endpoint)
	if err != nil {
		return false
	}
	defer conn.Close()
	return line == "direct" || conn.LocalAddr().(*net.TCPAddr).IP.String() == source[line]
}

func (p *dnsPicker) crossAllowed(line, group string) bool {
	// Respect both platform switches and any per-host resolver exceptions.
	for _, h := range sweepHosts(group) {
		if p.permitted(line, h) {
			return true
		}
	}
	return false
}

func (p *dnsPicker) crossCooling(line, host string, a netip.Addr) bool {
	h := &p.owner.hub
	ep := p.owner.activeStore().epoch()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cooling.active(ep, nodeKey{line, host, a}, time.Now())
}

func (p *dnsPicker) noteCross(ep uint64, line, host string, a netip.Addr, r nodeProbeResult) {
	h := &p.owner.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cooling.note(ep, nodeKey{line, host, a}, r, time.Now())
}

func (p *dnsPicker) allowedCross(c dnsPolicy, host string, v dnsCrossResult, now int64) bool {
	if !c.Measure || v.Until <= now || v.Until-now < 1000 || v.Mbps <= 0 || !slices.Contains(c.CrossPools[host], v.Group) {
		return false
	}
	a, err := netip.ParseAddr(v.IP)
	return err == nil && p.poolIndex().members[v.Group][a] && p.crossAllowed(c.Line, v.Group) && !p.crossCooling(c.Line, host, a)
}

// Build a request-local view. A manual sweep or the TCP latency fallback can
// never promote a catalog address to a DNS answer.
func (p *dnsPicker) merged(c dnsPolicy, host string, d dnsChoice, now int64) dnsChoice {
	if len(d.Cross) == 0 {
		return d
	}
	saved := d.Cross
	d.Cross = nil
	if !d.live(now) || d.Reason != "" || len(d.Healthy) == 0 {
		return d
	}
	d.Speeds = slices.Clone(d.Speeds)
	d.Healthy = slices.Clone(d.Healthy)
	for _, v := range saved {
		if !p.allowedCross(c, host, v, now) || containsDNS(d.Healthy, v.IP) {
			continue
		}
		d.Cross = append(d.Cross, v)
		d.Healthy = append(d.Healthy, dnsCandidate{v.IP, v.Millis})
		d.Speeds = append(d.Speeds, dnsSpeed{v.IP, v.Mbps, v.Until})
	}
	return d
}
func containsDNS(list []dnsCandidate, ip string) bool {
	for _, v := range list {
		if v.IP == ip {
			return true
		}
	}
	return false
}

func (p *dnsPicker) recheckCross(ctx context.Context, c dnsPolicy, host string, d *dnsChoice) {
	saved := d.Cross
	d.Cross = nil
	if len(saved) == 0 {
		return
	}
	if len(d.Healthy) == 0 {
		d.CrossNote = "原域名无健康节点，已暂停跨组优选"
		return
	}
	for _, v := range saved {
		if containsDNS(d.Healthy, v.IP) || !p.allowedCross(c, host, v, time.Now().UnixMilli()) {
			continue
		}
		a := netip.MustParseAddr(v.IP)
		ms, ok := p.check(ctx, c.Line, a)
		if !ok || !p.crossTLS(ctx, c.Line, host, a) {
			if ctx.Err() == nil {
				p.noteCross(p.owner.activeStore().epoch(), c.Line, host, a, nodeProbeResult{Error: "cross_health"})
			}
			continue
		}
		v.Millis = ms
		d.Cross = append(d.Cross, v)
	}
	if len(d.Cross) == 0 {
		d.CrossNote = "跨组成绩已过期或节点不可用，使用原域名策略"
	}
}

// Retain a prior winner and rotate challengers. Interleave selected groups.
// At most four TLS attempts and two guest slots within the existing 3 x 3 budget.
func (p *dnsPicker) challengers(ctx context.Context, c dnsPolicy, host string, d dnsChoice, ep uint64) ([]dnsCrossResult, string) {
	groups := c.CrossPools[host]
	if len(groups) == 0 {
		return nil, ""
	}
	idx := p.poolIndex()
	var pending [][]dnsCrossResult
	for _, g := range groups {
		list := idx.addresses[g]
		if len(list) == 0 || !p.crossAllowed(c.Line, g) {
			continue
		}
		var q []dnsCrossResult
		// Keep the fastest previous address in one slot. Rotate the other
		// even if both selected address groups previously produced a winner.
		var best dnsCrossResult
		for _, v := range d.Cross {
			if v.Mbps > best.Mbps && idx.members[v.Group][netip.MustParseAddr(v.IP)] {
				best = v
			}
		}
		if best.Group == g {
			q = append(q, best)
		}
		start := int(time.Now().Unix()/86400) % len(list)
		for i := 0; i < len(list); i++ {
			a := list[(start+i)%len(list)]
			q = append(q, dnsCrossResult{Group: g, IP: a.String()})
		}
		pending = append(pending, q)
	}
	tried := 0
	seen := map[netip.Addr]bool{}
	var result []dnsCrossResult
	for i := 0; tried < 4 && len(result) < 2; i++ {
		more := false
		for _, list := range pending {
			if i >= len(list) {
				continue
			}
			more = true
			v := list[i]
			a := netip.MustParseAddr(v.IP)
			if seen[a] || containsDNS(d.Healthy, v.IP) || p.crossCooling(c.Line, host, a) {
				continue
			}
			if ctx.Err() != nil || !p.idle() {
				return nil, "任务暂停"
			}
			seen[a] = true
			tried++
			ms, ok := p.check(ctx, c.Line, a)
			if ok && p.crossTLS(ctx, c.Line, host, a) {
				v.Millis = ms
				result = append(result, v)
			} else if ctx.Err() == nil {
				p.noteCross(ep, c.Line, host, a, nodeProbeResult{Error: "cross_health"})
			}
			if tried == 4 || len(result) == 2 {
				break
			}
		}
		if !more {
			break
		}
	}
	if len(result) == 0 {
		if tried == 0 {
			return nil, "暂无可用的跨组地址，已排除重复、冷却和停用节点"
		}
		return nil, "跨组连接或原域名证书检查失败，保留原域名候选"
	}
	return result, ""
}
