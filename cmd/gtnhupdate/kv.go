package main

import (
	"regexp"
	"strings"
)

// key=value files with optional [sections]: .properties, .ini, Prism's
// instance.cfg, non-Forge .cfg files.
var (
	reKVSection = regexp.MustCompile(`^\s*\[([^\]]*)\]\s*$`)
	reKVLine    = regexp.MustCompile(`^(\s*)([^#;!\s=\[][^=]*?)\s*=(.*)$`)
)

type kvEntry struct {
	path   string // section + "\x00" + key
	value  string
	prefix string
	line   int
}

type kvFile struct {
	lines   []string
	entries map[string]*kvEntry
	order   []string
	lastIn  map[string]int // section -> last line that belongs to it
}

func parseKV(text string) (*kvFile, bool) {
	f := &kvFile{lines: splitLines(text), entries: map[string]*kvEntry{}, lastIn: map[string]int{"": -1}}
	section := ""
	n := 0
	for i, line := range f.lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";") ||
			strings.HasPrefix(t, "!") || strings.HasPrefix(t, "//") {
			continue
		}
		if m := reKVSection.FindStringSubmatch(line); m != nil {
			section = m[1]
			f.lastIn[section] = i
			continue
		}
		m := reKVLine.FindStringSubmatch(line)
		if m == nil {
			return nil, false
		}
		raw := m[3]
		lead := len(raw) - len(strings.TrimLeft(raw, " \t"))
		e := &kvEntry{
			path:   section + "\x00" + m[2],
			value:  strings.TrimSpace(raw),
			prefix: line[:len(line)-len(raw)+lead],
			line:   i,
		}
		f.lastIn[section] = i
		if _, dup := f.entries[e.path]; !dup {
			f.entries[e.path] = e
			f.order = append(f.order, e.path)
		}
		n++
	}
	return f, n > 0
}

func mergeKV(base, user, nw *kvFile, eol string, preferPack bool) (string, mergeResult) {
	var res mergeResult
	lines := append([]string(nil), nw.lines...)
	for _, p := range user.order {
		u := user.entries[p]
		n, inNew := nw.entries[p]
		var b *kvEntry
		if base != nil {
			b = base.entries[p]
		}
		switch {
		case b == nil:
			// Not in the old pack: written by the mod, it will write it again.
		case sameValue(u.value, b.value) || versionStamp(p, u.value):
			// Untouched by the user.
		case !inNew:
			res.dropped = append(res.dropped, describe(p, b.value, u.value, "", "ключа нет в новой версии"))
		case sameValue(n.value, u.value):
		case !sameValue(n.value, b.value):
			if preferPack {
				res.conflicts = append(res.conflicts, describe(p, b.value, u.value, n.value, "оставлено значение пака"))
				continue
			}
			res.conflicts = append(res.conflicts, describe(p, b.value, u.value, n.value, "оставлено ваше значение"))
			lines[n.line] = n.prefix + u.value
			res.changed = true
		default:
			res.applied = append(res.applied, describe(p, b.value, u.value, "", ""))
			lines[n.line] = n.prefix + u.value
			res.changed = true
		}
	}
	if !res.changed {
		return "", res
	}
	return strings.Join(lines, eol), res
}

// setKV sets key in section, adding it when missing.
func setKV(text, section, key, value string) string {
	f, ok := parseKV(text)
	eol := detectEOL(text)
	if !ok {
		return text
	}
	if e, ok := f.entries[section+"\x00"+key]; ok {
		f.lines[e.line] = e.prefix + value
		return strings.Join(f.lines, eol)
	}
	line := key + "=" + value
	if at, ok := f.lastIn[section]; ok {
		tail := append([]string(nil), f.lines[at+1:]...)
		f.lines = append(append(f.lines[:at+1], line), tail...)
	} else {
		f.lines = append(f.lines, "["+section+"]", line)
	}
	return strings.Join(f.lines, eol)
}
