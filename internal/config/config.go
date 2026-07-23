// Package config charge et valide le dashboard décrit en YAML.
//
// Ce fichier est la seule surface d'édition du layout : en cluster il provient
// d'un ConfigMap monté en répertoire sur /config, et le serveur le relit à
// chaud quand son mtime change (cf. internal/server) — pas de redémarrage de
// pod nécessaire pour changer le dashboard.
package config

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Types de tuiles supportés par le moteur de rendu.
const (
	TileState     = "state"
	TileBinary    = "binary"
	TileWeather   = "weather"
	TileSparkline = "sparkline"
	TileText      = "text"
	TileClock     = "clock"
)

// Screen décrit la dalle physique et le post-traitement de l'image.
type Screen struct {
	// Dimensions du canvas de dessin, avant rotation. On dessine en paysage
	// (800x600) puis on tourne pour obtenir le portrait natif de la dalle.
	Width  int `yaml:"width"`
	Height int `yaml:"height"`
	// Rotation appliquée à la fin, en degrés horaires : 0, 90, 180 ou 270.
	// 90 transforme 800x600 -> 600x800.
	Rotate int `yaml:"rotate"`
	Margin int `yaml:"margin"`
	// Nombre de niveaux de gris conservés. La dalle e-ink du Kindle est en
	// 4 bits : quantifier à 16 évite le tramage parasite au rendu.
	GrayLevels int `yaml:"gray_levels"`
}

// Header décrit le bandeau supérieur.
type Header struct {
	Title       string `yaml:"title"`
	ShowTime    bool   `yaml:"show_time"`
	ShowDate    bool   `yaml:"show_date"`
	ShowBattery bool   `yaml:"show_battery"`
}

// Tile est une tuile du dashboard. Tous les champs ne sont pas pertinents pour
// tous les types ; la validation vérifie ceux qui sont obligatoires.
type Tile struct {
	Type   string `yaml:"type"`
	Entity string `yaml:"entity"`
	Name   string `yaml:"name"`
	Unit   string `yaml:"unit"`
	Icon   string `yaml:"icon"`
	// Decimals est un pointeur pour distinguer « non renseigné » de 0.
	Decimals *int `yaml:"decimals"`
	// Sparkline : profondeur d'historique en heures.
	Hours int `yaml:"hours"`
	// Weather : nombre d'échéances de prévision affichées.
	Forecast int `yaml:"forecast"`
	// Text/Clock : contenu statique et format d'heure (layout Go).
	Text   string `yaml:"text"`
	Format string `yaml:"format"`
	// Binary : libellés personnalisés pour les deux états.
	OnLabel  string `yaml:"on_label"`
	OffLabel string `yaml:"off_label"`
}

// Section est un groupe de tuiles disposées en grille.
type Section struct {
	Title   string `yaml:"title"`
	Columns int    `yaml:"columns"`
	Tiles   []Tile `yaml:"tiles"`
}

// Config est le dashboard complet.
type Config struct {
	Screen   Screen    `yaml:"screen"`
	Header   Header    `yaml:"header"`
	Sections []Section `yaml:"sections"`
}

// Entities liste les entités référencées par la config, sans doublon. Sert à
// ne demander à Home Assistant que l'historique réellement affiché.
func (c *Config) Entities() []string {
	seen := make(map[string]bool)
	var out []string
	for _, s := range c.Sections {
		for _, t := range s.Tiles {
			if t.Entity != "" && !seen[t.Entity] {
				seen[t.Entity] = true
				out = append(out, t.Entity)
			}
		}
	}
	return out
}

// applyDefaults remplit les valeurs non renseignées. Volontairement permissif :
// un YAML minimal doit produire un dashboard affichable.
func (c *Config) applyDefaults() {
	if c.Screen.Width == 0 {
		c.Screen.Width = 800
	}
	if c.Screen.Height == 0 {
		c.Screen.Height = 600
	}
	if c.Screen.Rotate == 0 {
		c.Screen.Rotate = 90
	}
	if c.Screen.Margin == 0 {
		c.Screen.Margin = 12
	}
	if c.Screen.GrayLevels == 0 {
		c.Screen.GrayLevels = 16
	}
	if c.Header.Title == "" {
		c.Header.Title = "Maison"
	}
	for i := range c.Sections {
		s := &c.Sections[i]
		if s.Columns <= 0 {
			s.Columns = 3
		}
		for j := range s.Tiles {
			t := &s.Tiles[j]
			if t.Type == "" {
				t.Type = TileState
			}
			if t.Hours <= 0 {
				t.Hours = 24
			}
			if t.Forecast <= 0 {
				t.Forecast = 3
			}
			if t.Format == "" {
				t.Format = "15:04"
			}
			if t.OnLabel == "" {
				t.OnLabel = "Allumé"
			}
			if t.OffLabel == "" {
				t.OffLabel = "Éteint"
			}
		}
	}
}

// Validate rejette les configurations qui ne pourraient pas être rendues.
func (c *Config) Validate() error {
	if c.Screen.Width < 100 || c.Screen.Height < 100 {
		return fmt.Errorf("screen: dimensions trop petites (%dx%d)", c.Screen.Width, c.Screen.Height)
	}
	switch c.Screen.Rotate {
	case 0, 90, 180, 270:
	default:
		return fmt.Errorf("screen.rotate: %d non supporté (0, 90, 180 ou 270)", c.Screen.Rotate)
	}
	if c.Screen.GrayLevels < 2 || c.Screen.GrayLevels > 256 {
		return fmt.Errorf("screen.gray_levels: %d hors bornes (2..256)", c.Screen.GrayLevels)
	}
	if len(c.Sections) == 0 {
		return fmt.Errorf("aucune section définie")
	}
	for i, s := range c.Sections {
		if len(s.Tiles) == 0 {
			return fmt.Errorf("sections[%d] (%q): aucune tuile", i, s.Title)
		}
		for j, t := range s.Tiles {
			where := fmt.Sprintf("sections[%d].tiles[%d]", i, j)
			switch t.Type {
			case TileState, TileBinary, TileWeather, TileSparkline:
				if t.Entity == "" {
					return fmt.Errorf("%s: type %q exige `entity`", where, t.Type)
				}
			case TileText:
				if t.Text == "" && t.Name == "" {
					return fmt.Errorf("%s: type text exige `text` ou `name`", where)
				}
			case TileClock:
			default:
				return fmt.Errorf("%s: type inconnu %q", where, t.Type)
			}
		}
	}
	return nil
}

// Load lit, complète et valide le YAML. Le mtime renvoyé sert de base au
// rechargement à chaud côté serveur.
func Load(path string) (*Config, time.Time, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("lecture de %s: %w", path, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("lecture de %s: %w", path, err)
	}
	var c Config
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, time.Time{}, fmt.Errorf("YAML invalide dans %s: %w", path, err)
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, time.Time{}, fmt.Errorf("config %s: %w", path, err)
	}
	return &c, st.ModTime(), nil
}

// ModTime renvoie le mtime courant du fichier, ou le zéro time s'il est
// illisible. Utilisé pour détecter un changement sans relire tout le fichier.
func ModTime(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}
