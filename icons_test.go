package main

import (
	"testing"
	"testing/fstest"
)

func TestItemURL(t *testing.T) {
	ic := LoadIcons(fstest.MapFS{
		"index.json": {Data: []byte(`{"[Пыль] Золото":"1.png","Красная сумка":"2.png","Водород":"4.png"}`)},
		"ids.json":   {Data: []byte(`{"single":{"gt:dust:86":"1.png"},"variants":{"m:bag:0":"3.png"}}`)},
	})
	for _, c := range []struct {
		name   string
		damage int
		label  string
		want   string
	}{
		{"gt:dust", 86, "Золотая пыль", "/icons/1.png"}, // renamed by a translation
		{"m:bag", 0, "Красная сумка", "/icons/2.png"},   // the label tells the NBT variant
		{"m:bag", 0, "Моя сумка", "/icons/3.png"},
		{"hydrogen", 0, "Водород", "/icons/4.png"},
		{"gt:dust", 87, "Новая пыль", unknownIcon},
	} {
		if got := ic.ItemURL(c.name, c.damage, c.label); got != c.want {
			t.Errorf("%s:%d %q = %s, want %s", c.name, c.damage, c.label, got, c.want)
		}
	}
}
