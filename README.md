# kindle-dash-render

Rend un dashboard [Home Assistant](https://www.home-assistant.io/) en PNG niveaux de gris
pour un Kindle jailbreaké faisant tourner [pascalw/kindle-dash](https://github.com/pascalw/kindle-dash).

Le dépôt `kindle-dash` ne produit pas l'image : il se contente de réveiller le Kindle, de
télécharger une PNG en HTTP, de l'afficher avec `eips` puis de suspendre l'appareil. C'est
exactement le trou que comble ce service.

Contrairement à l'approche « page web affichée par le navigateur du Kindle », **rien n'est rendu
côté appareil** : le serveur dessine lui-même l'image avec le paquet `image` de la bibliothèque
standard. Pas de navigateur headless, pas de Chrome, pas de JavaScript — un binaire statique de
quelques Mo qui ne consomme rien au repos.

## Format produit

```
$ file dash.png
dash.png: PNG image data, 600 x 800, 8-bit grayscale, non-interlaced
```

C'est la contrainte dure de `eips` (cf. `docs/tipstricks.md` de kindle-dash) : niveaux de gris,
**sans couche alpha**, aux dimensions de la dalle. Le canvas est un `image.Gray` du début à la
fin — ce type n'a pas de canal alpha, et `png.Encode` le sérialise en `colorType 0`. Il n'y a donc
aucune conversion RGBA → gris susceptible de réintroduire de la transparence.

La chaîne de post-traitement est, dans l'ordre :

1. **quantification** sur 16 niveaux (la dalle e-ink est en 4 bits) ;
2. **rotation** optionnelle (`screen.rotate`), pour faire correspondre le canvas à l'orientation
   de la dalle : `0` quand on dessine déjà en portrait 600x800, `90` quand on dessine en paysage
   800x600 et que l'appareil est posé sur le côté ;
3. **encodage** PNG.

## Utilisation

```sh
# Inventaire des entités, pour composer le YAML à partir de ce qui existe vraiment
HA_URL=https://ha.example.org HA_TOKEN=... kindle-dash-render -list-entities

# Un rendu unique, pour itérer sur la mise en page
HA_URL=... HA_TOKEN=... kindle-dash-render -config examples/dashboard.yaml -once -out /tmp/dash.png

# Serveur
HA_URL=... HA_TOKEN=... kindle-dash-render -config examples/dashboard.yaml
```

Puis `http://localhost:8080/` affiche l'image avec un rafraîchissement automatique — pratique pour
travailler la mise en page depuis un navigateur desktop.

### Endpoints

| Route | Rôle |
|---|---|
| `GET /dash.png` | L'image. Accepte `?battery=NN`, affiché dans l'en-tête. |
| `GET /` | Aperçu HTML auto-rafraîchi, pour itérer sur le layout. |
| `GET /healthz` | Probe k8s. Ne contacte jamais Home Assistant. |

### Variables d'environnement

| Variable | Défaut | Rôle |
|---|---|---|
| `HA_URL` | — | URL de Home Assistant (**obligatoire**) |
| `HA_TOKEN` | — | Long-Lived Access Token (**obligatoire**) |
| `CONFIG_PATH` | `/config/dashboard.yaml` | Chemin du dashboard |
| `PORT` | `8080` | Port d'écoute |
| `CACHE_TTL` | `60s` | Âge maximal de l'instantané HA avant nouvelle collecte |
| `TZ` | `Europe/Paris` | Fuseau horaire (tzdata est embarqué dans le binaire) |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

## Dashboard

Le layout est décrit en YAML (cf. [`examples/dashboard.yaml`](examples/dashboard.yaml)). En
cluster il provient d'un ConfigMap monté sur `/config` et **relu à chaud** quand son mtime change :
modifier le dashboard ne demande aucun redémarrage de pod.

```yaml
screen:  { width: 600, height: 800, rotate: 0, margin: 12, gray_levels: 16 }
columns:
  - width: 1
    rows:
      - tiles: [ { type: clock, show_date: true, show_battery: true } ]
      - tiles: [ { type: state, entity: sensor.salon_temperature, name: Temp, unit: "°C", decimals: 1 } ]
      - tiles: [ { type: binary, entity: light.salon_plafond, name: Plafond }, { type: sparkline, entity: sensor.salon_temperature, hours: 24 } ]
  - width: 1
    rows:
      - tiles: [ { type: text, text: "Salut Kindle" } ]
```

Types de tuiles : `state`, `binary`, `weather`, `sparkline`, `text`, `clock`. Les icônes
`mdi:*` déclarées par les entités Home Assistant sont rendues depuis la police Material Design
Icons embarquée (7448 glyphes).

Il n'y a **pas de bandeau supérieur** : la page n'est faite que de tuiles, aux cadres à coins
arrondis. L'heure, la date et le niveau de batterie du Kindle sont portés par une tuile `clock`,
placée où on veut dans le layout (`show_date`, `show_battery`, et `format` au format Go).

Le layout est toujours **2 colonnes**, la première à gauche, dont la largeur (`width`) est un
poids relatif (comme un flex-grow) : inutile de calculer des pixels, les colonnes se partagent la
largeur au prorata de ce poids. Dans chaque colonne, chaque ligne (`rows`) contient soit
**1 tuile** (pleine largeur de colonne), soit **2 tuiles** (côte à côte, demi-largeur chacune) ;
les lignes se répartissent automatiquement la hauteur disponible, indépendamment de l'autre
colonne.

L'exemple est en **portrait** (600x800, `rotate: 0`). Pour un dashboard paysage avec l'appareil
posé sur le côté : `width: 800, height: 600, rotate: 90`.

## Mode dégradé

Le Kindle ne reste éveillé que quelques secondes : il ne faut jamais le laisser sans réponse
exploitable.

- **Home Assistant injoignable, mais un rendu antérieur existe** → l'image précédente est servie
  en `200`, avec un bandeau « Données du JJ/MM HH:MM — HA injoignable ». Des données périmées
  affichées comme telles valent mieux qu'un écran figé sans explication.
- **Aucun rendu n'a jamais abouti** (démarrage à froid) → `503`. Associé à `--check-status` côté
  Kindle, `dash.sh` laisse alors l'écran inchangé.
- **Une entité absente ou `unavailable`** → la tuile affiche `—`, le reste du dashboard s'affiche.
- **Un YAML devenu invalide** → la config précédente est conservée, l'erreur est journalisée.

## Côté Kindle

Les deux fichiers ci-dessous sont ceux prévus par `kindle-dash` pour la personnalisation locale
(`src/local/`, exclus des mises à jour de l'outil). À recopier sur l'appareil.

### `local/fetch-dashboard.sh`

```sh
#!/usr/bin/env sh
# Récupère l'image et l'écrit dans "$1".
#
# --check-status est indispensable : sans lui, xh (comme HTTPie) sort en code 0
# même sur une 503 et écrirait la page d'erreur dans dash.png, que eips
# afficherait telle quelle. Avec, dash.sh voit un code non nul et laisse
# l'écran inchangé ("Not updating screen").
"$(dirname "$0")/../xh" --check-status -d -q -o "$1" \
  get "http://kindle-hass.kazoo.cc/dash.png?battery=$(gasgauge-info -c | tr -d '%')"
```

Le paramètre `battery` alimente l'affichage du niveau de batterie dans l'en-tête. `xh` est déjà
embarqué dans les releases de `kindle-dash`.

### `local/env.sh`

```sh
#!/usr/bin/env sh
export WIFI_TEST_IP=${WIFI_TEST_IP:-1.1.1.1}
export REFRESH_SCHEDULE=${REFRESH_SCHEDULE:-"*/1 6-23 * * *"}
export TIMEZONE="Europe/Paris"

# Un rafraîchissement complet toutes les 4 mises à jour partielles, pour effacer
# le ghosting e-ink.
export FULL_DISPLAY_REFRESH_RATE=4

# Au-delà de ce délai avant le prochain réveil, l'écran « veille » est affiché.
export SLEEP_SCREEN_INTERVAL=3600
```

Puis, sur l'appareil : `/mnt/us/dashboard/start.sh`.

> HTTP nu et non HTTPS : le Kindle est sur le LAN et son OpenSSL est trop ancien pour négocier
> avec un serveur TLS moderne.

## Développement

```sh
make preview   # rendu de démonstration sans Home Assistant -> /tmp/dash.png
make test      # tests (dont la vérification du format PNG)
make once      # rendu unique contre un vrai HA
make docker    # image arm64
make regen-mdi # régénère la table d'icônes depuis @mdi/font
```

Les tests vérifient notamment que l'image produite est bien en `colorType 0`, 8 bits,
non entrelacée et aux bonnes dimensions — c'est la seule chose que le Kindle ne pardonne pas.

## Déploiement

Image publiée sur `ghcr.io/emerout/kindle-dash-render` (arm64) par GitHub Actions.
Les manifests Kubernetes vivent dans le dépôt GitOps, sous `apps/kindle-dash/`.
