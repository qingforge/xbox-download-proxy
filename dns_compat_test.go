package main

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"
)

func compatQuery(flags byte, edns bool) []byte {
	b := []byte("\x42\x21\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07Assets1\x08xboxlive\x02cn\x00\x00\x01\x00\x01")
	b[3] = flags
	if edns {
		b[11] = 1
		b = append(b, 0, 0, 41, 16, 0, 0, 0, 0, 0, 0, 0)
	}
	return b
}

func TestDNSMacDefaultQuery(t *testing.T) {
	p := pickerTest(t)
	c := p.file.Policy

	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.refresh(ctx, benchHost, true); err != nil {
		t.Fatal(err)
	}
	if err := p.listen(ctx, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	for _, network := range []string{"udp4", "tcp4"} {
		for _, ad := range []byte{0x20, 0} {
			for _, edns := range []bool{true, false} {
				b := compatQuery(ad, edns)
				q, ok := readQuestion(b)
				if !ok || !q.simple || q.host != benchHost {
					t.Fatalf("unhandled flags %x edns=%t", ad, edns)
				}
				r, err := exchange(ctx, "127.0.0.1", network, p.addr, b, q)
				if err != nil {
					t.Fatal(err)
				}
				if len(r) != len(b)+16 || r[2] != 0x81 || r[3] != 0x80 || r[7] != 1 || r[11] != b[11] || !bytes.Equal(r[12:q.end], b[12:q.end]) || !bytes.Equal(r[q.end+12:q.end+16], []byte{8, 8, 8, 8}) {
					t.Fatalf("invalid synthetic response %x", r)
				}
				if ttl := dnsOrder.Uint32(r[q.end+6:]); ttl != 30 {
					t.Fatalf("ttl %d", ttl)
				}
			}
		}
	}
}

func TestDNSADPreservesExceptions(t *testing.T) {
	for name, change := range map[string]func([]byte) []byte{
		"CD":          func(b []byte) []byte { b[3] |= 16; return b },
		"DO":          func(b []byte) []byte { b[len(b)-4] = 128; return b },
		"reserved":    func(b []byte) []byte { b[3] |= 64; return b },
		"rcode":       func(b []byte) []byte { b[3] |= 1; return b },
		"noRD":        func(b []byte) []byte { b[2] = 0; return b },
		"AAAA":        func(b []byte) []byte { b[len(b)-14] = 28; return b },
		"CHAOS":       func(b []byte) []byte { b[len(b)-12] = 3; return b },
		"ednsVersion": func(b []byte) []byte { b[len(b)-5] = 1; return b },
		"option":      func(b []byte) []byte { b[len(b)-1] = 4; return append(b, 0, 12, 0, 0) },
		"extra":       func(b []byte) []byte { b[11] = 2; return b },
	} {
		t.Run(name, func(t *testing.T) {
			if q, ok := readQuestion(change(compatQuery(0x20, true))); !ok || q.simple {
				t.Fatalf("must forward %v", q)
			}
		})
	}
}

func TestDNSPeriodRebaseAndReload(t *testing.T) {
	p := pickerTest(t)
	ctx := context.Background()
	if err := p.refresh(ctx, "", true); err != nil {
		t.Fatal(err)
	}
	prior := p.file.Choices
	for _, period := range []int{5, 15, 60, 30, 5} {
		c := p.file.Policy
		c.Minutes = period
		if err := p.update(c); err != nil {
			t.Fatal(err)
		}
		restored := &dnsPicker{owner: p.owner, networks: p.networks}
		if err := restored.restore(filepath.Join(filepath.Dir(p.path), "settings.json")); err != nil {
			t.Fatal(err)
		}
		for h, old := range prior {
			now := p.file.Choices[h]
			if now.Checked != old.Checked || now.Until != old.Checked+int64(period+2)*60000 || len(now.Healthy) != 2 || restored.file.Choices[h].Until != now.Until {
				t.Fatalf("%s %d: %+v", h, period, now)
			}
		}
	}
}

func TestDNSPeriodNeverRevivesStale(t *testing.T) {
	p := pickerTest(t)
	c := p.file.Policy
	c.Minutes = 5

	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	stale := dnsChoice{Checked: now - 9*60000, Until: now - 2*60000, Healthy: []dnsCandidate{{"8.8.8.8", 4}}}
	p.file.Choices[benchHost] = stale
	c = p.file.Policy
	c.Minutes = 60
	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	if got := p.file.Choices[benchHost].ranked(now); len(got) > 0 {
		t.Fatal("stale candidate resurrected")
	}
	p.local = false
	if err := p.refresh(context.Background(), "", false); err != nil {
		t.Fatal(err)
	}
	if after := p.file.Choices[benchHost]; after.Checked < now || len(after.Healthy) == 0 {
		t.Fatalf("stale candidate did not trigger refresh: %+v", after)
	}
	// A shorter interval can immediately put a still-healthy result past expiry.
	stale.Until = stale.Checked + 62*60000
	p.file.Choices[benchHost] = stale
	c = p.file.Policy
	c.Minutes = 5
	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	if len(p.file.Choices[benchHost].ranked(now)) != 0 {
		t.Fatal("past shortened deadline")
	}
}

func TestDNSLegacyWindowAndTTL(t *testing.T) {
	p := pickerTest(t)
	c := p.file.Policy

	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	f := cloneChoices(p.file)
	f.Choices[benchHost] = dnsChoice{Checked: now - 60000, Until: now + 6*60000, Healthy: []dnsCandidate{{"8.8.8.8", 2}}}
	if err := p.commit(f); err != nil {
		t.Fatal(err)
	}
	if err := p.restore(filepath.Join(filepath.Dir(p.path), "settings.json")); err != nil {
		t.Fatal(err)
	}
	d := p.file.Choices[benchHost]
	if d.Until != d.Checked+17*60000 {
		t.Fatal("legacy mismatch not repaired")
	}
	d.Checked = now - 17*60000 + 9000
	d.Until = now + 9000
	p.file.Choices[benchHost] = d
	b := compatQuery(0x20, false)
	q, _ := readQuestion(b)
	r := p.answer("127.0.0.1", "udp4", b)
	if len(r) != q.end+16 || dnsOrder.Uint32(r[q.end+6:]) > 9 {
		t.Fatal("TTL crosses expiry")
	}
	if r = p.answer("10.1.1.3", "udp4", b); r[7] != 1 {
		t.Fatal("network-wide preference not applied")
	}
	if p.answer("10.1.1.7", "udp4", b) != nil {
		t.Fatal("outside deployment list")
	}
	d.Healthy = nil
	d.Reason = "无可连接节点"
	p.file.Choices[benchHost] = d
	c = p.file.Policy
	c.Minutes = 60
	if err := p.update(c); err != nil {
		t.Fatal(err)
	}
	if x := p.file.Choices[benchHost]; x.Until > d.Until || x.Reason != d.Reason {
		t.Fatal("failed candidate extended")
	}
}
