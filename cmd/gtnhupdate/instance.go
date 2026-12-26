package main

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// pack is a Prism/MultiMC pack zip. Its files are keyed by their path inside
// the instance: "instance.cfg", ".minecraft/config/x.cfg".
type pack struct {
	zr    *zip.ReadCloser
	files map[string]*zip.File
	names map[string]string // foldPath of a path -> its spelling in files
	mc    string            // ".minecraft" or "minecraft"
}

// foldCase: the file system takes a/B and a/b for one file. Packs do change
// the case of paths between versions, and even ship both spellings at once.
var foldCase = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

func foldPath(p string) string {
	if foldCase {
		return strings.ToLower(p)
	}
	return p
}

// add registers a file; of several with one path the last stays, as when
// the zip is unpacked.
func (p *pack) add(rel string, f *zip.File) {
	k := foldPath(rel)
	if prev, dup := p.names[k]; dup {
		delete(p.files, prev)
	}
	p.names[k] = rel
	p.files[rel] = f
}

// spell returns a path the way the pack spells it, or unchanged if the pack
// has no such file.
func (p *pack) spell(rel string) string {
	if s, ok := p.names[foldPath(rel)]; ok {
		return s
	}
	return rel
}

func openPack(p string) (*pack, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, err
	}
	root := ""
	best := -1
	for _, f := range zr.File {
		if path.Base(f.Name) == "mmc-pack.json" {
			if d := strings.Count(f.Name, "/"); best < 0 || d < best {
				best, root = d, strings.TrimSuffix(f.Name, "mmc-pack.json")
			}
		}
	}
	if best < 0 {
		zr.Close()
		return nil, fmt.Errorf("%s: это не сборка для Prism/MultiMC (нет mmc-pack.json)", p)
	}
	pk := &pack{zr: zr, files: map[string]*zip.File{}, names: map[string]string{}, mc: ".minecraft"}
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, root) || strings.HasSuffix(f.Name, "/") {
			continue
		}
		rel := f.Name[len(root):]
		pk.add(rel, f)
		if strings.HasPrefix(rel, "minecraft/") {
			pk.mc = "minecraft"
		}
	}
	return pk, nil
}

func (p *pack) read(rel string) []byte {
	if p == nil {
		return nil
	}
	f, ok := p.files[p.spell(rel)]
	if !ok {
		return nil
	}
	r, err := f.Open()
	if err != nil {
		return nil
	}
	defer r.Close()
	b, _ := io.ReadAll(r)
	return b
}

// same reports whether the pack's file at mc-relative path rel has exactly
// these bytes, using the zip's CRC instead of unpacking it.
func (p *pack) same(rel string, data []byte) bool {
	if p == nil {
		return false
	}
	f, ok := p.files[p.spell(p.mc+"/"+rel)]
	return ok && f.UncompressedSize64 == uint64(len(data)) && f.CRC32 == crc32.ChecksumIEEE(data)
}

// has reports whether the pack ships a file at mc-relative path rel.
func (p *pack) has(rel string) bool {
	if p == nil {
		return false
	}
	_, ok := p.files[p.spell(p.mc+"/"+rel)]
	return ok
}

func (p *pack) mcFile(rel string) []byte {
	if p == nil {
		return nil
	}
	return p.read(p.mc + "/" + rel)
}

type instance struct {
	dir     string
	mc      string // absolute path of .minecraft
	name    string
	ver     version
	java17  bool
	lastRun int64
}

func prismDataDir() string {
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(os.Getenv("APPDATA"), "PrismLauncher")
	case "darwin":
		h, _ := os.UserHomeDir()
		return filepath.Join(h, "Library", "Application Support", "PrismLauncher")
	}
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "PrismLauncher")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "PrismLauncher")
}

func prismInstancesDir() string {
	data := prismDataDir()
	dir := "instances"
	if b, err := os.ReadFile(filepath.Join(data, "prismlauncher.cfg")); err == nil {
		for _, l := range splitLines(string(b)) {
			if v, ok := strings.CutPrefix(l, "InstanceDir="); ok && strings.TrimSpace(v) != "" {
				dir = strings.TrimSpace(v)
			}
		}
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(data, dir)
}

var (
	reChangelog = regexp.MustCompile(`^changelog from .+ to (.+)\.md$`)
	reNameVer   = regexp.MustCompile(`(?i)(?:New[ _]Horizons|GTNH)[ _-]*(\d+\.\d+\.\d+(?:-[A-Za-z]+-?\d+)?)`)
)

// loadInstance reads an instance folder (or its .minecraft) and works out
// its GTNH version: from the changelog the pack ships, else from the name.
func loadInstance(dir string) (*instance, bool) {
	if b := filepath.Base(dir); b == ".minecraft" || b == "minecraft" {
		dir = filepath.Dir(dir)
	}
	in := &instance{dir: dir, name: filepath.Base(dir)}
	for _, mc := range []string{".minecraft", "minecraft"} {
		if st, err := os.Stat(filepath.Join(dir, mc)); err == nil && st.IsDir() {
			in.mc = filepath.Join(dir, mc)
			break
		}
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "instance.cfg"))
	if err != nil || in.mc == "" {
		return nil, false
	}
	for _, l := range splitLines(string(cfg)) {
		if v, ok := strings.CutPrefix(l, "name="); ok {
			in.name = v
		}
		if v, ok := strings.CutPrefix(l, "lastLaunchTime="); ok {
			in.lastRun, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	found := false
	if ents, err := os.ReadDir(in.mc); err == nil {
		for _, e := range ents {
			if m := reChangelog.FindStringSubmatch(e.Name()); m != nil {
				if v, ok := parseVersion(m[1]); ok && (!found || in.ver.less(v)) {
					in.ver, found = v, true
				}
			}
		}
	}
	if !found {
		for _, s := range []string{filepath.Base(dir), in.name} {
			if m := reNameVer.FindStringSubmatch(s); m != nil {
				if v, ok := parseVersion(m[1]); ok {
					in.ver, found = v, true
					break
				}
			}
		}
	}
	if !found {
		return nil, false
	}
	pk, _ := os.ReadFile(filepath.Join(dir, "mmc-pack.json"))
	in.java17 = strings.Contains(string(pk), "org.lwjgl3") || strings.Contains(in.name, "Java_17")
	return in, true
}

// partialSuffix marks the folder of an update that has not finished; it looks
// like an instance of the new version but must never be taken for one.
const partialSuffix = ".partial"

// findInstance picks the GTNH instance to update: the newest version, then
// the most recently played.
func findInstance() (*instance, []*instance, error) {
	dir := prismInstancesDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("не нашёл папку инстансов Prism (%s): %w", dir, err)
	}
	var all []*instance
	for _, e := range ents {
		if !e.IsDir() || strings.HasSuffix(e.Name(), partialSuffix) {
			continue
		}
		in, ok := loadInstance(filepath.Join(dir, e.Name()))
		if !ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(in.mc, "config", "GTNewHorizons")); err != nil &&
			!reNameVer.MatchString(e.Name()) {
			continue
		}
		all = append(all, in)
	}
	if len(all) == 0 {
		return nil, nil, fmt.Errorf("в %s нет инстансов GT New Horizons", dir)
	}
	sort.Slice(all, func(i, j int) bool {
		if c := all[i].ver.cmp(all[j].ver); c != 0 {
			return c > 0
		}
		return all[i].lastRun > all[j].lastRun
	})
	return all[0], all, nil
}

// waitForPrism waits until Prism and the game of this instance are closed:
// Prism rewrites instgroups.json on exit, and a running game would change
// the world while it is being copied.
func waitForPrism(instDir string) {
	if runtime.GOOS != "windows" {
		return
	}
	prism := func() bool {
		out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq prismlauncher.exe", "/NH").Output()
		return err == nil && strings.Contains(strings.ToLower(string(out)), "prismlauncher.exe")
	}
	want := strings.ToLower(filepath.Clean(instDir))
	game := func() bool {
		out, err := exec.Command("powershell", "-NoProfile", "-Command",
			"Get-CimInstance Win32_Process -Filter \"Name like 'java%'\" | ForEach-Object CommandLine").Output()
		if err != nil {
			return false
		}
		s := strings.ToLower(strings.ReplaceAll(string(out), "/", "\\"))
		return strings.Contains(s, want)
	}
	for _, w := range []struct {
		running func() bool
		what    string
	}{{game, "Игра из этого инстанса"}, {prism, "Prism Launcher"}} {
		if !w.running() {
			continue
		}
		fmt.Fprintf(os.Stderr, "\n  %s %s запущен(а). Закройте — продолжу сам…\n", yellow("!"), w.what)
		for w.running() {
			time.Sleep(time.Second)
		}
		fmt.Fprintf(os.Stderr, "  %s закрыто\n", green("✓"))
	}
}

func sameDir(a, b string) bool {
	a, _ = filepath.Abs(a)
	b, _ = filepath.Abs(b)
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// addToGroup puts the new instance into the old one's Prism group.
func addToGroup(instDir, oldName, newName string) {
	p := filepath.Join(instDir, "instgroups.json")
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var doc map[string]any
	if json.Unmarshal(b, &doc) != nil {
		return
	}
	groups, _ := doc["groups"].(map[string]any)
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		list, _ := gm["instances"].([]any)
		for _, v := range list {
			if v == oldName {
				gm["instances"] = append(list, newName)
				if out, err := json.MarshalIndent(doc, "", "    "); err == nil {
					os.WriteFile(p, out, 0o644)
				}
				return
			}
		}
	}
}

func confirm(q string) bool {
	fmt.Fprintf(os.Stderr, "\n  %s %s ", bold("?"), q+" [Y/n]")
	s, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && s == "" {
		return false
	}
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "" || s == "y" || s == "yes" || s == "д" || s == "да"
}
