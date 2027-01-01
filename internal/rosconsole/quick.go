package rosconsole

import (
	"crypto/sha256"
	_ "embed"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed pair.rsc.tmpl
var pairTemplate string

// Only a digest is stored. Rename publishes a complete ticket, invalidating
// the previous ticket for the same purpose. One service consumes tickets.
func digest(token string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(token))) }
func (s *console) issue(name string) (string, error) {
	token := random(24)
	f, err := os.CreateTemp(s.dir, ".ticket-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(digest(token))
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	return token, os.Rename(f.Name(), filepath.Join(s.dir, name+".once"))
}
func (s *console) consume(name, token string, ttl time.Duration) bool {
	if len(token) != 48 {
		return false
	}
	path := filepath.Join(s.dir, name+".once")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return false
	}
	age := time.Since(info.ModTime())
	if age < 0 || age > ttl {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && equal(digest(token), string(data)) && os.Remove(path) == nil
}
func (s *console) authorize(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		fail(w, 403, "请先登录")
		return false
	}
	if r.URL.Path == "/exchange" {
		if !s.consume("launch", token, time.Minute) {
			fail(w, 403, "登录链接已失效。请重新双击管理应用。")
			return false
		}
		s.session = random(32)
		s.until = time.Now().Add(8 * time.Hour)
		reply(w, map[string]string{"Session": s.session})
		return false
	}
	if !equal(token, s.admin) && !(time.Now().Before(s.until) && equal(token, s.session)) {
		fail(w, 403, "请重新双击管理应用或使用本机管理口令登录")
		return false
	}
	switch r.URL.Path {
	case "/logout":
		if equal(token, s.session) {
			s.session = ""
		}
		reply(w, true)
		return false
	case "/pair":
		if s.online() {
			fail(w, 409, "桥接已在线，无需重复配对")
			return false
		}
		command, err := s.command()
		if err != nil {
			fail(w, 500, "请检查配对证书和本机配置")
			return false
		}
		reply(w, map[string]string{"Command": command})
		return false
	}
	return true
}
func (s *console) command() (string, error) {
	b, _ := pem.Decode(s.ca())
	if !s.cfg.valid() || b == nil || b.Type != "CERTIFICATE" {
		return "", fmt.Errorf("invalid pairing profile")
	}
	ticket, e := s.issue("pair")
	if e != nil {
		return "", e
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.Bytes})
	rp := strings.NewReplacer("@ID@", random(5), "@PEM@", strconv.Quote(string(crt)), "@FP@", s.fingerprint(), "@CLIENT@", s.cfg.Client, "@ROUTER@", s.cfg.Router, "@CODE@", ticket, "@IMAGE@", s.cfg.Image, "@VETH@", s.cfg.Interface, "@CONTAINER@", s.cfg.Container)
	return rp.Replace(strings.Join(strings.Fields(pairTemplate), " ")), nil
}

func (s *console) deliver(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.online() || !s.consume("pair", r.Header.Get("X-Setup-Code"), 3*time.Minute) {
		fail(w, 403, "denied")
		return
	}
	script, _ := s.scripts()
	if script == "" {
		fail(w, 500, "configuration error")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(script)))
	_, _ = w.Write([]byte(script))
}
