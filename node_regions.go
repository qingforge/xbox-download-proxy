package main

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"

	"github.com/qingforge/xbox-download-proxy/internal/nodegeo"
)

//go:embed node_catalog.json
var offlineCatalog []byte

// Read-only batch lookup. A body keeps addresses out of URLs and access logs.
func serveNodeRegions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	if !sameOriginWriteAllowed(r) {
		http.Error(w, "same origin only", 403)
		return
	}
	var req struct {
		IPs []string `json:"ips"`
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil || json.Unmarshal(data, &req) != nil || len(req.IPs) == 0 || len(req.IPs) > 128 {
		writeJSON(w, 400, map[string]string{"error": "expected 1 to 128 IP addresses"})
		return
	}
	out := make(map[string]nodegeo.Region, len(req.IPs))
	var reader nodegeo.Reader
	for _, ip := range req.IPs {
		addr, err := netip.ParseAddr(ip)
		if err != nil || addr.Zone() != "" {
			writeJSON(w, 400, map[string]string{"error": "invalid IP address"})
			return
		}
		if r.Context().Err() != nil {
			return
		}
		if _, ok := out[ip]; !ok {
			out[ip] = reader.Lookup(addr)
		}
	}
	writeJSON(w, 200, out)
}

// Catalog permission is scoped to this individual admin request. Nothing
// enters the shared import pool, resolver or download scheduler.
func catalogPermits(raw []byte, key, host string, ips []netip.Addr) bool {
	targets := map[string]string{"XboxCn1": benchHost, "XboxCn2": "dlassets.xboxlive.cn", "Akamai": "xvcf1.xboxlive.com", "AkamaiV2": "xvcf1.xboxlive.com"}
	if host == "" || targets[key] != host || len(ips) == 0 {
		return false
	}
	var groups []struct {
		Key     string
		Entries []struct{ IP string }
	}
	if json.Unmarshal(raw, &groups) != nil {
		return false
	}
	allowed := make(map[string]bool)
	for _, g := range groups {
		if g.Key == key {
			for _, e := range g.Entries {
				allowed[e.IP] = true
			}
		}
	}
	for _, ip := range ips {
		if !public(ip) || !allowed[ip.String()] {
			return false
		}
	}
	return true
}
