package main

import "testing"

func TestCatalog(t *testing.T) {
	for _, bad := range []string{"Wrong\n8.8.8.8", "XboxCn1\n127.0.0.1", "XboxCn1\n10.2.3.4", "XboxCn1\nlocalhost", "XboxCn1\n::1", "XboxCn1\n"} {
		if _, err := parse("XboxCn1", []byte(bad)); err == nil {
			t.Fatal("accepted invalid source")
		}
	}
	g, err := parse("XboxCn1", []byte("XboxCn1\n\n8.8.8.8 (中国四川成都 电信)\n8.8.8.8\n2400:3200::1"))
	if err != nil || len(g.Entries) != 2 || g.Entries[0].Province != "四川省" || g.Entries[0].City != "成都" || g.Entries[0].Carrier != "电信" {
		t.Fatal(g, err)
	}
}
