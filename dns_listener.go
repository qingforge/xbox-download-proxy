package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"
)

var dnsOrder = binary.BigEndian

type dnsQuestion struct {
	host   string
	end    int
	simple bool
	size   int
}

// RFC 6840 section 5.7: AD in a query indicates that the client understands
// AD in a reply. It does not request DNSSEC data. Keep DO, CD, nonempty EDNS
// options and all nonstandard flags on the upstream path.
const dnsFlagAD byte = 0x20

// Parse a single uncompressed question.
func readQuestion(b []byte) (dnsQuestion, bool) {
	var q dnsQuestion
	if len(b) < 17 || b[2]&0xf8 != 0 || dnsOrder.Uint16(b[4:]) != 1 || dnsOrder.Uint32(b[6:]) != 0 {
		return q, false
	}
	var labels []string
	pos := 12
	for {
		if pos >= len(b) || pos > 266 {
			return q, false
		}
		n := int(b[pos])
		pos++
		if n == 0 {
			break
		}
		if n > 63 || pos+n > len(b) {
			return q, false
		}
		s := string(b[pos : pos+n])
		if strings.ContainsAny(s, ".\x00") {
			return q, false
		}
		labels = append(labels, s)
		pos += n
	}
	if pos+4 > len(b) {
		return q, false
	}
	q.host = strings.ToLower(strings.Join(labels, "."))
	q.end = pos + 4
	q.size = 512
	extra := dnsOrder.Uint16(b[10:])
	opt := b[q.end:]
	standard := extra == 0 && len(opt) == 0
	if extra == 1 && len(opt) >= 11 && opt[0] == 0 && dnsOrder.Uint16(opt[1:]) == 41 && int(dnsOrder.Uint16(opt[9:])) == len(opt)-11 {
		q.size = min(1232, max(512, int(dnsOrder.Uint16(opt[3:]))))
		standard = len(opt) == 11 && dnsOrder.Uint32(opt[5:]) == 0
	}
	q.simple = standard && b[2] == 1 && b[3]&^dnsFlagAD == 0 && dnsOrder.Uint32(b[pos:]) == 0x00010001
	return q, true
}
func shortReply(b []byte, q dnsQuestion, rcode byte, ip netip.Addr, ttl uint32) []byte {
	out := slices.Clone(b[:q.end])
	out[2] = 0x80 | (b[2] & 1)
	// Our local answers are never authenticated DNSSEC data.
	out[3] = 0x80 | (rcode & 0x0f)
	clear(out[6:12])
	if ip.Is4() {
		out[7] = 1
		out = append(out, 0xc0, 12, 0, 1, 0, 1)
		out = dnsOrder.AppendUint32(out, ttl)
		out = append(out, 0, 4)
		out = append(out, ip.AsSlice()...)
		if q.end < len(b) {
			out[11] = 1
			out = append(out, 0, 0, 41, 4, 208, 0, 0, 0, 0, 0, 0)
		}
	}
	return out
}
func readFrame(c net.Conn, limit int) ([]byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return nil, err
	}
	n := int(dnsOrder.Uint16(h[:]))
	if n < 12 || n > limit {
		return nil, errors.New("invalid DNS frame")
	}
	b := make([]byte, n)
	_, err := io.ReadFull(c, b)
	return b, err
}
func frame(b []byte) []byte { return append(dnsOrder.AppendUint16(nil, uint16(len(b))), b...) }
func exchange(ctx context.Context, src, proto, ns string, b []byte, q dnsQuestion) ([]byte, error) {
	c, err := dial(src, proto).DialContext(ctx, proto, ns)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	query := slices.Clone(b)
	if _, err = rand.Read(query[:2]); err != nil {
		return nil, err
	}
	var r []byte
	if proto == "tcp4" {
		if _, err = c.Write(frame(query)); err == nil {
			r, err = readFrame(c, 65535)
		}
	} else {
		if _, err = c.Write(query); err == nil {
			r = make([]byte, 65535)
			var n int
			n, err = c.Read(r)
			r = r[:n]
		}
	}
	if err != nil || len(r) < q.end || !bytes.Equal(query[:2], r[:2]) || r[2]&0xf8 != 0x80 || dnsOrder.Uint16(r[4:]) != 1 || !bytes.Equal(r[12:q.end], query[12:q.end]) {
		return nil, errors.New("invalid DNS response")
	}
	copy(r[:2], b[:2])
	return r, nil
}
func (p *dnsPicker) answer(client, proto string, b []byte) []byte {
	if !p.accepts(client) {
		return nil
	}
	q, valid := readQuestion(b)
	if !valid {
		return nil
	}
	p.mu.Lock()
	c := p.file.Policy
	if c.Mode == dnsBenchmark {
		p.mu.Unlock()
		return nil
	}
	tracked := slices.Contains(c.Domains, q.host)
	if c.Mode == dnsConditional && !tracked {
		p.refused++
		p.mu.Unlock()
		r := shortReply(b, q, 5, netip.Addr{}, 0)
		r[3] &^= 0x80
		return r
	}
	d := p.file.Choices[q.host]
	now := time.Now().UnixMilli()
	d = p.merged(c, q.host, d, now)
	ranked := d.publishable(now, c.Measure)
	good := p.problem == "" && q.simple && c.Enabled && tracked && p.permitted(c.Line, q.host) && len(ranked) > 0 && d.Until-now >= 1000
	if good {
		p.hits++
	} else {
		p.fallback++
	}
	p.mu.Unlock()
	row := dnsRecord{At: now, Client: client, SourceKind: "device", Domain: q.host, Line: c.Line, Action: "upstream", QType: "A"}
	if !q.simple {
		row.QType = "passthrough"
	}
	if good {
		ip := netip.MustParseAddr(ranked[0].IP)
		ttl := min(30, (d.Until-now)/1000)
		if c.Measure {
			for _, v := range d.Speeds {
				if v.IP == ranked[0].IP {
					ttl = min(ttl, (v.Until-now)/1000)
				}
			}
		}
		row.Answers = []string{ip.String()}
		row.TTLSeconds = int(ttl)
		row.Action = "preferred"
		dnsSvc.addRecord(row)
		return shortReply(b, q, 0, ip, uint32(ttl))
	}
	// Never log unrelated browsing history.
	if p.owner.activeStore().config().DoHMode != "strict" {
		for _, ns := range p.upstream {
			ctx, cancel := context.WithTimeout(context.Background(), 1600*time.Millisecond)
			transport := proto
			// A TCP client does not require upstream TCP unless the reply is truncated.
			if proto == "tcp4" && len(b) <= 1232 {
				transport = "udp4"
			}
			r, err := exchange(ctx, source[c.Line], transport, ns, b, q)
			if proto == "tcp4" && transport == "udp4" && (err != nil || r[2]&2 != 0) {
				r, err = exchange(ctx, source[c.Line], proto, ns, b, q)
			}
			cancel()
			if err != nil || (proto == "tcp4" && r[2]&2 != 0) || (r[3]&15 != 0 && r[3]&15 != 3) {
				continue
			}
			if tracked {
				row.Resolver = ns
				dnsSvc.addRecord(row)
			}
			if proto == "udp4" && len(r) > q.size {
				trunc := shortReply(b, q, r[3]&15, netip.Addr{}, 0)
				trunc[2] |= 2
				return trunc
			}
			return r
		}
	}
	p.mu.Lock()
	p.failed++
	p.mu.Unlock()
	if tracked {
		row.Reason = "SERVFAIL"
		dnsSvc.addRecord(row)
	}
	return shortReply(b, q, 2, netip.Addr{}, 0)
}
func (p *dnsPicker) listen(ctx context.Context, addr string) error {
	tcp, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	udp, err := net.ListenPacket("udp4", tcp.Addr().String())
	if err != nil {
		tcp.Close()
		return err
	}
	p.addr = tcp.Addr().String()
	ctx, cancel := context.WithCancel(ctx)
	shutdown := func() { tcp.Close(); udp.Close() }
	context.AfterFunc(ctx, shutdown)
	p.stop = func() { cancel(); shutdown() }
	slots := make(chan struct{}, 24)
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			ip := c.RemoteAddr().(*net.TCPAddr).IP.String()
			if !p.accepts(ip) {
				c.Close()
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				c.Close()
				continue
			}
			go func() {
				stop := context.AfterFunc(ctx, func() { c.Close() })
				defer stop()
				defer func() { c.Close(); <-slots }()
				c.SetDeadline(time.Now().Add(6 * time.Second))
				for i := 0; i < 8; i++ {
					b, err := readFrame(c, 4096)
					if err != nil {
						return
					}
					r := p.answer(ip, "tcp4", b)
					if len(r) == 0 || ctx.Err() != nil {
						return
					}
					if _, err = c.Write(frame(r)); err != nil {
						return
					}
				}
			}()
		}
	}()
	go func() {
		buf := make([]byte, 4097)
		for {
			n, a, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			ip := a.(*net.UDPAddr).IP.String()
			if n > 4096 || !p.accepts(ip) {
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				continue
			}
			b := slices.Clone(buf[:n])
			go func() {
				defer func() { <-slots }()
				if r := p.answer(ip, "udp4", b); len(r) > 0 && ctx.Err() == nil {
					udp.WriteTo(r, a)
				}
			}()
		}
	}()
	return nil
}
func (s *server) startPicker(ctx context.Context, state string) error {
	addr := os.Getenv("XBOX_DOWNLOAD_PROXY_DNS_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	a, err := netip.ParseAddrPort(addr)
	if err != nil || !a.Addr().Is4() || (!a.Addr().IsPrivate() && !a.Addr().IsLoopback()) || a.Port() < 1024 && (!a.Addr().IsLoopback() || a.Port() != 0) {
		return errors.New("invalid private DNS listener")
	}
	p := &dnsPicker{owner: s, local: a.Addr().IsLoopback(), wake: make(chan struct{}, 1), upstream: slices.Clone(resolvers), check: checkNode}
	p.lookup = p.resolve
	p.measure = p.sample
	p.bind = addr
	p.initialMode = os.Getenv("XBOX_DOWNLOAD_PROXY_DNS_MODE")
	if p.initialMode != "" && !validDNSMode(p.initialMode) {
		return errors.New("invalid DNS mode")
	}
	if p.local {
		p.networks = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	} else {
		if state == "" {
			return errors.New("DNS requires persistent state")
		}
		raw := os.Getenv("XBOX_DOWNLOAD_PROXY_DNS_NETWORKS")
		if raw == "" {
			if !controlEnabled || os.Getenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN") == "" {
				return errors.New("missing trusted DNS networks")
			}
			raw = os.Getenv("XBOX_DOWNLOAD_PROXY_DNS_CLIENTS")
		}
		p.networks, err = dnsNetworks(raw)
		if err != nil {
			return err
		}
	}
	if ns := os.Getenv("XBOX_DOWNLOAD_PROXY_DNS_UPSTREAM"); ns != "" {
		p.upstream = nil
		for _, ip := range strings.Split(ns, ",") {
			d, err := netip.ParseAddr(strings.TrimSpace(ip))
			if err != nil || !d.Is4() || (!d.IsPrivate() && !public(d)) || d == a.Addr() || slices.Contains(p.upstream, d.String()+":53") || len(p.upstream) >= 2 {
				return errors.New("invalid independent DNS upstream")
			}
			p.upstream = append(p.upstream, d.String()+":53")
		}
	}
	if err := p.restore(state); err != nil {
		p.problem = "优选文件无效，已停止 DNS 服务，请重新保存策略"
		p.file.Policy.Mode = dnsBenchmark
		p.file.Policy.Enabled = false
	}
	if !p.local && p.file.Policy.Mode != dnsBenchmark && p.problem == "" && p.file.Policy.Enabled && p.owner.activeStore().config().DoHMode == "strict" {
		return errors.New("strict encrypted resolution cannot serve plaintext DNS upstreams")
	}
	if err := p.start(ctx); err != nil {
		return err
	}
	s.picker = p
	return nil
}

// A read-only proof through the real loopback sockets. The caller cannot
// supply a target server, arbitrary name, packet or client address.
func (p *dnsPicker) prove(ctx context.Context, h string) (map[string]string, error) {
	p.mu.Lock()
	addr := p.addr
	p.mu.Unlock()
	if addr == "" || !p.local || !slices.Contains(dnsHosts(), h) {
		return nil, errors.New("仅允许回环白名单域名")
	}
	b := []byte{0, 0, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, v := range strings.Split(h, ".") {
		b = append(b, byte(len(v)))
		b = append(b, v...)
	}
	b = append(b, 0, 0, 1, 0, 1)
	q, _ := readQuestion(b)
	out := map[string]string{}
	for _, proto := range []string{"udp4", "tcp4"} {
		sub, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
		r, err := exchange(sub, "127.0.0.1", proto, addr, b, q)
		cancel()
		if err != nil {
			return nil, err
		}
		if r[3]&15 != 0 || dnsOrder.Uint16(r[6:]) == 0 {
			return nil, errors.New("回环未收到有效记录")
		}
		out[proto] = "上游响应"
		if len(r) == q.end+16 && bytes.Equal(r[q.end:q.end+6], []byte{192, 12, 0, 1, 0, 1}) {
			out[proto] = net.IP(r[len(r)-4:]).String()
		}
	}
	return out, nil
}
