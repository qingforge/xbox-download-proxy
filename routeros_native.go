package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/qingforge/xbox-download-proxy/internal/rosconsole"
)

func (s *server) startNative(state string, addr netip.AddrPort) error {
	get := func(name string) string { return os.Getenv("XBOX_DOWNLOAD_PROXY_NATIVE_" + name) }
	if get("TOKEN") == "" {
		return nil
	}
	if state == "" || addr.Port() != 18443 || !s.tlsOnly || s.dashboard == nil || !s.dashboard.controls || strings.TrimSpace(os.Getenv("XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN")) == "" || os.Getenv("XBOX_DOWNLOAD_PROXY_ROS_PEER") != "" || os.Getenv("XBOX_DOWNLOAD_PROXY_ROS_DNS_PEER") != "" {
		return errors.New("native RouterOS console requires exclusive TLS admin and persistent state")
	}
	c, err := rosconsole.NewNative(addr.Addr().String(), clientIP, get("PEER"), get("SOURCE"), get("WAN"), get("INTERFACE"), get("CONTAINER"), get("TOKEN"), filepath.Dir(state), s.nativeView)
	if err == nil {
		s.nativeConsole = c
	}
	return err
}

// Read only the live policy fields the planner actually needs, without
// serializing tokens or making a second request to the management listener.
func (s *server) nativeView(path string, v any) error {
	switch path {
	case "upgrade-idle":
		if os.Getenv("XBOX_DOWNLOAD_PROXY_NATIVE_CHANNEL") != "stable-v1" {
			return errors.New("当前安装未启用在线升级")
		}
		if v != nil {
			*v.(*string) = buildVersion
		}
		s.hub.mu.Lock()
		busy := s.hub.trial.Running || s.hub.trial.Verifying || s.hub.trial.Applied
		s.hub.mu.Unlock()
		if s.picker != nil {
			s.picker.mu.Lock()
			busy = busy || s.picker.busy
			s.picker.mu.Unlock()
		}
		if busy || !s.idleForTest() || s.manualProbe.Load() {
			return errors.New("请等待下载、测速和候选检查结束")
		}
		return nil
	case "nodes/catalog":
		return json.Unmarshal(s.hub.catalog(), v)
	case "dns/preference":
		if p := s.picker; p != nil {
			p.mu.Lock()
			defer p.mu.Unlock()
			b, err := json.Marshal(map[string]any{"File": map[string]any{"Policy": p.file.Policy}, "Persistent": p.path != "", "Listen": p.addr, "Local": p.local, "Networks": p.networkNames(), "Bind": p.bind, "Busy": p.busy, "Problem": p.problem})
			if err != nil {
				return err
			}
			return json.Unmarshal(b, v)
		}
	}
	return errors.New("暂时无法读取代理状态")
}

// RouterOS fetch needs an issuer. Keep the existing browser identity intact
// and offer a separate certificate chain solely to the gateway's VETH address.
func (s *server) nativeTLS(cfg *tls.Config, dir string) error {
	n := s.nativeConsole
	if n == nil {
		return nil
	}
	f := filepath.Join(dir, "native-agent.pem")
	data, err := os.ReadFile(f)
	if os.IsNotExist(err) {
		chain, key := n.NewIssuer()
		data = append(chain, key...)
		if err = atomicWriteBytes(f, data); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil || len(pair.Certificate) != 2 {
		return errors.New("invalid RouterOS bridge identity")
	}
	ca := pair.Certificate[1]
	raw := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca})
	exported := append([]byte(fmt.Sprintf("%x", sha256.Sum256(ca))), raw...)
	pub := filepath.Join(dir, "native-agent.pub")
	prev, _ := os.ReadFile(pub)
	if !bytes.Equal(prev, exported) {
		if err = atomicWriteBytes(pub, exported); err != nil {
			return err
		}
	}
	peerTLS := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, SessionTicketsDisabled: true}
	cfg.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		host, _, _ := net.SplitHostPort(h.Conn.RemoteAddr().String())
		if host == n.Peer() {
			return peerTLS, nil
		}
		return nil, nil
	}
	return nil
}
