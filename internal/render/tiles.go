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
	f, _ := r.fitSize(kind, s, maxW, size, min)
	return f
}

// drawTile trace le cadre puis délègue au dessin propre au type de tuile.
// Appelé avec le mutex du Renderer déjà pris.
func (r *Renderer) drawTile(img *image.Gray, box image.Rectangle, t config.Tile, d Data) {
	strokeRoundRect(img, box, grayBorder, 1, tileRadius)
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

	// drawCur superpose la valeur courante en grand dans rect. La portion de
	// courbe recouverte n'est pas effacée mais éclaircie : le tracé continue de
	// se lire en gris derrière la valeur, qui reste en noir au premier plan.
	drawCur := func(rect image.Rectangle) {
		if cur == "" || rect.Dy() < lineHeight(curFace) {
			return
		}
		baseline := centerBaseline(curFace, rect.Min.Y, rect.Max.Y)
		const haloPad = 2
		halo := image.Rect(rect.Min.X-haloPad, baseline-ascent(curFace)-haloPad, rect.Min.X+measure(curFace, cur)+haloPad, baseline+descent(curFace)+haloPad)
		lightenRect(img, halo, grayMid)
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

	// Ni graduation ni ligne de base : la valeur courante donne l'ordre de
	// grandeur, la courbe seule donne la tendance. Le tracé occupe donc toute la
	// boîte disponible.
	plot := area
	if plot.Dx() < 4 {
		drawCur(area)
		return
	}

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
// colonnes à droite. Contrairement aux autres tuiles, les tailles ne se
// déduisent pas de la seule hauteur : le bloc courant et chaque échéance sont
// des piles verticales (icône au-dessus du texte) tenant chacune dans une
// colonne, donc la largeur disponible est une contrainte aussi forte que la
// hauteur et les deux doivent être exploitées.
func (r *Renderer) drawWeatherTile(img *image.Gray, inner image.Rectangle, t config.Tile, d Data) {
	st, name, _, _, ok := resolve(t, d)
	top := r.tileHeader(img, inner, name, "", grayMid)
	band := image.Rect(inner.Min.X, top, inner.Max.X, inner.Max.Y)
	if band.Dy() <= 0 || band.Dx() <= 0 {
		return
	}
	h := float64(band.Dy())

	cond := ""
	if ok {
		cond = st.State
	}
	// Entité absente ou sans température : la tuile reste dessinée avec un tiret,
	// comme les autres types.
	cur := "—"
	if temp, okTemp := st.AttrFloat("temperature"); okTemp {
		cur = fmt.Sprintf("%.0f°", temp)
	}

	fc := d.Forecasts[t.Entity]
	n := min(t.Forecast, len(fc))
	if n < 0 {
		n = 0
	}
	labels, days, widestTemp, widestDay, widestIcon := r.forecastLabels(fc[:max(n, 0)])

	// Découpage horizontal. Le bloc courant pèse deux colonnes : il reste
	// dominant sans laisser de bande vide quel que soit le nombre d'échéances.
	// Une colonne trop étroite pour porter sa température à une taille lisible
	// n'est pas dessinée : on retire les échéances une à une plutôt que de les
	// abandonner toutes, ce qui garde un jour ou deux dans une tuile étroite.
	minColW := measure(r.face("bold", fcMinSize), widestTemp) + 6
	curW, colW := band.Dx(), 0
	for n > 0 {
		colW = band.Dx() / (n + 2)
		if colW >= minColW {
			curW = band.Dx() - n*colW
			break
		}
		n--
		colW = 0
	}

	// Bloc courant : icône puis température, empilées et centrées dans curW. Les
	// tailles partent de la hauteur puis sont ramenées à la largeur par fitSize,
	// qui mesure le glyphe réel plutôt qu'une largeur supposée.
	curIcon := iconString(weatherIcon(cond))
	curIconFace, curIconSize := r.fitSize("icon", curIcon, curW-max(6, curW/10), h*0.42, 14)
	curTempFace, curTempSize := r.fitSize("bold", cur, curW-max(6, curW/10), h*0.30, 12)
	drawStack(img, image.Rect(band.Min.X, band.Min.Y, band.Min.X+curW, band.Max.Y),
		[]stackLine{
			{face: curIconFace, s: curIcon, shade: black},
			{face: curTempFace, s: cur, shade: black},
		})
	if n == 0 {
		return
	}

	// Prévisions : une colonne par échéance. Une seule taille par ligne, calée
	// sur l'élément le plus large — des colonnes de tailles différentes se
	// verraient. Ces tailles sont bornées par celles du bloc courant pour que la
	// hiérarchie tienne à toute dimension de tuile : deux jeux de bornes
	// indépendants se rejoignent dans une tuile courte, et les jours suivants
	// s'affichent alors aussi gros que le jour courant.
	//
	// La gouttière est proportionnelle, sans quoi deux abréviations de jour se
	// touchent dès que les polices grandissent.
	gut := max(6, colW/6)
	fcTempFace, fcTempSize := r.fitSize("bold", widestTemp, colW-gut, min(h*0.20, curTempSize*0.62), fcMinSize)
	fcIconFace, _ := r.fitSize("icon", widestIcon, colW-gut, min(h*0.30, curIconSize*0.62), 9)
	// Le jour n'est qu'une étiquette : il reste sous la température de sa colonne.
	dayFace, _ := r.fitSize("regular", widestDay, colW-gut, min(h*0.14, fcTempSize*0.85), 8)

	baseX := band.Max.X - n*colW
	for i := 0; i < n; i++ {
		e := fc[i]
		col := image.Rect(baseX+i*colW, band.Min.Y, baseX+(i+1)*colW, band.Max.Y)
		drawStack(img, col, []stackLine{
			{face: dayFace, s: days[i], shade: grayDark},
			{face: fcIconFace, s: iconString(weatherIcon(e.Condition)), shade: black},
			{face: fcTempFace, s: labels[i], shade: black},
		})
	}
}

// fcMinSize est la taille en dessous de laquelle une température de prévision
// n'est plus lisible sur la dalle. Elle sert deux fois : de plancher au
// dimensionnement, et de critère pour décider combien d'échéances tiennent dans
// la largeur disponible.
const fcMinSize = 10

// forecastLabels prépare les textes d'une ligne de prévisions et, pour chaque
// ligne de la pile, l'élément le plus large — c'est lui qui fixe la taille
// commune à toutes les colonnes.
func (r *Renderer) forecastLabels(fc []hass.ForecastEntry) (labels, days []string, widestTemp, widestDay, widestIcon string) {
	labels = make([]string, len(fc))
	days = make([]string, len(fc))
	ref := r.face("icon", 20)
	refTxt := r.face("bold", 20)
	for i, e := range fc {
		labels[i] = fmt.Sprintf("%.0f°", e.Temperature)
		if e.TempLow != nil {
			labels[i] = fmt.Sprintf("%.0f/%.0f°", *e.TempLow, e.Temperature)
		}
		days[i] = frDayAbbr[int(e.DateTime.Weekday())]
		if measure(refTxt, labels[i]) > measure(refTxt, widestTemp) {
			widestTemp = labels[i]
		}
		if measure(refTxt, days[i]) > measure(refTxt, widestDay) {
			widestDay = days[i]
		}
		if s := iconString(weatherIcon(e.Condition)); measure(ref, s) > measure(ref, widestIcon) {
			widestIcon = s
		}
	}
	return
}

// stackLine est une ligne d'une pile verticale centrée (cf. drawStack).
type stackLine struct {
	face  font.Face
	s     string
	shade uint8
}

// drawStack empile des lignes centrées dans box, le tout centré verticalement.
// Les lignes vides sont ignorées, ce qui évite de réserver la place d'une
// température ou d'une icône absente.
func drawStack(img *image.Gray, box image.Rectangle, lines []stackLine) {
	total := 0
	for _, l := range lines {
		if l.s != "" {
			total += lineHeight(l.face)
		}
	}
	y := box.Min.Y + (box.Dy()-total)/2
	if y < box.Min.Y {
		y = box.Min.Y
	}
	cx := (box.Min.X + box.Max.X) / 2
	for _, l := range lines {
		if l.s == "" {
			continue
		}
		drawTextCenter(img, l.face, cx, y+ascent(l.face), l.s, l.shade)
		y += lineHeight(l.face)
	}
}

// iconString rend le glyphe MDI d'une icône, ou "" si elle est inconnue.
func iconString(name string) string {
	if gl, ok := iconRune(name); ok {
		return string(gl)
	}
	return ""
}

// fitSize est fitFace qui rend aussi la taille retenue, pour en déduire d'autres
// tailles (la tuile météo cale ses prévisions sur le bloc courant réellement
// dessiné, et non sur la hauteur brute de la tuile).
func (r *Renderer) fitSize(kind, s string, maxW int, size, minSize float64) (font.Face, float64) {
	if size < minSize {
		size = minSize
	}
	f := r.face(kind, size)
	for size > minSize && measure(f, s) > maxW {
		size--
		f = r.face(kind, size)
	}
	return f, size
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

// drawClockTile : heure courante en grand, suivie au besoin de la date et du
// niveau de batterie du Kindle. Il n'y a plus de bandeau supérieur : c'est
// cette tuile qui porte ces trois informations.
func (r *Renderer) drawClockTile(img *image.Gray, inner image.Rectangle, t config.Tile, d Data) {
	date, battery := "", ""
	if t.ShowDate {
		date = frDate(d.Now)
	}
	if t.ShowBattery && d.Battery != "" {
		battery = "Batterie " + d.Battery + " %"
	}

	// Chaque ligne secondaire prend sa part de la hauteur : l'heure reste
	// dominante sans pousser le bloc hors de la tuile.
	share := 0.55
	if date != "" {
		share -= 0.13
	}
	if battery != "" {
		share -= 0.11
	}

	h := float64(inner.Dy())
	timeStr := d.Now.Format(t.Format)
	timeFace := r.fitFace("bold", timeStr, inner.Dx(), clampSize(h*share, 18, 48), 12)
	subFace := r.face("regular", clampSize(h*0.13, 10, 15))

	total := lineHeight(timeFace)
	for _, s := range []string{date, battery} {
		if s != "" {
			total += lineHeight(subFace) + 2
		}
	}

	cx := (inner.Min.X + inner.Max.X) / 2
	y := inner.Min.Y + (inner.Dy()-total)/2
	if y < inner.Min.Y {
		y = inner.Min.Y
	}

	drawTextCenter(img, timeFace, cx, y+ascent(timeFace), timeStr, black)
	y += lineHeight(timeFace)
	for _, s := range []string{date, battery} {
		if s == "" {
			continue
		}
		y += 2
		drawTextCenter(img, subFace, cx, y+ascent(subFace), truncate(subFace, s, inner.Dx()), grayDark)
		y += lineHeight(subFace)
	}
}
