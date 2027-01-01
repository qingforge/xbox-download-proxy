// Build an optional private dashboard catalog from already downloaded text lists.
// Run from the source root with go run ./cmd/node-catalog /path/to/IP > node_catalog.json
package main

import (
	"encoding/json"
	"github.com/qingforge/xbox-download-proxy/internal/nodecatalog"
	"os"
	"path/filepath"
)

var parse = nodecatalog.Parse

func main() {
	if len(os.Args) != 2 {
		panic("expected local directory of XboxDownload IP files")
	}
	var groups []nodecatalog.Group
	for _, key := range nodecatalog.Keys {
		b, err := os.ReadFile(filepath.Join(os.Args[1], "IP."+key+".txt"))
		if err != nil {
			panic(err)
		}
		g, err := parse(key, b)
		if err != nil {
			panic(err)
		}
		groups = append(groups, g)
	}
	if err := json.NewEncoder(os.Stdout).Encode(groups); err != nil {
		panic(err)
	}
}
