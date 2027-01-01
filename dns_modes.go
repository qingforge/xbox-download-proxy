package main

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
)

const (
	dnsStandalone  = "standalone"
	dnsConditional = "conditional"
	dnsBenchmark   = "benchmark"
)

func validDNSMode(mode string) bool {
	return mode == dnsStandalone || mode == dnsConditional || mode == dnsBenchmark
}

// This is a deployment boundary, never an editable per-device policy.
// A private interface can still be reachable from untrusted routed networks.
func dnsNetworks(raw string) ([]netip.Prefix, error) {
	var networks []netip.Prefix
	for _, v := range strings.Split(raw, ",") {
		v = strings.TrimSpace(v)
		if !strings.Contains(v, "/") {
			v += "/32"
		}
		n, err := netip.ParsePrefix(v)
		if err != nil || !n.Addr().Is4() || !n.Addr().IsPrivate() || n != n.Masked() || len(networks) >= 32 {
			return nil, errors.New("DNS networks must be 1–32 canonical private IPv4 prefixes")
		}
		minBits := 16
		switch n.Addr().As4()[0] {
		case 10:
			minBits = 8
		case 172:
			minBits = 12
		}
		if n.Bits() < minBits || slices.Contains(networks, n) {
			return nil, errors.New("invalid or duplicate DNS network")
		}
		networks = append(networks, n)
	}
	return networks, nil
}

func (p *dnsPicker) accepts(client string) bool {
	ip, err := netip.ParseAddr(client)
	if err != nil || !ip.Is4() {
		return false
	}
	for _, n := range p.networks {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func (p *dnsPicker) stopLocked() {
	if p.stop != nil {
		p.stop()
		p.stop = nil
	}
	p.addr = ""
}

// All callers hold mu or are still in startup. Bind before committing a
// transition out of benchmark mode, so a port conflict leaves it off.
func (p *dnsPicker) switchLocked(f dnsFile) error {
	starting := p.bind != "" && p.addr == "" && f.Policy.Mode != dnsBenchmark
	if starting {
		if err := p.listen(p.ctx, p.bind); err != nil {
			return errors.New("DNS 端口不可用，保留原模式")
		}
	}
	if err := p.commit(f); err != nil {
		if starting {
			p.stopLocked()
		}
		return err
	}
	if p.cancelRefresh != nil {
		p.cancelRefresh()
	}
	if f.Policy.Mode == dnsBenchmark {
		p.stopLocked()
	}
	return nil
}

func (p *dnsPicker) benchmarkOnly() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.file.Policy.Mode == dnsBenchmark
}

func (p *dnsPicker) networkNames() []string {
	var result []string
	for _, n := range p.networks {
		result = append(result, n.String())
	}
	return result
}

func (p *dnsPicker) start(ctx context.Context) error {
	p.ctx = ctx
	if p.file.Policy.Mode != dnsBenchmark {
		if err := p.listen(ctx, p.bind); err != nil {
			return err
		}
	}
	go p.run(ctx)
	return nil
}
