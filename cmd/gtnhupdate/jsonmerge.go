package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// JSON is read into ordered objects so a merged file keeps the pack's key order.
type jobj struct {
	keys []string
	vals map[string]any
}

type missingT struct{}

var missing any = missingT{}

func parseJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := readJSON(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("лишние данные после JSON")
	}
	return v, nil
}

func readJSON(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		o := &jobj{vals: map[string]any{}}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k := kt.(string)
			v, err := readJSON(dec)
			if err != nil {
				return nil, err
			}
			if _, dup := o.vals[k]; !dup {
				o.keys = append(o.keys, k)
			}
			o.vals[k] = v
		}
		_, err := dec.Token()
		return o, err
	case json.Delim('['):
		a := []any{}
		for dec.More() {
			v, err := readJSON(dec)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err := dec.Token()
		return a, err
	}
	return t, nil
}

func jsonEqual(a, b any) bool {
	switch a := a.(type) {
	case *jobj:
		b, ok := b.(*jobj)
		if !ok || len(a.keys) != len(b.keys) {
			return false
		}
		for k, av := range a.vals {
			bv, ok := b.vals[k]
			if !ok || !jsonEqual(av, bv) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !jsonEqual(a[i], b[i]) {
				return false
			}
		}
		return true
	case json.Number:
		b, ok := b.(json.Number)
		if !ok {
			return false
		}
		if a == b {
			return true
		}
		af, e1 := strconv.ParseFloat(string(a), 64)
		bf, e2 := strconv.ParseFloat(string(b), 64)
		return e1 == nil && e2 == nil && af == bf
	}
	return a == b
}

type jsonMerger struct {
	res        mergeResult
	preferPack bool
}

func (m *jsonMerger) merge(path string, b, u, n any) any {
	if jsonEqual(u, n) {
		return n
	}
	if b != missing && jsonEqual(u, b) {
		return n
	}
	if b != missing && jsonEqual(n, b) {
		m.res.applied = append(m.res.applied, describe(path, jsonShort(b), jsonShort(u), "", ""))
		m.res.changed = true
		return u
	}
	uo, uok := u.(*jobj)
	no, nok := n.(*jobj)
	if uok && nok {
		bo, _ := b.(*jobj)
		lookup := func(k string) any {
			if bo == nil {
				return missing
			}
			if v, ok := bo.vals[k]; ok {
				return v
			}
			return missing
		}
		out := &jobj{vals: map[string]any{}}
		for _, k := range no.keys {
			out.keys = append(out.keys, k)
			uv, has := uo.vals[k]
			if !has {
				out.vals[k] = no.vals[k]
				continue
			}
			out.vals[k] = m.merge(path+"/"+k, lookup(k), uv, no.vals[k])
		}
		for _, k := range uo.keys {
			if _, inNew := no.vals[k]; inNew {
				continue
			}
			bv := lookup(k)
			if bv == missing {
				out.keys = append(out.keys, k)
				out.vals[k] = uo.vals[k]
				m.res.applied = append(m.res.applied, describe(path+"/"+k, "", jsonShort(uo.vals[k]), "", "добавлено"))
				m.res.changed = true
			} else if !jsonEqual(bv, uo.vals[k]) {
				m.res.dropped = append(m.res.dropped, describe(path+"/"+k, jsonShort(bv), jsonShort(uo.vals[k]), "", "ключа нет в новой версии"))
			}
		}
		return out
	}
	if b == missing {
		return n
	}
	if m.preferPack {
		m.res.conflicts = append(m.res.conflicts, describe(path, jsonShort(b), jsonShort(u), jsonShort(n), "оставлено значение пака"))
		return n
	}
	m.res.conflicts = append(m.res.conflicts, describe(path, jsonShort(b), jsonShort(u), jsonShort(n), "оставлено ваше значение"))
	m.res.changed = true
	return u
}

func jsonShort(v any) string {
	var sb strings.Builder
	writeJSON(&sb, v, "", "")
	return sb.String()
}

func writeJSON(sb *strings.Builder, v any, indent, step string) {
	nl := func(ind string) {
		if step != "" {
			sb.WriteString("\n" + ind)
		}
	}
	sep := ":"
	if step != "" {
		sep = ": "
	}
	switch v := v.(type) {
	case *jobj:
		if len(v.keys) == 0 {
			sb.WriteString("{}")
			return
		}
		sb.WriteString("{")
		for i, k := range v.keys {
			if i > 0 {
				sb.WriteString(",")
			}
			nl(indent + step)
			writeJSONString(sb, k)
			sb.WriteString(sep)
			writeJSON(sb, v.vals[k], indent+step, step)
		}
		nl(indent)
		sb.WriteString("}")
	case []any:
		if len(v) == 0 {
			sb.WriteString("[]")
			return
		}
		sb.WriteString("[")
		for i, e := range v {
			if i > 0 {
				sb.WriteString(",")
			}
			nl(indent + step)
			writeJSON(sb, e, indent+step, step)
		}
		nl(indent)
		sb.WriteString("]")
	case string:
		writeJSONString(sb, v)
	case json.Number:
		sb.WriteString(string(v))
	case bool:
		sb.WriteString(strconv.FormatBool(v))
	case nil:
		sb.WriteString("null")
	}
}

func writeJSONString(sb *strings.Builder, s string) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	sb.Write(bytes.TrimRight(buf.Bytes(), "\n"))
}

// jsonIndent guesses the indentation step of a pretty-printed file.
func jsonIndent(text string) string {
	for _, l := range splitLines(text)[1:] {
		if ind := leadingSpace(l); ind != "" {
			return ind
		}
	}
	if strings.Contains(strings.TrimSpace(text), "\n") {
		return "  "
	}
	return ""
}

func mergeJSONFile(base, user, nw []byte, preferPack bool) (string, mergeResult, bool) {
	u, err1 := parseJSON(user)
	n, err2 := parseJSON(nw)
	if err1 != nil || err2 != nil {
		return "", mergeResult{}, false
	}
	b := missing
	if base != nil {
		v, err := parseJSON(base)
		if err != nil {
			return "", mergeResult{}, false
		}
		b = v
	}
	m := &jsonMerger{preferPack: preferPack}
	out := m.merge("", b, u, n)
	if !m.res.changed {
		return "", m.res, true
	}
	text := string(nw)
	var sb strings.Builder
	writeJSON(&sb, out, "", jsonIndent(text))
	s := strings.ReplaceAll(sb.String(), "\n", detectEOL(text))
	if strings.HasSuffix(text, "\n") {
		s += detectEOL(text)
	}
	return s, m.res, true
}
