package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type snapshotKey struct{}

type configSnapshot struct {
	Settings    *settings
	Version     uint64
	PolicyEpoch uint64
	UpdatedAt   int64
	Action      string
}

type auditEntry struct {
	Seq         uint64 `json:"seq"`
	At          int64  `json:"at"`
	Actor       string `json:"actor"`
	Role        string `json:"role"`
	Action      string `json:"action"`
	Version     uint64 `json:"version"`
	PolicyEpoch uint64 `json:"policyEpoch"`
	Summary     string `json:"summary"`
}

type configDiffItem struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
	Impact string `json:"impact"` // "policy" or "runtime"
}

const maxSettingsBytes = 262144 // 256 KiB consistent read/write ceiling (comfortably holds 512 rules)

var errListenerConflict = errors.New("listener port conflict or bind failure")

type configStore struct {
	applyMu   sync.Mutex // serialize resource preparation, publication and activation
	mu        sync.Mutex
	current   atomic.Pointer[configSnapshot]
	snapshots []configSnapshot
	path      string
	maxBytes  int
	auditMu   sync.Mutex
	auditSeq  uint64
	audits    []auditEntry
}

func newConfigStore() *configStore {
	st := &configStore{}
	initSnap := configSnapshot{
		Settings:    cloneSettings(defaults()),
		Version:     1,
		PolicyEpoch: 1,
		UpdatedAt:   time.Now().UnixMilli(),
		Action:      "init",
	}
	st.current.Store(&initSnap)
	st.snapshots = []configSnapshot{cloneSnapshot(initSnap)}
	return st
}

func cloneSettings(c *settings) *settings {
	if c == nil {
		return nil
	}
	cp := *c
	cp.Lines = maps.Clone(c.Lines)
	if cp.Lines == nil {
		cp.Lines = map[string]lineSetting{}
	}
	cp.Original = maps.Clone(c.Original)
	if cp.Original == nil {
		cp.Original = map[string]bool{}
	}
	if c.LinePriorities != nil {
		cp.LinePriorities = maps.Clone(c.LinePriorities)
	}
	if c.LineResolvers != nil {
		cp.LineResolvers = maps.Clone(c.LineResolvers)
	}
	if c.DNSRules != nil {
		cp.DNSRules = make([]dnsRule, len(c.DNSRules))
		for i, r := range c.DNSRules {
			r.Addresses = slices.Clone(r.Addresses)
			cp.DNSRules[i] = r
		}
	}
	if c.Platforms != nil {
		cp.Platforms = maps.Clone(c.Platforms)
	}
	return &cp
}

func cloneSnapshot(s configSnapshot) configSnapshot {
	s.Settings = cloneSettings(s.Settings)
	return s
}

func (st *configStore) snapshot() *configSnapshot {
	if st == nil {
		return nil
	}
	return st.current.Load()
}

func (st *configStore) config() *settings {
	if st == nil {
		return nil
	}
	if snap := st.current.Load(); snap != nil {
		return snap.Settings
	}
	return nil
}

func (st *configStore) epoch() uint64 {
	if st == nil {
		return 1
	}
	if snap := st.current.Load(); snap != nil {
		return snap.PolicyEpoch
	}
	return 1
}

func (st *configStore) version() uint64 {
	if st == nil {
		return 1
	}
	if snap := st.current.Load(); snap != nil {
		return snap.Version
	}
	return 1
}

func (st *configStore) saving() bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.path != ""
}

func (st *configStore) withContext(ctx context.Context) context.Context {
	if st == nil {
		return ctx
	}
	snap := st.snapshot()
	if snap == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, settingsKey{}, snap.Settings)
	ctx = context.WithValue(ctx, snapshotKey{}, snap)
	return ctx
}

func snapshotFrom(ctx context.Context) *configSnapshot {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(snapshotKey{}).(*configSnapshot)
	return s
}

func epochFrom(ctx context.Context, fallback uint64) uint64 {
	if s := snapshotFrom(ctx); s != nil && s.PolicyEpoch > 0 {
		return s.PolicyEpoch
	}
	if fallback > 0 {
		return fallback
	}
	return 1
}

// sameRoutingPolicy returns true only when line membership, resolver bindings,
// domain mappings, DNS rules, and platform policies are semantically identical.
// Pure display edits (labels, theme/lang, concurrency/queue limits, logging)
// return true so existing speed measurements are preserved.
func sameRoutingPolicy(a, b *settings) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Resolver != b.Resolver || a.DoHMode != b.DoHMode || a.DoHServer != b.DoHServer {
		return false
	}
	for _, n := range names {
		if a.enabled(n) != b.enabled(n) {
			return false
		}
	}
	for h := range hosts {
		if a.Original[h] != b.Original[h] {
			return false
		}
	}
	if !maps.Equal(a.LinePriorities, b.LinePriorities) {
		return false
	}
	if !maps.Equal(a.LineResolvers, b.LineResolvers) {
		return false
	}
	if !slices.EqualFunc(a.DNSRules, b.DNSRules, equalDNSRule) {
		return false
	}
	if !maps.Equal(a.Platforms, b.Platforms) {
		return false
	}
	return true
}

func formatDNSRuleSummary(r dnsRule) string {
	target := strings.Join(r.Addresses, ",")
	if r.Mode == "upstream" || r.Mode == "doh" {
		target = r.Resolver
		if target == "" {
			target = "default"
		}
	} else if r.Mode == "empty" {
		target = "NODATA"
	}
	return fmt.Sprintf("enabled=%t mode=%s target=[%s] note=%q", r.Enabled, r.Mode, target, r.Note)
}

func diffSettings(a, b *settings) []configDiffItem {
	var diffs []configDiffItem
	if a == nil || b == nil {
		return diffs
	}
	add := func(field, before, after, impact string) {
		if before != after {
			diffs = append(diffs, configDiffItem{Field: field, Before: before, After: after, Impact: impact})
		}
	}
	for _, n := range names {
		la, lb := a.Lines[n], b.Lines[n]
		add("lines."+n+".enabled", fmt.Sprint(la.Enabled), fmt.Sprint(lb.Enabled), "policy")
		add("lines."+n+".label", la.Label, lb.Label, "runtime")
	}
	add("resolver", a.Resolver, b.Resolver, "policy")
	add("dohMode", a.DoHMode, b.DoHMode, "policy")
	add("dohServer", a.DoHServer, b.DoHServer, "policy")
	add("parallel", fmt.Sprint(a.Parallel), fmt.Sprint(b.Parallel), "runtime")
	add("queue", fmt.Sprint(a.Queue), fmt.Sprint(b.Queue), "runtime")
	add("interval", fmt.Sprint(a.Interval), fmt.Sprint(b.Interval), "runtime")
	add("cooldown", fmt.Sprint(a.Cooldown), fmt.Sprint(b.Cooldown), "runtime")
	add("autoTest", fmt.Sprint(a.AutoTest), fmt.Sprint(b.AutoTest), "runtime")
	add("slowRepair", fmt.Sprint(a.SlowRepair), fmt.Sprint(b.SlowRepair), "runtime")
	add("paused", fmt.Sprint(a.Paused), fmt.Sprint(b.Paused), "runtime")
	add("log", fmt.Sprint(a.Log), fmt.Sprint(b.Log), "runtime")
	for h := range hosts {
		add("original."+h, fmt.Sprint(a.Original[h]), fmt.Sprint(b.Original[h]), "policy")
	}
	if !maps.Equal(a.LinePriorities, b.LinePriorities) {
		ba, _ := json.Marshal(a.LinePriorities)
		bb, _ := json.Marshal(b.LinePriorities)
		add("linePriorities", string(ba), string(bb), "policy")
	}
	if !maps.Equal(a.LineResolvers, b.LineResolvers) {
		ba, _ := json.Marshal(a.LineResolvers)
		bb, _ := json.Marshal(b.LineResolvers)
		add("lineResolvers", string(ba), string(bb), "policy")
	}
	if !slices.EqualFunc(a.DNSRules, b.DNSRules, equalDNSRule) {
		mapA := make(map[string]dnsRule, len(a.DNSRules))
		var keys []string
		seenK := map[string]bool{}
		for _, r := range a.DNSRules {
			k := normalizeRulePatternKey(r.Pattern)
			mapA[k] = r
			if !seenK[k] {
				seenK[k] = true
				keys = append(keys, k)
			}
		}
		mapB := make(map[string]dnsRule, len(b.DNSRules))
		for _, r := range b.DNSRules {
			k := normalizeRulePatternKey(r.Pattern)
			mapB[k] = r
			if !seenK[k] {
				seenK[k] = true
				keys = append(keys, k)
			}
		}
		for _, k := range keys {
			ra, okA := mapA[k]
			rb, okB := mapB[k]
			switch {
			case okA && !okB:
				add("dnsRules."+k, formatDNSRuleSummary(ra), "(deleted)", "policy")
			case !okA && okB:
				add("dnsRules."+k, "(none)", formatDNSRuleSummary(rb), "policy")
			case okA && okB && !equalDNSRule(ra, rb):
				add("dnsRules."+k, formatDNSRuleSummary(ra), formatDNSRuleSummary(rb), "policy")
			}
		}
	}
	if !maps.Equal(a.Platforms, b.Platforms) {
		ba, _ := json.Marshal(a.Platforms)
		bb, _ := json.Marshal(b.Platforms)
		add("platforms", string(ba), string(bb), "policy")
	}
	return diffs
}

func (st *configStore) byteLimit() int {
	if st != nil && st.maxBytes > 0 {
		return st.maxBytes
	}
	return maxSettingsBytes
}

func decodeSettingsBytes(data []byte) (*settings, error) {
	return decodeSettingsBytesWithLimit(data, maxSettingsBytes)
}

func decodeSettingsBytesWithLimit(data []byte, maxLim int) (*settings, error) {
	if maxLim <= 0 {
		maxLim = maxSettingsBytes
	}
	if len(data) == 0 {
		return nil, errors.New("empty settings file")
	}
	if len(data) > maxLim {
		return nil, fmt.Errorf("settings file (%d bytes) exceeds %d byte limit", len(data), maxLim)
	}
	var c settings
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	c.normalize()
	if err := c.validateReason(); err != nil {
		return nil, fmt.Errorf("invalid proxy settings file: %w", err)
	}
	return &c, nil
}

// encodeVerifiedSettings marshals c and verifies it passes the exact startup
// size and validation loader before any write or commit is permitted.
func encodeVerifiedSettings(c *settings, maxLim int) ([]byte, error) {
	if c == nil {
		return nil, errInvalidConfig
	}
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	if _, err := decodeSettingsBytesWithLimit(data, maxLim); err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidConfig, err)
	}
	return data, nil
}

// Metadata is kept in the same atomic file as settings. The flat layout
// remains readable by older releases and never trusts a client-supplied revision.
type persistedSettings struct {
	*settings
	Revision uint64 `json:"_revision"`
	Epoch    uint64 `json:"_epoch"`
}

func diskMetadata(data []byte) (rev, epoch uint64) {
	var m struct {
		Revision uint64 `json:"_revision"`
		Epoch    uint64 `json:"_epoch"`
	}
	if json.Unmarshal(data, &m) != nil || m.Revision >= 1<<53-1 {
		return 0, 0
	}
	return m.Revision, m.Epoch
}
func encodeSnapshot(c *settings, rev, epoch uint64, limit int) ([]byte, error) {
	data, err := json.Marshal(persistedSettings{c, rev, epoch})
	if err != nil {
		return nil, err
	}
	if _, err = decodeSettingsBytesWithLimit(data, limit); err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidConfig, err)
	}
	return data, nil
}

func (st *configStore) load(path string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.path = path
	lim := st.byteLimit()

	primaryData, primaryReadErr := os.ReadFile(path)
	primaryExists := !errors.Is(primaryReadErr, os.ErrNotExist)
	if primaryReadErr != nil && primaryExists {
		return primaryReadErr
	}

	prevData, prevReadErr := os.ReadFile(path + ".prev")
	prevExists := !errors.Is(prevReadErr, os.ErrNotExist)
	var prevSettings *settings
	if prevReadErr == nil {
		prevSettings, _ = decodeSettingsBytesWithLimit(prevData, lim)
	}

	if !primaryExists && !prevExists {
		// Fresh first boot with no persisted state: single initial snapshot, no synthetic rollback target.
		cur := st.current.Load()
		if cur != nil {
			st.snapshots = []configSnapshot{cloneSnapshot(*cur)}
		}
		return nil
	}

	var loaded *settings
	action := "load"
	needHealPrimary := false

	if primaryExists {
		c, parseErr := decodeSettingsBytesWithLimit(primaryData, lim)
		// A deployment conflict is not corruption. The old image must be able
		// to reopen these unchanged files after a failed upgrade.
		if errors.Is(parseErr, errDeploymentConflict) {
			return parseErr
		}
		if parseErr == nil {
			loaded = c
		} else {
			if prevSettings == nil {
				return parseErr
			}
			loaded = prevSettings
			prevSettings = nil // .prev became our active recovered snapshot
			action = "load_recovered_prev"
			needHealPrimary = true
		}
	} else {
		// Primary missing while .prev exists
		if prevSettings == nil {
			return errors.New("persisted backup settings file is unreadable or corrupted")
		}
		loaded = prevSettings
		prevSettings = nil
		action = "load_recovered_prev"
		needHealPrimary = true
	}

	st.snapshots = nil
	ver, epoch := diskMetadata(primaryData)
	pv, pe := diskMetadata(prevData)
	if needHealPrimary || ver == 0 || ver <= pv {
		// Legacy files and recovered snapshots get a fresh JS-safe generation.
		ver = max(pv+1, uint64(time.Now().UnixMicro()))
		epoch = max(uint64(1), pe+1)
		if needHealPrimary {
			healed, err := encodeSnapshot(loaded, ver, epoch, lim)
			if err != nil {
				return err
			}
			if err := atomicWriteBytes(path, healed); err != nil {
				return fmt.Errorf("repair settings: %w", err)
			}
		}
	}
	if prevSettings != nil {
		if pv == 0 {
			pv = ver - 1
		}
		st.pushSnapshotLocked(configSnapshot{Settings: cloneSettings(prevSettings), Version: pv, PolicyEpoch: max(pe, uint64(1)), UpdatedAt: time.Now().UnixMilli(), Action: "load_prev"})
	}
	next := configSnapshot{
		Settings:    cloneSettings(loaded),
		Version:     ver,
		PolicyEpoch: epoch,
		UpdatedAt:   time.Now().UnixMilli(),
		Action:      action,
	}
	st.current.Store(&next)
	st.pushSnapshotLocked(next)
	st.recordAudit("system", "admin", action, ver, epoch, "loaded persisted configuration")
	return nil
}

func atomicWriteBytes(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".proxy-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp, path)
}

// saveWithBackup rotates ONLY verified decodable JSON into .prev before atomically
// replacing path. Never overwrites .prev with corrupted bytes, and surfaces backup errors.
func saveWithBackup(path string, cur *settings, nextVerifiedBytes []byte, maxLim int) error {
	var backupBytes []byte
	if diskData, readErr := os.ReadFile(path); readErr == nil {
		if _, decErr := decodeSettingsBytesWithLimit(diskData, maxLim); decErr == nil {
			backupBytes = diskData
		}
	}
	if len(backupBytes) == 0 && cur != nil {
		if curBytes, encErr := encodeVerifiedSettings(cur, maxLim); encErr == nil {
			backupBytes = curBytes
		}
	}
	if len(backupBytes) > 0 {
		if err := atomicWriteBytes(path+".prev", backupBytes); err != nil {
			return fmt.Errorf("failed writing settings backup: %w", err)
		}
	}
	return atomicWriteBytes(path, nextVerifiedBytes)
}

var errVersionConflict = errors.New("version conflict")
var errInvalidConfig = errors.New("invalid configuration")
var errRollbackUnavailable = errors.New("rollback target unavailable")

// update validates (including serialized byte limit & startup round-trip decode),
// persists atomically, and publishes a new immutable snapshot.
func (st *configStore) update(next *settings, action, actor, role string, expectedVersion uint64, forceEpochBump bool) (*configSnapshot, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := st.current.Load()
	if expectedVersion > 0 && cur != nil && cur.Version != expectedVersion {
		return nil, false, errVersionConflict
	}
	cp := cloneSettings(next)
	cp.normalize()
	lim := st.byteLimit()
	ver := uint64(1)
	epoch := uint64(1)
	epochChanged := forceEpochBump
	if cur != nil {
		ver = cur.Version + 1
		epoch = cur.PolicyEpoch
		if forceEpochBump || !sameRoutingPolicy(cur.Settings, cp) {
			epoch++
			epochChanged = true
		}
	}
	verifiedBytes, err := encodeSnapshot(cp, ver, epoch, lim)
	if err != nil {
		return nil, false, err
	}
	if st.path != "" {
		var current *settings
		if cur != nil {
			current = cur.Settings
		}
		if err := saveWithBackup(st.path, current, verifiedBytes, lim); err != nil {
			return nil, false, err
		}
	}
	snap := configSnapshot{
		Settings:    cp,
		Version:     ver,
		PolicyEpoch: epoch,
		UpdatedAt:   time.Now().UnixMilli(),
		Action:      action,
	}
	st.current.Store(&snap)
	st.pushSnapshotLocked(snap)
	st.recordAudit(actor, role, action, ver, epoch, fmt.Sprintf("applied %s (policy_changed=%t)", action, epochChanged))
	return &snap, epochChanged, nil
}

func (st *configStore) rollbackTarget(targetVersion uint64) (*settings, uint64, error) {
	st.mu.Lock()
	cur := st.current.Load()
	var chosen *settings
	if targetVersion == 0 {
		if len(st.snapshots) >= 2 {
			chosen = cloneSettings(st.snapshots[len(st.snapshots)-2].Settings)
		}
	} else {
		for i := len(st.snapshots) - 1; i >= 0; i-- {
			if st.snapshots[i].Version == targetVersion && (cur == nil || st.snapshots[i].Version != cur.Version) {
				chosen = cloneSettings(st.snapshots[i].Settings)
				break
			}
		}
	}
	st.mu.Unlock()
	if chosen == nil || cur == nil {
		return nil, 0, errRollbackUnavailable
	}
	return chosen, cur.Version, nil
}

// Store-only rollback is used by offline recovery tests. Live requests must
// use applySettingsUpdate to include the listener transaction.
func (st *configStore) rollback(targetVersion uint64, actor, role string) (*configSnapshot, bool, error) {
	chosen, base, err := st.rollbackTarget(targetVersion)
	if err != nil {
		return nil, false, err
	}
	return st.update(chosen, "rollback", actor, role, base, true)
}

func (st *configStore) pushSnapshotLocked(s configSnapshot) {
	const maxSnapshots = 16
	st.snapshots = append(st.snapshots, cloneSnapshot(s))
	if len(st.snapshots) > maxSnapshots {
		copy(st.snapshots, st.snapshots[len(st.snapshots)-maxSnapshots:])
		st.snapshots = st.snapshots[:maxSnapshots]
	}
}

func (st *configStore) historySnapshots() []configSnapshot {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]configSnapshot, len(st.snapshots))
	for i, s := range st.snapshots {
		out[i] = cloneSnapshot(s)
	}
	return out
}

func (st *configStore) recordAudit(actor, role, action string, version, epoch uint64, summary string) {
	if st == nil {
		return
	}
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	st.auditSeq++
	entry := auditEntry{
		Seq:         st.auditSeq,
		At:          time.Now().UnixMilli(),
		Actor:       actor,
		Role:        role,
		Action:      action,
		Version:     version,
		PolicyEpoch: epoch,
		Summary:     summary,
	}
	const maxAudits = 200
	if len(st.audits) < maxAudits {
		st.audits = append(st.audits, auditEntry{})
	}
	copy(st.audits[1:], st.audits)
	st.audits[0] = entry
}

func (st *configStore) auditSnapshot() []auditEntry {
	if st == nil {
		return nil
	}
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	return slices.Clone(st.audits)
}
