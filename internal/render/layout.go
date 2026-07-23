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
	sectionTitleH  = 22
	sectionGap     = 10
	rowGap         = 6
	colGap         = 8
	minTileHeight  = 46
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

	r.drawSections(img, cfg, d, x0, x1, y, cfg.Screen.Height-m)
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

// sectionLayout précalcule le nombre de lignes de chaque section.
type sectionLayout struct {
	rows   int
	titleH int
}

// drawSections répartit la hauteur disponible entre toutes les lignes de
// tuiles, de sorte que le dashboard remplisse la page quel que soit le nombre
// de sections.
func (r *Renderer) drawSections(img *image.Gray, cfg *config.Config, d Data, x0, x1, yTop, yBottom int) {
	if len(cfg.Sections) == 0 {
		return
	}

	layouts := make([]sectionLayout, len(cfg.Sections))
	totalRows, fixed := 0, 0
	for i, s := range cfg.Sections {
		rows := (len(s.Tiles) + s.Columns - 1) / s.Columns
		l := sectionLayout{rows: rows}
		if s.Title != "" {
			l.titleH = sectionTitleH
		}
		layouts[i] = l
		totalRows += rows
		fixed += l.titleH + (rows-1)*rowGap
	}
	fixed += (len(cfg.Sections) - 1) * sectionGap

	avail := yBottom - yTop
	tileH := minTileHeight
	if totalRows > 0 {
		if h := (avail - fixed) / totalRows; h > tileH {
			tileH = h
		}
	}

	y := yTop
	for i, s := range cfg.Sections {
		l := layouts[i]
		if s.Title != "" {
			f := r.face("bold", 16)
			drawTextTop(img, f, x0, y, s.Title, black)
			// Filet sous le titre, sur la largeur du texte : discret mais
			// suffisant pour structurer la page sur e-ink.
			hLine(img, x0, x0+measure(f, s.Title), y+sectionTitleH-4, grayBorder)
			y += l.titleH
		}

		totalW := x1 - x0
		tileW := (totalW - (s.Columns-1)*colGap) / s.Columns
		for idx, t := range s.Tiles {
			col := idx % s.Columns
			row := idx / s.Columns
			bx := x0 + col*(tileW+colGap)
			by := y + row*(tileH+rowGap)
			box := image.Rect(bx, by, bx+tileW, by+tileH)
			if box.Max.Y > yBottom {
				break // débordement : on tronque plutôt que de dessiner hors page
			}
			r.drawTile(img, box, t, d)
		}
		y += l.rows*tileH + (l.rows-1)*rowGap + sectionGap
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
