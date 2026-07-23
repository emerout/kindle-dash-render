// Package assets embarque les ressources binaires (polices, table de
// codepoints) directement dans l'exécutable via go:embed.
//
// C'est ce qui permet à l'image finale d'être un distroless/static : aucune
// police à installer au runtime, aucun fichier à monter.
package assets

import _ "embed"

// Polices texte : DejaVu Sans (Bitstream Vera / domaine public modifié),
// bonne couverture latine et rendu net à petite taille sur e-ink.
//
//go:embed DejaVuSans.ttf
var DejaVuSans []byte

//go:embed DejaVuSans-Bold.ttf
var DejaVuSansBold []byte

// Material Design Icons v7.4.47 (Apache-2.0) — rend l'attribut `icon: mdi:*`
// des entités Home Assistant. Les glyphes sont dans la zone privée U+F0000+.
//
//go:embed materialdesignicons.ttf
var MaterialIcons []byte

// Table nom d'icône -> codepoint, générée depuis le CSS du paquet @mdi/font
// à la même version que le TTF ci-dessus (cf. Makefile, cible `regen-mdi`).
//
//go:embed mdi-codepoints.json
var MDICodepoints []byte
