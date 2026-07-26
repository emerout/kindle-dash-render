// Package server expose le dashboard en HTTP.
//
// Deux partis pris guidés par l'usage réel : le Kindle ne se réveille que
// toutes les N minutes, donc (1) le rendu est paresseux — rien n'est recalculé
// tant que personne ne demande l'image, il n'y a aucune goroutine de fond et la
// consommation au repos est nulle ; (2) la config est relue à chaud quand son
// mtime change, ce qui permet de modifier le layout via le ConfigMap sans
// redémarrer le pod.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/emerout/kindle-dash-render/internal/config"
	"github.com/emerout/kindle-dash-render/internal/hass"
	"github.com/emerout/kindle-dash-render/internal/render"
)

// ErrNoImage signale qu'aucun rendu n'a jamais abouti : il n'y a rien à servir,
// même périmé.
var ErrNoImage = errors.New("aucune image disponible")

// Server assemble client HA, moteur de rendu et caches.
type Server struct {
	client *hass.Client
	rend   *render.Renderer
	ttl    time.Duration
	loc    *time.Location
	log    *slog.Logger

	cfgPath string

	mu     sync.Mutex
	cfg    *config.Config
	cfgMod time.Time

	// Instantané des données HA, rafraîchi au plus une fois par TTL.
	data   *render.Data
	dataAt time.Time

	// Dernier canvas rendu avec des données valides (paysage, non quantifié),
	// conservé pour pouvoir servir une image périmée si HA tombe.
	lastCanvas *image.Gray
	lastGood   time.Time

	// PNG mémorisé, valable pour une combinaison données/batterie/config.
	png      []byte
	pngKey   string
	etag     string
	modified time.Time
}

// New construit le serveur avec une config déjà chargée.
func New(client *hass.Client, rend *render.Renderer, cfg *config.Config, cfgPath string, cfgMod time.Time, ttl time.Duration, loc *time.Location, log *slog.Logger) *Server {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	if loc == nil {
		loc = time.Local
	}
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		client:  client,
		rend:    rend,
		ttl:     ttl,
		loc:     loc,
		log:     log,
		cfgPath: cfgPath,
		cfg:     cfg,
		cfgMod:  cfgMod,
	}
}

// reloadConfig relit le YAML si son mtime a changé. Une config devenue
// invalide n'écrase pas la précédente : on préfère continuer à afficher un
// dashboard correct plutôt que de tomber en panne sur une faute de frappe.
func (s *Server) reloadConfig() {
	mod := config.ModTime(s.cfgPath)
	if mod.IsZero() || mod.Equal(s.cfgMod) {
		return
	}
	cfg, newMod, err := config.Load(s.cfgPath)
	if err != nil {
		s.log.Error("config modifiée mais invalide, on conserve la précédente", "err", err)
		// On mémorise quand même le mtime pour ne pas réessayer en boucle.
		s.cfgMod = mod
		return
	}
	s.log.Info("config rechargée à chaud", "path", s.cfgPath)
	s.cfg, s.cfgMod = cfg, newMod
	// Le layout a changé : les caches d'image ne sont plus valables.
	s.png, s.pngKey, s.lastCanvas = nil, "", nil
}

// Fetch collecte tout ce dont le rendu a besoin auprès de Home Assistant.
// Les erreurs d'historique ou de prévision ne sont pas fatales : la tuile
// concernée se dégrade, le reste du dashboard s'affiche.
func Fetch(ctx context.Context, c *hass.Client, cfg *config.Config, log *slog.Logger) (*render.Data, error) {
	states, err := c.States(ctx)
	if err != nil {
		return nil, err
	}
	d := &render.Data{
		States:    states,
		History:   map[string][]hass.Point{},
		Forecasts: map[string][]hass.ForecastEntry{},
	}

	// Historique : on regroupe par profondeur pour ne faire qu'un appel par
	// valeur distincte de `hours`.
	byHours := map[int][]string{}
	var weather []string
	for _, col := range cfg.Columns {
		for _, row := range col.Rows {
			for _, t := range row.Tiles {
				switch t.Type {
				case config.TileSparkline:
					byHours[t.Hours] = append(byHours[t.Hours], t.Entity)
				case config.TileWeather:
					weather = append(weather, t.Entity)
				}
			}
		}
	}
	for hours, entities := range byHours {
		pts, err := c.History(ctx, entities, hours)
		if err != nil {
			log.Warn("historique indisponible", "hours", hours, "err", err)
			continue
		}
		for k, v := range pts {
			d.History[k] = v
		}
	}
	for _, e := range weather {
		fc, err := c.Forecast(ctx, e, "daily")
		if err != nil {
			log.Warn("prévisions indisponibles", "entity", e, "err", err)
			continue
		}
		d.Forecasts[e] = fc
	}
	return d, nil
}

// image produit le PNG courant. Renvoie aussi un indicateur de fraîcheur.
func (s *Server) image(ctx context.Context, battery string) (png []byte, etag string, mod time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reloadConfig()

	now := time.Now()
	var fetchErr error
	if s.data == nil || now.Sub(s.dataAt) > s.ttl {
		d, err := Fetch(ctx, s.client, s.cfg, s.log)
		if err != nil {
			fetchErr = err
			s.log.Warn("collecte Home Assistant en échec", "err", err)
		} else {
			s.data, s.dataAt = d, now
		}
	}

	// Rafraîchissement impossible : on rejoue le dernier rendu valide en le
	// marquant comme périmé. Peu importe qu'un instantané plus ancien traîne
	// encore en mémoire — le servir sans bandeau ferait passer des données
	// mortes pour des données fraîches. S'il n'y a jamais eu de rendu, il n'y a
	// rien à afficher et l'appelant décidera (503).
	if fetchErr != nil {
		if s.lastCanvas == nil {
			return nil, "", time.Time{}, fmt.Errorf("%w: %v", ErrNoImage, fetchErr)
		}
		c := render.Clone(s.lastCanvas)
		s.rend.StaleBadge(c, s.lastGood, s.loc)
		b, encErr := render.Finalize(c, s.cfg)
		if encErr != nil {
			return nil, "", time.Time{}, encErr
		}
		return b, etagOf(b), now, nil
	}

	key := fmt.Sprintf("%d|%s|%d", s.dataAt.UnixNano(), battery, s.cfgMod.UnixNano())
	if s.png != nil && s.pngKey == key {
		return s.png, s.etag, s.modified, nil
	}

	d := *s.data
	d.Battery = battery
	d.Now = now
	d.Loc = s.loc

	canvas := s.rend.Canvas(s.cfg, d)
	// On conserve une copie non quantifiée : Finalize modifie l'image en place.
	s.lastCanvas = render.Clone(canvas)
	s.lastGood = s.dataAt

	b, err := render.Finalize(canvas, s.cfg)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	s.png, s.pngKey, s.etag, s.modified = b, key, etagOf(b), now
	return s.png, s.etag, s.modified, nil
}

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

// Handler construit le routeur HTTP.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/dash.png", s.handleDash)
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/", s.handleIndex)
	return mux
}

func (s *Server) handleDash(w http.ResponseWriter, req *http.Request) {
	// Le Kindle transmet son niveau de batterie (cf. fetch-dashboard.sh) ;
	// il est purement décoratif et n'influe que sur l'en-tête.
	battery := req.URL.Query().Get("battery")

	ctx, cancel := context.WithTimeout(req.Context(), 20*time.Second)
	defer cancel()

	png, etag, mod, err := s.image(ctx, battery)
	if err != nil {
		if errors.Is(err, ErrNoImage) {
			// 503 : fetch-dashboard.sh (avec --check-status) renverra un code
			// non nul et dash.sh laissera l'écran inchangé.
			s.log.Error("aucune image à servir", "err", err)
			http.Error(w, "dashboard indisponible", http.StatusServiceUnavailable)
			return
		}
		s.log.Error("rendu en échec", "err", err)
		http.Error(w, "erreur de rendu", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	w.Header().Set("Last-Modified", mod.UTC().Format(http.TimeFormat))
	if match := req.Header.Get("If-None-Match"); match != "" && match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(png)))
	if req.Method == http.MethodHead {
		return
	}
	if _, err := w.Write(png); err != nil {
		s.log.Debug("écriture de la réponse interrompue", "err", err)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	// Volontairement sans appel à HA : la probe teste le processus, pas une
	// dépendance externe dont l'indisponibilité ne doit pas tuer le pod.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

// indexHTML sert à itérer sur la mise en page depuis un navigateur desktop.
const indexHTML = `<!doctype html>
<meta charset="utf-8">
<meta http-equiv="refresh" content="30">
<title>kindle-dash-render</title>
<style>
 body{margin:0;background:#333;display:flex;align-items:center;justify-content:center;height:100vh}
 img{image-rendering:pixelated;box-shadow:0 0 24px #000;background:#fff}
</style>
<img src="/dash.png?preview=1">
`

func (s *Server) handleIndex(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/" {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(indexHTML))
}
