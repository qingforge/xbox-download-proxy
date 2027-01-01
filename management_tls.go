package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

// The self-signed identity belongs to this installation only. Use one
// atomic file so interruption cannot leave a mismatched certificate/key.
func managementIdentity(state string, addr netip.Addr) (*tls.Config, error) {
	certPath, keyPath := os.Getenv("XBOX_DOWNLOAD_PROXY_MGMT_CERT"), os.Getenv("XBOX_DOWNLOAD_PROXY_MGMT_KEY")
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if certPath != "" || keyPath != "" {
		if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
			return nil, err
		}
		cfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			pair, err := tls.LoadX509KeyPair(certPath, keyPath)
			return &pair, err
		}
		return cfg, nil
	}
	if state == "" {
		return nil, errors.New("persistent state or explicit TLS identity required")
	}
	path := filepath.Join(filepath.Dir(state), "management.pem")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			return nil, e
		}
		serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if e != nil {
			return nil, e
		}
		now := time.Now()
		template := &x509.Certificate{SerialNumber: serial, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			IPAddresses: []net.IP{addr.AsSlice(), net.IPv4(127, 0, 0, 1)}, DNSNames: []string{"localhost"}}
		der, e := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if e != nil {
			return nil, e
		}
		priv, e := x509.MarshalPKCS8PrivateKey(key)
		if e != nil {
			return nil, e
		}
		data = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv})...)
		if err = atomicWriteBytes(path, data); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return nil, err
	}
	cfg.Certificates = []tls.Certificate{pair}
	log.Printf("Management certificate SHA-256 %x", sha256.Sum256(pair.Certificate[0]))
	return cfg, nil
}

func (s *server) startManagement(state string) error {
	addr := os.Getenv("XBOX_DOWNLOAD_PROXY_MGMT_TLS_LISTEN")
	if addr == "" {
		addr = os.Getenv("XBOX_DOWNLOAD_PROXY_MGMT_LISTEN")
	}
	s.tlsOnly = os.Getenv("XBOX_DOWNLOAD_PROXY_MGMT_ONLY_TLS") == "1"
	if addr == "" && !s.tlsOnly {
		return nil
	}
	a, err := netip.ParseAddrPort(addr)
	base, _ := netip.ParseAddrPort(listener)
	if err != nil || a.Addr() != base.Addr() || a.Port() < 1024 || a == base || s.dashboard == nil {
		return errors.New("management TLS requires dashboard and separate port on service IP")
	}
	if err := s.startNative(state, a); err != nil {
		return err
	}
	cfg, err := managementIdentity(state, a.Addr())
	if err != nil {
		return err
	}
	if err := s.nativeTLS(cfg, filepath.Dir(state)); err != nil {
		return err
	}
	l, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s, TLSConfig: cfg, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 16384}
	go func() {
		if err := srv.ServeTLS(l, "", ""); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	return nil
}
