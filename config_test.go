package main

import (
	"net/http/httptest"
	"testing"
)

func TestReadConfig(t *testing.T) {
	e := map[string]string{"XBOX_DOWNLOAD_PROXY_LISTEN": "172.22.0.2:18080", "XBOX_DOWNLOAD_PROXY_CLIENT": "172.22.0.1", "XBOX_DOWNLOAD_PROXY_SOURCES": "172.22.0.3,172.22.0.4,172.22.0.5"}
	read := func(k string) string { return e[k] }
	if c, err := readConfig(read); err != nil || len(c.sources) != 3 {
		t.Fatal(err)
	}
	for k, vals := range map[string][]string{
		"XBOX_DOWNLOAD_PROXY_LISTEN":    {"0.0.0.0:8080", "172.22.0.2:80", "[::]:8080"},
		"XBOX_DOWNLOAD_PROXY_CLIENT":    {"", "0.0.0.0", "*", "192.168.0.1/24", "1.1.1.1"},
		"XBOX_DOWNLOAD_PROXY_SOURCES":   {"172.22.0.3,", "172.22.0.2,172.22.0.3,172.22.0.4", "172.22.0.3,172.22.0.4,172.22.0.3"},
		"XBOX_DOWNLOAD_PROXY_DASHBOARD": {"yes", "2"},
		"XBOX_DOWNLOAD_PROXY_RESOLVERS": {"127.0.0.1,1.1.1.1", "1.1.1.1,1.1.1.1"},
	} {
		old := e[k]
		for _, v := range vals {
			e[k] = v
			if _, err := readConfig(read); err == nil {
				t.Fatal("accepted", k, v)
			}
		}
		e[k] = old
	}
	delete(e, "XBOX_DOWNLOAD_PROXY_SOURCES")
	if c, err := readConfig(read); err != nil || len(c.sources) != 0 {
		t.Fatal(err)
	}
}
func TestRejectTestHeader(t *testing.T) {
	r := httptest.NewRequest("GET", "http://"+benchHost+testPath, nil)
	r.RemoteAddr = clientIP + ":123"
	r.Header.Set("Xbox-Download-Proxy-Test-Down", "first")
	w := httptest.NewRecorder()
	fixture().ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}
