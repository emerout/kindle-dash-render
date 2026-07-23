// Package hass est un client minimal de l'API REST de Home Assistant.
//
// Volontairement réduit aux trois appels dont le dashboard a besoin, sur la
// base de net/http : aucune dépendance externe, et un timeout court pour ne
// jamais faire attendre le Kindle (qui ne reste éveillé que quelques secondes).
package hass

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Client interroge une instance Home Assistant.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New construit un client. timeout borne chaque requête individuellement.
func New(baseURL, token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    &http.Client{Timeout: timeout},
	}
}

// State est l'état d'une entité tel que renvoyé par /api/states.
type State struct {
	EntityID    string         `json:"entity_id"`
	State       string         `json:"state"`
	Attributes  map[string]any `json:"attributes"`
	LastChanged time.Time      `json:"last_changed"`
	LastUpdated time.Time      `json:"last_updated"`
}

// States indexe les entités par entity_id.
type States map[string]State

// Get renvoie l'état d'une entité et un booléen de présence.
func (s States) Get(entityID string) (State, bool) {
	st, ok := s[entityID]
	return st, ok
}

// attr lit un attribut sous forme de chaîne.
func (s State) attr(name string) string {
	if s.Attributes == nil {
		return ""
	}
	if v, ok := s.Attributes[name].(string); ok {
		return v
	}
	return ""
}

// FriendlyName renvoie le nom lisible de l'entité, ou son id à défaut.
func (s State) FriendlyName() string {
	if n := s.attr("friendly_name"); n != "" {
		return n
	}
	return s.EntityID
}

// Unit renvoie l'unité de mesure déclarée par l'entité.
func (s State) Unit() string { return s.attr("unit_of_measurement") }

// Icon renvoie l'icône mdi:* déclarée par l'entité, si elle en a une.
func (s State) Icon() string { return s.attr("icon") }

// Domain renvoie le domaine de l'entité (light, sensor, binary_sensor…).
func (s State) Domain() string {
	if i := strings.IndexByte(s.EntityID, '.'); i > 0 {
		return s.EntityID[:i]
	}
	return ""
}

// Available indique si l'entité a une valeur exploitable.
func (s State) Available() bool {
	return s.State != "" && s.State != "unknown" && s.State != "unavailable"
}

// Float tente d'interpréter l'état comme un nombre.
func (s State) Float() (float64, bool) {
	if !s.Available() {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s.State), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// IsOn couvre les différentes façons dont HA exprime un état actif.
func (s State) IsOn() bool {
	switch strings.ToLower(s.State) {
	case "on", "open", "opened", "home", "playing", "unlocked", "detected", "active", "true":
		return true
	}
	return false
}

// AttrFloat lit un attribut numérique (les nombres JSON arrivent en float64,
// mais HA renvoie parfois des chaînes).
func (s State) AttrFloat(name string) (float64, bool) {
	if s.Attributes == nil {
		return 0, false
	}
	switch v := s.Attributes[name].(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(v, 64)
		return f, err == nil
	}
	return 0, false
}

// do exécute une requête authentifiée et décode la réponse JSON dans out.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encodage du corps: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return fmt.Errorf("requête %s: %w", path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("appel %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// On borne la lecture : inutile d'avaler une page d'erreur entière.
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("%s a répondu %s: %s", path, resp.Status, strings.TrimSpace(string(snippet)))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("réponse %s illisible: %w", path, err)
	}
	return nil
}

// States récupère l'intégralité des états en une seule requête. C'est moins
// coûteux, côté HA comme côté réseau, que d'interroger chaque entité.
func (c *Client) States(ctx context.Context) (States, error) {
	var list []State
	if err := c.do(ctx, http.MethodGet, "/api/states", nil, &list); err != nil {
		return nil, err
	}
	out := make(States, len(list))
	for _, s := range list {
		out[s.EntityID] = s
	}
	return out, nil
}

// Point est un échantillon d'historique.
type Point struct {
	T time.Time
	V float64
}

// histEntry couvre les deux formes renvoyées par /api/history : l'objet complet
// (premier élément de chaque série) et la forme réduite par minimal_response.
type histEntry struct {
	EntityID    string    `json:"entity_id"`
	State       string    `json:"state"`
	LastChanged time.Time `json:"last_changed"`
	LastUpdated time.Time `json:"last_updated"`
}

func (h histEntry) when() time.Time {
	if !h.LastChanged.IsZero() {
		return h.LastChanged
	}
	return h.LastUpdated
}

// History récupère l'historique numérique des entités demandées sur les
// dernières `hours` heures. Le résultat est trié par date croissante.
//
// minimal_response + no_attributes réduisent fortement le volume : on ne veut
// que des couples (date, valeur) pour tracer une sparkline.
func (c *Client) History(ctx context.Context, entities []string, hours int) (map[string][]Point, error) {
	if len(entities) == 0 {
		return map[string][]Point{}, nil
	}
	if hours <= 0 {
		hours = 24
	}
	start := time.Now().Add(-time.Duration(hours) * time.Hour).UTC()

	q := url.Values{}
	q.Set("filter_entity_id", strings.Join(entities, ","))
	q.Set("minimal_response", "")
	q.Set("no_attributes", "")
	q.Set("end_time", time.Now().UTC().Format(time.RFC3339))
	path := "/api/history/period/" + start.Format(time.RFC3339) + "?" + q.Encode()

	var series [][]histEntry
	if err := c.do(ctx, http.MethodGet, path, nil, &series); err != nil {
		return nil, err
	}

	out := make(map[string][]Point, len(series))
	for _, serie := range series {
		if len(serie) == 0 {
			continue
		}
		// Seul le premier élément porte l'entity_id en réponse minimale.
		id := serie[0].EntityID
		if id == "" {
			continue
		}
		pts := make([]Point, 0, len(serie))
		for _, e := range serie {
			v, err := strconv.ParseFloat(strings.TrimSpace(e.State), 64)
			if err != nil {
				continue // "unavailable", "unknown"… : on saute le point
			}
			pts = append(pts, Point{T: e.when(), V: v})
		}
		sort.Slice(pts, func(i, j int) bool { return pts[i].T.Before(pts[j].T) })
		out[id] = pts
	}
	return out, nil
}

// ForecastEntry est une échéance de prévision météo.
type ForecastEntry struct {
	DateTime      time.Time `json:"datetime"`
	Condition     string    `json:"condition"`
	Temperature   float64   `json:"temperature"`
	TempLow       *float64  `json:"templow"`
	Precipitation *float64  `json:"precipitation"`
}

type forecastResponse struct {
	ServiceResponse map[string]struct {
		Forecast []ForecastEntry `json:"forecast"`
	} `json:"service_response"`
}

// Forecast appelle le service weather.get_forecasts. C'est la seule façon
// d'obtenir les prévisions depuis HA 2024.x : elles ne sont plus exposées
// comme attribut de l'entité weather.
func (c *Client) Forecast(ctx context.Context, entity, kind string) ([]ForecastEntry, error) {
	if kind == "" {
		kind = "daily"
	}
	body := map[string]any{"entity_id": entity, "type": kind}
	var resp forecastResponse
	err := c.do(ctx, http.MethodPost, "/api/services/weather/get_forecasts?return_response=true", body, &resp)
	if err != nil {
		return nil, err
	}
	if r, ok := resp.ServiceResponse[entity]; ok {
		return r.Forecast, nil
	}
	return nil, fmt.Errorf("aucune prévision renvoyée pour %s", entity)
}
