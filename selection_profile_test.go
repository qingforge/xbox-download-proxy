package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func TestCityAndCarrierProfile(t *testing.T) {
	s := trialFixture(t)
	s.hub.raw = []byte(`[
 {"key":"XboxCn2","entries":[
 {"ip":"8.8.8.8","country":"中国","province":"四川省","city":"成都市","carrier":"中国电信"},
 {"ip":"9.9.9.9","country":"中国","province":"四川省","city":"成都","carrier":"移动"},
 {"ip":"8.8.4.4","country":"中国","province":"四川省","city":"南充","carrier":"电信"},
 {"ip":"1.1.1.1","country":"中国","province":"四川省","city":"成都","carrier":"电信/联通"}]},
 {"key":"Akamai","entries":[{"ip":"4.2.2.2","country":"Japan","province":"Tokyo","city":"Chengdu","carrier":"电信"}]}
 ]`)
	const city = "中国 / 四川省 / 成都"
	p := sweepProfile{Groups: []string{"XboxCn2", "Akamai"}, Mode: 1, Lines: names[:1], Samples: 1, Regions: map[string][]string{"XboxCn2": {city}, "Akamai": {city}}, Carriers: map[string][]string{"XboxCn2": {"电信"}, "Akamai": {"电信"}}}
	calls := map[string]int{}
	s.dial = func(_ context.Context, line, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		calls[ip.String()]++
		return nil, ip, errors.New("offline")
	}
	const base = "/api/v1/selection/"
	post := func(action string, x any, want int) []byte {
		t.Helper()
		w := apiCall(s, "POST", base+action, "trial-admin", x)
		if w.Code != want {
			t.Fatal(action, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	for _, method := range []string{"GET", "POST"} {
		if w := apiCall(s, method, base+"profile", "trial-view", p); w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	post("profile", map[string]any{"Fingerprint": "x"}, 400)
	var saved sweepProfile
	if json.Unmarshal(post("profile", p, 200), &saved) != nil || saved.Revision == 0 {
		t.Fatal("no saved revision")
	}
	post("profile", p, 409)
	stale := saved
	stale.Lines = []string{"unknown"}
	post("profile", stale, 409)
	fi, err := os.Stat(s.hub.profilePath())
	if err != nil || fi.Mode().Perm()&0077 != 0 {
		t.Fatal("profile mode")
	}
	// Reconstruct a fresh process using only the persistent volume.
	reboot := trialFixture(t)
	reboot.hub.restore(filepath.Join(filepath.Dir(s.hub.path), "settings.json"))
	var loaded sweepProfile
	w := apiCall(reboot, "GET", base+"profile", "trial-admin", nil)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &loaded) != nil || loaded.Revision != saved.Revision || loaded.Regions["XboxCn2"][0] != city || loaded.Carriers["Akamai"][0] != "电信" || reboot.hub.trial.ID != 0 {
		t.Fatal("restore failed")
	}
	q, err := loaded.request()
	if err != nil {
		t.Fatal(err)
	}
	var plan sweepState
	if json.Unmarshal(post("plan-all", q, 200), &plan) != nil || plan.Entries != 2 || plan.MiB != 4 || len(plan.SkippedGroups) != 1 || plan.SkippedGroups[0] != "Akamai" || len(plan.Domains) != 2 || len(calls) != 0 {
		t.Fatal(plan, calls)
	}
	q.Fingerprint = plan.Fingerprint
	changed := q
	changed.Carriers = map[string][]string{"XboxCn2": {"移动"}}
	post("start-all", changed, 409)
	changed.Carriers = map[string][]string{"XboxCn2": {"未知"}}
	post("plan-all", changed, 409)
	changed.Carriers = map[string][]string{"XboxCn2": {}}
	post("plan-all", changed, 409)
	post("start-all", q, 200)
	done := waitSweep(t, s)
	if done.Done != 4 || len(calls) != 2 || calls["8.8.8.8"] != 2 || calls["1.1.1.1"] != 2 {
		t.Fatal(done.Done, calls)
	}
}

func TestProfileInvalidStorage(t *testing.T) {
	s := trialFixture(t)
	if err := os.WriteFile(s.hub.profilePath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if w := apiCall(s, "GET", "/api/v1/selection/profile", "trial-admin", nil); w.Code != 500 {
		t.Fatal("silent reset")
	}
	s.hub.path = ""
	p := sweepProfile{Mode: 2, Groups: []string{"XboxCn1"}, Domain: benchHost, Selected: []string{"8.8.8.8"}, Samples: 1, Lines: names[:1]}
	if w := apiCall(s, "POST", "/api/v1/selection/profile", "trial-admin", p); w.Code != 409 {
		t.Fatal("saved without a volume")
	}
}
