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
	// 90 transforme 800x600 -> 600x800. Pointeur pour distinguer « non
	// renseigné » (=> 90, le défaut historique) de « 0 » explicite, qui est une
	// valeur utile : un canvas déjà portrait (600x800) ne doit pas être tourné.
	Rotate *int `yaml:"rotate"`
	Margin int  `yaml:"margin"`
	// Nombre de niveaux de gris conservés. La dalle e-ink du Kindle est en
	// 4 bits : quantifier à 16 évite le tramage parasite au rendu.
	GrayLevels int `yaml:"gray_levels"`
}

// RotateDeg renvoie la rotation à appliquer, 90 par défaut si `rotate` est
// absent du YAML.
func (s Screen) RotateDeg() int {
	if s.Rotate == nil {
		return 90
	}
	return *s.Rotate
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
	// Clock : lignes secondaires sous l'heure. Il n'y a plus de bandeau
	// supérieur, c'est cette tuile qui porte la date et la batterie du Kindle
	// (alimentée par ?battery=NN).
	ShowDate    bool `yaml:"show_date"`
	ShowBattery bool `yaml:"show_battery"`
	// Binary : libellés personnalisés pour les deux états.
	OnLabel  string `yaml:"on_label"`
	OffLabel string `yaml:"off_label"`
}

// Row est un emplacement empilé dans une colonne : soit une grande tuile en
// pleine largeur (1 tuile), soit deux petites tuiles côte à côte à demi-largeur
// (2 tuiles).
type Row struct {
	Tiles []Tile `yaml:"tiles"`
}

// Column est une colonne verticale du layout portrait. Width est un poids
// relatif (comme un flex-grow) : les largeurs des colonnes se répartissent au
// prorata de ce poids, sans calcul de pixels.
type Column struct {
	Width float64 `yaml:"width"`
	Rows  []Row   `yaml:"rows"`
}

// Config est le dashboard complet. Il n'y a pas de bandeau supérieur : toute la
// surface utile est occupée par les colonnes de tuiles.
type Config struct {
	Screen  Screen   `yaml:"screen"`
	Columns []Column `yaml:"columns"`
}

// Entities liste les entités référencées par la config, sans doublon. Sert à
// ne demander à Home Assistant que l'historique réellement affiché.
func (c *Config) Entities() []string {
	seen := make(map[string]bool)
	var out []string
	for _, col := range c.Columns {
		for _, r := range col.Rows {
			for _, t := range r.Tiles {
				if t.Entity != "" && !seen[t.Entity] {
					seen[t.Entity] = true
					out = append(out, t.Entity)
				}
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
	if c.Screen.Margin == 0 {
		c.Screen.Margin = 12
	}
	if c.Screen.GrayLevels == 0 {
		c.Screen.GrayLevels = 16
	}
	for i := range c.Columns {
		col := &c.Columns[i]
		if col.Width <= 0 {
			col.Width = 1
		}
		for j := range col.Rows {
			for k := range col.Rows[j].Tiles {
				t := &col.Rows[j].Tiles[k]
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
}

// Validate rejette les configurations qui ne pourraient pas être rendues.
func (c *Config) Validate() error {
	if c.Screen.Width < 100 || c.Screen.Height < 100 {
		return fmt.Errorf("screen: dimensions trop petites (%dx%d)", c.Screen.Width, c.Screen.Height)
	}
	switch c.Screen.RotateDeg() {
	case 0, 90, 180, 270:
	default:
		return fmt.Errorf("screen.rotate: %d non supporté (0, 90, 180 ou 270)", c.Screen.RotateDeg())
	}
	if c.Screen.GrayLevels < 2 || c.Screen.GrayLevels > 256 {
		return fmt.Errorf("screen.gray_levels: %d hors bornes (2..256)", c.Screen.GrayLevels)
	}
	if len(c.Columns) != 2 {
		return fmt.Errorf("columns: le layout portrait exige exactement 2 colonnes (%d fournies)", len(c.Columns))
	}
	for i, col := range c.Columns {
		if len(col.Rows) == 0 {
			return fmt.Errorf("columns[%d]: aucune ligne définie", i)
		}
		for j, row := range col.Rows {
			where := fmt.Sprintf("columns[%d].rows[%d]", i, j)
			if len(row.Tiles) != 1 && len(row.Tiles) != 2 {
				return fmt.Errorf("%s: 1 tuile (grande) ou 2 tuiles (côte à côte) attendues, %d fournies", where, len(row.Tiles))
			}
			for k, t := range row.Tiles {
				tileWhere := fmt.Sprintf("%s.tiles[%d]", where, k)
				switch t.Type {
				case TileState, TileBinary, TileWeather, TileSparkline:
					if t.Entity == "" {
						return fmt.Errorf("%s: type %q exige `entity`", tileWhere, t.Type)
					}
				case TileText:
					if t.Text == "" && t.Name == "" {
						return fmt.Errorf("%s: type text exige `text` ou `name`", tileWhere)
					}
				case TileClock:
				default:
					return fmt.Errorf("%s: type inconnu %q", tileWhere, t.Type)
				}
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
