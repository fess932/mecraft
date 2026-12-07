package main

import (
	"bytes"
	"path"
	"regexp"
	"strconv"
	"strings"
)

type mergeResult struct {
	changed   bool     // the output differs from the new pack's file
	applied   []string // user changes carried into the new file
	conflicts []string // both the user and the pack changed it
	dropped   []string // user changes the new version has no place for
}

// mergeText does a three-way merge of one config file by format. base is
// the old pack's file (nil when the old pack did not ship it), user the
// player's, nw the new pack's. ok is false when the format is unknown or a
// file does not parse; the caller then decides for the whole file.
func mergeText(name string, base, user, nw []byte, preferPack bool) (out []byte, res mergeResult, ok bool) {
	ext := strings.ToLower(path.Ext(name))
	eol := detectEOL(string(nw))
	finish := func(s string) []byte {
		if s != "" && hasFinalEOL(nw) && !strings.HasSuffix(s, eol) {
			s += eol
		}
		return []byte(s)
	}
	switch ext {
	case ".json":
		s, res, ok := mergeJSONFile(base, user, nw, preferPack)
		return []byte(s), res, ok
	case ".cfg", ".conf":
		u, uok := parseForgeCfg(string(user))
		n, nok := parseForgeCfg(string(nw))
		var b *cfgFile
		bok := true
		if base != nil {
			b, bok = parseForgeCfg(string(base))
		}
		if uok && nok && bok {
			s, res := mergeForgeCfg(b, u, n, eol, preferPack)
			return finish(s), res, true
		}
		fallthrough
	case ".properties", ".ini", ".toml", ".txt":
		u, uok := parseKV(string(user))
		n, nok := parseKV(string(nw))
		var b *kvFile
		bok := true
		if base != nil {
			b, bok = parseKV(string(base))
		}
		if uok && nok && bok {
			s, res := mergeKV(b, u, n, eol, preferPack)
			return finish(s), res, true
		}
	}
	return nil, mergeResult{}, false
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func detectEOL(s string) string {
	if strings.Contains(s, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func hasFinalEOL(b []byte) bool { return bytes.HasSuffix(b, []byte("\n")) }

// sameText compares files ignoring line endings and trailing whitespace.
func sameText(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	norm := func(x []byte) []byte {
		return bytes.TrimRight(bytes.ReplaceAll(x, []byte("\r\n"), []byte("\n")), " \t\r\n")
	}
	return bytes.Equal(norm(a), norm(b))
}

// sameValue compares setting values, taking 5 and 5.0, or a float and its
// float32 rounding (0.03 and 0.029999999329447746), as equal: mods rewrite
// numbers that way without anyone touching them.
func sameValue(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == b {
		return true
	}
	x, err1 := strconv.ParseFloat(a, 64)
	y, err2 := strconv.ParseFloat(b, 64)
	return err1 == nil && err2 == nil && float32(x) == float32(y)
}

var reVersionValue = regexp.MustCompile(`^"?v?\d+(\.\d+)+\S*"?$`)

// versionStamp spots settings like OpenComputers' "version" that a mod
// writes to remember which version last ran: carrying them over would make
// the new mod skip its config migration.
func versionStamp(key, value string) bool {
	if i := strings.LastIndexAny(key, "/\x00"); i >= 0 {
		key = key[i+1:]
	}
	return strings.Contains(strings.ToLower(key), "version") && reVersionValue.MatchString(strings.TrimSpace(value))
}
