package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	cat "github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
)

const catalogHost = "raw.githubusercontent.com"

// Resolve over the first line. Only the catalog client uses the dedicated HTTPS source.
// The catalog service never receives an administrator credential.
func (s *server) catalogClient() *http.Client {
	t := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, DisableCompression: true, IdleConnTimeout: 20 * time.Second}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != catalogHost+":443" {
			return nil, errors.New("unexpected catalog origin")
		}
		wan := names[0]
		for _, ip := range resolve(s.activeStore().withContext(ctx), wan, catalogHost) {
			if !public(ip) {
				continue
			}
			if c, e := dial("172.29.253.4", "tcp4").DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), "443")); e == nil {
				return c, nil
			}
		}
		return nil, errors.New("catalog origin unreachable")
	}
	return &http.Client{Timeout: 18 * time.Second, Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func fetchCatalog(ctx context.Context, client *http.Client) (map[string]string, error) {
	result := map[string]string{}
	for _, group := range cat.Keys {
		req, err := http.NewRequestWithContext(ctx, "GET", "https://"+catalogHost+"/skydevil88/XboxDownload/master/IP/IP."+group+".txt", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "Xbox-Download-Proxy-Catalog")
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, 262145))
		res.Body.Close()
		if err != nil || len(raw) > 262144 || res.StatusCode != 200 {
			return nil, errors.New("invalid group response")
		}
		result[group] = strings.TrimPrefix(string(raw), "\ufeff")
	}
	_, err := compileLists(result)
	return result, err
}
func (x listState) due(now int64) bool {
	if x.Requested {
		return true
	}
	if x.Hours == 0 {
		return false
	}
	delay := int64(x.Hours) * 3600000
	if x.Error != "" {
		delay = 3600000
	}
	return x.Checked == 0 || now-x.Checked >= delay
}

func (s *server) catalogTick(ctx context.Context, client *http.Client) {
	h := &s.hub
	h.mu.Lock()
	h.expireLocked(s.activeStore().epoch())
	due := h.lists.due(time.Now().UnixMilli()) && !h.trial.Running && !h.trial.Verifying && !h.trial.Applied
	stamp := h.catalogRevision
	h.mu.Unlock()
	if !due {
		return
	}
	files, err := fetchCatalog(ctx, client)
	if ctx.Err() != nil {
		return
	}
	q := selectionRequest{Files: files}
	if err != nil {
		q.Error = "fetch"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.catalogRevision != stamp {
		return
	}
	if err := h.changeLocked("sync", q); err != nil && !h.trial.Running && !h.trial.Applied && !h.trial.Verifying {
		_ = h.changeLocked("sync", selectionRequest{Error: "validation"})
	}
}
func (s *server) startCatalog(ctx context.Context) error {
	if os.Getenv("XBOX_DOWNLOAD_PROXY_NATIVE_CATALOG") != "1" {
		return nil
	}
	if s.nativeConsole == nil || s.hub.path == "" {
		return errors.New("native catalog requires persistent integrated management")
	}
	if _, err := os.Stat(s.hub.path); os.IsNotExist(err) {
		if err = s.hub.change("schedule", selectionRequest{Hours: 24}); err != nil {
			return err
		}
	}
	go func() {
		c := s.catalogClient()
		defer c.CloseIdleConnections()
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.catalogTick(ctx, c)
			}
		}
	}()
	return nil
}
