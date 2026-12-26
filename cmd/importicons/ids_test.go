package main

import "testing"

func TestMatchIDs(t *testing.T) {
	panel, err := parsePanel("{Damage:0s,id:1s}\n{Damage:5s,id:2s}\n" +
		"{tag:{Items:[{id:9s,Damage:3s}]},Damage:0s,id:3s}\n{tag:{a:1},Damage:0s,id:3s}\n")
	if err != nil {
		t.Fatal(err)
	}
	items := map[int]itemInfo{1: {"m:stone", "Камень"}, 2: {"gt:dust", ""}, 3: {"m:bag", "Сумка"}}
	names := []string{"Камень", "[Пыль] Золото", "Сумка", "Сумка_2"}
	ix, err := matchIDs(names, panel, items)
	if err != nil {
		t.Fatal(err)
	}
	if ix.single["gt:dust:5"] != "[Пыль] Золото" || ix.single["m:stone:0"] != "Камень" ||
		ix.variants["m:bag:0"] != "Сумка" || len(ix.single) != 2 || len(ix.variants) != 1 {
		t.Errorf("got %+v", ix)
	}
	if _, err := matchIDs([]string{"[Пыль] Золото", "Камень", "Сумка", "Сумка_2"}, panel, items); err == nil {
		t.Error("shifted icons were accepted")
	}
	if _, err := matchIDs(names[:3], panel, items); err == nil {
		t.Error("a missing icon was accepted")
	}
}
