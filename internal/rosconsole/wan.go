package rosconsole

import (
	"net/netip"
	"strconv"
	"strings"
)

// Keep counters private. A missing rate is different from a measured zero.
type wanSample struct {
	Name, Address string
	Running       bool
	RxBps, TxBps  *float64
	rx, tx        string
}

func counterRate(before, after string, seconds int64) *float64 {
	if seconds <= 0 || seconds >= 35 {
		return nil
	}
	a, err := strconv.ParseUint(before, 10, 64)
	b, err2 := strconv.ParseUint(after, 10, 64)
	if err != nil || err2 != nil || b < a {
		return nil
	}
	rate := float64(b-a) * 8 / float64(seconds)
	return &rate
}

// The bound egress is first. Other interfaces are observations, never action targets.
func wanSamples(raw string, previous []wanSample, seconds int64) []wanSample {
	var out []wanSample
	seen := map[string]bool{}
	for _, row := range strings.SplitN(raw, ";", 9) {
		if len(out) >= 8 {
			break
		}
		f := strings.Split(row, "|")
		if len(f) != 5 || !safeName.MatchString(f[0]) || seen[f[0]] || (f[1] != "true" && f[1] != "false") {
			continue
		}
		seen[f[0]] = true
		w := wanSample{Name: f[0], Running: f[1] == "true", rx: f[3], tx: f[4]}
		if ip, err := netip.ParseAddr(f[2]); err == nil && ip.Is4() && w.Running {
			w.Address = ip.String()
		}
		for _, old := range previous {
			if w.Running && old.Running && old.Name == w.Name && old.Address == w.Address {
				w.RxBps = counterRate(old.rx, w.rx, seconds)
				w.TxBps = counterRate(old.tx, w.tx, seconds)
				break
			}
		}
		out = append(out, w)
	}
	return out
}
