package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func testPack(t *testing.T, files ...[2]string) *pack {
	t.Helper()
	fp := filepath.Join(t.TempDir(), "pack.zip")
	f, err := os.Create(fp)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	files = append([][2]string{{"mmc-pack.json", "{}"}, {"instance.cfg", "[General]\nname=x\n"}}, files...)
	for _, e := range files {
		w, err := zw.Create("GTNH/" + e[0])
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(e[1]))
	}
	zw.Close()
	f.Close()
	pk, err := openPack(fp)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pk.zr.Close() })
	return pk
}

// GTNH 2.9.3 spells some folders differently than they are on disk, and
// ships ru_Ru.lang next to ru_RU.lang.
func TestPathCase(t *testing.T) {
	defer func(v bool) { foldCase = v }(foldCase)
	foldCase = true

	const disk, packed = "config/load/Books/de.lang", "config/load/books/de.lang"
	const mineDisk, minePacked = "config/load/Books/mine.bin", "config/load/books/mine.bin"
	old := testPack(t, [2]string{".minecraft/" + packed, "old"}, [2]string{".minecraft/" + minePacked, "base"})
	nw := testPack(t,
		[2]string{".minecraft/" + packed, "new pack"},
		[2]string{".minecraft/" + minePacked, "base"},
		[2]string{".minecraft/config/ru_Ru.lang", "first"},
		[2]string{".minecraft/config/ru_RU.lang", "last"})

	dir := t.TempDir()
	for rel, s := range map[string]string{
		"instance.cfg": "[General]\nname=x\n", ".minecraft/" + disk: "old", ".minecraft/" + mineDisk: "player's",
	} {
		fp := filepath.Join(dir, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(fp), 0o755)
		if err := os.WriteFile(fp, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := newPlanner(&instance{dir: dir, mc: filepath.Join(dir, ".minecraft")}, old, nw)
	if err := p.build("new"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for k := range p.items {
		if prev, dup := seen[foldPath(k)]; dup {
			t.Errorf("two items for one file: %s, %s", prev, k)
		}
		seen[foldPath(k)] = k
	}
	dest := filepath.Join(t.TempDir(), "new")
	if err := p.execute(dest); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{packed: "new pack", minePacked: "player's", "config/ru_RU.lang": "last"} {
		got, err := os.ReadFile(filepath.Join(dest, ".minecraft", filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", rel, got, err, want)
		}
	}
}
