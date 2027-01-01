package rosconsole

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Native is served only by the existing TLS management listener. It has no
// local launcher, pairing endpoint, second login, or outbound API client.
type Native struct{ c *console }

func NewNative(proxy, client, router, source, wan, iface, container, key, dir string, read func(string, any) error) (*Native, error) {
	c := config{Proxy: proxy, Client: client, Router: router, Source: source, WAN: wan, Interface: iface, Container: container}
	// The router checks the actual image ID before every operation.
	if !c.validScope() || !regexp.MustCompile("^[a-zA-Z0-9]{48,96}$").MatchString(key) || dir == "" || read == nil {
		return nil, errors.New("invalid native RouterOS management scope")
	}
	return &Native{&console{cfg: c, key: key, dir: dir, nativeRead: read}}, nil
}

func (n *Native) Serve(w http.ResponseWriter, r *http.Request, admin bool) {
	s := n.c
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.TLS == nil || r.Host != s.cfg.Proxy+":18443" || r.URL.IsAbs() || r.URL.RawQuery != "" {
		fail(w, 403, "denied")
		return
	}
	if r.URL.Path == "/routeros/agent/ready" {
		if r.Method != "POST" || !strings.HasPrefix(r.RemoteAddr, s.cfg.Router+":") || !equal(r.Header.Get("X-DNS-Bridge-Token"), s.key) {
			fail(w, 403, "denied")
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var version string
		err := s.read("upgrade-idle", &version)
		if version == "" {
			fail(w, 409, "unsupported")
			return
		}
		if s.job == nil {
			_, _ = w.Write([]byte("live " + version))
			return
		}
		s.expire()
		j := s.job
		if err != nil || j.Action != "upgrade" || j.Preview || j.State != "dispatched" {
			fail(w, 409, "busy")
			return
		}
		_, _ = w.Write([]byte("idle " + version + " " + j.ID))
		return
	}
	if r.URL.Path == "/routeros/agent" {
		req := r.Clone(r.Context())
		req.URL.Path = "/agent"
		s.agent(w, req)
		return
	}
	if !strings.HasPrefix(r.RemoteAddr, s.cfg.Client+":") {
		fail(w, 403, "denied")
		return
	}
	if r.URL.Path == "/routeros/" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
		return
	}
	if !admin || r.Method != "POST" || r.Header.Get("Origin") != "https://"+r.Host {
		fail(w, 403, "请使用代理管理员身份登录")
		return
	}
	switch r.URL.Path {
	case "/routeros/status":
		s.status(w)
	case "/routeros/plan":
		s.plan(w, r)
	case "/routeros/policy":
		s.policy(w)
	default:
		http.NotFound(w, r)
	}
}

// NewIssuer is used only during the first boot. The signing key is never saved.
func (n *Native) NewIssuer() ([]byte, []byte) {
	_, chain, key := certs(n.c.cfg.Proxy, time.Now())
	return chain, key
}
func (n *Native) Peer() string { return n.c.cfg.Router }
