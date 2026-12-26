package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Icon files are named after display names, which change with the language
// and with every new translation. The other two dumps of NEI tell the ids:
// itempanel.json lists the items of the panel in the order the icons were
// written, item.csv names the numeric ids.

type panelItem struct {
	id, damage int
	nbt        bool
}

var (
	rePanelID     = regexp.MustCompile(`[{,]id:(-?\d+)s`)
	rePanelDamage = regexp.MustCompile(`[{,]Damage:(-?\d+)s`)
	reFormat      = regexp.MustCompile(`§.`)
)

// parsePanel reads itempanel.json: one item in NBT notation per line.
func parsePanel(text string) ([]panelItem, error) {
	var out []panelItem
	for n, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		// Items inside the tag have ids too; the item's own come last.
		ids, dmg := rePanelID.FindAllStringSubmatch(l, -1), rePanelDamage.FindAllStringSubmatch(l, -1)
		if ids == nil || dmg == nil {
			return nil, fmt.Errorf("itempanel.json:%d: нет id или Damage", n+1)
		}
		id, _ := strconv.Atoi(ids[len(ids)-1][1])
		d, _ := strconv.Atoi(dmg[len(dmg)-1][1])
		out = append(out, panelItem{id, d, strings.Contains(l, "tag:")})
	}
	return out, nil
}

type itemInfo struct{ name, display string }

func readItems(path string) (map[int]itemInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	out := map[int]itemInfo{}
	for _, row := range rows {
		if len(row) < 6 {
			continue
		}
		if id, err := strconv.Atoi(row[1]); err == nil {
			out[id] = itemInfo{row[0], cleanName(row[5])}
		}
	}
	return out, nil
}

// cleanName is NEI's GuiItemIconDumper.cleanFileName.
func cleanName(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`"<>|:*?\/`, r) {
			return '_'
		}
		return r
	}, reFormat.ReplaceAllString(s, ""))
}

// idIndex maps "mod:item:damage" to the icon (file name without .png).
// single holds items with one entry in the panel, variants those with NBT
// variants, where the icon is only the first of several.
type idIndex struct{ single, variants map[string]string }

func matchIDs(ordered []string, panel []panelItem, items map[int]itemInfo) (idIndex, error) {
	ix := idIndex{map[string]string{}, map[string]string{}}
	if len(ordered) != len(panel) {
		return ix, fmt.Errorf("иконок %d, а предметов в itempanel.json %d", len(ordered), len(panel))
	}
	checked, right := 0, 0
	for i, p := range panel {
		it, ok := items[p.id]
		if !ok {
			continue
		}
		if p.damage == 0 && !p.nbt && it.display != "" {
			checked++
			if n := ordered[i]; n == it.display || strings.HasPrefix(n, it.display+"_") {
				right++
			}
		}
		key := it.name + ":" + strconv.Itoa(p.damage)
		_, one := ix.single[key]
		_, many := ix.variants[key]
		switch {
		case many:
		case one:
			ix.variants[key] = ix.single[key]
			delete(ix.single, key)
		case p.nbt:
			ix.variants[key] = ordered[i]
		default:
			ix.single[key] = ordered[i]
		}
	}
	// One lost or extra file would shift every icon after it.
	if checked == 0 || right*100 < checked*99 {
		return ix, fmt.Errorf("порядок иконок не сходится с itempanel.json (%d из %d)", right, checked)
	}
	return ix, nil
}

// loadIDs reads the dumps next to the icon folder.
func loadIDs(src string, names []string) (idIndex, error) {
	dumps := filepath.Dir(filepath.Clean(src))
	text, err := os.ReadFile(filepath.Join(dumps, "itempanel.json"))
	if err != nil {
		return idIndex{}, err
	}
	panel, err := parsePanel(string(text))
	if err != nil {
		return idIndex{}, err
	}
	items, err := readItems(filepath.Join(dumps, "item.csv"))
	if err != nil {
		return idIndex{}, err
	}
	type entry struct {
		name string
		born int64
		num  uint64
		ok   bool
	}
	list := make([]entry, len(names))
	idx := make(chan int)
	var wg sync.WaitGroup
	for range runtime.NumCPU() {
		wg.Go(func() {
			for i := range idx {
				e := entry{name: names[i]}
				e.born, e.num, e.ok = fileOrder(filepath.Join(src, names[i]+".png"))
				list[i] = e
			}
		})
	}
	for i := range names {
		idx <- i
	}
	close(idx)
	wg.Wait()
	for _, e := range list {
		if !e.ok {
			return idIndex{}, errors.New("порядок создания файлов неизвестен (нужна Windows)")
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].born != list[j].born {
			return list[i].born < list[j].born
		}
		return list[i].num < list[j].num
	})
	ordered := make([]string, len(list))
	for i, e := range list {
		ordered[i] = e.name
	}
	return matchIDs(ordered, panel, items)
}
