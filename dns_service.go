package main

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type dnsRecord struct {
	At          int64    `json:"at"`
	SourceKind  string   `json:"sourceKind"` // "proxy"
	Client      string   `json:"client"`
	Domain      string   `json:"domain"`
	QType       string   `json:"qtype"`
	Line        string   `json:"line"`
	Resolver    string   `json:"resolver"`
	Answers     []string `json:"answers"`
	Millis      int64    `json:"millis"`
	CacheHit    bool     `json:"cacheHit"`
	TTLSeconds  int      `json:"ttlSeconds"`
	MatchedRule string   `json:"matchedRule"`
	Action      string   `json:"action"`
	RCode       string   `json:"rcode,omitempty"`
	Reason      string   `json:"reason"`
}

type dnsEngine struct {
	mu                 sync.Mutex
	records            []dnsRecord
	plainUpstreamCount atomic.Uint64
}

var dnsSvc = &dnsEngine{}

func (e *dnsEngine) addRecord(r dnsRecord) {
	e.mu.Lock()
	defer e.mu.Unlock()
	const maxRecords = 240
	if len(e.records) < maxRecords {
		e.records = append(e.records, dnsRecord{})
	}
	copy(e.records[1:], e.records)
	e.records[0] = r
}

func (e *dnsEngine) snapshotRecords() []dnsRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.records)
}

func (e *dnsEngine) clearRecords() {
	e.mu.Lock()
	e.records = nil
	e.mu.Unlock()
}

func findBestDNSRule(rules []dnsRule, host string) (*dnsRule, bool) {
	var best *dnsRule
	bestScore := -1
	for i := range rules {
		r := &rules[i]
		if !r.Enabled {
			continue
		}
		p := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(r.Pattern)), ".")
		score := -1
		switch {
		case p == host && !strings.HasPrefix(p, "*"):
			score = 10000 + len(p)
		case strings.HasPrefix(p, "*."):
			suffix := p[1:]
			if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
				score = 5000 + len(suffix)
			}
		case strings.HasPrefix(p, "*"):
			root := p[1:]
			if host == root || strings.HasSuffix(host, "."+root) {
				score = 2000 + len(root)
			}
		}
		if score > bestScore {
			bestScore = score
			best = r
		}
	}
	return best, best != nil
}
