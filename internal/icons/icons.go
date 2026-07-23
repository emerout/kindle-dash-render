// Package icons résout un nom d'icône Material Design Icons ("mdi:thermometer")
// vers le codepoint Unicode correspondant dans la police MDI embarquée.
package icons

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/emerout/kindle-dash-render/assets"
)

var (
	once  sync.Once
	table map[string]rune
	err   error
)

func load() {
	var raw map[string]int
	if e := json.Unmarshal(assets.MDICodepoints, &raw); e != nil {
		err = fmt.Errorf("table de codepoints MDI illisible: %w", e)
		return
	}
	table = make(map[string]rune, len(raw))
	for name, cp := range raw {
		table[name] = rune(cp)
	}
}

// Rune renvoie le glyphe correspondant au nom donné. Le préfixe "mdi:" est
// optionnel, ce qui permet de passer directement l'attribut `icon` d'une
// entité Home Assistant. Le second retour est false si l'icône est inconnue.
func Rune(name string) (rune, bool) {
	once.Do(load)
	if err != nil || name == "" {
		return 0, false
	}
	name = strings.TrimPrefix(strings.TrimSpace(name), "mdi:")
	r, ok := table[name]
	return r, ok
}

// RuneOr résout name et retombe sur fallback si name est vide ou inconnu.
// Renvoie 0 (et false) si aucun des deux ne résout.
func RuneOr(name, fallback string) (rune, bool) {
	if r, ok := Rune(name); ok {
		return r, true
	}
	return Rune(fallback)
}

// Count expose la taille de la table (utile en test / diagnostic).
func Count() int {
	once.Do(load)
	return len(table)
}
