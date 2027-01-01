package nodecatalog

import (
	"bufio"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/qingforge/xbox-download-proxy/internal/nodegeo"
)

type Entry struct {
	IP    string `json:"ip"`
	Label string `json:"label"`
	nodegeo.Region
}
type Group struct {
	Key     string  `json:"key"`
	Digest  string  `json:"sha256"`
	Entries []Entry `json:"entries"`
}

func Parse(key string, data []byte) (Group, error) {
	out := Group{Key: key, Digest: fmt.Sprintf("%x", sha256.Sum256(data))}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	if len(data) > 1<<20 || !sc.Scan() || strings.TrimPrefix(sc.Text(), "\ufeff") != key {
		return out, fmt.Errorf("invalid header for %s", key)
	}
	var db nodegeo.Reader
	seen := map[netip.Addr]bool{}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		addr, err := netip.ParseAddr(strings.Fields(line)[0])
		if err != nil || !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.Zone() != "" || addr.Is4In6() {
			return out, fmt.Errorf("invalid catalog Entry in %s", key)
		}
		if seen[addr] {
			continue
		}
		seen[addr] = true
		label := strings.Trim(strings.TrimSpace(line[len(strings.Fields(line)[0]):]), "()")
		if len(seen) > 4096 || !utf8.ValidString(label) || len(label) > 192 {
			return out, fmt.Errorf("catalog limits exceeded")
		}
		region := db.Lookup(addr)
		// Keep upstream Chinese labels together, never mix a different province's city.
		if strings.HasPrefix(label, "中国") {
			parts := strings.Fields(label)
			if len(parts) > 1 {
				region.Carrier = parts[1]
			}
			region.Country = "中国"
			region.Code = "CN"
			loc := strings.TrimPrefix(parts[0], "中国")
			for _, name := range strings.Fields("黑龙江 内蒙古 北京 天津 河北 山西 辽宁 吉林 上海 江苏 浙江 安徽 福建 江西 山东 河南 湖北 湖南 广东 广西 海南 重庆 四川 贵州 云南 西藏 陕西 甘肃 青海 宁夏 新疆 香港 澳门 台湾") {
				if !strings.HasPrefix(loc, name) {
					continue
				}
				region.Province = name + "省"
				if strings.Contains("北京 天津 上海 重庆", name) {
					region.Province = name + "市"
				}
				if strings.Contains("内蒙古 广西 西藏 宁夏 新疆 香港 澳门", name) {
					region.Province = name
				}
				region.City = strings.TrimPrefix(loc, name)
				if region.City == "" && strings.HasSuffix(region.Province, "市") {
					region.City = region.Province
				}
				break
			}
		}
		out.Entries = append(out.Entries, Entry{addr.String(), label, region})
	}
	if len(out.Entries) == 0 {
		return out, fmt.Errorf("empty Group")
	}
	return out, sc.Err()
}

var Keys = []string{"XboxCn1", "XboxCn2", "Akamai", "AkamaiV2", "XboxApp", "Ps"}
