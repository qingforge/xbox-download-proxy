package rosconsole

import (
	"archive/zip"
	"crypto/sha256"
	_ "embed"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/qingforge/xbox-download-proxy/deploy"
)

//go:embed agent.rsc.tmpl
var template string

func hostLiteral() string {
	_, b, _ := strings.Cut(deploy.DNSAgent, ":local hosts ")
	a, _, _ := strings.Cut(b, "\n")
	return strings.TrimSpace(a)
}
func domains() []string { return strings.Split(strings.Trim(hostLiteral(), "{}\""), "\";\"") }
func (s *console) ca() []byte {
	b, _ := os.ReadFile(filepath.Join(s.dir, "console-ca.crt"))
	return b
}
func (s *console) fingerprint() string {
	b, _ := pem.Decode(s.ca())
	if b == nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(b.Bytes))
}
func (s *console) scripts() (string, string) {
	c := s.cfg
	fp := s.fingerprint()
	if !c.valid() || len(fp) != 64 {
		return "", ""
	}
	_, body, start := strings.Cut(deploy.DNSAgent, "# BEGIN scoped DNS operations")
	src, _, end := strings.Cut(body, "# END scoped DNS operations")
	if !start || !end || len(domains()) != 17 {
		return "", ""
	}
	uninstall := `# First clear temporary permissions, restore test access and review disabled entries.
{
    :if ([:len [/ip/firewall/filter/find where comment="xbox-check-@MARK@" or comment="xbox-pause-@MARK@"]]>0 || [:len [/ip/firewall/address-list/find where list="xbox-check-@MARK@"]]>0) do={:error "clear test restrictions and TLS entries first"}
    :local tasks [/system/scheduler/find where name="xbox-local-agent" and comment="xbox-console-@MARK@"]
    :foreach task in=$tasks do={/system/scheduler/remove $task}
    :delay 2s
    :foreach sc in=[/system/script/find where name="xbox-local-agent" and comment="xbox-console-@MARK@"] do={/system/script/remove $sc}
    :foreach ca in=[/certificate/find where fingerprint="@FP@" and trust-store=fetch] do={/certificate/remove $ca}
}
`
	rp := strings.NewReplacer("@IP@", c.Proxy, "@VETH@", c.Interface, "@WAN@", c.WAN, "@CLIENT@", c.Client, "@SOURCE@", c.Source, "@ROUTER@", c.Router, "@ROUTER_RE@", strings.ReplaceAll(c.Router, ".", "[.]"), "@TOKEN@", s.key, "@CONTAINER@", c.Container, "@IMAGE@", c.Image, "@MARK@", fp[:10], "@FP@", fp, "@HOSTS@", hostLiteral(), "@DNS@", src)
	return rp.Replace(template), rp.Replace(uninstall)
}
func (s *console) kit(w io.Writer) {
	a, b := s.scripts()
	z := zip.NewWriter(w)
	defer z.Close()
	for name, body := range map[string]string{"console-ca.crt": string(s.ca()), "install-console.rsc": a, "remove-console.rsc": b, "SHA256.txt": s.fingerprint() + "   console-ca.crt (DER)\n"} {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0600)
		f, e := z.CreateHeader(h)
		if e != nil {
			return
		}
		if _, e = io.WriteString(f, body); e != nil {
			return
		}
	}
}
