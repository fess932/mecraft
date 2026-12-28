// mecraft shows the contents of a GTNH ME network in the browser and
// places crafting orders. An OpenComputers computer (oc/mecraft.lua)
// connects over TCP and streams the network state; the web UI is htmx.
package main

import (
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

//go:embed assets/templates/*.html
var templatesFS embed.FS

//go:embed assets/static
var staticFS embed.FS

//go:embed all:assets/icons
var iconsFS embed.FS

//go:embed oc/*.lua
var ocFS embed.FS

func sub(f fs.FS, dir string) fs.FS {
	s, err := fs.Sub(f, dir)
	if err != nil {
		log.Fatal(err)
	}
	return s
}

func main() {
	configPath := flag.String("config", "mecraft.json", "settings and stock levels; created with defaults if missing")
	httpAddr := flag.String("http", "", "address of the web UI (overrides http in the config)")
	ocAddr := flag.String("oc", "", "address for the OC client (overrides oc in the config)")
	token := flag.String("token", "", "password the OC client must send (overrides token in the config)")
	every := flag.String("maintain-every", "", "how often stock levels are checked, e.g. 5s (overrides maintainEvery)")
	flag.Parse()
	log.Printf("mecraft: версия %s", buildVersion())

	fileCfg, err := LoadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	// Flags given on the command line win over the file but are not saved.
	cfg := fileCfg
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "http":
			cfg.HTTP = *httpAddr
		case "oc":
			cfg.OC = *ocAddr
		case "token":
			cfg.Token = *token
		case "maintain-every":
			cfg.MaintainEvery = *every
		}
	})
	interval, err := cfg.Interval()
	if err != nil {
		log.Fatal(err)
	}

	store := NewStore()
	hub := NewHub(store, cfg.Token)
	statsDir := filepath.Join(filepath.Dir(*configPath), "mecraft-stats")
	stats, err := OpenStats(statsDir)
	if err != nil {
		log.Fatal(err)
	}
	hub.Stats = stats
	go stats.Run()
	// Ctrl+C: write the current minute of the statistics out first.
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		if err := stats.Close(); err != nil {
			log.Printf("stats: %v", err)
		}
		os.Exit(0)
	}()
	rules := NewRules(*configPath, fileCfg)
	icons := sub(iconsFS, "assets/icons")
	static := sub(staticFS, "assets/static")
	version := assetVersion(static, icons)
	web, err := NewWeb(store, hub, LoadIcons(icons), rules, sub(templatesFS, "assets/templates"), version)
	if err != nil {
		log.Fatal(err)
	}
	maintainer := NewMaintainer(store, hub, rules, interval)
	web.Debug = maintainer.Debug
	go maintainer.Run()

	go func() {
		if err := hub.Serve(cfg.OC); err != nil {
			log.Fatal(err)
		}
	}()

	log.Printf("web: listening on %s", cfg.HTTP)
	handler := web.Routes(static, icons, sub(ocFS, "oc"))
	if err := http.ListenAndServe(cfg.HTTP, handler); err != nil {
		log.Fatal(err)
	}
}
