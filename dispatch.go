package main

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"time"

	sel "github.com/qingforge/xbox-download-proxy/selector"
)

type sample struct {
	speed float64
	at    time.Time
}

var onNewRouterForTest func(*router)

func newRouter() *router {
	r := &router{
		store:          newConfigStore(),
		cool:           map[string]time.Time{},
		halfOpen:       map[string]bool{},
		domainCool:     map[domainKey]domainBackoff{},
		domainFailures: map[string]map[string]time.Time{},
		stats:          map[string]*lineTelemetry{},
		active:         map[string]int{},
		observed:       map[string]sample{},
		probe:          bench,
	}
	if onNewRouterForTest != nil {
		onNewRouterForTest(r)
	}
	return r
}

func (s *router) stopScan() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel := s.scanCancel
	done := s.scan
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *router) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *router) readMem() memoryStats {
	if s != nil && s.memFn != nil {
		return s.memFn()
	}
	return readMemoryStats()
}

func (s *router) currentEpochLocked() uint64 {
	if st := s.activeStore(); st != nil {
		return st.epoch()
	}
	return 1
}

// fail puts an entire WAN into cooldown (line-level fault).
func (s *router) fail(wan string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failLocked(wan, s.now())
}

func (s *router) failLocked(wan string, now time.Time) {
	cfg := s.currentConfig()
	if cfg.count() > 1 {
		cooldown := 20
		if cfg != nil {
			cooldown = cfg.Cooldown
		}
		s.cool[wan] = now.Add(time.Duration(cooldown) * time.Second)
		if s.halfOpen == nil {
			s.halfOpen = map[string]bool{}
		}
		s.halfOpen[wan] = false
		s.lineStatLocked(wan).lineFaults++
	}
	delete(s.observed, wan)
}

func (s *router) recordAttempt(wan string) {
	s.mu.Lock()
	s.lineStatLocked(wan).attempts++
	s.mu.Unlock()
}

func (s *router) recordNodeFault(epoch uint64, wan, host string, ip netip.Addr, dt time.Duration) {
	nodes.noteEpoch(epoch, nodeKey{wan, host, ip}, 0, dt, 0, true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch > 0 && epoch != s.currentEpochLocked() {
		return
	}
	if host == benchHost && s.benchmarkChoices[wan].ip == ip {
		delete(s.benchmarkChoices, wan)
	}
	s.lineStatLocked(wan).nodeFaults++
}

// recordDomainFault isolates failure to (WAN, Host) first, escalating to a
// whole-line cooldown only when local binding fails, half-open recovery fails,
// or >= 2 independent domains fail on the same WAN within 30 seconds.
func (s *router) recordDomainFault(epoch uint64, wan, host, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch > 0 && epoch != s.currentEpochLocked() {
		return
	}
	// Short bodies and corrupt blocks are object/node evidence. Even a
	// failure on every WAN for this object says nothing about other paths
	// on the same host. The caller already penalized the failed node.
	if kind == "short" || kind == "hash" {
		return
	}
	now := s.now()
	cfg := s.currentConfig()
	st := s.lineStatLocked(wan)
	st.domainFaults++
	if cfg.count() <= 1 {
		return
	}
	cooldown := 20
	if cfg != nil {
		cooldown = cfg.Cooldown
	}
	if s.domainCool == nil {
		s.domainCool = map[domainKey]domainBackoff{}
	}
	if host != "" {
		key := domainKey{wan, host}
		s.clearDomainLocked(key)
		s.domainCool[key] = domainBackoff{until: now.Add(time.Duration(cooldown) * time.Second)}
	}
	if s.domainFailures == nil {
		s.domainFailures = map[string]map[string]time.Time{}
	}
	byHost := s.domainFailures[wan]
	if byHost == nil {
		byHost = map[string]time.Time{}
		s.domainFailures[wan] = byHost
	}
	for h, t := range byHost {
		if now.Sub(t) > 30*time.Second {
			delete(byHost, h)
		}
	}
	if host != "" {
		byHost[host] = now
	}
	if kind == "binding" || (s.halfOpen != nil && s.halfOpen[wan]) || len(byHost) >= 2 {
		s.failLocked(wan, now)
	}
}

// Wake all followers to re-evaluate policy. With multiple trials, waiting
// only for the first ranked WAN would hide a faster recovery on another.
func (s *router) signalTrialLocked() {
	if s.trialChanged != nil {
		close(s.trialChanged)
		s.trialChanged = nil
	}
}

func (s *router) clearDomainLocked(key domainKey) {
	if trial := s.domainCool[key].trial; trial != nil {
		s.signalTrialLocked()
	}
	delete(s.domainCool, key)
}

// If a trial is cancelled or inconclusive, its successor may try again.
// The pointer identifies one reservation. A late completion cannot release a new one.
func (s *router) abandonTrial(trial *domainKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := *trial
	if b := s.domainCool[key]; b.trial == trial {
		s.signalTrialLocked()
		b.trial = nil
		s.domainCool[key] = b
	}
}

func (s *router) recordSuccess(epoch uint64, wan, host string, ttfb time.Duration, trial *domainKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch > 0 && epoch != s.currentEpochLocked() {
		return
	}
	st := s.lineStatLocked(wan)
	st.successes++
	if ttfb > 0 {
		st.ttfbMs = ttfb.Milliseconds()
	}
	st.egressVerified = true
	st.verifiedAt = time.Now().UnixMilli()
	key := domainKey{wan, host}
	if b, ok := s.domainCool[key]; ok {
		// A success that was already in flight when the fault was raised
		// must not erase the newer backoff.
		if trial == nil || trial != b.trial {
			return
		}
		s.clearDomainLocked(key)
	}
	delete(s.halfOpen, wan)
	if host != "" && s.domainFailures != nil && s.domainFailures[wan] != nil {
		delete(s.domainFailures[wan], host)
	}
}

func (s *router) onConfigApplied(snap *configSnapshot, isReset, epochChanged bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if isReset || !snap.Settings.enabled(s.preferred) {
		s.preferred = ""
		s.preferredUntil = time.Time{}
	}
	if isReset || epochChanged {
		nodes.resetEpoch(snap.PolicyEpoch)
		if s.scanCancel != nil {
			s.scanCancel()
		}
		s.cached = ranking{}
		s.measured = nil
		s.measuredAt = 0
		s.nodes = nil
		s.benchmarkChoices = nil
		s.goodAt = time.Time{}
		s.current = sel.Path{}
		s.since = time.Time{}
		clear(s.cool)
		clear(s.halfOpen)
		for key := range s.domainCool {
			s.clearDomainLocked(key)
		}
		clear(s.domainFailures)
		clear(s.observed)
		s.nextTest = time.Time{}
	}
}

// A demand-triggered background refresh is independent of the triggering
// request. Avoid traffic from idle containers, even after long idle periods.
func (s *router) refresh() (ranking, bool, uint64) {
	mem := s.readMem()
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.currentConfig()
	interval := 90
	if cfg != nil {
		interval = cfg.Interval
	}
	if !mem.Pressure && cfg.count() > 1 && (cfg == nil || cfg.AutoTest) &&
		now.Sub(s.cached.At) >= time.Duration(interval)*time.Second && s.scan == nil && !s.resolving {
		s.beginScan()
	}
	v := s.cached
	if len(v.Order) == 0 || now.Sub(v.At) > 5*time.Minute {
		v = ranking{Order: names}
	}
	return v, s.scan != nil, s.generation
}

// Select and reserve in one critical section. The single-flow preference
// retains probe hysteresis. Under load the measured per-flow rate is blended
// with a recent probe and divided by outstanding work on that WAN.
func (s *router) take(v ranking, tried map[string]bool) (string, []string, int) {
	wan, order, n, _ := s.reserveWithPolicy(context.Background(), v, "", "", false, tried, false)
	return wan, order, n
}

// Only the selected line enters a trial. Prefer another ready line over
// waiting. Followers without an alternative share a bounded wait and never
// issue an extra probe. Repair must not stall a still-usable stream.
func (s *router) reserveWithPolicy(ctx context.Context, v ranking, host, preferred string, strict bool, tried map[string]bool, repair bool) (string, []string, int, *domainKey) {
	var timeout <-chan time.Time
	for {
		if ctx.Err() != nil {
			return "", nil, 0, nil
		}
		var pending bool
		s.mu.Lock()
		wan, order, n := s.reserveLocked(v, host, preferred, strict, tried, repair, &pending)
		var trial *domainKey
		if wan != "" {
			key := domainKey{wan, host}
			if b, ok := s.domainCool[key]; ok {
				trial = &domainKey{wan, host}
				b.trial = trial
				s.domainCool[key] = b
			}
		}
		if wan != "" || !pending || repair {
			s.mu.Unlock()
			return wan, order, n, trial
		}
		if s.trialChanged == nil {
			s.trialChanged = make(chan struct{})
		}
		wait := s.trialChanged
		s.mu.Unlock()
		if timeout == nil {
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			timeout = timer.C
		}
		select {
		case <-ctx.Done():
			return "", nil, 0, nil
		case <-timeout:
			return "", nil, 0, nil
		case <-wait:
		}
	}
}

// Strict and automatic requests must pass the same health and trial checks.
func (s *router) reserveLocked(v ranking, host, policyPreferred string, strictLine bool, tried map[string]bool, repair bool, pending *bool) (string, []string, int) {
	now := s.now()
	if !s.preferredUntil.IsZero() && !now.Before(s.preferredUntil) {
		s.preferred = ""
		s.preferredUntil = time.Time{}
	}
	cfg := s.currentConfig()
	var order []string
	score := map[string]float64{}
	total := 0
	best := 0.0
	for _, w := range v.Order {
		total += s.active[w]
		if !cfg.enabled(w) || tried[w] || (strictLine && w != policyPreferred) {
			continue
		}
		if coolUntil, hasCool := s.cool[w]; hasCool && !coolUntil.IsZero() {
			if now.Before(coolUntil) {
				continue
			}
			// Line cooldown just expired: clear stale domain blocks and enter single-request half-open recovery.
			delete(s.cool, w)
			if s.halfOpen == nil {
				s.halfOpen = map[string]bool{}
			}
			s.halfOpen[w] = true
			for dk := range s.domainCool {
				if dk.wan == w {
					s.clearDomainLocked(dk)
				}
			}
			if s.domainFailures != nil {
				delete(s.domainFailures, w)
			}
		}
		if s.halfOpen != nil && s.halfOpen[w] && s.active[w] >= 1 {
			continue
		}
		if b, ok := s.domainCool[domainKey{w, host}]; ok {
			if now.Before(b.until) {
				continue
			}
			if b.trial != nil {
				*pending = true
				continue
			}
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
		if cfg != nil && len(cfg.LinePriorities) > 0 {
			if prio := cfg.LinePriorities[w]; prio != 0 {
				if weight > 0 {
					weight *= 1.0 + float64(prio)*0.002
				} else {
					weight += float64(prio) * 0.01
				}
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
			if best <= 0 {
				score[w] = 1
				if i == 0 {
					score[w] = 3
				}
				if cfg != nil && len(cfg.LinePriorities) > 0 {
					score[w] += float64(cfg.LinePriorities[w]) * 0.05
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
	} else if cfg != nil && len(cfg.LinePriorities) > 0 && best <= 0 {
		sort.SliceStable(order, func(i, j int) bool {
			return cfg.LinePriorities[order[i]] > cfg.LinePriorities[order[j]]
		})
	}
	// Precedence: manual/temporary s.preferred > original platform policyPreferred > automatic ranking.
	preferred := s.preferred
	if !repair && preferred == "" && policyPreferred != "" && cfg.enabled(policyPreferred) {
		preferred = policyPreferred
	}
	if !repair && preferred != "" {
		for i, line := range order {
			if line == preferred {
				copy(order[1:i+1], order[:i])
				order[0] = line
				break
			}
		}
	}
	w := order[0]
	s.active[w]++
	return w, order, total + 1
}

func preferredLineForHost(cfg *settings, host string) string {
	if cfg == nil || len(cfg.Platforms) == 0 {
		return ""
	}
	if pid := platformIDForHost(host); pid != "" {
		return cfg.Platforms[pid].PreferredLine
	}
	return ""
}

func platformIDForHost(host string) string {
	spec, found, excluded := matchPlatformForAuthority(host)
	if !found || excluded {
		return ""
	}
	return spec.ID
}

func (s *router) finish(w string, n int64, dt time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[w]--
	if n > 0 && s.halfOpen != nil {
		delete(s.halfOpen, w)
	}
	if n < 1<<20 || dt <= 0 || time.Now().Before(s.cool[w]) {
		return
	}
	rate := float64(n) * 8 / 1e6 / dt.Seconds()
	if t := s.observed[w]; t.speed > 0 && time.Since(t.at) < 2*time.Minute {
		rate = 0.75*t.speed + 0.25*rate
	}
	s.observed[w] = sample{rate, time.Now()}
}

// Caller holds the routing lock. Both automatic and manual probes share this slot.
// Each scan binds to the active PolicyEpoch at start; stale results are discarded.
func (s *router) beginScan() {
	done := make(chan struct{})
	s.scan = done
	st := s.activeStore()
	epoch := uint64(1)
	baseCtx := context.Background()
	if s.dashboard != nil {
		baseCtx = s.dashboard.tracing(baseCtx, "test")
	} else if st != nil {
		baseCtx = st.withContext(baseCtx)
	}
	if st != nil {
		epoch = st.epoch()
	}
	scanCtx, cancel := context.WithCancel(baseCtx)
	s.scanCancel = cancel
	go func() {
		defer cancel()
		cs := s.probe(scanCtx)
		s.mu.Lock()
		defer s.mu.Unlock()
		curEpoch := s.currentEpochLocked()
		if epoch == curEpoch {
			s.update(time.Now(), cs)
			s.generation++
		} else {
			s.staleDrops++
			if st != nil {
				st.recordAudit("scheduler", "system", "discard_stale_scan", st.version(), curEpoch,
					fmt.Sprintf("discarded outdated probe from policy_epoch=%d (current=%d)", epoch, curEpoch))
			}
		}
		if s.scan == done {
			s.scan = nil
			s.scanCancel = nil
		}
		close(done)
	}()
}
