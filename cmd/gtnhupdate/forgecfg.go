package main

import (
	"regexp"
	"sort"
	"strings"
)

// Forge's Configuration format:
//
//	# comment [range: 0 ~ 10, default: 3]
//	category {
//	    I:key=3
//	    S:list <
//	        a
//	     >
//	    sub { ... }
//	}
//
// OpenComputers.cfg is HOCON, close enough to parse the same way, but its
// lists are arrays: key=[] or key=[, one item per line and a closing ].
var (
	reCfgCat     = regexp.MustCompile(`^\s*("[^"]*"|[^\s"=<>{}#][^"=<>{}#]*?)\s*\{\s*$`)
	reCfgClose   = regexp.MustCompile(`^\s*\}\s*$`)
	reCfgKey     = regexp.MustCompile(`^(\s*)(?:([A-Za-z]):)?("[^"]*"|[^\s"=<>{}#~][^"=<>{}#]*?)\s*([=<])(.*)$`)
	reCfgListEnd = regexp.MustCompile(`^\s*>\s*$`)
	reCfgDefault = regexp.MustCompile(`default:\s*(.*)\]\s*$`)
)

type cfgEntry struct {
	path       string // category path + "/" + key
	list       bool
	array      bool     // a HOCON array; items are its elements
	value      string   // single value, trimmed
	items      []string // list items, trimmed
	prefix     string   // the line up to the value, for single values
	start, end int      // line range, inclusive
	dflt       string   // "[default: x]" from the comment above, single values only
	hasDefault bool
}

func (e *cfgEntry) repr() string {
	if e.list {
		return strings.Join(e.items, "\n")
	}
	if e.array {
		return "[" + strings.Join(e.items, ", ") + "]"
	}
	return e.value
}

// parseArray reads the HOCON array whose text starts with first and goes on
// in the lines after it. more is how many of those lines it takes; ok is
// false when it is not an array or never closes.
func parseArray(first string, after []string) (items []string, more int, ok bool) {
	if !strings.HasPrefix(first, "[") {
		return nil, 0, false
	}
	var item strings.Builder
	flush := func() {
		if it := strings.TrimSpace(item.String()); it != "" {
			items = append(items, it)
		}
		item.Reset()
	}
	depth := 0
	for line := first; ; more++ {
		quoted := false
	scan:
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case quoted:
				if c == '\\' && i+1 < len(line) {
					item.WriteByte(c)
					i++
					c = line[i]
				} else if c == '"' {
					quoted = false
				}
			case c == '"':
				quoted = true
			case c == '#':
				break scan
			case c == '[' || c == '{':
				if depth++; depth == 1 {
					continue
				}
			case c == ']' || c == '}':
				if depth--; depth == 0 {
					flush()
					return items, more, strings.TrimSpace(line[i+1:]) == ""
				}
			case c == ',' && depth == 1:
				flush()
				continue
			}
			item.WriteByte(c)
		}
		if depth == 1 {
			flush() // a line break separates items like a comma
		}
		if more == len(after) {
			return nil, 0, false
		}
		line = after[more]
	}
}

type cfgFile struct {
	lines   []string
	entries map[string]*cfgEntry
	order   []string
	closeAt map[string]int // category path -> line of its closing brace
	typed   bool           // seen a typed key (B:, I:, S:, ...) or a category
}

func parseForgeCfg(text string) (*cfgFile, bool) {
	f := &cfgFile{lines: splitLines(text), entries: map[string]*cfgEntry{}, closeAt: map[string]int{}}
	var stack []string
	var comments []string
	catPath := func() string { return strings.Join(stack, "/") }
	for i := 0; i < len(f.lines); i++ {
		line := f.lines[i]
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			continue
		case strings.HasPrefix(t, "#"):
			comments = append(comments, t)
			continue
		case reCfgClose.MatchString(line):
			if len(stack) == 0 {
				return nil, false
			}
			f.closeAt[catPath()] = i
			stack = stack[:len(stack)-1]
			comments = nil
			continue
		}
		if m := reCfgCat.FindStringSubmatch(line); m != nil {
			stack = append(stack, unquote(m[1]))
			f.typed = true
			comments = nil
			continue
		}
		m := reCfgKey.FindStringSubmatch(line)
		if m == nil {
			// ~CONFIG_VERSION and similar lines carry no settings.
			comments = nil
			continue
		}
		if m[2] != "" {
			f.typed = true
		}
		e := &cfgEntry{path: catPath() + "/" + unquote(m[3]), start: i, end: i}
		if m[4] == "<" {
			e.list = true
			rest := strings.TrimSpace(m[5])
			if rest == ">" {
				// "S:x < >" on one line: empty list.
			} else {
				if rest != "" {
					return nil, false
				}
				j := i + 1
				for ; j < len(f.lines) && !reCfgListEnd.MatchString(f.lines[j]); j++ {
					if it := strings.TrimSpace(f.lines[j]); it != "" {
						e.items = append(e.items, it)
					}
				}
				if j == len(f.lines) {
					return nil, false
				}
				e.end = j
				i = j
			}
		} else {
			raw := m[5]
			e.value = strings.TrimSpace(raw)
			lead := len(raw) - len(strings.TrimLeft(raw, " \t"))
			e.prefix = line[:len(line)-len(raw)+lead]
			for k := len(comments) - 1; k >= 0; k-- {
				if d := reCfgDefault.FindStringSubmatch(comments[k]); d != nil {
					e.dflt, e.hasDefault = strings.TrimSpace(d[1]), true
					break
				}
			}
			if m[2] == "" {
				if items, more, ok := parseArray(e.value, f.lines[i+1:]); ok {
					e.array, e.items = true, items
					e.end = i + more
					i = e.end
				}
			}
		}
		comments = nil
		if _, dup := f.entries[e.path]; !dup {
			f.entries[e.path] = e
			f.order = append(f.order, e.path)
		}
	}
	if len(stack) != 0 {
		return nil, false
	}
	return f, f.typed
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

// mergeForgeCfg applies the user's changes (user against base, the old pack's
// file) to the new pack's file. base may be nil: then a key counts as changed
// when it differs from the default its comment documents.
func mergeForgeCfg(base, user, nw *cfgFile, eol string, preferPack bool) (string, mergeResult) {
	var res mergeResult
	type edit struct {
		from, to int // replace lines [from, to); from == to inserts
		lines    []string
	}
	var edits []edit
	for _, p := range user.order {
		u := user.entries[p]
		n, inNew := nw.entries[p]
		var b *cfgEntry
		if base != nil {
			b = base.entries[p]
		}
		var baseVal string
		switch {
		case b != nil:
			baseVal = b.repr()
		case !u.list && u.hasDefault:
			baseVal = u.dflt
		default:
			// Neither the old pack nor a documented default says what the
			// value was: written by the mod itself, keep the pack's.
			continue
		}
		if sameValue(u.repr(), baseVal) || versionStamp(p, u.repr()) {
			continue
		}
		if !inNew {
			if b != nil {
				res.dropped = append(res.dropped, describe(p, b.repr(), u.repr(), "", "ключа нет в новой версии"))
				continue
			}
			cat := p[:strings.LastIndex(p, "/")]
			at, ok := nw.closeAt[cat]
			if !ok && cat != "" {
				res.dropped = append(res.dropped, describe(p, baseVal, u.repr(), "", "категории нет в новой версии"))
				continue
			}
			if !ok {
				at = len(nw.lines)
			}
			edits = append(edits, edit{at, at, user.lines[u.start : u.end+1]})
			res.applied = append(res.applied, describe(p, baseVal, u.repr(), "", ""))
			continue
		}
		if sameValue(n.repr(), u.repr()) {
			continue
		}
		if n.list != u.list {
			res.conflicts = append(res.conflicts, describe(p, baseVal, u.repr(), n.repr(), "сменился тип, оставлено значение пака"))
			continue
		}
		if !sameValue(n.repr(), baseVal) {
			if preferPack {
				res.conflicts = append(res.conflicts, describe(p, baseVal, u.repr(), n.repr(), "оставлено значение пака"))
				continue
			}
			res.conflicts = append(res.conflicts, describe(p, baseVal, u.repr(), n.repr(), "оставлено ваше значение"))
		} else {
			res.applied = append(res.applied, describe(p, baseVal, u.repr(), "", ""))
		}
		if n.array || u.array {
			edits = append(edits, edit{n.start, n.end + 1, user.lines[u.start : u.end+1]})
			continue
		}
		if !n.list {
			edits = append(edits, edit{n.start, n.start + 1, []string{n.prefix + u.value}})
			continue
		}
		indent := leadingSpace(nw.lines[n.start]) + "    "
		if n.end > n.start+1 {
			indent = leadingSpace(nw.lines[n.start+1])
		}
		items := make([]string, len(u.items))
		for i, it := range u.items {
			items[i] = indent + it
		}
		if n.end == n.start {
			// Single-line empty list: rewrite it as a block.
			head := strings.TrimRight(nw.lines[n.start], " \t>")
			lines := append([]string{head}, items...)
			lines = append(lines, leadingSpace(nw.lines[n.start])+" >")
			edits = append(edits, edit{n.start, n.start + 1, lines})
		} else {
			edits = append(edits, edit{n.start + 1, n.end, items})
		}
	}
	if len(edits) == 0 {
		return "", res
	}
	res.changed = true
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].from > edits[j].from })
	lines := append([]string(nil), nw.lines...)
	for _, e := range edits {
		tail := append([]string(nil), lines[e.to:]...)
		lines = append(append(lines[:e.from], e.lines...), tail...)
	}
	return strings.Join(lines, eol), res
}

func leadingSpace(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, " \t"))]
}

func describe(p, base, user, pack, why string) string {
	p = strings.TrimPrefix(p, "/")
	p = strings.ReplaceAll(p, "\x00", "/")
	s := p + ": " + short(base) + " → " + short(user)
	if pack != "" {
		s += " (в паке теперь " + short(pack) + ")"
	}
	if why != "" {
		s += " — " + why
	}
	return s
}

func short(s string) string {
	s = strings.ReplaceAll(s, "\n", ", ")
	if s == "" {
		s = `""`
	}
	if r := []rune(s); len(r) > 60 {
		return string(r[:57]) + "…"
	}
	return s
}
