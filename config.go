package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
)

// Set once before opening a socket. Tests use RFC 5737 documentation addresses.
var (
	fallbackEnabled bool
	listener        = "127.0.0.1:18080"
	clientIP        = "192.0.2.10"
	source          = map[string]string{}
	resolvers       = []string{"223.5.5.5:53", "119.29.29.29:53"}
)

const maxLines = 8

type config struct {
	dashboard bool
	bind      netip.AddrPort
	client    netip.Addr
	sources   []netip.Addr
	dns       []string
}

func readConfig(get func(string) string) (config, error) {
	var c config
	c.bind, _ = netip.ParseAddrPort(get("XBOX_DOWNLOAD_PROXY_LISTEN"))
	c.client, _ = netip.ParseAddr(get("XBOX_DOWNLOAD_PROXY_CLIENT"))
	valid := func(a netip.Addr) bool { return a.Is4() && (a.IsPrivate() || a.IsLoopback()) }
	if !valid(c.bind.Addr()) || c.bind.Port() < 1024 || !valid(c.client) {
		return c, fmt.Errorf("XBOX_DOWNLOAD_PROXY_LISTEN must be private IPv4:port (>=1024) and XBOX_DOWNLOAD_PROXY_CLIENT a single private IPv4 address")
	}
	switch get("XBOX_DOWNLOAD_PROXY_DASHBOARD") {
	case "", "0":
	case "1":
		c.dashboard = true
	default:
		return c, fmt.Errorf("XBOX_DOWNLOAD_PROXY_DASHBOARD must be 0 or 1")
	}
	raw := get("XBOX_DOWNLOAD_PROXY_SOURCES")
	if raw != "" {
		seen := map[netip.Addr]bool{c.bind.Addr(): true, c.client: true}
		for _, s := range strings.Split(raw, ",") {
			a, err := netip.ParseAddr(strings.TrimSpace(s))
			if err != nil || !a.Is4() || !a.IsPrivate() || seen[a] {
				return c, fmt.Errorf("invalid or duplicated source address")
			}
			c.sources = append(c.sources, a)
			seen[a] = true
		}
		if len(c.sources) > maxLines {
			return c, fmt.Errorf("XBOX_DOWNLOAD_PROXY_SOURCES accepts up to %d source addresses", maxLines)
		}
	}
	if raw := get("XBOX_DOWNLOAD_PROXY_RESOLVERS"); raw != "" {
		for _, s := range strings.Split(raw, ",") {
			a, err := netip.ParseAddr(strings.TrimSpace(s))
			if err != nil || !public(a) {
				return c, fmt.Errorf("XBOX_DOWNLOAD_PROXY_RESOLVERS requires two public IPv4 resolvers")
			}
			c.dns = append(c.dns, a.String()+":53")
		}
		if len(c.dns) != 2 || c.dns[0] == c.dns[1] {
			return c, fmt.Errorf("expected two different IPv4 resolvers")
		}
	}
	return c, nil
}

func configure() error {
	c, err := readConfig(os.Getenv)
	if err != nil {
		return err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	own := map[netip.Addr]bool{}
	for _, s := range addrs {
		if p, e := netip.ParsePrefix(s.String()); e == nil {
			own[p.Addr()] = true
		}
	}
	for _, a := range append(c.sources, c.bind.Addr()) {
		if !own[a] {
			return fmt.Errorf("address %s is missing on the container", a)
		}
	}
	listener = c.bind.String()
	clientIP = c.client.String()
	if len(c.dns) != 0 {
		resolvers = c.dns
	}
	names, source = bindings(c.sources)
	fallbackEnabled = len(c.sources) == 0 && os.Getenv("XBOX_DOWNLOAD_PROXY_ENCRYPTED_LOOKUP_FALLBACK") == "1"
	dashboardEnabled = c.dashboard
	return nil
}

// A supplied address always means explicit binding, even with one line.
func bindings(addrs []netip.Addr) ([]string, map[string]string) {
	if len(addrs) == 0 {
		return []string{"direct"}, map[string]string{"direct": "0.0.0.0"}
	}
	ids := make([]string, len(addrs))
	addresses := make(map[string]string, len(addrs))
	for i, addr := range addrs {
		ids[i] = fmt.Sprintf("line-%d", i+1)
		addresses[ids[i]] = addr.String()
	}
	return ids, addresses
}
