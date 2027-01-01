// The browser talks only to loopback. RouterOS pulls typed requests from
// a different HTTPS listener. Neither listener accepts CLI source.
package rosconsole

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"

	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var page []byte

type config struct {
	Client, Router, Proxy, Source, Container, Interface, WAN, Image string
	Certificate, TokenFile                                          string
}

var safeName = regexp.MustCompile("^[A-Za-z0-9_-]{1,48}$")

func (c config) valid() bool {
	return c.validScope() && regexp.MustCompile("^[0-9a-f]{64}$").MatchString(c.Image)
}
func (c config) validScope() bool {
	used := map[string]bool{}
	for _, s := range []string{c.Client, c.Router, c.Proxy, c.Source} {
		ip, e := netip.ParseAddr(s)
		if e != nil || !ip.Is4() || !ip.IsPrivate() || used[s] {
			return false
		}
		used[s] = true
	}
	return safeName.MatchString(c.Container) && safeName.MatchString(c.Interface) && safeName.MatchString(c.WAN) && c.Interface != c.WAN
}
func random(n int) string {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func must(e error) {
	if e != nil {
		log.Fatal(e)
	}
}
func save(path string, b []byte) {
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	must(e)
	_, e = f.Write(b)
	must(e)
	must(f.Close())
}
func secret(path string) string {
	b, e := os.ReadFile(path)
	must(e)
	v := strings.TrimSpace(string(b))
	if len(v) < 24 {
		log.Fatal("short secret")
	}
	return v
}
func certs(ip string, now time.Time) (root, chain, key []byte) {
	// The temporary issuer's private key is never persisted.
	gen := func() *rsa.PrivateKey { k, e := rsa.GenerateKey(rand.Reader, 2048); must(e); return k }
	serial := func() *big.Int {
		n, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
		must(e)
		return n
	}
	ca := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: "Xbox Console " + random(5)}, NotBefore: now.Add(-10 * time.Minute), NotAfter: now.AddDate(2, 0, 0), IsCA: true, MaxPathLenZero: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	server := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: ip}, IPAddresses: []net.IP{net.ParseIP(ip)}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	a, b := gen(), gen()
	der, e := x509.CreateCertificate(rand.Reader, ca, ca, &a.PublicKey, a)
	must(e)
	ca, e = x509.ParseCertificate(der)
	must(e)
	leaf, e := x509.CreateCertificate(rand.Reader, server, ca, &b.PublicKey, a)
	must(e)
	encode := func(t string, b []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: t, Bytes: b}) }
	root = encode("CERTIFICATE", der)
	return root, append(encode("CERTIFICATE", leaf), root...), encode("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(b))
}

type console struct {
	mu                    sync.Mutex
	cfg                   config
	key, admin, dir, host string
	last, until           time.Time
	session               string
	stats                 metrics
	job                   *job
	log                   []string
	client                *http.Client
	nativeRead            func(string, any) error
}

func newClient(c config) (*http.Client, error) {
	b, e := os.ReadFile(c.Certificate)
	if e != nil {
		return nil, e
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("invalid public certificate")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(b) {
		return nil, errors.New("invalid issuer")
	}
	pin := sha256.Sum256(block.Bytes)
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, VerifyConnection: func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 || sha256.Sum256(cs.PeerCertificates[0].Raw) != pin {
			return errors.New("certificate changed")
		}
		return nil
	}}, DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(c.Client)}, Timeout: 3 * time.Second}).DialContext}
	return &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}
func (s *console) read(path string, v any) error {
	if s.nativeRead != nil {
		return s.nativeRead(path, v)
	}
	if s.client == nil {
		return errors.New("管理证书不可用")
	}
	b, e := os.ReadFile(s.cfg.TokenFile)
	if e != nil || len(strings.TrimSpace(string(b))) < 16 {
		return errors.New("未找到代理管理令牌")
	}
	req, e := http.NewRequest("GET", "https://"+s.cfg.Proxy+":18443/api/v1/"+path, nil)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
	r, e := s.client.Do(req)
	if e != nil {
		return errors.New("代理暂不可达或证书校验失败")
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("代理拒绝读取 (%d)", r.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(r.Body, 3<<20)).Decode(v)
}
func equal(a, b string) bool {
	return len(a) > 0 && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, n int, m string) { http.Error(w, m, n) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(&struct{}{}) == io.EOF
}
func (s *console) browser(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Host != s.host || r.URL.IsAbs() || r.URL.RawQuery != "" {
		fail(w, 403, "仅限本机")
		return
	}
	if r.URL.Path == "/" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
		return
	}
	if r.Method != "POST" || r.Header.Get("Origin") != "http://"+s.host {
		fail(w, 403, "请使用本机管理口令登录")
		return
	}
	if !s.authorize(w, r) {
		return
	}
	switch r.URL.Path {
	case "/status":
		s.status(w)
	case "/plan":
		s.plan(w, r)
	case "/policy":
		s.policy(w)
	case "/kit":
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename=routeros-private.zip")
		s.kit(w)
	default:
		http.NotFound(w, r)
	}
}
func serve(addr string, h http.HandlerFunc) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadTimeout: 6 * time.Second, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 12 * time.Second, MaxHeaderBytes: 16384, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
}
