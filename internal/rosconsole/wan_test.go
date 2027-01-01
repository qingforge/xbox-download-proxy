package rosconsole

import (
	"strings"
	"testing"
)

func TestWANInterfaceSamples(t *testing.T) {
	if len(wanSamples("", nil, 10)) != 0 {
		t.Fatal("old agents must not invent links")
	}
	first := wanSamples("wan-a|true|192.0.2.1|20|40;wan-b|false|||;wan-x|true||3|1;", nil, 10)
	if len(first) != 3 || first[0].RxBps != nil || first[1].Running {
		t.Fatal(first)
	}
	raw := "wan-b|true|192.0.2.3|20|40;wan-a|true|192.0.2.1|120|40;wan-a|false|||;<invalid>|true|||;wan-x|true||1|2;"
	next := wanSamples(raw, first, 10)
	if len(next) != 3 || next[0].RxBps != nil || next[1].RxBps == nil || *next[1].RxBps != 80 || next[1].TxBps == nil || *next[1].TxBps != 0 || next[2].RxBps != nil {
		t.Fatal(next)
	}
	for _, gap := range []int64{-1, 0, 35, 40} {
		if wanSamples(raw, first, gap)[1].RxBps != nil {
			t.Fatal("stale rate")
		}
	}
	if len(wanSamples(strings.Repeat("invalid;", 1000), nil, 10)) != 0 {
		t.Fatal("invalid link")
	}
}
