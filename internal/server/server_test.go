package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emerout/kindle-dash-render/internal/config"
	"github.com/emerout/kindle-dash-render/internal/hass"
	"github.com/emerout/kindle-dash-render/internal/render"
)

const testYAML = `
screen: { width: 800, height: 600, rotate: 90, margin: 12, gray_levels: 16 }
header: { title: "Maison", show_time: true, show_battery: true }
columns:
  - width: 1
    rows:
      - tiles:
          - { type: state,  entity: sensor.temp, name: Temp, unit: "°C", decimals: 1 }
          - { type: binary, entity: light.salon, name: Lampe }
  - width: 1
    rows:
      - tiles:
          - { type: clock }
`

// fakeHA simule Home Assistant et peut être basculé en panne à la demande.
type fakeHA struct {
	down atomic.Bool
	srv  *httptest.Server
}

func newFakeHA() *fakeHA {
	f := &fakeHA{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/states", func(w http.ResponseWriter, _ *http.Request) {
		if f.down.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"entity_id": "sensor.temp", "state": "21.4",
				"attributes": map[string]any{"friendly_name": "Temp", "unit_of_measurement": "°C"}},
			{"entity_id": "light.salon", "state": "on",
				"attributes": map[string]any{"friendly_name": "Lampe"}},
		})
	})
	f.srv = httptest.NewServer(mux)
	return f
}

func newTestServer(t *testing.T, haURL string) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dashboard.yaml")
	if err := os.WriteFile(path, []byte(testYAML), 0o600); err != nil {
		t.Fatalf("écriture config: %v", err)
	}
	cfg, mod, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	rend, err := render.New()
	if err != nil {
		t.Fatalf("render.New: %v", err)
	}
	client := hass.New(haURL, "token-de-test", 2*time.Second)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// TTL nul : chaque requête retente la collecte, ce qui rend les scénarios
	// de panne déterministes sans attendre.
	return New(client, rend, cfg, path, mod, time.Nanosecond, time.UTC, log), path
}

func get(t *testing.T, h http.Handler, target string) (*http.Response, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	return res, body
}

func assertGrayPNG(t *testing.T, body []byte) {
	t.Helper()
	if len(body) < 33 || !bytes.Equal(body[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		t.Fatal("réponse non PNG")
	}
	if body[25] != 0 {
		t.Errorf("colorType = %d, attendu 0 (grayscale sans alpha)", body[25])
	}
}

func TestServeDashboard(t *testing.T) {
	ha := newFakeHA()
	defer ha.srv.Close()
	s, _ := newTestServer(t, ha.srv.URL)
	h := s.Handler()

	res, body := get(t, h, "/dash.png?battery=87")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("code = %d, attendu 200", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type = %q", ct)
	}
	if res.Header.Get("ETag") == "" {
		t.Error("ETag absent")
	}
	assertGrayPNG(t, body)
}

// TestStaleWhenHADown est la régression qui compte : après un rendu valide,
// une panne de HA doit produire une image *marquée comme périmée*, et non
// l'ancienne image resservie telle quelle — sinon le Kindle affiche des
// données mortes sans que rien ne le signale.
func TestStaleWhenHADown(t *testing.T) {
	ha := newFakeHA()
	defer ha.srv.Close()
	s, _ := newTestServer(t, ha.srv.URL)
	h := s.Handler()

	res, fresh := get(t, h, "/dash.png")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("rendu initial: code = %d", res.StatusCode)
	}

	ha.down.Store(true)

	res, stale := get(t, h, "/dash.png")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("HA en panne: code = %d, attendu 200 (image périmée)", res.StatusCode)
	}
	assertGrayPNG(t, stale)
	if bytes.Equal(fresh, stale) {
		t.Error("image identique à la précédente : le bandeau « données périmées » n'a pas été appliqué")
	}
}

// TestColdStartUnavailable : sans aucun rendu antérieur, il n'y a rien à
// afficher. Le 503 fait échouer fetch-dashboard.sh (--check-status) et dash.sh
// laisse alors l'écran du Kindle inchangé.
func TestColdStartUnavailable(t *testing.T) {
	ha := newFakeHA()
	ha.down.Store(true)
	defer ha.srv.Close()
	s, _ := newTestServer(t, ha.srv.URL)

	res, _ := get(t, s.Handler(), "/dash.png")
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("code = %d, attendu 503", res.StatusCode)
	}
}

// TestHealthzIgnoresHA : la probe ne doit pas dépendre de Home Assistant, sinon
// une panne de HA ferait redémarrer le pod en boucle sans raison.
func TestHealthzIgnoresHA(t *testing.T) {
	ha := newFakeHA()
	ha.down.Store(true)
	defer ha.srv.Close()
	s, _ := newTestServer(t, ha.srv.URL)

	res, _ := get(t, s.Handler(), "/healthz")
	if res.StatusCode != http.StatusOK {
		t.Errorf("code = %d, attendu 200", res.StatusCode)
	}
}

// TestConfigHotReload : modifier le YAML doit changer le rendu sans redémarrage,
// c'est ce qui permet d'éditer le dashboard via le ConfigMap.
func TestConfigHotReload(t *testing.T) {
	ha := newFakeHA()
	defer ha.srv.Close()
	s, path := newTestServer(t, ha.srv.URL)
	h := s.Handler()

	_, before := get(t, h, "/dash.png")

	// Le mtime a une granularité limitée : on le force explicitement.
	modified := bytes.ReplaceAll([]byte(testYAML), []byte(`title: "Maison"`), []byte(`title: "Autre titre"`))
	if err := os.WriteFile(path, modified, 0o600); err != nil {
		t.Fatalf("réécriture config: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	_, after := get(t, h, "/dash.png")
	if bytes.Equal(before, after) {
		t.Error("le rendu n'a pas changé : la config n'a pas été rechargée")
	}
}

// TestInvalidConfigKeepsPrevious : une config cassée ne doit pas faire tomber
// le dashboard en production.
func TestInvalidConfigKeepsPrevious(t *testing.T) {
	ha := newFakeHA()
	defer ha.srv.Close()
	s, path := newTestServer(t, ha.srv.URL)
	h := s.Handler()

	res, _ := get(t, h, "/dash.png")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("rendu initial: code = %d", res.StatusCode)
	}

	if err := os.WriteFile(path, []byte("columns: [ this is not valid ]"), 0o600); err != nil {
		t.Fatalf("réécriture config: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(path, future, future)

	res, body := get(t, h, "/dash.png")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("code = %d, attendu 200 malgré la config invalide", res.StatusCode)
	}
	assertGrayPNG(t, body)
}
