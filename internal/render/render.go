// Package render dessine le dashboard en niveaux de gris.
//
// Choix structurant : le canvas est un *image.Gray dès la première ligne. Ce
// type n'a pas de canal alpha, et png.Encode le sérialise en colorType 0
// (grayscale 8 bits, non entrelacé) — exactement ce qu'attend `eips` sur le
// Kindle. Il n'y a donc jamais de conversion RGBA -> gris ni d'alpha à retirer.
package render

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/emerout/kindle-dash-render/assets"
	"github.com/emerout/kindle-dash-render/internal/config"
	"github.com/emerout/kindle-dash-render/internal/hass"
)

// Niveaux de gris utilisés. Sur e-ink le contraste franc prime : le texte est
// noir pur, les séparateurs restent lisibles sans attirer l'œil.
const (
	white      uint8 = 255
	black      uint8 = 0
	grayDark   uint8 = 24
	grayMid    uint8 = 128
	grayBorder uint8 = 170
)

// Data agrège tout ce que le rendu peut afficher. Le moteur ne fait aucun appel
// réseau : il reçoit un instantané déjà collecté.
type Data struct {
	States    hass.States
	History   map[string][]hass.Point
	Forecasts map[string][]hass.ForecastEntry
	// Battery est le pourcentage transmis par le Kindle (?battery=NN), vide si
	// non fourni.
	Battery string
	Now     time.Time
	Loc     *time.Location
}

type faceKey struct {
	kind string
	size float64
}

// Renderer conserve les polices parsées et un cache de faces. Les font.Face de
// x/image ne sont pas sûres en concurrence : le mutex protège aussi bien le
// cache que leur utilisation.
type Renderer struct {
	mu      sync.Mutex
	regular *opentype.Font
	bold    *opentype.Font
	icons   *opentype.Font
	faces   map[faceKey]font.Face
}

// New parse les trois polices embarquées.
func New() (*Renderer, error) {
	reg, err := opentype.Parse(assets.DejaVuSans)
	if err != nil {
		return nil, fmt.Errorf("police DejaVuSans: %w", err)
	}
	bold, err := opentype.Parse(assets.DejaVuSansBold)
	if err != nil {
		return nil, fmt.Errorf("police DejaVuSans-Bold: %w", err)
	}
	ico, err := opentype.Parse(assets.MaterialIcons)
	if err != nil {
		return nil, fmt.Errorf("police MaterialDesignIcons: %w", err)
	}
	return &Renderer{
		regular: reg,
		bold:    bold,
		icons:   ico,
		faces:   make(map[faceKey]font.Face),
	}, nil
}

// face renvoie (et mémorise) une face à la taille demandée. DPI 72 => la taille
// en points correspond à la hauteur d'em en pixels, ce qui rend le
// dimensionnement du layout directement intuitif.
func (r *Renderer) face(kind string, size float64) font.Face {
	k := faceKey{kind, size}
	if f, ok := r.faces[k]; ok {
		return f
	}
	var src *opentype.Font
	switch kind {
	case "bold":
		src = r.bold
	case "icon":
		src = r.icons
	default:
		src = r.regular
	}
	f, err := opentype.NewFace(src, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		// Taille invalide : on retombe sur une face déjà connue plutôt que
		// de faire échouer tout le rendu.
		if fb, ok := r.faces[faceKey{"regular", 14}]; ok {
			return fb
		}
		f, _ = opentype.NewFace(r.regular, &opentype.FaceOptions{Size: 14, DPI: 72, Hinting: font.HintingFull})
	}
	r.faces[k] = f
	return f
}

// --- primitives de dessin -------------------------------------------------

// fillRect remplit un rectangle d'un gris uni.
func fillRect(img *image.Gray, rect image.Rectangle, g uint8) {
	rect = rect.Intersect(img.Bounds())
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		row := img.Pix[y*img.Stride+rect.Min.X : y*img.Stride+rect.Max.X]
		for i := range row {
			row[i] = g
		}
	}
}

// strokeRect trace le contour d'un rectangle, épaisseur w vers l'intérieur.
func strokeRect(img *image.Gray, rect image.Rectangle, g uint8, w int) {
	if w <= 0 {
		return
	}
	fillRect(img, image.Rect(rect.Min.X, rect.Min.Y, rect.Max.X, rect.Min.Y+w), g)
	fillRect(img, image.Rect(rect.Min.X, rect.Max.Y-w, rect.Max.X, rect.Max.Y), g)
	fillRect(img, image.Rect(rect.Min.X, rect.Min.Y, rect.Min.X+w, rect.Max.Y), g)
	fillRect(img, image.Rect(rect.Max.X-w, rect.Min.Y, rect.Max.X, rect.Max.Y), g)
}

// lightenRect éclaircit à g tout pixel plus sombre que g dans rect. Sert à
// faire passer un tracé *derrière* un texte : ce qui est recouvert reste
// visible en gris au lieu d'être effacé.
func lightenRect(img *image.Gray, rect image.Rectangle, g uint8) {
	rect = rect.Intersect(img.Bounds())
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		row := img.Pix[y*img.Stride+rect.Min.X : y*img.Stride+rect.Max.X]
		for i, p := range row {
			if p < g {
				row[i] = g
			}
		}
	}
}

// setPixel allume un pixel s'il tombe dans l'image.
func setPixel(img *image.Gray, x, y int, g uint8) {
	if (image.Point{x, y}).In(img.Bounds()) {
		img.SetGray(x, y, color.Gray{Y: g})
	}
}

// strokeRoundRect trace le contour d'un rectangle à coins arrondis, épaisseur w
// vers l'intérieur. C'est la forme des cadres de tuiles.
//
// Le rayon est ramené à la moitié du plus petit côté : une tuile étroite (moitié
// de colonne, ou ligne très basse) reste dessinée correctement au lieu de voir
// ses arcs se croiser.
func strokeRoundRect(img *image.Gray, rect image.Rectangle, g uint8, w, radius int) {
	if w <= 0 || rect.Dx() <= 0 || rect.Dy() <= 0 {
		return
	}
	if maxR := min(rect.Dx(), rect.Dy()) / 2; radius > maxR {
		radius = maxR
	}
	if radius <= 0 {
		strokeRect(img, rect, g, w)
		return
	}
	// Contours concentriques : à chaque anneau vers l'intérieur, le rayon
	// diminue d'autant, sinon l'épaisseur serait plus fine dans les coins.
	for i := 0; i < w; i++ {
		r := radius - i
		if r < 0 {
			r = 0
		}
		roundRectOutline(img, rect.Inset(i), g, r)
	}
}

// roundRectOutline trace un contour arrondi d'un pixel d'épaisseur : quatre
// segments droits amputés des coins, plus un quart de cercle par coin (tracé de
// Bresenham, donc entièrement en entiers).
func roundRectOutline(img *image.Gray, rect image.Rectangle, g uint8, radius int) {
	if rect.Dx() <= 0 || rect.Dy() <= 0 {
		return
	}
	// x1/y1 sont les derniers pixels *inclus* du cadre.
	x0, y0 := rect.Min.X, rect.Min.Y
	x1, y1 := rect.Max.X-1, rect.Max.Y-1

	fillRect(img, image.Rect(x0+radius, y0, x1-radius+1, y0+1), g)
	fillRect(img, image.Rect(x0+radius, y1, x1-radius+1, y1+1), g)
	fillRect(img, image.Rect(x0, y0+radius, x0+1, y1-radius+1), g)
	fillRect(img, image.Rect(x1, y0+radius, x1+1, y1-radius+1), g)
	if radius <= 0 {
		return
	}

	// Centres des quatre quarts de cercle.
	cx0, cx1 := x0+radius, x1-radius
	cy0, cy1 := y0+radius, y1-radius
	x, y, err := radius, 0, 0
	for x >= y {
		setPixel(img, cx0-x, cy0-y, g) // haut-gauche
		setPixel(img, cx0-y, cy0-x, g)
		setPixel(img, cx1+x, cy0-y, g) // haut-droit
		setPixel(img, cx1+y, cy0-x, g)
		setPixel(img, cx0-x, cy1+y, g) // bas-gauche
		setPixel(img, cx0-y, cy1+x, g)
		setPixel(img, cx1+x, cy1+y, g) // bas-droit
		setPixel(img, cx1+y, cy1+x, g)

		y++
		err += 1 + 2*y
		if 2*(err-x)+1 > 0 {
			x--
			err += 1 - 2*x
		}
	}
}

// line trace un segment (Bresenham), utilisé par les sparklines.
func line(img *image.Gray, x0, y0, x1, y1 int, g uint8) {
	dx := abs(x1 - x0)
	dy := -abs(y1 - y0)
	sx, sy := -1, -1
	if x0 < x1 {
		sx = 1
	}
	if y0 < y1 {
		sy = 1
	}
	err := dx + dy
	for {
		if p := (image.Point{x0, y0}); p.In(img.Bounds()) {
			img.SetGray(x0, y0, color.Gray{Y: g})
		}
		if x0 == x1 && y0 == y1 {
			return
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			x0 += sx
		}
		if e2 <= dx {
			err += dx
			y0 += sy
		}
	}
}

// thickLine épaissit un segment en le retraçant décalé verticalement : suffisant
// pour une courbe lisible sur e-ink, sans moteur vectoriel.
func thickLine(img *image.Gray, x0, y0, x1, y1 int, g uint8, w int) {
	for i := 0; i < w; i++ {
		line(img, x0, y0+i, x1, y1+i, g)
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// --- texte ----------------------------------------------------------------

func measure(f font.Face, s string) int { return font.MeasureString(f, s).Ceil() }

func ascent(f font.Face) int  { return f.Metrics().Ascent.Ceil() }
func descent(f font.Face) int { return f.Metrics().Descent.Ceil() }

// lineHeight est la hauteur totale d'une ligne pour cette face.
func lineHeight(f font.Face) int { return ascent(f) + descent(f) }

// drawText écrit s avec sa ligne de base en (x, baseline) et renvoie la largeur
// consommée.
func drawText(img *image.Gray, f font.Face, x, baseline int, s string, g uint8) int {
	d := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(color.Gray{Y: g}),
		Face: f,
		Dot:  fixed.P(x, baseline),
	}
	start := d.Dot.X
	d.DrawString(s)
	return (d.Dot.X - start).Ceil()
}

// drawTextTop écrit s en positionnant le haut du texte à y.
func drawTextTop(img *image.Gray, f font.Face, x, y int, s string, g uint8) int {
	return drawText(img, f, x, y+ascent(f), s, g)
}

// drawTextCenter centre le texte sur cx.
func drawTextCenter(img *image.Gray, f font.Face, cx, baseline int, s string, g uint8) {
	drawText(img, f, cx-measure(f, s)/2, baseline, s, g)
}

// truncate raccourcit s (avec une ellipse) pour tenir dans maxW.
func truncate(f font.Face, s string, maxW int) string {
	if maxW <= 0 || measure(f, s) <= maxW {
		return s
	}
	const ell = "…"
	ellW := measure(f, ell)
	runes := []rune(s)
	for len(runes) > 0 {
		runes = runes[:len(runes)-1]
		if measure(f, string(runes))+ellW <= maxW {
			return string(runes) + ell
		}
	}
	return ""
}

// --- post-traitement ------------------------------------------------------

// quantize réduit l'image au nombre de niveaux de gris de la dalle. La dalle
// e-ink du Kindle est en 4 bits : au-delà de 16 niveaux, les nuances sont de
// toute façon tramées par le contrôleur, souvent salement.
func quantize(img *image.Gray, levels int) {
	if levels < 2 || levels >= 256 {
		return
	}
	step := 255 / (levels - 1)
	if step < 1 {
		return
	}
	for i, p := range img.Pix {
		v := ((int(p) + step/2) / step) * step
		if v > 255 {
			v = 255
		}
		img.Pix[i] = uint8(v)
	}
}

// rotate fait pivoter l'image dans le sens horaire. 90° transforme le canvas
// paysage 800x600 en 600x800, l'orientation native de la dalle.
func rotate(src *image.Gray, deg int) *image.Gray {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	switch deg {
	case 0:
		return src
	case 90:
		dst := image.NewGray(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetGray(h-1-y, x, src.GrayAt(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 180:
		dst := image.NewGray(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetGray(w-1-x, h-1-y, src.GrayAt(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 270:
		dst := image.NewGray(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetGray(y, w-1-x, src.GrayAt(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	default:
		return src
	}
}

// Clone copie le canvas, pour pouvoir y superposer un bandeau sans altérer
// l'original conservé en cache.
func Clone(src *image.Gray) *image.Gray {
	dst := image.NewGray(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

// Finalize applique la chaîne quantification -> rotation -> encodage PNG.
// Le résultat est un PNG grayscale 8 bits sans alpha, prêt pour `eips -g`.
func Finalize(img *image.Gray, cfg *config.Config) ([]byte, error) {
	quantize(img, cfg.Screen.GrayLevels)
	out := rotate(img, cfg.Screen.RotateDeg())
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, out); err != nil {
		return nil, fmt.Errorf("encodage PNG: %w", err)
	}
	return buf.Bytes(), nil
}

// --- utilitaires de formatage --------------------------------------------

// formatFloat met en forme une valeur numérique avec le nombre de décimales
// demandé (1 par défaut, 0 pour les grandeurs entières comme les watts).
func formatFloat(v float64, decimals *int) string {
	d := 1
	if decimals != nil {
		d = *decimals
	}
	if d < 0 {
		d = 0
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "—"
	}
	return fmt.Sprintf("%.*f", d, v)
}
