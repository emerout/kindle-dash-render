package render

import (
	"fmt"
	"image"
	"time"

	"github.com/emerout/kindle-dash-render/internal/config"
)

// Constantes de mise en page, en pixels sur le canvas paysage.
const (
	headerHeight   = 60
	columnGap      = 10
	rowGap         = 6
	pairGap        = 8
	minColumnWidth = 46
	minRowHeight   = 46
	tilePad        = 8
	separatorAfter = 8
)

// Jours et mois en français : le paquet time de Go ne localise pas, et une
// table de 19 entrées est plus simple qu'une dépendance i18n.
var (
	frDays = [...]string{"dimanche", "lundi", "mardi", "mercredi", "jeudi", "vendredi", "samedi"}
	frMons = [...]string{"janvier", "février", "mars", "avril", "mai", "juin",
		"juillet", "août", "septembre", "octobre", "novembre", "décembre"}
	frDayAbbr = [...]string{"dim", "lun", "mar", "mer", "jeu", "ven", "sam"}
)

func frDate(t time.Time) string {
	return fmt.Sprintf("%s %d %s", frDays[int(t.Weekday())], t.Day(), frMons[int(t.Month())-1])
}

// Canvas dessine le dashboard complet sur un canvas paysage non tourné.
// L'orientation finale est appliquée par Finalize.
func (r *Renderer) Canvas(cfg *config.Config, d Data) *image.Gray {
	r.mu.Lock()
	defer r.mu.Unlock()

	if d.Loc == nil {
		d.Loc = time.Local
	}
	if d.Now.IsZero() {
		d.Now = time.Now()
	}
	d.Now = d.Now.In(d.Loc)

	img := image.NewGray(image.Rect(0, 0, cfg.Screen.Width, cfg.Screen.Height))
	fillRect(img, img.Bounds(), white)

	m := cfg.Screen.Margin
	x0, x1 := m, cfg.Screen.Width-m
	y := r.drawHeader(img, cfg, d, x0, x1, m)

	r.drawColumns(img, cfg, d, x0, x1, y, cfg.Screen.Height-m)
	return img
}

// drawHeader dessine le bandeau supérieur et renvoie l'ordonnée libre en
// dessous du séparateur.
func (r *Renderer) drawHeader(img *image.Gray, cfg *config.Config, d Data, x0, x1, y0 int) int {
	titleFace := r.face("bold", 25)
	timeFace := r.face("bold", 34)
	dateFace := r.face("regular", 14)
	metaFace := r.face("regular", 12)

	// Titre à gauche, heure à droite : les deux sur la même ligne de base
	// optique pour équilibrer le bandeau.
	drawText(img, titleFace, x0, y0+28, cfg.Header.Title, black)

	if cfg.Header.ShowTime {
		drawTextRight(img, timeFace, x1, y0+32, d.Now.Format("15:04"), black)
	}
	if cfg.Header.ShowDate {
		drawTextRight(img, dateFace, x1, y0+52, frDate(d.Now), grayDark)
	}
	if cfg.Header.ShowBattery && d.Battery != "" {
		drawText(img, metaFace, x0, y0+50, "Batterie "+d.Battery+"%", grayDark)
	}

	sep := y0 + headerHeight
	hLine(img, x0, x1, sep, grayMid)
	return sep + separatorAfter
}

// drawColumns juxtaposte les colonnes horizontalement sur x0..x1, au prorata de
// leur poids. La colonne déclarée en premier dans le YAML est la plus à gauche.
//
// Le repère est celui du canvas, qui est aussi celui de lecture : x va de la
// gauche vers la droite, y du haut vers le bas — comme le montre drawHeader, qui
// écrit le titre en x0 et l'heure alignée à droite sur x1. La rotation finale de
// Finalize n'entre pas en jeu ici : elle ne sert qu'à faire correspondre les
// pixels à l'orientation de la dalle, et s'annule soit parce que le canvas est
// déjà portrait (rotate 0), soit parce que l'appareil est posé sur le côté.
func (r *Renderer) drawColumns(img *image.Gray, cfg *config.Config, d Data, x0, x1, yTop, yBottom int) {
	if len(cfg.Columns) == 0 {
		return
	}

	totalWeight := 0.0
	for _, c := range cfg.Columns {
		totalWeight += c.Width
	}
	if totalWeight <= 0 {
		totalWeight = float64(len(cfg.Columns))
	}

	avail := x1 - x0 - (len(cfg.Columns)-1)*columnGap
	x := x0
	for i, c := range cfg.Columns {
		w := int(float64(avail) * c.Width / totalWeight)
		if i == len(cfg.Columns)-1 {
			// La dernière colonne absorbe le reste de la division entière, pour
			// que le bord droit tombe pile sur x1.
			w = x1 - x
		}
		if w < minColumnWidth {
			w = minColumnWidth
		}
		r.drawColumn(img, c, d, x, x+w, yTop, yBottom)
		x += w + columnGap
	}
}

// drawColumn empile les lignes d'une colonne de haut en bas. Chaque colonne
// répartit la hauteur disponible entre ses propres lignes, indépendamment de
// l'autre colonne : ajouter une tuile ne demande jamais de calculer des pixels.
//
// Une ligne à 1 tuile occupe toute la largeur de la colonne ; une ligne à
// 2 tuiles les place côte à côte, à demi-largeur chacune.
func (r *Renderer) drawColumn(img *image.Gray, c config.Column, d Data, x0, x1, yTop, yBottom int) {
	if len(c.Rows) == 0 {
		return
	}

	avail := yBottom - yTop - (len(c.Rows)-1)*rowGap
	rowH := avail / len(c.Rows)
	if rowH < minRowHeight {
		rowH = minRowHeight
	}

	y := yTop
	for _, row := range c.Rows {
		if y+rowH > yBottom {
			break // débordement : on tronque plutôt que de dessiner hors page
		}
		switch len(row.Tiles) {
		case 1:
			r.drawTile(img, image.Rect(x0, y, x1, y+rowH), row.Tiles[0], d)
		case 2:
			half := (x1 - x0 - pairGap) / 2
			r.drawTile(img, image.Rect(x0, y, x0+half, y+rowH), row.Tiles[0], d)
			r.drawTile(img, image.Rect(x1-half, y, x1, y+rowH), row.Tiles[1], d)
		}
		y += rowH + rowGap
	}
}

// ErrorCanvas produit une carte d'erreur horodatée. Utilisée quand Home
// Assistant est injoignable et qu'aucun rendu antérieur n'est disponible :
// mieux vaut un écran explicite qu'un plantage.
func (r *Renderer) ErrorCanvas(cfg *config.Config, cause error, now time.Time, loc *time.Location) *image.Gray {
	r.mu.Lock()
	defer r.mu.Unlock()

	if loc == nil {
		loc = time.Local
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.In(loc)

	img := image.NewGray(image.Rect(0, 0, cfg.Screen.Width, cfg.Screen.Height))
	fillRect(img, img.Bounds(), white)

	m := cfg.Screen.Margin
	box := image.Rect(m, m, cfg.Screen.Width-m, cfg.Screen.Height-m)
	strokeRect(img, box, grayMid, 2)

	cx := (box.Min.X + box.Max.X) / 2
	y := box.Min.Y + box.Dy()/3

	if gl, ok := iconRune("alert-circle-outline"); ok {
		f := r.face("icon", 64)
		drawTextCenter(img, f, cx, y, string(gl), black)
	}
	y += 60
	drawTextCenter(img, r.face("bold", 26), cx, y, "Home Assistant injoignable", black)
	y += 34

	msg := "—"
	if cause != nil {
		msg = cause.Error()
	}
	f := r.face("regular", 14)
	drawTextCenter(img, f, cx, y, truncate(f, msg, box.Dx()-40), grayDark)
	y += 30
	drawTextCenter(img, r.face("regular", 15), cx, y, "Dernière tentative "+now.Format("02/01 15:04"), grayDark)

	return img
}

// StaleBadge superpose un bandeau « données périmées » sur un canvas déjà
// rendu. Il est dessiné avant rotation, donc dans le repère du dashboard.
func (r *Renderer) StaleBadge(img *image.Gray, since time.Time, loc *time.Location) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if loc == nil {
		loc = time.Local
	}
	label := "Données du " + since.In(loc).Format("02/01 15:04") + " — HA injoignable"

	f := r.face("bold", 13)
	w := measure(f, label) + 20
	h := lineHeight(f) + 8
	b := img.Bounds()
	// Coin bas-droit : la zone la moins susceptible de masquer une tuile utile.
	box := image.Rect(b.Max.X-w-4, b.Max.Y-h-4, b.Max.X-4, b.Max.Y-4)

	fillRect(img, box, black)
	drawTextCenter(img, f, (box.Min.X+box.Max.X)/2, box.Min.Y+4+ascent(f), label, white)
}
