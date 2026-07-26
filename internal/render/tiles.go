package render

import (
	"fmt"
	"image"
	"strings"

	"golang.org/x/image/font"

	"github.com/emerout/kindle-dash-render/internal/config"
	"github.com/emerout/kindle-dash-render/internal/hass"
	"github.com/emerout/kindle-dash-render/internal/icons"
)

// iconRune est un raccourci local vers la table MDI.
func iconRune(name string) (rune, bool) { return icons.Rune(name) }

// clampSize borne une taille de police calculée à partir de la hauteur d'une
// tuile, pour rester lisible sans déborder.
func clampSize(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// fitFace réduit la taille de police jusqu'à ce que s tienne dans maxW, sans
// descendre sous min. Les tailles de ce paquet sont déduites de la hauteur de la
// tuile ; dans une tuile étroite (demi-largeur de colonne) elles déborderaient.
func (r *Renderer) fitFace(kind, s string, maxW int, size, min float64) font.Face {
	f := r.face(kind, size)
	for size > min && measure(f, s) > maxW {
		size--
		f = r.face(kind, size)
	}
	return f
}

// drawTile trace le cadre puis délègue au dessin propre au type de tuile.
// Appelé avec le mutex du Renderer déjà pris.
func (r *Renderer) drawTile(img *image.Gray, box image.Rectangle, t config.Tile, d Data) {
	strokeRect(img, box, grayBorder, 1)
	inner := box.Inset(tilePad)
	if inner.Dx() <= 0 || inner.Dy() <= 0 {
		return
	}
	switch t.Type {
	case config.TileState:
		r.drawStateTile(img, inner, t, d)
	case config.TileBinary:
		r.drawBinaryTile(img, inner, t, d)
	case config.TileSparkline:
		r.drawSparklineTile(img, inner, t, d)
	case config.TileWeather:
		r.drawWeatherTile(img, inner, t, d)
	case config.TileText:
		r.drawTextTile(img, inner, t)
	case config.TileClock:
		r.drawClockTile(img, inner, t, d)
	}
}

// tileHeader écrit le libellé en haut à gauche et l'icône en haut à droite,
// puis renvoie l'ordonnée sous cette ligne. Mutualisé par la plupart des types.
func (r *Renderer) tileHeader(img *image.Gray, inner image.Rectangle, name, icon string, iconShade uint8) int {
	nameFace := r.face("regular", 12)
	iconW := 0
	if gl, ok := iconRune(icon); ok {
		size := clampSize(float64(inner.Dy())*0.32, 14, 22)
		f := r.face("icon", size)
		s := string(gl)
		iconW = measure(f, s) + 4
		drawText(img, f, inner.Max.X-measure(f, s), inner.Min.Y+ascent(f), s, iconShade)
	}
	if name != "" {
		drawTextTop(img, nameFace, inner.Min.X, inner.Min.Y,
			truncate(nameFace, name, inner.Dx()-iconW), grayDark)
	}
	return inner.Min.Y + lineHeight(nameFace) + 2
}

// resolve rassemble les informations d'affichage d'une entité, en laissant la
// config surcharger ce que déclare Home Assistant.
func resolve(t config.Tile, d Data) (st hass.State, name, unit, icon string, ok bool) {
	st, ok = d.States.Get(t.Entity)
	name = t.Name
	if name == "" {
		if ok {
			name = st.FriendlyName()
		} else {
			name = t.Entity
		}
	}
	unit = t.Unit
	if unit == "" && ok {
		unit = st.Unit()
	}
	icon = t.Icon
	if icon == "" && ok {
		icon = st.Icon()
	}
	return
}

// centerBaseline renvoie la ligne de base centrant verticalement un texte dans
// la bande [top, bottom].
func centerBaseline(f font.Face, top, bottom int) int {
	return top + (bottom-top+ascent(f)-descent(f))/2
}

// drawStateTile : valeur numérique ou textuelle d'une entité, avec son unité.
func (r *Renderer) drawStateTile(img *image.Gray, inner image.Rectangle, t config.Tile, d Data) {
	st, name, unit, icon, ok := resolve(t, d)
	top := r.tileHeader(img, inner, name, icon, grayMid)

	value := "—"
	if ok && st.Available() {
		if f, isNum := st.Float(); isNum {
			value = formatFloat(f, t.Decimals)
		} else {
			value = st.State
		}
	} else {
		unit = ""
	}

	valFace := r.face("bold", clampSize(float64(inner.Dy())*0.40, 17, 34))
	unitFace := r.face("regular", clampSize(float64(inner.Dy())*0.20, 11, 16))
	baseline := centerBaseline(valFace, top, inner.Max.Y)

	value = truncate(valFace, value, inner.Dx())
	w := drawText(img, valFace, inner.Min.X, baseline, value, black)
	if unit != "" {
		drawText(img, unitFace, inner.Min.X+w+4, baseline, unit, grayDark)
	}
}

// binaryIcon choisit une icône reflétant l'état, en repli sur le domaine de
// l'entité quand celle-ci n'en déclare pas.
func binaryIcon(st hass.State, on bool) string {
	switch st.Domain() {
	case "light":
		if on {
			return "lightbulb-on"
		}
		return "lightbulb-outline"
	case "lock":
		if on {
			return "lock-open-variant"
		}
		return "lock"
	case "switch", "input_boolean":
		if on {
			return "toggle-switch"
		}
		return "toggle-switch-off-outline"
	case "cover":
		if on {
			return "window-open"
		}
		return "window-closed"
	case "person", "device_tracker":
		if on {
			return "home"
		}
		return "home-export-outline"
	default:
		if on {
			return "check-circle"
		}
		return "circle-outline"
	}
}

// drawBinaryTile : état on/off, l'icône et la graisse portent l'information.
func (r *Renderer) drawBinaryTile(img *image.Gray, inner image.Rectangle, t config.Tile, d Data) {
	st, name, _, _, ok := resolve(t, d)
	on := ok && st.IsOn()

	// L'icône déclarée par l'entité est fixe et ne distinguerait pas les deux
	// états : sauf surcharge explicite en config, on utilise la paire d'icônes
	// déduite du domaine.
	icon := t.Icon
	if icon == "" {
		icon = binaryIcon(st, on)
	}

	shade := grayMid
	if on {
		shade = black
	}
	top := r.tileHeader(img, inner, name, icon, shade)

	label := t.OffLabel
	if on {
		label = t.OnLabel
	}
	if !ok || !st.Available() {
		label = "—"
	}

	valFace := r.face("bold", clampSize(float64(inner.Dy())*0.32, 15, 26))
	baseline := centerBaseline(valFace, top, inner.Max.Y)
	drawText(img, valFace, inner.Min.X, baseline, truncate(valFace, label, inner.Dx()), black)
}

// drawSparklineTile : courbe de l'historique récent, avec valeur courante et
// bornes min/max.
func (r *Renderer) drawSparklineTile(img *image.Gray, inner image.Rectangle, t config.Tile, d Data) {
	st, name, unit, icon, ok := resolve(t, d)
	top := r.tileHeader(img, inner, name, icon, grayMid)

	var cur string
	if ok && st.Available() {
		cur = st.State
		if f, isNum := st.Float(); isNum {
			cur = formatFloat(f, t.Decimals)
		}
		if unit != "" {
			cur += " " + unit
		}
	}
	curFace := r.face("bold", clampSize(float64(inner.Dy())*0.40, 17, 34))

	// drawCur superpose la valeur courante en grand dans rect, avec un halo
	// blanc pour rester lisible par-dessus le tracé recouvert.
	drawCur := func(rect image.Rectangle) {
		if cur == "" || rect.Dy() < lineHeight(curFace) {
			return
		}
		baseline := centerBaseline(curFace, rect.Min.Y, rect.Max.Y)
		const haloPad = 2
		halo := image.Rect(rect.Min.X-haloPad, baseline-ascent(curFace)-haloPad, rect.Min.X+measure(curFace, cur)+haloPad, baseline+descent(curFace)+haloPad)
		fillRect(img, halo, white)
		drawText(img, curFace, rect.Min.X, baseline, cur, black)
	}

	pts := d.History[t.Entity]
	area := image.Rect(inner.Min.X, top, inner.Max.X, inner.Max.Y)
	if area.Dy() < 8 || len(pts) < 2 {
		drawCur(area)
		return
	}

	minV, maxV := pts[0].V, pts[0].V
	for _, p := range pts {
		if p.V < minV {
			minV = p.V
		}
		if p.V > maxV {
			maxV = p.V
		}
	}
	t0, t1 := pts[0].T, pts[len(pts)-1].T
	span := t1.Sub(t0).Seconds()
	if span <= 0 {
		drawCur(area)
		return
	}

	// Bornes en tout petit à gauche : deux repères suffisent à donner l'échelle.
	lblFace := r.face("regular", 9)
	drawText(img, lblFace, area.Min.X, area.Min.Y+ascent(lblFace), formatFloat(maxV, t.Decimals), grayMid)
	drawText(img, lblFace, area.Min.X, area.Max.Y, formatFloat(minV, t.Decimals), grayMid)

	plot := image.Rect(area.Min.X+measure(lblFace, formatFloat(maxV, t.Decimals))+4, area.Min.Y, area.Max.X, area.Max.Y)
	if plot.Dx() < 4 {
		drawCur(area)
		return
	}
	hLine(img, plot.Min.X, plot.Max.X, plot.Max.Y, grayLight)

	rng := maxV - minV
	yFor := func(v float64) int {
		if rng <= 0 {
			return plot.Min.Y + plot.Dy()/2
		}
		return plot.Max.Y - int((v-minV)/rng*float64(plot.Dy()-1))
	}
	xFor := func(p hass.Point) int {
		return plot.Min.X + int(p.T.Sub(t0).Seconds()/span*float64(plot.Dx()-1))
	}

	px, py := xFor(pts[0]), yFor(pts[0].V)
	for _, p := range pts[1:] {
		x, y := xFor(p), yFor(p.V)
		thickLine(img, px, py, x, y, black, 2)
		px, py = x, y
	}

	drawCur(plot)
}

// weatherIcon traduit une condition Home Assistant en icône MDI.
func weatherIcon(cond string) string {
	switch strings.ToLower(cond) {
	case "sunny", "clear":
		return "weather-sunny"
	case "clear-night":
		return "weather-night"
	case "partlycloudy":
		return "weather-partly-cloudy"
	case "cloudy":
		return "weather-cloudy"
	case "rainy":
		return "weather-rainy"
	case "pouring":
		return "weather-pouring"
	case "lightning", "lightning-rainy":
		return "weather-lightning"
	case "snowy":
		return "weather-snowy"
	case "snowy-rainy":
		return "weather-snowy-rainy"
	case "fog":
		return "weather-fog"
	case "windy", "windy-variant":
		return "weather-windy"
	case "hail":
		return "weather-hail"
	case "exceptional":
		return "alert-circle-outline"
	default:
		return "weather-cloudy"
	}
}

// drawWeatherTile : condition et température courantes à gauche, prévisions en
// colonnes à droite.
func (r *Renderer) drawWeatherTile(img *image.Gray, inner image.Rectangle, t config.Tile, d Data) {
	st, name, _, _, ok := resolve(t, d)
	top := r.tileHeader(img, inner, name, "", grayMid)

	cond := ""
	if ok {
		cond = st.State
	}

	// Bloc courant : icône + température.
	iconFace := r.face("icon", clampSize(float64(inner.Dy())*0.42, 20, 40))
	x := inner.Min.X
	if gl, okIcon := iconRune(weatherIcon(cond)); okIcon {
		s := string(gl)
		drawText(img, iconFace, x, top+ascent(iconFace), s, black)
		x += measure(iconFace, s) + 6
	}
	tempFace := r.face("bold", clampSize(float64(inner.Dy())*0.34, 16, 30))
	if temp, okTemp := st.AttrFloat("temperature"); okTemp {
		s := fmt.Sprintf("%.0f°", temp)
		drawText(img, tempFace, x, top+ascent(iconFace), s, black)
		x += measure(tempFace, s)
	}

	// Prévisions : une colonne par échéance, sur la moitié droite.
	fc := d.Forecasts[t.Entity]
	if len(fc) == 0 {
		return
	}
	n := t.Forecast
	if n > len(fc) {
		n = len(fc)
	}
	if n <= 0 {
		return
	}
	colW := inner.Dx() / 2 / n
	if colW < 24 {
		return
	}
	baseX := inner.Max.X - n*colW
	// Dans une tuile étroite, le bloc courant (icône + température) mange déjà
	// la place des prévisions : mieux vaut ne pas les dessiner que les empiler
	// par-dessus.
	if baseX < x+6 {
		return
	}
	dayFace := r.face("regular", 10)
	fcIconFace := r.face("icon", clampSize(float64(inner.Dy())*0.22, 12, 18))
	fcTempFace := r.face("bold", 11)

	for i := 0; i < n; i++ {
		e := fc[i]
		cx := baseX + i*colW + colW/2
		y := top
		drawTextCenter(img, dayFace, cx, y+ascent(dayFace), frDayAbbr[int(e.DateTime.Weekday())], grayDark)
		y += lineHeight(dayFace) + 1
		if gl, okIcon := iconRune(weatherIcon(e.Condition)); okIcon {
			drawTextCenter(img, fcIconFace, cx, y+ascent(fcIconFace), string(gl), black)
		}
		y += lineHeight(fcIconFace)
		label := fmt.Sprintf("%.0f°", e.Temperature)
		if e.TempLow != nil {
			label = fmt.Sprintf("%.0f/%.0f°", *e.TempLow, e.Temperature)
		}
		drawTextCenter(img, fcTempFace, cx, y+ascent(fcTempFace), label, black)
	}
}

// drawTextTile : libellé statique, utile pour un titre ou une note.
func (r *Renderer) drawTextTile(img *image.Gray, inner image.Rectangle, t config.Tile) {
	s := t.Text
	if s == "" {
		s = t.Name
	}
	f := r.fitFace("bold", s, inner.Dx(), clampSize(float64(inner.Dy())*0.34, 13, 26), 11)
	cx := (inner.Min.X + inner.Max.X) / 2
	cy := (inner.Min.Y+inner.Max.Y)/2 + ascent(f)/2
	drawTextCenter(img, f, cx, cy, truncate(f, s, inner.Dx()), black)
}

// drawClockTile : heure courante en grand.
func (r *Renderer) drawClockTile(img *image.Gray, inner image.Rectangle, t config.Tile, d Data) {
	s := d.Now.Format(t.Format)
	f := r.fitFace("bold", s, inner.Dx(), clampSize(float64(inner.Dy())*0.55, 18, 48), 12)
	cx := (inner.Min.X + inner.Max.X) / 2
	cy := (inner.Min.Y+inner.Max.Y)/2 + ascent(f)/2
	drawTextCenter(img, f, cx, cy, s, black)
}
