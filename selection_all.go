package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"time"

	cat "github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
)

// Fixed per-group authorities. The request may select lines and repetition
// count or catalog subset, never an external address, path, token, arbitrary Host or non-standard port.
const psNetworkHost = "gst.prod.dl.playstation.net"

type sweepDomain struct {
	Finalists                          []finalist
	Expires                            int64
	Hit                                *hitResult
	Skipped                            int
	Host                               string
	Groups                             []string
	Nodes, Total, Done, Passed, Failed int
	ResponseOnly                       bool
	Best                               *nodeProbeResult
	ByLine                             map[string]nodeProbeResult
	addresses                          []netip.Addr
	// Row-major by address, then requested line. Zero is pending, -1 failed,
	// -2 response-only. At most 250000 cells, never copied in status polls.
	matrix  []float64
	details []probeDetail
	Counts  map[string]lineSamples
}

type sweepState struct {
	TopThree, Retesting                                              bool
	RetestMax, Retested                                              int
	SkippedGroups                                                    []string
	Reserve                                                          int
	Rechecking                                                       bool
	Domains                                                          []sweepDomain
	Entries, IPv6, Rejected, MissingGroups, Duplicates, MiB, Batches int
	Current, Batch, Responses                                        int
	Bytes                                                            int64
	Waiting                                                          bool
	Fingerprint                                                      string
}

func sweepHosts(key string) []string {
	switch key {
	case "XboxCn1":
		return []string{benchHost, "assets2.xboxlive.cn", "d1.xboxlive.cn", "d2.xboxlive.cn"}
	case "XboxCn2":
		return []string{"dlassets.xboxlive.cn", "dlassets2.xboxlive.cn"}
	case "Akamai", "AkamaiV2", "XboxApp", "Ps":
		id := map[string]string{"Akamai": "xbox-global", "AkamaiV2": "xbox-global", "XboxApp": "ms-store", "Ps": "playstation"}[key]
		for _, p := range builtinPlatforms {
			if p.ID == id {
				if key == "Ps" {
					return append([]string{psNetworkHost}, p.Domains...)
				}
				return p.Domains
			}
		}
	}
	return nil
}

// Region filters refer to catalog labels, never to client-supplied addresses.
// Keep the country in the key: two countries can share a province name.
func regionKey(e cat.Entry) string {
	country, province := e.Country, e.Province
	if country == "" {
		country = "未知国家"
	}
	switch province {
	case "香港特别行政区":
		province = "香港"
	case "澳门特别行政区":
		province = "澳门"
	case "":
		province = "未标注"
	}
	return country + " / " + province
}

func (s *server) planAll(q selectionRequest, cfg *settings, ep uint64) (*sweepState, error) {
	if len(q.IPs) != 0 || len(q.Lines) == 0 || len(q.Lines) > len(names) || (q.Samples != 1 && q.Samples != 3) {
		return nil, errors.New("请选择启用线路和测试次数")
	}
	for i, l := range q.Lines {
		if !slices.Contains(names, l) || !cfg.enabled(l) || slices.Contains(q.Lines[:i], l) {
			return nil, errors.New("出口不可用或重复")
		}
	}
	for i, key := range q.Groups {
		if !slices.Contains(cat.Keys, key) || slices.Contains(q.Groups[:i], key) {
			return nil, errors.New("地址组无效或重复")
		}
	}
	for _, filters := range []map[string][]string{q.Regions, q.Carriers} {
		if !validFilters(filters) {
			return nil, errors.New("地区或运营商筛选无效")
		}
		for k := range filters {
			if len(q.Groups) > 0 && !slices.Contains(q.Groups, k) || q.Domain != "" && !slices.Contains(sweepHosts(k), q.Domain) || len(q.Selected) > 0 {
				return nil, errors.New("筛选与测试范围不匹配")
			}
		}
	}
	if len(q.Selected) > 32 || (len(q.Selected) > 0 && q.Domain == "") {
		return nil, errors.New("请选择同一域名下的 1 至 32 个节点")
	}
	chosen := make(map[string]bool)
	for _, addr := range q.Selected {
		if _, ok := chosen[addr]; ok {
			return nil, errors.New("重复节点")
		}
		chosen[addr] = false
	}
	var groups []cat.Group
	raw := s.hub.catalog()
	if json.Unmarshal(raw, &groups) != nil {
		return nil, errors.New("地址库无效")
	}
	p := &sweepState{}
	// Merge both Akamai lists only within the same authority.
	byHost := map[string]int{}
	seen := map[string]map[netip.Addr]bool{}
	digest := sha256.New()
	digest.Write(raw)
	fmt.Fprintf(digest, "/%d/%q/%d", ep, q.Lines, q.Samples)
	fmt.Fprintf(digest, "/%q/%q/%q", q.Groups, q.Domain, q.Selected)
	for _, key := range cat.Keys {
		if len(q.Groups) > 0 && !slices.Contains(q.Groups, key) || q.Domain != "" && !slices.Contains(sweepHosts(key), q.Domain) {
			continue
		}
		var entries []cat.Entry
		for _, g := range groups {
			if g.Key == key {
				entries = g.Entries
				break
			}
		}
		if key == "XboxCn1" {
			entries = nil
			for _, v := range s.unifiedPool() {
				entries = append(entries, v.Entry)
			}
		}
		// Apply the filter before merging Akamai groups and computing budgets.
		areas, carriers := q.Regions[key], q.Carriers[key]
		scoped := len(areas) > 0 || len(carriers) > 0
		if scoped {
			fmt.Fprintf(digest, "/filters/%s/%q/%q/%t", key, areas, carriers, q.SkipEmpty)
			allowed, providers := map[string]bool{}, map[string]bool{}
			for _, v := range areas {
				allowed[v] = false
			}
			for _, v := range carriers {
				providers[v] = false
			}
			filtered := make([]cat.Entry, 0, len(entries))
			for _, e := range entries {
				areaOK, ispOK := len(areas) == 0, len(carriers) == 0
				for _, v := range []string{regionKey(e), cityKey(e)} {
					if _, ok := allowed[v]; ok {
						allowed[v] = true
						areaOK = true
					}
				}
				for _, v := range nodeCarriers(e) {
					if _, ok := providers[v]; ok {
						providers[v] = true
						ispOK = true
					}
				}
				if areaOK && ispOK {
					filtered = append(filtered, e)
				}
			}
			if !q.SkipEmpty {
				for _, m := range []map[string]bool{allowed, providers} {
					for _, present := range m {
						if !present {
							return nil, errors.New("地区或运营商不在该地址组")
						}
					}
				}
			}
			entries = filtered
			if len(entries) == 0 {
				if !q.SkipEmpty {
					return nil, errors.New("该组没有匹配的节点")
				}
				p.SkippedGroups = append(p.SkippedGroups, key)
				continue
			}
		}
		if len(entries) == 0 {
			p.MissingGroups++
			continue
		}

		var ips []netip.Addr
		for _, item := range entries {
			if len(chosen) > 0 {
				if _, ok := chosen[item.IP]; !ok {
					continue
				}
			}
			p.Entries++
			ip, err := netip.ParseAddr(item.IP)
			if err == nil && ip.Is6() && !ip.Is4In6() {
				p.IPv6++
				continue
			}
			if err != nil || !public(ip) {
				p.Rejected++
				continue
			}
			if len(chosen) > 0 {
				chosen[item.IP] = true
			}
			ips = append(ips, ip)
		}
		if len(ips) == 0 && scoped {
			if q.SkipEmpty {
				p.SkippedGroups = append(p.SkippedGroups, key)
				continue
			}
			return nil, fmt.Errorf("%s 所选地区没有可测 IPv4 节点", key)
		}
		for _, host := range sweepHosts(key) {
			if q.Domain != "" && host != q.Domain {
				continue
			}
			idx, ok := byHost[host]
			if !ok {
				idx = len(p.Domains)
				byHost[host] = idx
				seen[host] = map[netip.Addr]bool{}
				uri, seconds := probeTarget(host)
				fmt.Fprintf(digest, "/target/%s/%q/%d", host, uri, seconds)
				p.Domains = append(p.Domains, sweepDomain{Host: host, ResponseOnly: uri == ""})
			}
			d := &p.Domains[idx]
			d.Groups = append(d.Groups, key)
			for _, ip := range ips {
				if seen[host][ip] {
					p.Duplicates++
					continue
				}
				seen[host][ip] = true
				d.addresses = append(d.addresses, ip)
				fmt.Fprintf(digest, "/%s/%s", host, ip)
			}
		}
	}
	for _, ok := range chosen {
		if !ok {
			return nil, errors.New("所选地址不在该域名的可测节点中")
		}
	}
	if q.TopThree && q.Samples != 1 {
		return nil, errors.New("前三复测仅支持单次初筛")
	}
	p.TopThree = q.TopThree
	fmt.Fprintf(digest, "/runoff/%t", q.TopThree)
	n := len(q.Lines) * q.Samples
	batchSize := min(32, 96/n)
	total := 0
	for i := range p.Domains {
		d := &p.Domains[i]
		d.Nodes = len(d.addresses)
		if d.Host == benchHost && d.Nodes > 0 {
			p.Reserve = 1
		}
		d.Total = d.Nodes * n
		total += d.Total
		p.Batches += (d.Nodes + batchSize - 1) / batchSize
		if d.ResponseOnly {
			p.Responses += d.Total
		} else {
			p.MiB += d.Total
			if q.TopThree {
				p.RetestMax += 3 * min(3, d.Nodes*len(q.Lines))
			}
		}
	}
	if total == 0 {
		return nil, errors.New("没有匹配的可测 IPv4 节点，请调整筛选或更新地址库")
	}
	if total+p.RetestMax > 250000 {
		return nil, errors.New("任务超过 250000 个样本，请减少出口或次数")
	}
	p.Fingerprint = fmt.Sprintf("%x", digest.Sum(nil))
	return p, nil
}

func (s *server) beginAll(q selectionRequest) error {
	st := s.activeStore()
	ctx := st.withContext(context.Background())
	ep := epochFrom(ctx, st.epoch())
	cfg := configFrom(ctx)
	h := &s.hub
	h.mu.Lock()
	stamp := h.lists.Updated
	h.mu.Unlock()
	p, err := s.planAll(q, cfg, ep)
	if err != nil {
		return err
	}
	if q.Fingerprint != p.Fingerprint {
		return errors.New("地址库、策略或线路有变动，请重新确认流量")
	}
	if cfg.Paused || !s.idleForTest() {
		return errors.New("请等待代理空闲")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.trial.Running || h.trial.Verifying || h.trial.Applied || st.epoch() != ep || stamp != h.lists.Updated || s.manualProbe.Load() {
		return errors.New("任务冲突，请稍后重试")
	}
	ctx, cancel := context.WithTimeout(ctx, 48*time.Hour)
	h.next = max(h.next+1, time.Now().UnixMicro())
	t := trialState{ID: h.next, Epoch: ep, Lines: slices.Clone(q.Lines), Samples: q.Samples, Total: p.MiB + p.Responses, Running: true, All: p}
	for i := range p.Domains {
		d := &p.Domains[i]
		d.ByLine = make(map[string]nodeProbeResult)
		d.matrix = make([]float64, d.Nodes*len(t.Lines))
		d.details = make([]probeDetail, d.Total)
		d.Counts = make(map[string]lineSamples)
	}
	h.trial = t
	h.cancel = cancel
	go s.executeAll(ctx, cancel, t)
	return nil
}

// Wait for short background measurements or active downloads. An epoch change
// always invalidates the plan. Never run a backlog of concurrent probes.
func (s *server) waitForIdle(ctx context.Context, ep uint64) bool {
	for ctx.Err() == nil && s.activeStore().epoch() == ep {
		ready := s.idleForTest()
		s.hub.mu.Lock()
		s.hub.trial.All.Waiting = !ready
		s.hub.mu.Unlock()
		if ready {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	return false
}

func (s *server) sweepSample(ctx context.Context, d *sweepDomain, line string, ip netip.Addr) nodeProbeResult {
	h := &s.hub
	h.mu.Lock()
	skip := h.cooling.active(h.trial.Epoch, nodeKey{line, d.Host, ip}, time.Now())
	h.mu.Unlock()
	if skip {
		return nodeProbeResult{WAN: line, Host: d.Host, IP: ip.String(), Error: "cooldown"}
	}
	uri, seconds := probeTarget(d.Host)
	if uri != "" {
		return s.runNodeProbes(ctx, line, d.Host, []netip.Addr{ip}, seconds, true)[0]
	}
	// The Microsoft Store requires an expiring product URL. Do not distribute
	// signed URLs to a node list. Only report a response, never throughput.
	sub, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	resp, _, err := s.dialCandidate(sub, line, d.Host, "HEAD", "/", http.Header{}, ip, 1)
	r := nodeProbeResult{Host: d.Host, WAN: line, IP: ip.String(), DiagnosticOnly: true, TTFBMs: time.Since(start).Milliseconds()}
	if err == nil {
		resp.Body.Close()
		r.StatusCode = resp.StatusCode
		r.OK = true
	} else {
		r.Error = probeFailure(sub, err, false)
	}
	r.ElapsedMs = time.Since(start).Milliseconds()
	return r
}

func medianProbe(samples []nodeProbeResult, requireDigest bool) nodeProbeResult {
	for _, v := range samples {
		if !v.OK || (requireDigest && !v.VerifiedSHA256) {
			return v
		}
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i].SpeedMbps < samples[j].SpeedMbps })
	return samples[len(samples)/2]
}

func (s *server) executeAll(ctx context.Context, cancel context.CancelFunc, t trialState) {
	defer cancel()
	h := &s.hub
	p := t.All
	var chosen *nodeProbeResult
	var at time.Time
	defer func() {
		h.mu.Lock()
		defer func() {
			done := h.trial
			// Detach the immutable finalists from live per-domain hit telemetry.
			snapshot := *done.All
			snapshot.Domains = slices.Clone(done.All.Domains)
			done.All = &snapshot
			h.mu.Unlock()
			s.picker.learn(done)
		}()
		h.cancel = nil
		h.trial.Running = false
		p.Waiting = false
		p.Rechecking = false
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			h.trial.Problem = "已达到任务时限"
		case ctx.Err() != nil:
			h.trial.Problem = "已停止"
		case t.Epoch != s.activeStore().epoch():
			h.trial.Problem = "策略已变更"
		case h.trial.Done != h.trial.Total:
			h.trial.Problem = "任务未完成"
		case chosen != nil:
			h.trial.Winner = chosen
			h.trial.Expires = at.Add(100 * time.Second).UnixMilli()
		}
	}()
	size := min(32, 96/(len(t.Lines)*t.Samples))
	// Finish with the one domain eligible for a verified, one-shot application.
	for i := len(p.Domains) - 1; i >= 0; i-- {
		d := &p.Domains[i]
		var top []finalist
		offset := 0
		for batch := range slices.Chunk(d.addresses, size) {
			start := offset
			offset += len(batch)
			h.mu.Lock()
			p.Current = i
			p.Batch++
			h.mu.Unlock()
			readings := make([][]nodeProbeResult, len(batch)*len(t.Lines))
			for round := 0; round < t.Samples; round++ {
				for j, ip := range batch {
					for k, line := range t.Lines {
						if !s.waitForIdle(ctx, t.Epoch) {
							return
						}
						r := s.sweepSample(ctx, d, line, ip)
						pos := j*len(t.Lines) + k
						if round > 0 && !d.ResponseOnly && r.OK && readings[pos][0].OK && readings[pos][0].digest != r.digest {
							r.OK = false
							r.Error = "content_changed"
						}
						readings[pos] = append(readings[pos], r)
						h.mu.Lock()
						p.Bytes += r.Bytes
						if ctx.Err() != nil || t.Epoch != s.activeStore().epoch() {
							h.mu.Unlock()
							return
						}

						d.Done++
						h.trial.Done++
						idx := (start+j)*len(t.Lines) + k
						d.details[idx*t.Samples+round] = detailOf(r)
						c := d.Counts[line]
						switch {
						case r.Error == "cooldown":
							c.Skipped++
						case !r.OK || d.Host == benchHost && !r.VerifiedSHA256:
							c.Failed++
						case d.ResponseOnly:
							c.Response++
						default:
							c.Download++
						}
						d.Counts[line] = c
						if round == t.Samples-1 {
							v := medianProbe(readings[pos], d.Host == benchHost)
							h.cooling.note(t.Epoch, nodeKey{line, d.Host, ip}, v, time.Now())
							if !v.OK || (d.Host == benchHost && !v.VerifiedSHA256) {
								d.matrix[(start+j)*len(t.Lines)+k] = -1
								if v.Error == "cooldown" {
									d.Skipped++
								} else {
									d.Failed++
								}
							} else {
								d.Passed++
								score := v.SpeedMbps
								if d.ResponseOnly {
									score = -2
								} else if old, ok := d.ByLine[line]; !ok || old.SpeedMbps < v.SpeedMbps {
									d.ByLine[line] = v
								}
								d.matrix[(start+j)*len(t.Lines)+k] = score
								if p.TopThree && !d.ResponseOnly {
									top = keepThree(top, v)
								}
								if !d.ResponseOnly && (d.Best == nil || v.SpeedMbps > d.Best.SpeedMbps) {
									d.Best = &v
									d.Expires = time.Now().Add(100 * time.Second).UnixMilli()
									if !p.TopThree && d.Host == benchHost && v.VerifiedSHA256 {
										chosen = &v
										at = time.Now()
									}
								}
							}
						}
						h.mu.Unlock()
					}
				}
			}
		}
		if p.TopThree && len(top) > 0 {
			if !s.runoff(ctx, t, d, top) {
				return
			}
			h.mu.Lock()
			if d.Best != nil {
				d.Expires = time.Now().Add(100 * time.Second).UnixMilli()
				if d.Host == benchHost {
					chosen = d.Best
					at = time.Now()
				}
			}
			h.mu.Unlock()
		}
	}
	// A long sweep can outlive the short validity window of its winner.
	// Do not extend it unless the identical first block verifies again.
	if chosen != nil && time.Since(at) > 50*time.Second {
		h.mu.Lock()
		h.trial.Total++
		p.Rechecking = true
		h.mu.Unlock()
		if !s.waitForIdle(ctx, t.Epoch) {
			return
		}
		result := s.sweepSample(ctx, &sweepDomain{Host: benchHost}, chosen.WAN, netip.MustParseAddr(chosen.IP))
		h.mu.Lock()
		p.Rechecking = false
		p.Bytes += result.Bytes
		h.trial.Done++
		h.mu.Unlock()
		if !result.OK || !result.VerifiedSHA256 {
			chosen = nil
		} else {
			at = time.Now()
		}
	}
}
