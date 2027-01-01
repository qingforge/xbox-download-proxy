package rosconsole

import (
	"crypto/tls"

	"net/http/httptest"

	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testConsole(t *testing.T) *console {
	s := fixture(t)
	s.last = time.Time{}
	ca, _, _ := certs(s.cfg.Client, time.Now())
	if err := os.WriteFile(filepath.Join(s.dir, "console-ca.crt"), ca, 0600); err != nil {
		t.Fatal(err)
	}
	return s
}

func pairing(s *console, ip, code string, secure bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/pair", strings.NewReader("pair"))
	if secure {
		r.TLS = &tls.ConnectionState{}
	}
	r.RemoteAddr = ip + ":10000"
	r.Header.Set("X-Setup-Code", code)
	w := httptest.NewRecorder()
	s.agent(w, r)
	return w
}
func TestPairingRestrictedAndAtomic(t *testing.T) {
	s := testConsole(t)
	code := func() string {
		w := call(s, "/pair", nil, s.admin)
		b := w.Body.String()
		m := regexp.MustCompile("X-Setup-Code: ([0-9a-f]{48})").FindStringSubmatch(b)
		if w.Code != 200 || len(m) != 2 || !strings.Contains(b, "check-certificate=yes http-max-redirect-count=0") || !strings.Contains(b, s.fingerprint()) || strings.Contains(b, s.key) {
			t.Fatal("invalid bootstrap")
		}
		return m[1]
	}
	old := code()
	now := code()
	ip := s.cfg.Router
	if pairing(s, ip, old, true).Code != 403 || pairing(s, ip, now, false).Code != 403 || pairing(s, s.cfg.Proxy, now, true).Code != 403 || call(s, "/pair", nil, "").Code != 403 {
		t.Fatal("invalid request accepted")
	}
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := pairing(s, ip, now, true)
			if w.Code == 200 && strings.Contains(w.Body.String(), s.key) {
				ok.Add(1)
			} else if w.Code != 403 {
				t.Error("unexpected response")
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatal("pairing must be single use")
	}
	s.last = time.Now()
	if call(s, "/pair", nil, s.admin).Code != 409 {
		t.Fatal("pairing online")
	}
}
func TestExpiredTickets(t *testing.T) {
	s := fixture(t)
	for _, name := range []string{"launch", "pair"} {
		c, e := s.issue(name)
		file := filepath.Join(s.dir, name+".once")
		b, _ := os.ReadFile(file)
		if e != nil || string(b) != digest(c) {
			t.Fatal("ticket storage")
		}
		old := time.Now().Add(-4 * time.Minute)
		if os.Chtimes(file, old, old) != nil || s.consume(name, c, 3*time.Minute) {
			t.Fatal("expired ticket accepted")
		}
	}
}
