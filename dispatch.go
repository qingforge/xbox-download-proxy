package main

import (
	"context"
	"sort"
	"time"
)

type sample struct {
	speed float64
	at    time.Time
}

func newRouter() *router {
	return &router{cool: map[string]time.Time{}, active: map[string]int{}, observed: map[string]sample{}, probe: bench}
}
func (s *router) fail(wan string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(names) > 1 {
		s.cool[wan] = time.Now().Add(20 * time.Second)
	}
	delete(s.observed, wan)
}

// A demand-triggered background refresh is independent of the triggering
// request. Avoid traffic from idle containers, even after long idle periods.
func (s *router) refresh() (ranking, bool, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(names) > 1 && time.Since(s.cached.At) >= 90*time.Second && s.scan == nil {
		s.scan = make(chan struct{})
		go func() {
			cs := s.probe(context.Background())
			s.mu.Lock()
			defer s.mu.Unlock()
			s.update(time.Now(), cs)
			s.generation++
			close(s.scan)
			s.scan = nil
		}()
	}
	v := s.cached
	if len(v.Order) == 0 || time.Since(v.At) > 5*time.Minute {
		v = ranking{Order: names}
	}
	return v, s.scan != nil, s.generation
}

// Select and reserve in one critical section. The single-flow preference
// retains probe hysteresis. Under load the measured per-flow rate is blended
// with a recent probe and divided by outstanding work on that WAN.
func (s *router) take(v ranking, tried map[string]bool) (string, []string, int) {
	return s.reserve(v, tried, false)
}

// During compensation, favor observed fast transfers even if the WAN is busy.
func (s *router) reserve(v ranking, tried map[string]bool, repair bool) (string, []string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var order []string
	score := map[string]float64{}
	total := 0
	best := 0.0
	for _, w := range v.Order {
		total += s.active[w]
		if tried[w] || now.Before(s.cool[w]) {
			continue
		}
		order = append(order, w)
		weight := v.Rates[w]
		if t := s.observed[w]; t.speed > 0 && now.Sub(t.at) < 2*time.Minute {
			if weight > 0 {
				if repair {
					weight = 0.3*weight + 0.7*t.speed
				} else {
					weight = 0.65*weight + 0.35*t.speed
				}
			} else {
				weight = t.speed
			}
		}
		score[w] = weight
		best = max(best, weight)
	}
	if len(order) == 0 {
		return "", nil, 0
	}
	if total > 0 {
		for i, w := range order {
			if best == 0 {
				score[w] = 1
				if i == 0 {
					score[w] = 3
				}
			} else if score[w] > 0 {
				// Give even a slower verified line a share at high concurrency.
				score[w] = max(score[w], best/5)
			}
			if repair {
				score[w] /= 1 + 0.12*float64(s.active[w])
			} else {
				score[w] /= float64(1 + s.active[w])
			}
		}
		sort.SliceStable(order, func(i, j int) bool { return score[order[i]] > score[order[j]] })
	}
	w := order[0]
	s.active[w]++
	return w, order, total + 1
}
func (s *router) finish(w string, n int64, dt time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[w]--
	if n < 1<<20 || dt <= 0 || time.Now().Before(s.cool[w]) {
		return
	}
	rate := float64(n) * 8 / 1e6 / dt.Seconds()
	if t := s.observed[w]; t.speed > 0 && time.Since(t.at) < 2*time.Minute {
		rate = 0.75*t.speed + 0.25*rate
	}
	s.observed[w] = sample{rate, time.Now()}
}
