package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrivateManagementPreview(t *testing.T) {
	s := trialFixture(t)
	s.tlsOnly = true
	old := listener
	listener = "10.23.45.6:18080"
	t.Cleanup(func() { listener = old })
	const host = "10.23.45.6:18443"
	addr := &net.TCPAddr{IP: net.ParseIP("10.23.45.6"), Port: 18443}
	body, _ := json.Marshal(selectionRequest{Groups: []string{"XboxCn1"}, Domain: benchHost, Selected: []string{"8.8.8.8"}, Samples: 1, Lines: names[:1]})
	for _, tc := range []struct {
		name, authority, origin, token string
		tls, local                     bool
		status                         int
	}{
		{"management", host, "https://" + host, "trial-admin", true, true, 200},
		{"wrong port", listener, "https://" + listener, "trial-admin", true, true, 403},
		{"wrong origin", host, "https://" + listener, "trial-admin", true, true, 403},
		{"plain origin", host, "http://" + host, "trial-admin", true, true, 403},
		{"missing origin", host, "", "trial-admin", true, true, 403},
		{"missing endpoint", host, "https://" + host, "trial-admin", true, false, 403},
		{"viewer", host, "https://" + host, "trial-view", true, true, 403},
		{"plaintext", host, "http://" + host, "trial-admin", false, true, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/selection/plan-all", bytes.NewReader(body))
			r.Host = tc.authority
			r.RemoteAddr = clientIP + ":24000"
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Authorization", "Bearer "+tc.token)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if tc.local {
				r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("preview got %d, want %d", w.Code, tc.status)
			}
		})
	}
	if s.hub.trial.Running {
		t.Fatal("preview started a trial")
	}
}
