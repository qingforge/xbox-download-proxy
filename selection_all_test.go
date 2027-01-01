package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cat "github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
)

func waitSweep(t *testing.T, s *server) trialState {
	t.Helper()
	until := time.Now().Add(30 * time.Second)
	for time.Now().Before(until) {
		x := trialStatus(t, s)
		if !x.Running {
			return x
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("sweep did not finish")
	return trialState{}
}

func TestSweepAllDomains(t *testing.T) {
	s := trialFixture(t)
	var groups []cat.Group
	for _, key := range cat.Keys {
		g := cat.Group{Key: key, Entries: []cat.Entry{{IP: "1.1.1.1"}, {IP: "2606:4700:4700::1111"}, {IP: "10.0.0.1"}}}
		if key == "XboxCn2" {
			for i := 1; i <= 33; i++ {
				g.Entries = append(g.Entries, cat.Entry{IP: fmt.Sprintf("8.8.4.%d", i)})
			}
		}
		groups = append(groups, g)
	}
	s.hub.raw, _ = json.Marshal(groups)
	s.lookup = func(context.Context, string, string) []netip.Addr { t.Error("unexpected resolver call"); return nil }
	b := bytes.Repeat([]byte("v"), block)
	old := hashes[0]
	defer func() { hashes[0] = old }()
	hashes[0] = fmt.Sprintf("%x", sha256.Sum256(b))
	var count int
	calls := map[string]int{}
	s.dial = func(_ context.Context, line, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		count++
		if !public(ip) {
			t.Error("unexpected address")
		}
		calls[host+line+ip.String()]++
		if strings.HasSuffix(host, ".microsoft.com") || strings.HasPrefix(host, "poseidon.") || strings.HasPrefix(host, "ares.") {
			if method != "HEAD" || uri != "/" || h.Get("Range") != "" {
				t.Error("store object request")
			}
			return &http.Response{StatusCode: 403, Body: http.NoBody}, ip, nil
		}
		if method != "GET" || h.Get("Range") != "bytes=0-1048575" {
			t.Error("invalid range")
		}
		if host == psNetworkHost && uri != "/networktest/get_192m" {
			t.Error("wrong network benchmark")
		}
		if line != names[1] || (host != benchHost && host != "assets2.xboxlive.cn") {
			return nil, ip, errors.New("test failure")
		}
		return &http.Response{StatusCode: 206, Header: http.Header{"Content-Range": {"bytes 0-1048575/309714493"}}, ContentLength: block, Body: io.NopCloser(bytes.NewReader(b))}, ip, nil
	}
	post := func(k string, q selectionRequest, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := apiCall(s, "POST", "/api/v1/selection/"+k, "trial-admin", q)
		if w.Code != want {
			t.Fatal(k, w.Code, w.Body.String())
		}
		return w
	}
	q := selectionRequest{Lines: names, Samples: 3}
	if apiCall(s, "POST", "/api/v1/selection/plan-all", "trial-view", q).Code != 403 {
		t.Fatal("viewer allowed")
	}
	post("start-all", q, 409)
	var plan sweepState
	if json.Unmarshal(post("plan-all", q, 200).Body.Bytes(), &plan) != nil || len(plan.Domains) != 22 || plan.Duplicates != 8 || plan.IPv6 != 6 || plan.Rejected != 6 || plan.Responses != 45 || plan.Reserve != 1 || plan.Batches != 28 || count != 0 {
		t.Fatalf("bad preview %+v", plan)
	}
	q.Fingerprint = plan.Fingerprint
	altered := q
	altered.Samples = 1
	post("start-all", altered, 409)
	altered = q
	altered.IPs = []string{"9.9.9.9"}
	post("plan-all", altered, 409)
	post("start-all", q, 200)
	v := waitSweep(t, s)
	if len(v.All.Domains[0].ByLine) != 1 || v.All.Domains[0].ByLine[names[1]].IP != "1.1.1.1" {
		t.Fatal("missing line summary")
	}
	path := fmt.Sprintf("/api/v1/selection/matrix?id=%d&host=%s", v.ID, benchHost)
	var matrix struct{ Cells []float64 }
	if r := apiCall(s, "GET", path, "trial-admin", nil); r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &matrix) != nil || len(matrix.Cells) != 3 || matrix.Cells[1] <= 0 || matrix.Cells[0] != -1 {
		t.Fatal("wrong node results", r.Code, r.Body.String())
	}
	if apiCall(s, "GET", path+"x", "trial-admin", nil).Code != 404 {
		t.Fatal("unknown host")
	}
	if v.Done != count || count != 88*9 || v.Total != v.Done || v.All.Batch != plan.Batches || v.All.Bytes != 6*block || v.Winner == nil || v.Winner.Host != benchHost || v.Winner.WAN != names[1] || v.Applied || v.Problem != "" {
		t.Fatal(count, v)
	}
	for k, n := range calls {
		if n != 3 {
			t.Fatal("duplicate or missing sample", k, n)
		}
	}
	for _, d := range v.All.Domains {
		if d.Done != d.Total || d.Passed+d.Failed != d.Nodes*3 || d.ResponseOnly && (d.Best != nil || d.Passed != 3) {
			t.Fatal(d)
		}
	}
	if v.All.Domains[1].Best == nil || v.All.Domains[1].Best.VerifiedSHA256 {
		t.Fatal("wrong cross-domain verification")
	}
	if s.deliveredBytes.Load() != 0 {
		t.Fatal("live delivery changed")
	}
	post("apply", selectionRequest{ID: v.ID}, 200)
}

func TestSweepStopAndSingleLine(t *testing.T) {
	s := trialFixture(t)
	entered := make(chan struct{}, 1)
	s.dial = func(ctx context.Context, line, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		if line != names[0] {
			t.Error("wrong line")
		}
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ip, ctx.Err()
	}
	q := selectionRequest{Lines: names[:1], Samples: 1}
	plan, e := s.planAll(q, s.store.config(), s.store.epoch())
	if e != nil || plan.MiB != 8 || plan.MissingGroups != 5 {
		t.Fatal(plan, e)
	}
	q.Fingerprint = plan.Fingerprint
	if err := s.beginAll(q); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("did not start")
	}
	x := trialStatus(t, s)
	if s.beginAll(q) == nil || s.hub.change("sync", q) == nil || !x.Running {
		t.Fatal("overlapping operation")
	}
	if err := s.selectionAction(context.Background(), "cancel", selectionRequest{ID: x.ID}); err != nil {
		t.Fatal(err)
	}
	v := waitSweep(t, s)
	if v.Problem != "已停止" || v.Winner != nil || v.Done != 0 || v.Applied {
		t.Fatal(v)
	}
}

func TestRetiredManagementEndpoints(t *testing.T) {
	s := trialFixture(t)
	for _, path := range strings.Fields("devices devices/tasks devices/action ext/rules ext/markets ext/rates/refresh ext/store/search ext/store/product ext/store/prices ext/store/links ext/packages ext/packages/scan ext/packages/inspect-remote ext/packages/rename security/tls/rotate security/revoke platforms/export platforms/preset platforms/simulate dns/compare dns/query dns/import-preview") {
		for _, method := range []string{"GET", "POST"} {
			if code := apiCall(s, method, "/api/v1/"+path, "trial-admin", map[string]string{}).Code; code != 404 {
				t.Fatal(path, method, code)
			}
		}
	}
	dir := t.TempDir()
	t.Setenv("XBOX_DOWNLOAD_PROXY_LOCAL_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "test.xvc"), bytes.Repeat([]byte("z"), 131072), 0600); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "http://"+benchHost+"/test.xvc", nil)
	r.RemoteAddr = clientIP + ":40100"
	r.Header.Set("Range", "bytes=0-131071")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.Len() != 131072 || w.Body.Bytes()[0] == 'z' || w.Header().Get("Xbox-Download-Proxy-Connection") != "line-1" {
		t.Fatal(w.Code, w.Header())
	}
	res := apiCall(s, "GET", "/api/v1/downloads", "trial-admin", nil)
	if res.Code != 200 {
		t.Fatal(res.Code)
	}
	for _, field := range strings.Fields("localFiles localHits localBytes contentId packageVersion loopback") {
		if strings.Contains(res.Body.String(), field) {
			t.Fatal(field)
		}
	}
}

// With a private build snapshot, replay every scheduled request with a
// deterministic offline transport. The public source kit ships no addresses.
func TestFullSnapshotOffline(t *testing.T) {
	var groups []cat.Group
	if json.Unmarshal(offlineCatalog, &groups) != nil || len(groups) != len(cat.Keys) {
		t.Skip("no embedded catalog")
	}
	s := trialFixture(t)
	s.hub.raw = offlineCatalog
	count := 0
	s.dial = func(ctx context.Context, line, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		if !public(ip) {
			t.Error("unexpected destination")
		}
		count++
		return nil, ip, errors.New("offline")
	}
	for _, lines := range [][]string{names[:1], names} {
		q := selectionRequest{Lines: lines, Samples: 1}
		p, err := s.planAll(q, s.store.config(), s.store.epoch())
		if err != nil {
			t.Fatal(err)
		}
		count = 0
		// Exercise full coverage independently of the previous run’s failed probes.
		s.hub.mu.Lock()
		s.hub.cooling = coolingTable{}
		s.hub.mu.Unlock()
		q.Fingerprint = p.Fingerprint
		if err = s.beginAll(q); err != nil {
			t.Fatal(err)
		}
		v := waitSweep(t, s)
		if v.Done != count || count != p.MiB+p.Responses || v.Problem != "" || v.Winner != nil || v.All.Batch != p.Batches {
			t.Fatal("incomplete snapshot", v.Done, count, v.Problem)
		}
		t.Logf("lines=%d entries=%d IPv6=%d rejected=%d domains=%d batches=%d requests=%d MiB=%d reserve=%d response-only=%d", len(lines), p.Entries, p.IPv6, p.Rejected, len(p.Domains), p.Batches, count, p.MiB, p.Reserve, p.Responses)
	}
}

func TestScopedPreview(t *testing.T) {
	s := trialFixture(t)
	q := selectionRequest{Groups: []string{"XboxCn1"}, Domain: benchHost, Selected: []string{"8.8.8.8"}, Samples: 1, Lines: names[:1]}
	post := func(q selectionRequest) *httptest.ResponseRecorder {
		return apiCall(s, "POST", "/api/v1/selection/plan-all", "trial-admin", q)
	}
	var plan sweepState
	if r := post(q); r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &plan) != nil || len(plan.Domains) != 1 || plan.MiB != 1 || plan.Reserve != 1 {
		t.Fatal(r.Code, r.Body.String())
	}
	for _, addr := range []string{"127.0.0.1", "8.8.4.4"} {
		bad := q
		bad.Selected = []string{addr}
		if post(bad).Code != 409 {
			t.Fatal(addr)
		}
	}
	bad := q
	bad.Domain = "example.com"
	if post(bad).Code != 409 {
		t.Fatal("open authority")
	}
	bad = q
	bad.Groups = []string{"Ps"}
	if post(bad).Code != 409 {
		t.Fatal("group mismatch")
	}
	q.Domain = ""
	q.Selected = nil
	if json.Unmarshal(post(q).Body.Bytes(), &plan) != nil || len(plan.Domains) != 4 || plan.MiB != 8 {
		t.Fatal("single group")
	}
}

// Exercise the actual worker with a local fake dialer; an overbroad plan
// must not even attempt the adjacent region, including after a stale preview.
func TestRegionScopedSweep(t *testing.T) {
	s := trialFixture(t)
	s.hub.raw = []byte(`[
 {"key":"XboxCn2","entries":[
 {"ip":"8.8.8.8","country":"中国","province":"四川省"},
 {"ip":"1.1.1.1","country":"中国","province":"重庆市"},
 {"ip":"9.9.9.9","country":"中国","province":"广东省"},
 {"ip":"2606:4700:4700::1111","country":"中国","province":"湖北省"}]},
 {"key":"Akamai","entries":[{"ip":"8.8.4.4","country":"Japan","province":"Tokyo"},{"ip":"4.2.2.2","country":"Japan","province":"Osaka"}]},
 {"key":"AkamaiV2","entries":[{"ip":"4.2.2.2","country":"Japan","province":"Osaka"},{"ip":"8.8.4.4","country":"Japan","province":"Tokyo"}]}
 ]`)
	calls := map[string]int{}
	s.dial = func(_ context.Context, line, host, method, uri string, h http.Header, ip netip.Addr) (*http.Response, netip.Addr, error) {
		calls[ip.String()]++
		return nil, ip, errors.New("offline")
	}
	post := func(action string, q selectionRequest, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := apiCall(s, "POST", "/api/v1/selection/"+action, "trial-admin", q)
		if r.Code != want {
			t.Fatal(action, r.Code, r.Body.String())
		}
		return r
	}
	q := selectionRequest{Groups: []string{"XboxCn2"}, Lines: names[:1], Samples: 1}
	for _, a := range []map[string][]string{
		{"XboxCn2": {}}, {"XboxCn2": {"中国 / 湖北省"}}, {"XboxCn2": {"中国 / 未知"}}, {"Akamai": {"Japan / Tokyo"}}, {"XboxCn2": {"中国 / 四川省", "中国 / 四川省"}}, {"other": {"abc"}},
	} {
		q.Regions = a
		post("plan-all", q, 409)
	}
	q.Regions = map[string][]string{"XboxCn2": {"中国 / 四川省", "中国 / 重庆市"}}
	post("start", q, 400)
	var plan sweepState
	if json.Unmarshal(post("plan-all", q, 200).Body.Bytes(), &plan) != nil || plan.Entries != 2 || plan.MiB != 4 || plan.IPv6 != 0 || len(calls) != 0 {
		t.Fatal(plan)
	}
	q.Fingerprint = plan.Fingerprint
	changed := q
	changed.Regions = map[string][]string{"XboxCn2": {"中国 / 广东省"}}
	post("start-all", changed, 409)
	post("start-all", q, 200)
	done := waitSweep(t, s)
	if done.Done != 4 || len(calls) != 2 || calls["8.8.8.8"] != 2 || calls["1.1.1.1"] != 2 {
		t.Fatal(done, calls)
	}
	q.Groups = []string{"Akamai", "AkamaiV2"}
	q.Regions = map[string][]string{"Akamai": {"Japan / Tokyo"}, "AkamaiV2": {"Japan / Osaka"}}
	if json.Unmarshal(post("plan-all", q, 200).Body.Bytes(), &plan) != nil || plan.Entries != 2 || plan.MiB != 16 || plan.Duplicates != 0 {
		t.Fatal(plan)
	}
	q.Regions["AkamaiV2"] = []string{"Japan / Tokyo"}
	if json.Unmarshal(post("plan-all", q, 200).Body.Bytes(), &plan) != nil || plan.Duplicates != 8 || plan.MiB != 8 {
		t.Fatal(plan)
	}
}
