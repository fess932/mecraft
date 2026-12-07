// gtnhupdate updates a GT New Horizons instance in Prism Launcher to the
// newest version, following the wiki's "Migrating to a New Instance"
// procedure (https://wiki.gtnewhorizons.com/wiki/Installing_and_Migrating):
//
//   - finds the GTNH instance and its version, and the newest release on
//     gtnewhorizons.com, never skipping a minor version;
//   - downloads the new pack and, as a reference, the pack of the current
//     version, so it can tell the player's config changes from the pack's;
//   - builds a new instance next to the old one, which stays untouched:
//     the new pack, plus saves, journeymap, options and other player data;
//   - merges config/ and serverutilities/ three ways: a setting the player
//     changed is carried into the new pack's file, key by key, for Forge
//     .cfg, key=value and JSON files; a setting only the pack changed takes
//     the pack's value;
//   - keeps extra mods and mods the player disabled;
//   - writes a report of every carried change and conflict.
//
// Usage: gtnhupdate [--beta|--rc] [instance folder]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	beta := flag.Bool("beta", false, "обновляться и до бет/RC, если они новее релиза")
	flag.BoolVar(beta, "rc", false, "то же, что --beta")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Обновляет GT New Horizons в Prism Launcher до последней версии.")
		fmt.Fprintln(os.Stderr, "\nИспользование: gtnhupdate [--beta|--rc] [папка инстанса]")
		flag.PrintDefaults()
	}
	flag.Parse()
	enableANSI()
	if err := run(*beta, flag.Arg(0)); err != nil {
		fmt.Fprintf(os.Stderr, "\n  %s %v\n", red("✗"), err)
		os.Exit(1)
	}
}

func run(beta bool, instArg string) error {
	fmt.Fprintf(os.Stderr, "\n  %s\n\n", bold("GT New Horizons — обновление"))

	var inst *instance
	if instArg != "" {
		in, ok := loadInstance(instArg)
		if !ok {
			return fmt.Errorf("%s: не похоже на инстанс GTNH (нет instance.cfg/.minecraft или не понять версию)", instArg)
		}
		inst = in
	} else {
		in, all, err := findInstance()
		if err != nil {
			return err
		}
		inst = in
		if len(all) > 1 {
			fmt.Fprintf(os.Stderr, "  %s\n", dim(fmt.Sprintf("инстансов GTNH: %d, беру самый свежий", len(all))))
		}
	}
	flavor := "Java 8"
	if inst.java17 {
		flavor = "Java 17+"
	}
	fmt.Fprintf(os.Stderr, "  Инстанс:          %s\n", bold(filepath.Base(inst.dir)))
	fmt.Fprintf(os.Stderr, "  Текущая версия:   %s %s\n", bold(inst.ver.String()), dim("("+flavor+")"))

	sp := spin("Ищу последнюю версию на gtnewhorizons.com")
	rels, err := fetchReleases()
	sp.Done()
	if err != nil {
		return err
	}
	target, more, err := pickTarget(rels, inst.ver, inst.java17, beta)
	if err != nil {
		return err
	}
	if target.url == "" {
		fmt.Fprintf(os.Stderr, "\n  %s У вас уже последняя версия (%s).", green("✓"), inst.ver)
		if !beta {
			for _, r := range rels {
				if r.java17() == inst.java17 && r.ver.pre() && inst.ver.less(r.ver) {
					fmt.Fprintf(os.Stderr, " Есть бета %s — запустите с --beta.", r.ver)
					break
				}
			}
		}
		fmt.Fprintln(os.Stderr)
		return nil
	}
	fmt.Fprintf(os.Stderr, "  Новая версия:     %s\n", bold(green(target.ver.String())))
	if more {
		fmt.Fprintf(os.Stderr, "  %s\n", yellow("Есть версия ещё новее, но минорные версии нельзя перепрыгивать:"))
		fmt.Fprintf(os.Stderr, "  %s\n", yellow("после этого обновления зайдите в мир, выйдите и запустите обновление ещё раз."))
	}

	newDirName := strings.TrimSuffix(filepath.Base(target.url), ".zip")
	instRoot := filepath.Dir(inst.dir)
	dest := filepath.Join(instRoot, newDirName)
	if sameDir(dest, inst.dir) {
		return fmt.Errorf("новый инстанс совпал бы со старым (%s): переименуйте старый в Prism", dest)
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("инстанс %s уже есть. Если это неудачная попытка — удалите его и запустите снова", dest)
	}

	fmt.Fprintln(os.Stderr)
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	// One folder per version: a pack is downloaded once and reused.
	cache = filepath.Join(cache, "gtnh-update")
	newZip, err := download(target.url, filepath.Join(cache, target.ver.String()), "Скачиваю "+target.ver.String())
	if err != nil {
		return err
	}
	var oldPack *pack
	if cur, ok := findRelease(rels, inst.ver, inst.java17); ok {
		oldZip, err := download(cur.url, filepath.Join(cache, inst.ver.String()), "Скачиваю "+inst.ver.String())
		if err != nil {
			return err
		}
		if oldPack, err = openPack(oldZip); err != nil {
			return err
		}
		defer oldPack.zr.Close()
	} else {
		fmt.Fprintf(os.Stderr, "  %s Сборки %s на сайте нет: свои изменения в конфигах узнаю только по значениям по умолчанию\n", yellow("!"), inst.ver)
	}
	newPack, err := openPack(newZip)
	if err != nil {
		return err
	}
	defer newPack.zr.Close()

	newName := newDirName
	if inst.name != filepath.Base(inst.dir) && strings.Contains(inst.name, inst.ver.String()) {
		newName = strings.ReplaceAll(inst.name, inst.ver.String(), target.ver.String())
	}

	pl := newPlanner(inst, oldPack, newPack)
	if err := pl.build(newName); err != nil {
		return err
	}
	pl.printSummary(inst, target)

	if !confirm("Создать инстанс " + newDirName + "?") {
		fmt.Fprintln(os.Stderr, "  Отменено, ничего не изменено.")
		return nil
	}
	waitForPrism(inst.dir)
	if err := pl.execute(dest); err != nil {
		return err
	}
	addToGroup(instRoot, filepath.Base(inst.dir), newDirName)

	fmt.Fprintf(os.Stderr, "\n  %s Готово: %s\n", green("✓"), bold(dest))
	fmt.Fprintf(os.Stderr, "  Старый инстанс %s не тронут — это ваша резервная копия.\n", filepath.Base(inst.dir))
	fmt.Fprintf(os.Stderr, "  Отчёт: %s\n", filepath.Join(dest, filepath.FromSlash(pl.reportRel)))
	fmt.Fprintf(os.Stderr, "\n  %s При первом входе в мир игра может спросить про недостающие блоки/предметы —\n", yellow("!"))
	fmt.Fprintf(os.Stderr, "    отвечайте %s. Если ничего не спросила, а должна была — не сохраняйте мир, проверьте лог.\n", bold("Yes"))
	if more {
		fmt.Fprintf(os.Stderr, "  %s Зайдите в мир на %s, выйдите и запустите обновление снова.\n", yellow("!"), target.ver)
	}
	return nil
}
