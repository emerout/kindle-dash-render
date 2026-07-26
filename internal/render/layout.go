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
	slotGap        = 6
	pairGap        = 8
	minColumnWidth = 46
	minSlotHeight  = 46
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

// drawColumns dessine les 2 colonnes du layout portrait.
//
// Repère important (cf. rotate() dans render.go, confirmé par TestRotate) : le
// canvas est composé ici en paysage puis pivoté de 90° pour obtenir l'image
// finale portrait. Cette rotation échange les axes et en inverse un :
//   - l'axe Height du canvas (yTop..yBottom, utilisé ici pour juxtaposer les
//     colonnes) devient l'axe LARGEUR de l'image finale, INVERSÉ : un y grand
//     ici finit près du bord GAUCHE final, un y petit près du bord droit.
//   - l'axe Width du canvas (x0..x1, utilisé ici pour empiler les tuiles dans
//     une colonne) devient l'axe HAUTEUR de l'image finale, dans le même sens.
//
// D'où le choix, contre-intuitif à la lecture, de positionner la colonne 0 (la
// première du YAML) sur la tranche de y la PLUS GRANDE (la plus proche de
// yBottom) : c'est ce qui la fait apparaître à gauche, comme on l'attend d'une
// colonne déclarée en premier.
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

	avail := yBottom - yTop - (len(cfg.Columns)-1)*columnGap
	yCursor := yBottom
	for _, c := range cfg.Columns {
		thickness := int(float64(avail) * c.Width / totalWeight)
		if thickness < minColumnWidth {
			thickness = minColumnWidth
		}
		yHi := yCursor
		yLo := yHi - thickness
		r.drawColumn(img, c, d, x0, x1, yLo, yHi)
		yCursor = yLo - columnGap
	}
}

// drawColumn empile les lignes d'une colonne le long de l'axe x0..x1 (qui
// deviendra l'axe vertical de l'image finale une fois pivoté). Chaque colonne
// répartit cet axe indépendamment des autres, pour toujours remplir la page
// quel que soit son propre nombre de lignes.
func (r *Renderer) drawColumn(img *image.Gray, c config.Column, d Data, x0, x1, yLo, yHi int) {
	if len(c.Rows) == 0 {
		return
	}

	avail := x1 - x0 - (len(c.Rows)-1)*slotGap
	slotH := avail / len(c.Rows)
	if slotH < minSlotHeight {
		slotH = minSlotHeight
	}

	thickness := yHi - yLo
	xCursor := x0
	for _, row := range c.Rows {
		box := image.Rect(xCursor, yLo, xCursor+slotH, yHi)
		if box.Max.X > x1 {
			break // débordement : on tronque plutôt que de dessiner hors page
		}
		switch len(row.Tiles) {
		case 1:
			r.drawTile(img, box, row.Tiles[0], d)
		case 2:
			half := (thickness - pairGap) / 2
			box1 := image.Rect(xCursor, yLo, xCursor+slotH, yLo+half)
			box2 := image.Rect(xCursor, yHi-half, xCursor+slotH, yHi)
			r.drawTile(img, box1, row.Tiles[0], d)
			r.drawTile(img, box2, row.Tiles[1], d)
		}
		xCursor += slotH + slotGap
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
