package main

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestConditionalCatalog(t *testing.T) {
	p := pickerTest(t)
	w := httptest.NewRecorder()
	p.owner.dashboard = newDashboardWithStore(p.owner.store)
	p.owner.dashboard.controls = true
	p.api(w, httptest.NewRequest("GET", "/api/v1/dns/preference", nil), "admin")
	var s struct {
		Catalog []dnsCatalogEntry
		Hosts   []string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &s) != nil || len(s.Catalog) != 22 || len(s.Hosts) != 17 {
		t.Fatalf("catalog shape: %d, %d, %d", w.Code, len(s.Catalog), len(s.Hosts))
	}
	seen := map[string]bool{}
	pairs := 0
	for _, e := range s.Catalog {
		if seen[e.Host] || e.Selectable != slices.Contains(s.Hosts, e.Host) || len(e.Groups) == 0 {
			t.Fatalf("invalid row %+v", e)
		}
		seen[e.Host] = true
		for _, group := range e.Groups {
			if !slices.Contains(sweepHosts(group), e.Host) {
				t.Fatal(group, e.Host)
			}
		}
		if len(e.Groups) > 1 {
			if !slices.Equal(e.Groups, []string{"Akamai", "AkamaiV2"}) {
				t.Fatal(e.Groups)
			}
			pairs++
		}
		if !e.Selectable && (e.Preferred || e.Note == "") {
			t.Fatal(e)
		}
		if e.Host == psNetworkHost && (e.Preferred || e.Note == "") {
			t.Fatal("benchmark-only host mislabeled")
		}
	}
	if pairs != 8 {
		t.Fatal(pairs)
	}
	for _, p := range builtinPlatforms {
		for _, ex := range p.ExcludedDomains {
			if seen[ex] {
				t.Fatal("control host in forwarding catalog", ex)
			}
		}
	}
}
