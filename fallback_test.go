package main

import (
	"strings"
	"testing"
)

func TestFallbackOnlyPublic(t *testing.T) {
	raw := `{"Status":0,"Question":{"name":"example.org.","type":1},"Answer":[{"type":1,"data":"1.1.1.1"},{"type":1,"data":"1.1.1.1"},{"type":1,"data":"198.18.2.7"},{"type":1,"data":"127.0.0.1"},{"type":1,"data":"172.20.0.5"},{"type":1,"data":"169.254.169.254"},{"type":5,"data":"8.8.8.8"}]}`
	v := parseDNSJSON(strings.NewReader(raw), "example.org")
	if len(v) != 1 || v[0].String() != "1.1.1.1" {
		t.Fatal(v)
	}
	if len(parseDNSJSON(strings.NewReader(raw), "other.org")) > 0 {
		t.Fatal("mismatched question")
	}
}
