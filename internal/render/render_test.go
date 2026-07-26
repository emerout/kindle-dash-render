package render

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emerout/kindle-dash-render/internal/config"
	"github.com/emerout/kindle-dash-render/internal/hass"
)

// Le YAML exerce tous les types de tuiles d'un coup : une régression sur l'un
// d'eux fait tomber le test de format.
const testYAML = `
screen: { width: 600, height: 800, rotate: 0, margin: 12, gray_levels: 16 }
header: { title: "Maison", show_time: true, show_date: true, show_battery: true }
columns:
  - width: 1
    rows:
      - tiles:
          - { type: state,  entity: sensor.salon_temperature, name: Température, unit: "°C", decimals: 1 }
      - tiles:
          - { type: binary, entity: light.salon_plafond, name: Plafond }
          - { type: clock }
  - width: 1.5
    rows:
      - tiles:
          - { type: state,     entity: sensor.puissance, name: Conso, unit: W, decimals: 0 }
      - tiles:
          - { type: sparkline, entity: sensor.puissance, name: 24 h, hours: 24, decimals: 0 }
      - tiles:
          - { type: weather, entity: weather.maison, forecast: 3 }
          - { type: text,    text: "Salut Kindle" }
`

func loadTestConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "dashboard.yaml")
	if err := os.WriteFile(path, []byte(testYAML), 0o600); err != nil {
		t.Fatalf("écriture du YAML de test: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

// fixture construit un instantané Home Assistant figé.
func fixture() Data {
	now := time.Date(2026, 7, 23, 18, 42, 0, 0, time.UTC)
	states := hass.States{
		"sensor.salon_temperature": {
			EntityID:   "sensor.salon_temperature",
			State:      "21.7",
			Attributes: map[string]any{"friendly_name": "Salon température", "unit_of_measurement": "°C", "icon": "mdi:thermometer"},
		},
		"light.salon_plafond": {
			EntityID:   "light.salon_plafond",
			State:      "on",
			Attributes: map[string]any{"friendly_name": "Plafond salon"},
		},
		"sensor.puissance": {
			EntityID:   "sensor.puissance",
			State:      "1840",
			Attributes: map[string]any{"friendly_name": "Puissance", "unit_of_measurement": "W"},
		},
		"weather.maison": {
			EntityID:   "weather.maison",
			State:      "partlycloudy",
			Attributes: map[string]any{"friendly_name": "Météo", "temperature": 24.3},
		},
	}

	// Historique synthétique : une sinusoïde sur 24 h, 96 points.
	pts := make([]hass.Point, 0, 96)
	for i := 0; i < 96; i++ {
		ts := now.Add(-24 * time.Hour).Add(time.Duration(i) * 15 * time.Minute)
		pts = append(pts, hass.Point{T: ts, V: 1500 + 800*math.Sin(float64(i)/8)})
	}

	low := 14.0
	return Data{
		States:  states,
		History: map[string][]hass.Point{"sensor.puissance": pts},
		Forecasts: map[string][]hass.ForecastEntry{
			"weather.maison": {
				{DateTime: now.Add(24 * time.Hour), Condition: "sunny", Temperature: 26, TempLow: &low},
				{DateTime: now.Add(48 * time.Hour), Condition: "rainy", Temperature: 21, TempLow: &low},
				{DateTime: now.Add(72 * time.Hour), Condition: "cloudy", Temperature: 23, TempLow: &low},
			},
		},
		Battery: "87",
		Now:     now,
		Loc:     time.UTC,
	}
}

// ihdr extrait les champs de l'en-tête PNG, seule source de vérité sur le
// format réellement encodé.
type ihdr struct {
	width, height              uint32
	bitDepth, colorType        uint8
	compression, filter, ilace uint8
}

func parseIHDR(t *testing.T, b []byte) ihdr {
	t.Helper()
	if len(b) < 33 {
		t.Fatalf("PNG trop court: %d octets", len(b))
	}
	if !bytes.Equal(b[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		t.Fatal("signature PNG absente")
	}
	if string(b[12:16]) != "IHDR" {
		t.Fatalf("premier chunk = %q, attendu IHDR", b[12:16])
	}
	return ihdr{
		width:       binary.BigEndian.Uint32(b[16:20]),
		height:      binary.BigEndian.Uint32(b[20:24]),
		bitDepth:    b[24],
		colorType:   b[25],
		compression: b[26],
		filter:      b[27],
		ilace:       b[28],
	}
}

// TestPNGFormat est le test central : le Kindle n'affiche l'image que si elle
// est en niveaux de gris 8 bits sans alpha et non entrelacée (cf.
// pascalw/kindle-dash docs/tipstricks.md), aux dimensions de la dalle.
func TestPNGFormat(t *testing.T) {
	cfg := loadTestConfig(t)
	r, err := New()
	if err != nil {
		t.Fatalf("render.New: %v", err)
	}

	canvas := r.Canvas(cfg, fixture())
	out, err := Finalize(canvas, cfg)
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}

	h := parseIHDR(t, out)
	// colorType 0 = grayscale sans alpha. 4 (gray+alpha), 2 (RGB) ou 6 (RGBA)
	// seraient refusés par eips.
	if h.colorType != 0 {
		t.Errorf("colorType = %d, attendu 0 (grayscale sans alpha)", h.colorType)
	}
	if h.bitDepth != 8 {
		t.Errorf("bitDepth = %d, attendu 8", h.bitDepth)
	}
	if h.ilace != 0 {
		t.Errorf("interlace = %d, attendu 0 (non entrelacé)", h.ilace)
	}
	// Canvas déjà portrait (rotate 0) : 600x800, l'orientation native de la dalle.
	if h.width != 600 || h.height != 800 {
		t.Errorf("dimensions = %dx%d, attendu 600x800", h.width, h.height)
	}

	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("PNG illisible: %v", err)
	}
	gray, ok := img.(*image.Gray)
	if !ok {
		t.Fatalf("image décodée de type %T, attendu *image.Gray", img)
	}
	if got := gray.Bounds().Dx(); got != 600 {
		t.Errorf("largeur décodée = %d, attendu 600", got)
	}

	// Le dashboard doit être réellement dessiné : une image uniformément
	// blanche signalerait un rendu vide malgré un format valide.
	var dark int
	for _, p := range gray.Pix {
		if p < 128 {
			dark++
		}
	}
	if dark == 0 {
		t.Error("aucun pixel sombre : le dashboard semble vide")
	}

	// Utile pour inspecter le rendu à l'œil : KDR_DUMP=/tmp/dash.png go test ./...
	if dst := os.Getenv("KDR_DUMP"); dst != "" {
		if err := os.WriteFile(dst, out, 0o644); err != nil {
			t.Logf("dump impossible: %v", err)
		} else {
			t.Logf("image écrite dans %s (%d octets)", dst, len(out))
		}
	}
}

// TestQuantize vérifie que les niveaux sont bien ramenés sur la grille 4 bits.
func TestQuantize(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 256, 1))
	for i := 0; i < 256; i++ {
		img.Pix[i] = uint8(i)
	}
	quantize(img, 16)

	step := 255 / 15 // 17
	seen := map[uint8]bool{}
	for _, p := range img.Pix {
		if int(p)%step != 0 {
			t.Fatalf("valeur %d n'est pas un multiple de %d", p, step)
		}
		seen[p] = true
	}
	if len(seen) > 16 {
		t.Errorf("%d niveaux distincts, maximum attendu 16", len(seen))
	}
	// Les extrêmes doivent être préservés, sinon le contraste s'effondre.
	if img.Pix[0] != 0 {
		t.Errorf("le noir est devenu %d", img.Pix[0])
	}
	if img.Pix[255] != 255 {
		t.Errorf("le blanc est devenu %d", img.Pix[255])
	}
}

// TestRotate contrôle les dimensions et l'orientation des quatre rotations.
func TestRotate(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 4, 2))
	src.SetGray(0, 0, color.Gray{Y: 10}) // coin haut-gauche, repère de contrôle

	for _, tc := range []struct {
		deg  int
		w, h int
	}{{0, 4, 2}, {90, 2, 4}, {180, 4, 2}, {270, 2, 4}} {
		got := rotate(src, tc.deg)
		if got.Bounds().Dx() != tc.w || got.Bounds().Dy() != tc.h {
			t.Errorf("rotate(%d) => %dx%d, attendu %dx%d", tc.deg,
				got.Bounds().Dx(), got.Bounds().Dy(), tc.w, tc.h)
		}
	}

	// Rotation horaire de 90° : le pixel (0,0) part en haut à droite.
	r90 := rotate(src, 90)
	if r90.GrayAt(1, 0).Y != 10 {
		t.Errorf("rotate(90) : pixel repère en (1,0) = %d, attendu 10", r90.GrayAt(1, 0).Y)
	}
}

// TestDegradedEntities garantit qu'une entité absente ou indisponible dégrade
// la tuile sans faire tomber le rendu : HA peut redémarrer, le Kindle non.
func TestDegradedEntities(t *testing.T) {
	cfg := loadTestConfig(t)
	r, err := New()
	if err != nil {
		t.Fatalf("render.New: %v", err)
	}

	for name, d := range map[string]Data{
		"états vides":     {States: hass.States{}, Now: time.Now(), Loc: time.UTC},
		"états nil":       {Now: time.Now(), Loc: time.UTC},
		"indisponible":    {States: hass.States{"sensor.salon_temperature": {EntityID: "sensor.salon_temperature", State: "unavailable"}}, Now: time.Now(), Loc: time.UTC},
		"sans historique": {States: fixture().States, Now: time.Now(), Loc: time.UTC},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Finalize(r.Canvas(cfg, d), cfg)
			if err != nil {
				t.Fatalf("Finalize: %v", err)
			}
			if h := parseIHDR(t, out); h.colorType != 0 || h.width != 600 || h.height != 800 {
				t.Errorf("format dégradé: colorType=%d %dx%d", h.colorType, h.width, h.height)
			}
		})
	}
}

// TestErrorCanvas couvre le mode dégradé total (HA injoignable au démarrage).
func TestErrorCanvas(t *testing.T) {
	cfg := loadTestConfig(t)
	r, err := New()
	if err != nil {
		t.Fatalf("render.New: %v", err)
	}
	canvas := r.ErrorCanvas(cfg, errors.New("connexion refusée"), time.Now(), time.UTC)
	out, err := Finalize(canvas, cfg)
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if h := parseIHDR(t, out); h.colorType != 0 || h.width != 600 || h.height != 800 {
		t.Errorf("carte d'erreur au mauvais format: colorType=%d %dx%d", h.colorType, h.width, h.height)
	}
}

// TestStaleBadge vérifie que le bandeau « données périmées » s'applique sur une
// copie sans altérer le canvas de référence conservé en cache.
func TestStaleBadge(t *testing.T) {
	cfg := loadTestConfig(t)
	r, err := New()
	if err != nil {
		t.Fatalf("render.New: %v", err)
	}
	canvas := r.Canvas(cfg, fixture())
	clone := Clone(canvas)
	r.StaleBadge(clone, time.Now().Add(-2*time.Hour), time.UTC)

	if bytes.Equal(canvas.Pix, clone.Pix) {
		t.Error("StaleBadge n'a rien dessiné sur la copie")
	}
}

// TestIconsResolved s'assure que la table MDI est bien embarquée et exploitable.
func TestIconsResolved(t *testing.T) {
	for _, name := range []string{"thermometer", "mdi:lightbulb-on", "weather-partly-cloudy", "alert-circle-outline"} {
		if _, ok := iconRune(name); !ok {
			t.Errorf("icône %q non résolue", name)
		}
	}
	if _, ok := iconRune("cette-icone-nexiste-pas"); ok {
		t.Error("une icône inconnue ne devrait pas être résolue")
	}
}
