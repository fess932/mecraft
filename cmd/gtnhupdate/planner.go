package main

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Everything else in .minecraft is the player's (saves, journeymap,
// shaderpacks, resourcepacks, options, ...) and is carried over, except
// logs, caches and files the game unpacks or generates for its version.
// A file the pack also ships keeps the pack's version unless the player
// changed it.
var junk = map[string]bool{
	"logs": true, "crash-reports": true, "dumps": true, "nestedmods": true,
	"angelica": true, "coretweaks": true, "falsepattern": true, "gtnh-update": true,
}

var reJunkFile = regexp.MustCompile(`(?i)(\.log$|^GregTech_.*\.lang$|^OpenComputersMod-.*\.(dll|so|dylib)$|^bettercrashes-.*\.csv$|^changelog .*\.md$)`)

// Folders whose files never change once written: hard-linked, not copied.
var linkData = map[string]bool{"backups": true, "backups_before_restore": true}

// Folders merged file by file and setting by setting.
var merged = map[string]bool{"config": true, "serverutilities": true}

type srcKind int

const (
	fromPack srcKind = iota
	fromUser
	fromData
	linkUser
)

type item struct {
	kind  srcKind
	zf    *zip.File
	src   string
	data  []byte
	size  int64
	mtime time.Time // of a player's file when planned
}

type planner struct {
	inst      *instance
	old, nw   *pack
	items     map[string]*item // path in the new instance, slash-separated
	reportRel string

	applied   map[string][]string // file -> carried settings
	conflicts map[string][]string
	dropped   map[string][]string
	kept      []string // whole files kept as the player had them
	packWins  []string // files the player changed but the pack's version stays
	modNotes  []string
	notCopied []string
	userBytes int64
	linkBytes int64
}

func newPlanner(inst *instance, old, nw *pack) *planner {
	return &planner{
		inst: inst, old: old, nw: nw,
		items:     map[string]*item{},
		applied:   map[string][]string{},
		conflicts: map[string][]string{},
		dropped:   map[string][]string{},
		reportRel: nw.mc + "/gtnh-update/report.txt",
	}
}

// out returns the new instance's path of a .minecraft-relative file, in the
// new pack's spelling: a player's file replaces the pack's item, never sits
// beside it under a name that differs only in case.
func (p *planner) out(rel string) string { return p.nw.spell(p.nw.mc + "/" + rel) }

func (p *planner) build(newName string) error {
	for rel, f := range p.nw.files {
		p.items[rel] = &item{kind: fromPack, zf: f, size: int64(f.UncompressedSize64)}
	}
	if err := p.instanceCfg(newName); err != nil {
		return err
	}

	ents, err := os.ReadDir(p.inst.mc)
	if err != nil {
		return err
	}
	// Count config files first for the progress bar.
	var mergeFiles []string
	for _, e := range ents {
		if merged[e.Name()] {
			filepath.WalkDir(filepath.Join(p.inst.mc, e.Name()), func(fp string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					mergeFiles = append(mergeFiles, fp)
				}
				return nil
			})
		}
	}
	b := newBar("Сравниваю конфиги", int64(len(mergeFiles)), false)
	// Reading is the slow part on a cold disk: read and checksum in
	// parallel, merge what differs from both packs one by one.
	contents := make([][]byte, len(mergeFiles))
	errs := make([]error, len(mergeFiles))
	idx := make(chan int)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range idx {
				rel := p.rel(mergeFiles[i])
				if p.nw.has(rel) || p.old.has(rel) {
					contents[i], errs[i] = os.ReadFile(mergeFiles[i])
				}
				b.Add(1)
			}
		})
	}
	for i := range mergeFiles {
		idx <- i
		b.Note(p.rel(mergeFiles[i]))
	}
	close(idx)
	wg.Wait()
	b.Done()
	for i, fp := range mergeFiles {
		if errs[i] != nil {
			return errs[i]
		}
		if err := p.mergeFile(p.rel(fp), fp, contents[i]); err != nil {
			return err
		}
		contents[i] = nil
	}

	sp := spin("Собираю сохранения, моды и прочие данные")
	defer sp.Done()
	for _, e := range ents {
		name := e.Name()
		switch {
		case merged[name]:
		case name == "mods":
			if err := p.mods(); err != nil {
				return err
			}
		case junk[name] || (!e.IsDir() && reJunkFile.MatchString(name)):
			p.notCopied = append(p.notCopied, name)
		default:
			if err := p.userData(name, linkData[name]); err != nil {
				return err
			}
		}
	}
	p.items[p.reportRel] = &item{kind: fromData, data: []byte(p.report())}
	return nil
}

func (p *planner) rel(fp string) string {
	r, _ := filepath.Rel(p.inst.mc, fp)
	return filepath.ToSlash(r)
}

func readFile(fp string) ([]byte, error) { return os.ReadFile(fp) }

// mergeFile decides one file of config/ or serverutilities/.
func (p *planner) mergeFile(rel, fp string, user []byte) error {
	if strings.HasSuffix(strings.ToLower(rel), ".bak") {
		return nil
	}
	inNew := p.nw.has(rel)
	inOld := p.old.has(rel)
	if !inNew && !inOld {
		// Written by a mod, not shipped by any pack: keep it.
		p.copyUser(rel, fp)
		return nil
	}
	if p.nw.same(rel, user) || p.old.same(rel, user) {
		return nil // as shipped: the new pack's file stays
	}
	var base []byte
	if inOld {
		base = p.old.mcFile(rel)
	}
	if !inNew {
		if !sameText(user, base) {
			p.dropped[rel] = append(p.dropped[rel], "файла больше нет в паке, ваша версия сохранена в gtnh-update/conflicts/")
			p.items[p.out("gtnh-update/conflicts/"+rel)] = &item{kind: fromData, data: user}
		}
		return nil
	}
	nw := p.nw.mcFile(rel)
	switch {
	case sameText(user, nw):
		return nil
	case inOld && sameText(user, base):
		return nil // the player did not touch it: the pack's new version
	}
	out, res, ok := mergeText(rel, base, user, nw, false)
	if ok {
		if res.changed {
			p.items[p.out(rel)] = &item{kind: fromData, data: out, size: int64(len(out))}
		}
		if len(res.applied) > 0 {
			p.applied[rel] = res.applied
		}
		if len(res.conflicts) > 0 {
			p.conflicts[rel] = res.conflicts
		}
		if len(res.dropped) > 0 {
			p.dropped[rel] = res.dropped
		}
		return nil
	}
	// A format we cannot merge by setting: decide for the whole file.
	switch {
	case inOld && sameText(nw, base):
		p.copyUser(rel, fp)
		p.kept = append(p.kept, rel)
	case !inOld:
		// Generated by the mod before, shipped by the pack now: the pack's.
		p.packWins = append(p.packWins, rel+" (раньше создавался модом, теперь его даёт пак)")
		p.items[p.out("gtnh-update/conflicts/"+rel+".yours")] = &item{kind: fromData, data: user}
	default:
		p.copyUser(rel, fp)
		p.conflicts[rel] = append(p.conflicts[rel], "файл изменили и вы, и пак; оставлен ваш, версия пака в gtnh-update/conflicts/"+rel+".pack")
		p.items[p.out("gtnh-update/conflicts/"+rel+".pack")] = &item{kind: fromData, data: nw}
	}
	return nil
}

func (p *planner) copyUser(rel, fp string) {
	st, err := os.Stat(fp)
	if err != nil {
		return
	}
	p.items[p.out(rel)] = &item{kind: fromUser, src: fp, size: st.Size(), mtime: st.ModTime()}
}

func (p *planner) userData(name string, link bool) error {
	return filepath.WalkDir(filepath.Join(p.inst.mc, name), func(fp string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := p.rel(fp)
		if p.nw.has(rel) {
			user, err := readFile(fp)
			if err != nil {
				return err
			}
			if p.nw.same(rel, user) || p.old.same(rel, user) || sameText(user, p.nw.mcFile(rel)) || (p.old.has(rel) && sameText(user, p.old.mcFile(rel))) {
				return nil
			}
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		k := fromUser
		if link {
			k = linkUser
			p.linkBytes += info.Size()
		} else {
			p.userBytes += info.Size()
		}
		p.items[p.out(rel)] = &item{kind: k, src: fp, size: info.Size(), mtime: info.ModTime()}
		return nil
	})
}

var reModStem = regexp.MustCompile(`^(.*?)[-_+ ]v?\d`)

// modStem is a jar name without its version: "NotEnoughItems-2.7.3.jar" -> "notenoughitems".
func modStem(name string) string {
	name = strings.TrimSuffix(path.Base(name), ".disabled")
	name = strings.TrimSuffix(name, path.Ext(name))
	if m := reModStem.FindStringSubmatch(name); m != nil && m[1] != "" {
		name = m[1]
	}
	return strings.ToLower(name)
}

func (p *planner) mods() error {
	newByStem := map[string][]string{}
	for rel := range p.nw.files {
		if r, ok := strings.CutPrefix(rel, p.nw.mc+"/mods/"); ok {
			s := modStem(r)
			newByStem[s] = append(newByStem[s], r)
		}
	}
	userHas := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(p.inst.mc, "mods"), func(fp string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := p.rel(fp)
		r := strings.TrimPrefix(rel, "mods/")
		userHas[foldPath(r)] = true
		if orig, ok := strings.CutSuffix(r, ".disabled"); ok && p.old.has("mods/"+orig) {
			userHas[foldPath(orig)] = true
			target := ""
			if p.nw.has("mods/" + orig) {
				target = orig
			} else if c := newByStem[modStem(orig)]; len(c) == 1 {
				target = c[0]
			}
			if target == "" {
				p.modNotes = append(p.modNotes, "вы отключали "+orig+", в новой версии такого мода нет")
				return nil
			}
			f := p.nw.files[p.out("mods/"+target)]
			delete(p.items, p.out("mods/"+target))
			p.items[p.out("mods/"+target+".disabled")] = &item{kind: fromPack, zf: f, size: int64(f.UncompressedSize64)}
			p.modNotes = append(p.modNotes, "отключён, как у вас: "+target)
			return nil
		}
		if p.old.has(rel) || p.nw.has(rel) {
			return nil
		}
		if p.old == nil && len(newByStem[modStem(r)]) > 0 {
			return nil // no reference pack: an older copy of a pack mod
		}
		p.copyUser(rel, fp)
		if !strings.Contains(r, "/") {
			p.modNotes = append(p.modNotes, "ваш мод перенесён: "+r+" (проверьте, что он совместим с новой версией)")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if p.old != nil {
		for rel := range p.old.files {
			r, ok := strings.CutPrefix(rel, p.old.mc+"/mods/")
			if !ok || userHas[foldPath(r)] {
				continue
			}
			p.modNotes = append(p.modNotes, "вы удаляли "+r+" — в новой версии он снова на месте")
		}
	}
	return nil
}

// instanceCfg keeps the player's Prism settings (Java, memory, arguments)
// and takes the new pack's values for settings the player left alone.
func (p *planner) instanceCfg(newName string) error {
	user, err := os.ReadFile(filepath.Join(p.inst.dir, "instance.cfg"))
	if err != nil {
		return err
	}
	text := string(user)
	uf, ok := parseKV(text)
	nf, ok2 := parseKV(string(p.nw.read("instance.cfg")))
	if ok && ok2 {
		var base *kvFile
		if p.old != nil {
			base, _ = parseKV(string(p.old.read("instance.cfg")))
		}
		byKey := func(f *kvFile, key string) (string, bool) {
			if f == nil {
				return "", false
			}
			for path, e := range f.entries {
				if path[strings.IndexByte(path, 0)+1:] == key {
					return e.value, true
				}
			}
			return "", false
		}
		for _, path := range nf.order {
			key := path[strings.IndexByte(path, 0)+1:]
			if key == "name" {
				continue
			}
			nv := nf.entries[path].value
			uv, has := byKey(uf, key)
			bv, hasBase := byKey(base, key)
			if !has || (hasBase && uv == bv && nv != bv) {
				text = setKV(text, "General", key, nv)
			}
		}
	}
	text = setKV(text, "General", "name", newName)
	p.items["instance.cfg"] = &item{kind: fromData, data: []byte(text)}
	return nil
}

func (p *planner) printSummary(inst *instance, target release) {
	var packBytes int64
	n := 0
	for _, it := range p.items {
		if it.kind == fromPack {
			packBytes += it.size
		}
		n++
	}
	count := func(m map[string][]string) (files, lines int) {
		for _, l := range m {
			files++
			lines += len(l)
		}
		return
	}
	af, al := count(p.applied)
	cf, cl := count(p.conflicts)
	df, dl := count(p.dropped)

	fmt.Fprintf(os.Stderr, "\n  %s\n", bold("План"))
	fmt.Fprintf(os.Stderr, "    Новый пак:            %s\n", fmtSize(packBytes))
	fmt.Fprintf(os.Stderr, "    Ваши данные:          %s копируется", fmtSize(p.userBytes))
	if p.linkBytes > 0 {
		fmt.Fprintf(os.Stderr, ", %s бэкапов — жёсткими ссылками", fmtSize(p.linkBytes))
	}
	fmt.Fprintln(os.Stderr)
	fmt.Fprintf(os.Stderr, "    Ваши настройки:       %s в %d файлах перенесено в новые конфиги\n", green(fmt.Sprint(al)), af)
	if len(p.kept) > 0 {
		fmt.Fprintf(os.Stderr, "                          %d файлов оставлено целиком вашими\n", len(p.kept))
	}
	if cl > 0 {
		fmt.Fprintf(os.Stderr, "    Конфликты:            %s в %d файлах (поменяли и вы, и пак — оставлено ваше)\n", yellow(fmt.Sprint(cl)), cf)
	}
	if dl > 0 {
		fmt.Fprintf(os.Stderr, "    Некуда перенести:     %s в %d файлах (в новой версии этих настроек нет)\n", yellow(fmt.Sprint(dl)), df)
	}
	for _, m := range p.modNotes {
		fmt.Fprintf(os.Stderr, "    Моды:                 %s\n", m)
	}
	if len(p.notCopied) > 0 {
		fmt.Fprintf(os.Stderr, "    Не переносится:       %s\n", dim(strings.Join(p.notCopied, ", ")))
	}
	show := func(title string, m map[string][]string, max int, color func(string) string) {
		if len(m) == 0 {
			return
		}
		fmt.Fprintf(os.Stderr, "\n  %s\n", bold(title))
		shown := 0
		for _, f := range sortedKeys(m) {
			for _, l := range m[f] {
				if shown == max {
					fmt.Fprintf(os.Stderr, "    %s\n", dim("… остальное в отчёте"))
					return
				}
				fmt.Fprintf(os.Stderr, "    %s %s\n", dim(f+":"), color(l))
				shown++
			}
		}
	}
	show("Ваши изменения в конфигах", p.applied, 15, func(s string) string { return s })
	show("Конфликты", p.conflicts, 15, yellow)
	show("Не перенесено", p.dropped, 10, yellow)
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (p *planner) report() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Обновление GT New Horizons %s: перенос настроек из %s\n", p.inst.ver, p.inst.dir)
	fmt.Fprintf(&sb, "Формат строки: файл: настройка: было в старом паке → ваше значение\n")
	section := func(title string, m map[string][]string) {
		if len(m) == 0 {
			return
		}
		fmt.Fprintf(&sb, "\n== %s ==\n", title)
		for _, f := range sortedKeys(m) {
			for _, l := range m[f] {
				fmt.Fprintf(&sb, "%s: %s\n", f, l)
			}
		}
	}
	list := func(title string, l []string) {
		if len(l) == 0 {
			return
		}
		sort.Strings(l)
		fmt.Fprintf(&sb, "\n== %s ==\n", title)
		for _, s := range l {
			sb.WriteString(s + "\n")
		}
	}
	section("Ваши изменения, перенесённые в новые конфиги", p.applied)
	section("Конфликты: поменяли и вы, и пак", p.conflicts)
	section("Не перенесено: в новой версии этого нет", p.dropped)
	list("Файлы, оставленные целиком вашими (пак их не менял, а формат не разобрать)", p.kept)
	list("Файлы, где оставлена версия пака", p.packWins)
	list("Моды", p.modNotes)
	list("Не переносилось из старого .minecraft", p.notCopied)
	return sb.String()
}

// execute writes the new instance into dest+".partial" and renames it into
// place, so a failed run never leaves a half-made instance in Prism.
func (p *planner) execute(dest string) error {
	tmp := dest + partialSuffix
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	var total int64
	keys := make([]string, 0, len(p.items))
	for k, it := range p.items {
		keys = append(keys, k)
		if it.kind != linkUser {
			total += it.size
		}
	}
	sort.Strings(keys)
	b := newBar("Устанавливаю", total, true)
	jobs := make(chan string)
	errs := make(chan error, 1)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for k := range jobs {
				if err := p.writeItem(filepath.Join(tmp, filepath.FromSlash(k)), p.items[k], b); err != nil {
					select {
					case errs <- fmt.Errorf("%s: %w", k, err):
					default:
					}
				}
			}
		})
	}
	for _, k := range keys {
		select {
		case err := <-errs:
			close(jobs)
			wg.Wait()
			fmt.Fprintln(os.Stderr)
			return err
		case jobs <- k:
			b.Note(path.Base(k))
		}
	}
	close(jobs)
	wg.Wait()
	select {
	case err := <-errs:
		fmt.Fprintln(os.Stderr)
		return err
	default:
	}
	b.Done()
	if err := p.verify(tmp, keys); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

// verify checks every copied player file, saves first of all: the copy has
// the original's size, and the original did not change while it was copied
// (a running game would do that and leave a torn copy). The old instance is
// only ever read, so whatever happens here the original saves are safe.
func (p *planner) verify(tmp string, keys []string) error {
	var n int64
	for _, k := range keys {
		if it := p.items[k]; it.kind == fromUser || it.kind == linkUser {
			n++
		}
	}
	b := newBar("Проверяю копию", n, false)
	for _, k := range keys {
		it := p.items[k]
		if it.kind != fromUser && it.kind != linkUser {
			continue
		}
		dst, err := os.Stat(filepath.Join(tmp, filepath.FromSlash(k)))
		if err != nil {
			return fmt.Errorf("%s не скопировался: %w", k, err)
		}
		if dst.Size() != it.size {
			return fmt.Errorf("%s скопировался не полностью (%d из %d байт)", k, dst.Size(), it.size)
		}
		src, err := os.Stat(it.src)
		if err != nil || src.Size() != it.size || !src.ModTime().Equal(it.mtime) {
			return fmt.Errorf("%s менялся во время копирования — игра запущена? Закройте её и запустите обновление снова (недоделанная копия: %s)", k, tmp)
		}
		b.Add(1)
	}
	b.Done()
	return nil
}

func (p *planner) writeItem(dst string, it *item, b *bar) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	switch it.kind {
	case fromData:
		b.Add(int64(len(it.data)))
		return os.WriteFile(dst, it.data, 0o644)
	case linkUser:
		if os.Link(it.src, dst) == nil {
			return nil
		}
		b.AddTotal(it.size) // another drive: copy instead
		fallthrough
	case fromUser:
		src, err := os.Open(it.src)
		if err != nil {
			return err
		}
		defer src.Close()
		if err := copyTo(dst, src, b); err != nil {
			return err
		}
		if st, err := src.Stat(); err == nil {
			os.Chtimes(dst, st.ModTime(), st.ModTime())
		}
		return nil
	default:
		r, err := it.zf.Open()
		if err != nil {
			return err
		}
		defer r.Close()
		if err := copyTo(dst, r, b); err != nil {
			return err
		}
		os.Chtimes(dst, it.zf.Modified, it.zf.Modified)
		return nil
	}
}

func copyTo(dst string, r io.Reader, b *bar) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(io.MultiWriter(f, b), r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
