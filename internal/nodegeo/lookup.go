// Package nodegeo reads the immutable ip2region snapshot (see NOTICE).
// Only the management UI uses these labels. No network or scheduling dependencies.
package nodegeo

import (
	"bytes"
	"compress/zlib"
	_ "embed"
	"encoding/binary"
	"io"
	"net/netip"
	"sort"
	"strings"
)

//go:embed v4.bin
var v4 []byte

type Region struct {
	Country  string `json:"country"`
	Province string `json:"province"`
	City     string `json:"city"`
	Carrier  string `json:"carrier"`
	Code     string `json:"code"`
}

// Reader reuses a single decompression buffer per request, never loading the
// complete database on a memory-constrained gateway.
type Reader struct {
	raw  [16384]byte
	zr   io.ReadCloser
	last []byte
	size int
}

func block(db, key []byte) []byte {
	n := len(key)
	width := n + 4
	start := 4 + int(binary.BigEndian.Uint32(db))
	index := db[4:start]
	count := len(index) / width
	i := sort.Search(count, func(i int) bool { return bytes.Compare(index[i*width:i*width+n], key) > 0 }) - 1
	if i < 0 {
		return nil
	}
	offset := func(i int) int { return start + int(binary.BigEndian.Uint32(index[i*width+n:])) }
	end := len(db)
	if i+1 < count {
		end = offset(i + 1)
	}
	return db[offset(i):end]
}

func (r *Reader) Lookup(addr netip.Addr) Region {
	addr = addr.Unmap()
	if !addr.Is4() || !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.Zone() != "" {
		return Region{}
	}
	db := v4
	key := addr.AsSlice()
	compressed := block(db, key)
	if len(compressed) == 0 {
		return Region{}
	}
	if r.last == nil || &compressed[0] != &r.last[0] {
		r.last = nil
		src := bytes.NewReader(compressed)
		var err error
		if r.zr == nil {
			r.zr, err = zlib.NewReader(src)
		} else {
			err = r.zr.(zlib.Resetter).Reset(src, nil)
		}
		if err != nil {
			return Region{}
		}
		r.size, err = io.ReadFull(r.zr, r.raw[:])
		closeErr := r.zr.Close()
		if (err != nil && err != io.ErrUnexpectedEOF) || closeErr != nil {
			return Region{}
		}
		r.last = compressed
	}
	// Each compressed page contains sorted range starts and NUL-terminated labels.
	n := len(key)
	var label []byte
	for data := r.raw[:r.size]; len(data) > n && bytes.Compare(data[:n], key) <= 0; {
		end := bytes.IndexByte(data[n:], 0)
		if end < 0 {
			return Region{}
		}
		label = data[n : n+end]
		data = data[n+end+1:]
	}
	fields := strings.Split(string(label), "|")
	if len(fields) != 5 {
		return Region{}
	}
	for i, s := range fields {
		if s == "0" || s == "Reserved" || s == "内网IP" {
			fields[i] = ""
		}
	}
	return Region{fields[0], fields[1], fields[2], fields[3], fields[4]}
}
