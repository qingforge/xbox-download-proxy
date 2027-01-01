// Package deploy provides the same constrained DNS operations to both installers.
package deploy

import _ "embed"

//go:embed routeros-dns-bridge.rsc
var DNSAgent string
