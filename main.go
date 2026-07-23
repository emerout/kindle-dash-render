// Command kindle-dash-render lit l'état de Home Assistant et dessine un
// dashboard en PNG niveaux de gris destiné à un Kindle jailbreaké faisant
// tourner pascalw/kindle-dash.
//
// Trois modes :
//
//	kindle-dash-render                          # serveur HTTP (défaut)
//	kindle-dash-render -once -out dash.png      # un rendu, puis on sort
//	kindle-dash-render -list-entities           # inventaire des entités HA
package main

import (
	"context"
	"flag"
	"fmt"
	"image"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	// L'image finale est un distroless/static, sans base de fuseaux horaires :
	// on embarque tzdata pour que TZ=Europe/Paris fonctionne.
	_ "time/tzdata"

	"github.com/emerout/kindle-dash-render/internal/config"
	"github.com/emerout/kindle-dash-render/internal/hass"
	"github.com/emerout/kindle-dash-render/internal/render"
	"github.com/emerout/kindle-dash-render/internal/server"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	var (
		cfgPath   = flag.String("config", env("CONFIG_PATH", "/config/dashboard.yaml"), "chemin du dashboard YAML")
		once      = flag.Bool("once", false, "effectuer un seul rendu puis quitter")
		out       = flag.String("out", "dash.png", "fichier de sortie en mode -once")
		addr      = flag.String("addr", ":"+env("PORT", "8080"), "adresse d'écoute du serveur")
		listEnts  = flag.Bool("list-entities", false, "lister les entités disponibles dans Home Assistant puis quitter")
		timeoutMs = flag.Int("timeout", 5000, "timeout des appels Home Assistant, en millisecondes")
	)
	flag.Parse()

	log := newLogger(env("LOG_LEVEL", "info"))

	haURL := os.Getenv("HA_URL")
	haToken := os.Getenv("HA_TOKEN")
	if haURL == "" || haToken == "" {
		log.Error("HA_URL et HA_TOKEN sont obligatoires")
		os.Exit(2)
	}
	client := hass.New(haURL, haToken, time.Duration(*timeoutMs)*time.Millisecond)

	if *listEnts {
		if err := listEntities(client); err != nil {
			log.Error("inventaire impossible", "err", err)
			os.Exit(1)
		}
		return
	}

	loc := loadLocation(env("TZ", "Europe/Paris"), log)

	cfg, cfgMod, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("config illisible", "err", err)
		os.Exit(2)
	}
	rend, err := render.New()
	if err != nil {
		log.Error("initialisation du moteur de rendu", "err", err)
		os.Exit(1)
	}

	if *once {
		os.Exit(renderOnce(client, rend, cfg, loc, *out, log))
	}

	ttl := 60 * time.Second
	if v := os.Getenv("CACHE_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			ttl = d
		} else if n, err := strconv.Atoi(v); err == nil {
			ttl = time.Duration(n) * time.Second
		} else {
			log.Warn("CACHE_TTL illisible, valeur par défaut conservée", "value", v)
		}
	}

	srv := server.New(client, rend, cfg, *cfgPath, cfgMod, ttl, loc, log)
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Arrêt propre sur SIGTERM : k8s l'envoie à chaque rollout.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Info("démarrage", "addr", *addr, "config", *cfgPath, "cache_ttl", ttl, "tz", loc.String())
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Error("serveur arrêté", "err", err)
		os.Exit(1)
	}
	log.Info("arrêt propre")
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

func loadLocation(name string, log *slog.Logger) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		log.Warn("fuseau horaire inconnu, UTC utilisé", "tz", name, "err", err)
		return time.UTC
	}
	return loc
}

// renderOnce produit une image unique. En cas d'échec côté HA on écrit tout de
// même la carte d'erreur — c'est ce que verrait le Kindle — mais on sort en
// code non nul pour que l'appelant le sache.
func renderOnce(client *hass.Client, rend *render.Renderer, cfg *config.Config, loc *time.Location, out string, log *slog.Logger) int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	code := 0
	canvas := func() *image.Gray {
		d, err := server.Fetch(ctx, client, cfg, log)
		if err != nil {
			log.Error("collecte Home Assistant en échec, carte d'erreur générée", "err", err)
			code = 1
			return rend.ErrorCanvas(cfg, err, time.Now(), loc)
		}
		d.Now, d.Loc = time.Now(), loc
		return rend.Canvas(cfg, *d)
	}()

	png, err := render.Finalize(canvas, cfg)
	if err != nil {
		log.Error("encodage PNG", "err", err)
		return 1
	}
	if err := os.WriteFile(out, png, 0o644); err != nil {
		log.Error("écriture du fichier", "path", out, "err", err)
		return 1
	}
	log.Info("image écrite", "path", out, "bytes", len(png))
	return code
}

// listEntities affiche l'inventaire trié des entités, pour composer le YAML du
// dashboard à partir de ce qui existe réellement.
func listEntities(client *hass.Client) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	states, err := client.States(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(states))
	for id := range states {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := states[id]
		unit := s.Unit()
		if unit != "" {
			unit = " " + unit
		}
		fmt.Printf("%-52s %-24s %s%s\n", id, truncateRunes(s.FriendlyName(), 24), truncateRunes(s.State, 18), unit)
	}
	fmt.Fprintf(os.Stderr, "\n%d entités\n", len(ids))
	return nil
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
