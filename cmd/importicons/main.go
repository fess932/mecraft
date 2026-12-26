// importicons copies the NEI item panel icon dump (Options → Tools →
// Data Dumps → Item Panel, PNG mode) into assets/icons with safe file
// names and writes assets/icons/index.json mapping each NEI file name
// (the cleaned display name) to its new file.
//
// NEI names files after the display name and appends _2, _3, ... when two
// items share a name; those duplicates map to the first file. With the
// item.csv and itempanel.json dumps next to the icons it also writes
// ids.json, which finds icons by item id in any language (see ids.go).
package main

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var dupSuffix = regexp.MustCompile(`^(.*)_(\d+)$`)

func main() {
	src := flag.String("src", "", "NEI dump folder, e.g. .minecraft/dumps/itempanel_icons")
	dst := flag.String("dst", "assets/icons", "output folder")
	flag.Parse()
	if *src == "" {
		log.Fatal("usage: importicons -src <.minecraft/dumps/itempanel_icons> [-dst assets/icons]")
	}

	entries, err := os.ReadDir(*src)
	if err != nil {
		log.Fatal(err)
	}
	names := map[string]bool{}
	var list []string
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".png") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		names[base] = true
		list = append(list, base)
	}
	sort.Strings(list)

	if err := os.MkdirAll(*dst, 0o755); err != nil {
		log.Fatal(err)
	}
	if err := clean(*dst); err != nil {
		log.Fatal(err)
	}

	ids, err := loadIDs(*src, list)
	if err != nil {
		log.Printf("иконки будут искаться только по названию: %v", err)
		ids = idIndex{}
	}
	byID := map[string]bool{}
	for _, m := range []map[string]string{ids.single, ids.variants} {
		for _, base := range m {
			byID[base] = true
		}
	}

	index := map[string]string{}
	files := map[string]string{}           // dump name -> icon file
	seen := map[[sha256.Size]byte]string{} // same picture, same file
	copied, dups := 0, 0
	for _, base := range list {
		key := base
		if m := dupSuffix.FindStringSubmatch(base); m != nil && names[m[1]] {
			dups++
			key = "" // same display name as m[1], which has the name
			if !byID[base] {
				continue
			}
		}
		data, err := os.ReadFile(filepath.Join(*src, base+".png"))
		if err != nil {
			log.Fatal(err)
		}
		sum := sha256.Sum256(data)
		file, ok := seen[sum]
		if !ok {
			file = fmt.Sprintf("%05d.png", copied)
			if err := os.WriteFile(filepath.Join(*dst, file), data, 0o644); err != nil {
				log.Fatal(err)
			}
			seen[sum] = file
			copied++
		}
		files[base] = file
		if key != "" {
			index[key] = file
		}
	}

	writeJSON(filepath.Join(*dst, "index.json"), index)
	if len(byID) > 0 {
		toFiles := func(m map[string]string) map[string]string {
			out := make(map[string]string, len(m))
			for k, base := range m {
				out[k] = files[base]
			}
			return out
		}
		writeJSON(filepath.Join(*dst, "ids.json"), map[string]any{
			"single": toFiles(ids.single), "variants": toFiles(ids.variants),
		})
	}
	fmt.Printf("icons: %d files, %d names (%d repeated), %d ids -> %s\n",
		copied, len(index), dups, len(ids.single)+len(ids.variants), *dst)
}

func writeJSON(path string, v any) {
	data, err := json.MarshalIndent(v, "", " ")
	if err == nil {
		err = os.WriteFile(path, data, 0o644)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// clean removes previously imported icons but keeps other files (.gitkeep).
func clean(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".png") || n == "index.json" || n == "ids.json" {
			if err := os.Remove(filepath.Join(dir, n)); err != nil {
				return err
			}
		}
	}
	return nil
}
