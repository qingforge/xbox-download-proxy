// Package selector ranks recently validated HTTP paths. It does no network I/O.
// Call Pick separately for each object version, Host and comparable range size.
// The caller supplies one candidate per WAN, in chronological order per path.
package selector

import (
	"math"
	"net/netip"
	"sort"
	"time"
)

type Path struct {
	WAN string // china-telecom, china-unicom, china-mobile
	IP  netip.Addr
}

type Sample struct {
	At                  time.Time
	Status              int
	RangeOK, SameObject bool
	Bytes               int64
	Elapsed             time.Duration
}

type Candidate struct {
	Path Path
	// Expires is the earliest expiry of the DNS answer and WAN verification.
	Expires time.Time
	// Verified requires egress proof, the right Host, and approved public CDN IP.
	Verified bool
	Samples  []Sample
}

type Decision struct {
	Path   Path // zero means use original resolution
	Mbps   float64
	Reason string
}

func score(now time.Time, c Candidate) (float64, bool) {
	if !c.Verified || !now.Before(c.Expires) || !c.Path.IP.Is4() || len(c.Samples) < 3 {
		return 0, false
	}
	switch c.Path.WAN {
	case "china-telecom", "china-unicom", "china-mobile":
	default:
		return 0, false
	}
	var rates [3]float64
	var last time.Time
	for i, s := range c.Samples[len(c.Samples)-3:] {
		if s.Status != 206 || !s.RangeOK || !s.SameObject || s.Bytes <= 0 || s.Elapsed <= 0 ||
			!s.At.After(last) || s.At.After(now) || now.Sub(s.At) > 2*time.Minute {
			return 0, false
		}
		rates[i] = float64(s.Bytes) * 8 / 1e6 / s.Elapsed.Seconds()
		last = s.At
	}
	sort.Float64s(rates[:])
	return rates[1], true
}

// Pick never changes an in-flight transfer. A caller can use the decision for
// the next request only. Revalidate the candidate before opening a connection.
func Pick(now time.Time, current Path, since time.Time, candidates []Candidate) Decision {
	best := Decision{Reason: "original"}
	var active Decision
	for _, c := range candidates {
		speed, ok := score(now, c)
		if !ok {
			continue
		}
		if c.Path == current {
			active = Decision{current, speed, "hold"}
		}
		if speed > best.Mbps {
			best = Decision{c.Path, speed, "best"}
		}
	}
	if active.Mbps == 0 {
		return best
	}
	if best.Path == current || now.Sub(since) < 5*time.Minute || best.Mbps < math.Max(active.Mbps*1.2, active.Mbps+20) {
		return active
	}
	best.Reason = "faster"
	return best
}
