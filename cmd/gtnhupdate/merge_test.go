package main

import (
	"strings"
	"testing"
)

const cfgBase = `# Configuration file

general {
    # Speed [range: 0 ~ 10, default: 3]
    I:speed=3

    # Pack tweak [default: false]
    B:packTweak=false

    S:list <
        a
        b
     >

    B:gone=true
}
`

func mergeCfg(t *testing.T, base, user, nw string) (string, mergeResult) {
	t.Helper()
	var b []byte
	if base != "" {
		b = []byte(base)
	}
	out, res, ok := mergeText("x.cfg", b, []byte(user), []byte(nw), false)
	if !ok {
		t.Fatal("not merged")
	}
	if !res.changed {
		return nw, res
	}
	return string(out), res
}

func TestForgeCfgMerge(t *testing.T) {
	user := strings.NewReplacer("I:speed=3", "I:speed=7", "        b\n", "        b\n        c\n", "B:gone=true", "B:gone=false").Replace(cfgBase)
	// Mods add keys at runtime; this one is not in any pack.
	user = strings.Replace(user, "}\n", "    # New [default: 1]\n    I:runtime=5\n}\n", 1)
	nw := strings.Replace(cfgBase, "B:packTweak=false", "B:packTweak=true", 1)
	nw = strings.Replace(nw, "\n    B:gone=true\n", "\n", 1)

	out, res := mergeCfg(t, cfgBase, user, nw)
	for _, want := range []string{"I:speed=7", "B:packTweak=true", "        c\n", "I:runtime=5"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "gone") {
		t.Errorf("removed key came back:\n%s", out)
	}
	if len(res.dropped) != 1 || len(res.conflicts) != 0 {
		t.Errorf("dropped %v conflicts %v", res.dropped, res.conflicts)
	}
}

func TestForgeCfgUntouched(t *testing.T) {
	// Forge rewrote the file (other comments) but the values are the pack's.
	user := strings.ReplaceAll(cfgBase, "# Speed", "# Speed of things")
	nw := strings.Replace(cfgBase, "I:speed=3", "I:speed=4", 1)
	out, res := mergeCfg(t, cfgBase, user, nw)
	if out != nw || res.changed {
		t.Errorf("expected the pack's file, got\n%s", out)
	}
}

func TestForgeCfgConflictKeepsUser(t *testing.T) {
	user := strings.Replace(cfgBase, "I:speed=3", "I:speed=9", 1)
	nw := strings.Replace(cfgBase, "I:speed=3", "I:speed=4", 1)
	out, res := mergeCfg(t, cfgBase, user, nw)
	if !strings.Contains(out, "I:speed=9") || len(res.conflicts) != 1 {
		t.Errorf("conflicts %v\n%s", res.conflicts, out)
	}
}

func TestForgeCfgNoBaseUsesDefaults(t *testing.T) {
	user := strings.Replace(cfgBase, "I:speed=3", "I:speed=8", 1)
	user = strings.Replace(user, "B:packTweak=false", "B:packTweak=true", 1)
	nw := strings.Replace(cfgBase, "B:packTweak=false", "B:packTweak=true", 1)
	out, _ := mergeCfg(t, "", user, nw)
	if !strings.Contains(out, "I:speed=8") {
		t.Errorf("default-differing value lost:\n%s", out)
	}
}

func TestCRLF(t *testing.T) {
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	user := strings.Replace(cfgBase, "I:speed=3", "I:speed=7", 1)
	nw := crlf(strings.Replace(cfgBase, "B:packTweak=false", "B:packTweak=true", 1))
	out, _ := mergeCfg(t, crlf(cfgBase), user, nw)
	if !strings.Contains(out, "I:speed=7\r\n") || strings.Count(out, "\r\n") != strings.Count(out, "\n") {
		t.Errorf("line endings broken: %q", out)
	}
}

const hoconBase = `opencomputers {
  internet {
    blacklist=[]
    enableTcp=true
    # Rules
    filteringRules=[
      "deny ip:192.168.0.0/16",
      removeme,
      "allow default"
    ]
    sizes=[1, 2]
  }
}
`

func TestHOCONArrayMerge(t *testing.T) {
	user := strings.Replace(hoconBase, "      \"deny ip:192.168.0.0/16\",\n      removeme,\n", "      \"allow ip:192.168.0.0/16\", # ] home\n", 1)
	user = strings.Replace(user, "blacklist=[]", "blacklist=[\n      \"a,]b\"\n    ]", 1)
	nw := strings.Replace(hoconBase, "enableTcp=true", "enableTcp=false", 1)
	want := strings.Replace(user, "enableTcp=true", "enableTcp=false", 1)
	out, res := mergeCfg(t, hoconBase, user, nw)
	if out != want || len(res.applied) != 2 || len(res.conflicts) != 0 {
		t.Errorf("applied %q conflicts %q\n%s", res.applied, res.conflicts, out)
	}

	// The pack changed the same list: the player's stays, as a conflict.
	nw = strings.Replace(hoconBase, "removeme,", "\"deny bogon\",", 1)
	out, res = mergeCfg(t, hoconBase, user, nw)
	if out != user || len(res.conflicts) != 1 {
		t.Errorf("conflicts %q\n%s", res.conflicts, out)
	}
}

func TestHOCONArrayLayoutIsNoChange(t *testing.T) {
	user := strings.Replace(hoconBase, "sizes=[1, 2]", "sizes=[\n      1,\n      2\n    ]", 1)
	nw := strings.Replace(hoconBase, "removeme,", "\"deny bogon\",", 1)
	if out, res := mergeCfg(t, hoconBase, user, nw); res.changed {
		t.Errorf("expected the pack's file, got\n%s", out)
	}
}

func TestKVMerge(t *testing.T) {
	base := "a=1\nb=2\n"
	user := "a=5\nb=2\nc=3\n"
	nw := "a=1\nb=9\nd=4\n"
	out, res, ok := mergeText("x.properties", []byte(base), []byte(user), []byte(nw), false)
	// c was never in a pack: the program wrote it and will write it again.
	if !ok || string(out) != "a=5\nb=9\nd=4\n" {
		t.Errorf("got %q %+v", out, res)
	}
}

func TestJSONMerge(t *testing.T) {
	base := `{"z": 1, "a": {"x": true, "y": [1, 2]}, "old": 1}`
	user := `{"z": 2, "a": {"x": true, "y": [1, 2]}, "old": 1, "mine": "<s>"}`
	nw := `{"z": 1, "a": {"x": false, "y": [1, 2, 3]}, "new": 0}`
	out, res, ok := mergeText("x.json", []byte(base), []byte(user), []byte(nw), false)
	want := `{"z":2,"a":{"x":false,"y":[1,2,3]},"new":0,"mine":"<s>"}`
	if !ok || string(out) != want {
		t.Errorf("got %s %+v", out, res)
	}
}

func TestVersionOrder(t *testing.T) {
	order := []string{"2.8.0-beta-4", "2.8.0-rc-1", "2.8.0", "2.8.4", "2.9.0-beta-3", "2.9.0-RC-1", "2.9.0-RC-2", "2.9.0", "2.9.2", "2.10.0-beta-1", "2.10.0"}
	for i := 1; i < len(order); i++ {
		a, _ := parseVersion(order[i-1])
		b, _ := parseVersion(order[i])
		if !a.less(b) {
			t.Errorf("%s should be before %s", a, b)
		}
	}
}

func TestPickTarget(t *testing.T) {
	var rs []release
	for _, s := range []string{"2.8.4", "2.9.0", "2.9.2", "2.10.0-beta-1", "2.10.0", "2.11.0"} {
		v, _ := parseVersion(s)
		rs = append(rs, release{ver: v, flavor: "Java_17-26", url: s})
	}
	cur, _ := parseVersion("2.8.4")
	r, more, err := pickTarget(rs, cur, true, false)
	if err != nil || r.url != "2.9.2" || !more {
		t.Errorf("from 2.8.4: %v %v %v", r.url, more, err)
	}
	cur, _ = parseVersion("2.9.2")
	r, _, _ = pickTarget(rs, cur, true, false)
	if r.url != "2.10.0" {
		t.Errorf("from 2.9.2: %v", r.url)
	}
}

func TestModNoise(t *testing.T) {
	base := "general {\n    S:version=1.11\n    B:showJavaVersion=true\n    D:w=5\n    D:f=0.03\n    # x [default:  [%s]]\n    S:fmt= [%s]\n}\n"
	user := "general {\n    S:version=1.12\n    B:showJavaVersion=false\n    D:w=5.0\n    D:f=0.029999999329447746\n    # x [default:  [%s]]\n    S:fmt= [%s]\n}\n"
	out, res := mergeCfg(t, base, user, base)
	if len(res.applied) != 1 || !strings.Contains(out, "showJavaVersion=false") || !strings.Contains(out, "version=1.11") {
		t.Errorf("applied %v\n%s", res.applied, out)
	}
	_, res = mergeCfg(t, "", user, user)
	if res.changed {
		t.Errorf("no-base merge changed: %v", res.applied)
	}
}
