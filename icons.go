package main

import (
	"encoding/json"
	"io/fs"
	"log"
	"strconv"
	"strings"
)

// Icons maps item labels to icon files produced by cmd/importicons.
type Icons struct {
	byKey   map[string]string
	byLower map[string]string
	ids     struct {
		Single   map[string]string `json:"single"`   // "mod:item:damage" of plain items
		Variants map[string]string `json:"variants"` // of items with NBT variants: the first one's icon
	}
}

const unknownIcon = "/static/unknown.svg"

func LoadIcons(fsys fs.FS) *Icons {
	ic := &Icons{byKey: map[string]string{}, byLower: map[string]string{}}
	data, err := fs.ReadFile(fsys, "index.json")
	if err != nil {
		log.Printf("icons: no index.json, icons disabled (run cmd/importicons)")
		return ic
	}
	if err := json.Unmarshal(data, &ic.byKey); err != nil {
		log.Printf("icons: bad index.json: %v", err)
		return ic
	}
	for k, v := range ic.byKey {
		lk := strings.ToLower(k)
		if _, ok := ic.byLower[lk]; !ok {
			ic.byLower[lk] = v
		}
	}
	if data, err := fs.ReadFile(fsys, "ids.json"); err == nil {
		if err := json.Unmarshal(data, &ic.ids); err != nil {
			log.Printf("icons: bad ids.json: %v", err)
		}
	}
	log.Printf("icons: %d labels, %d ids", len(ic.byKey), len(ic.ids.Single)+len(ic.ids.Variants))
	return ic
}

// ItemURL returns the icon path for an item. Ids do not depend on the
// language and the translation, so they go before the label, except for
// items whose NBT variants look different: there the label is more exact.
func (ic *Icons) ItemURL(name string, damage int, label string) string {
	id := name + ":" + strconv.Itoa(damage)
	if f, ok := ic.ids.Single[id]; ok {
		return "/icons/" + f
	}
	if u := ic.URL(label); u != unknownIcon {
		return u
	}
	if f, ok := ic.ids.Variants[id]; ok {
		return "/icons/" + f
	}
	return unknownIcon
}

// URL returns the icon path for a label, or a placeholder.
func (ic *Icons) URL(label string) string {
	k := IconKey(label)
	if f, ok := ic.byKey[k]; ok {
		return "/icons/" + f
	}
	if f, ok := ic.byLower[strings.ToLower(k)]; ok {
		return "/icons/" + f
	}
	return unknownIcon
}

// IconKey turns a display name into the file name NEI uses for its icon
// dump: formatting codes stripped, then `"<>|:*?\/` and control characters
// replaced with '_' (NEI GuiItemIconDumper.cleanFileName).
func IconKey(label string) string {
	var b strings.Builder
	skip := false
	for _, r := range label {
		if skip {
			skip = false
			continue
		}
		if r == '§' {
			skip = true
			continue
		}
		if r < 32 || strings.ContainsRune(`"<>|:*?\/`, r) {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
