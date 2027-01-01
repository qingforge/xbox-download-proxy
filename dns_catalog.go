package main

import "slices"

// A shared inventory for the policy editor and offline RouterOS previews.
// Preserve both Akamai group memberships without duplicating DNS records.
type dnsCatalogEntry struct {
	CrossGroups []string
	Host        string
	Groups      []string
	Selectable  bool
	Preferred   bool
	Note        string
}

func (p *dnsPicker) domainCatalog(line string) []dnsCatalogEntry {
	hosts := dnsHosts()
	var catalog []dnsCatalogEntry
	index := make(map[string]int)
	for _, group := range []string{"XboxCn1", "XboxCn2", "Akamai", "AkamaiV2", "XboxApp", "Ps"} {
		for _, host := range sweepHosts(group) {
			if id, ok := index[host]; ok {
				catalog[id].Groups = append(catalog[id].Groups, group)
				continue
			}
			e := dnsCatalogEntry{CrossGroups: crossGroups(host), Host: host, Groups: []string{group}, Selectable: slices.Contains(hosts, host)}
			e.Preferred = e.Selectable && p.permitted(line, host)
			switch {
			case !e.Selectable:
				e.Note = "仅响应检查，未纳入条件转发"
			case host == psNetworkHost:
				e.Note = "测速专用，解析时沿用上游"
			case !e.Preferred:
				e.Note = "当前平台或解析策略不允许优选，沿用上游"
			}
			index[host] = len(catalog)
			catalog = append(catalog, e)
		}
	}
	return catalog
}
