package selector

import (
	"net/netip"
	"testing"
	"time"
)

func TestPick(t *testing.T) {
	now := time.Unix(1800000000, 0)
	mk := func(wan string, rate int64) Candidate {
		c := Candidate{Path: Path{wan, netip.MustParseAddr("192.0.2.10")}, Verified: true, Expires: now.Add(time.Minute)}
		for i := 3; i >= 1; i-- {
			c.Samples = append(c.Samples, Sample{now.Add(-time.Duration(i) * time.Second), 206, true, true, rate * 1250, time.Millisecond * 10})
		}
		return c
	}
	telecom, unicom, m := mk("china-telecom", 200), mk("china-unicom", 350), mk("china-mobile", 250)
	old := now.Add(-6 * time.Minute)
	check := func(name string, current Path, since time.Time, want Path, cs ...Candidate) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			got := Pick(now, current, since, cs)
			if got.Path != want {
				t.Fatalf("want %v got %+v", want, got)
			}
		})
	}
	check("unknown-wan", Path{}, old, telecom.Path, telecom, mk("other", 1000))
	check("cold", Path{}, old, unicom.Path, telecom, unicom, m)
	check("hold", telecom.Path, now, telecom.Path, telecom, unicom, m)
	check("improvement", telecom.Path, old, unicom.Path, telecom, unicom, m)
	check("relative", telecom.Path, old, telecom.Path, telecom, mk("china-unicom", 230))
	check("absolute", telecom.Path, old, telecom.Path, mk("china-telecom", 10), mk("china-unicom", 25))
	outlier := mk("china-telecom", 100)
	outlier.Samples[2].Bytes *= 100
	check("outlier", Path{}, old, m.Path, outlier, m)
	for name, mutate := range map[string]func(*Candidate){
		"forbidden":      func(c *Candidate) { c.Samples[2].Status = 403 },
		"ignored-range":  func(c *Candidate) { c.Samples[2].Status = 200 },
		"wrong-bytes":    func(c *Candidate) { c.Samples[2].RangeOK = false },
		"object-changed": func(c *Candidate) { c.Samples[2].SameObject = false },
		"dns-expired":    func(c *Candidate) { c.Expires = now },
		"wrong-wan":      func(c *Candidate) { c.Verified = false },
		"stale":          func(c *Candidate) { c.Samples[0].At = now.Add(-3 * time.Minute) },
		"too-few":        func(c *Candidate) { c.Samples = c.Samples[1:] },
	} {
		bad := mk("china-unicom", 350)
		mutate(&bad)
		check(name, bad.Path, now, m.Path, telecom, bad, m)
		check(name+"-fallback", bad.Path, now, Path{}, bad)
	}
}
