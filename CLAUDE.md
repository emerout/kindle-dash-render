# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

> Le code, les commentaires, les messages d'erreur et la documentation de ce dépôt sont **en français**. S'y conformer pour toute contribution.

## Commandes

```sh
make build      # binaire statique (CGO_ENABLED=0, -trimpath)
make test       # go test ./...
make vet        # go vet ./...
make preview    # rendu de démo SANS Home Assistant -> /tmp/dash.png, puis `file`
make once       # rendu unique contre un vrai HA -> /tmp/dash.png
make run        # serveur local sur examples/dashboard.yaml
make docker     # image arm64
make regen-mdi  # régénère la table d'icônes depuis @mdi/font (MDI_VER)
```

Un seul test, avec dump visuel du rendu :

```sh
go test ./internal/render/ -run TestPNGFormat -count=1 -v
KDR_DUMP=/tmp/dash.png go test ./internal/render/ -run TestPNGFormat -count=1
```

`KDR_DUMP` est le levier principal pour **itérer sur la mise en page** : il écrit le PNG produit
par la fixture de test, sans avoir besoin d'un Home Assistant joignable. C'est ce que fait
`make preview`. Après tout changement de layout, régénérer l'image et **la regarder** — la
géométrie de ce projet ne se valide pas au raisonnement seul (cf. « Repère et rotation »).

`HA_URL` et `HA_TOKEN` sont obligatoires pour tout ce qui parle à HA (`make run`, `make once`,
`-list-entities`). Les tests, eux, n'en ont jamais besoin.

La CI (`.github/workflows/build.yml`) lance `go vet ./...` puis `go test -race ./...`.

## Architecture

Binaire Go unique, sans dépendance de rendu externe (pas de navigateur headless, pas de Cairo) :
tout est dessiné à la main sur un `image.Gray` avec le paquet `image` de la stdlib. Trois modes
dans `main.go` : serveur HTTP (défaut), `-once` (un rendu puis sortie), `-list-entities`
(inventaire HA, pour composer le YAML à partir des entités réelles).

Chaîne de bout en bout :

```
config.Load (YAML)  ──►  server.Fetch (HA REST)  ──►  render.Canvas  ──►  render.Finalize  ──►  PNG
   hot-reload mtime      states/history/forecast     canvas paysage      quantize→rotate→encode
```

- **`internal/config`** — schéma YAML, défauts permissifs, validation. Seule surface d'édition du
  dashboard ; en cluster c'est un ConfigMap monté sur `/config`.
- **`internal/hass`** — client REST minimal (3 appels : `/api/states`, `/api/history/period`,
  `weather.get_forecasts`). Les prévisions passent obligatoirement par le service depuis HA 2024.x.
- **`internal/render`** — `render.go` (primitives de dessin, polices, post-traitement),
  `layout.go` (page : colonnes et lignes), `tiles.go` (dessin par type de tuile).
- **`internal/server`** — HTTP, caches, rechargement à chaud, modes dégradés.
- **`internal/icons` + `assets`** — police Material Design Icons embarquée + table nom→codepoint.

### La contrainte dure : le format PNG

`eips` sur le Kindle n'affiche l'image que si elle est en **niveaux de gris 8 bits, colorType 0,
sans alpha, non entrelacée**, aux dimensions exactes de la dalle (600x800). C'est la seule chose
que l'appareil ne pardonne pas, et c'est pour ça que le canvas est un `image.Gray` **de la
première à la dernière ligne** : ce type n'a pas de canal alpha, donc `png.Encode` produit
mécaniquement un colorType 0, sans conversion RGBA→gris susceptible de réintroduire de la
transparence. `TestPNGFormat` parse l'IHDR pour verrouiller ça — ne jamais introduire un
`image.RGBA` intermédiaire dans la chaîne.

### Repère : le canvas est déjà l'orientation de lecture

**Le repère du canvas est celui de lecture** : `x` va de la gauche vers la droite, `y` du haut
vers le bas. Tout le layout se raisonne directement dans ce repère, sans compensation d'aucune
sorte. La preuve est dans `drawColumn` : une ligne à 2 tuiles les place à `x0..x0+half` et
`x1-half..x1` sur le **même** `y` — ça ne donne deux tuiles côte à côte que si `x` est
l'horizontale.

`rotate()` dans `Finalize()` **ne concerne pas le layout**. C'est une correspondance de pixels avec
la dalle, et elle s'annule toujours du point de vue du lecteur :

- **dashboard portrait** (le défaut de `examples/dashboard.yaml`) : canvas 600x800, `rotate: 0`,
  aucune rotation, l'appareil est droit ;
- **dashboard paysage** : canvas 800x600, `rotate: 90`, et l'appareil est **posé sur le côté** —
  la rotation physique défait la rotation des pixels.

> Piège historique : ne pas essayer de « compenser » la rotation dans le code de layout en
> inversant ou en échangeant les axes. Ça a été tenté, et le résultat était deux bandes
> horizontales empilées au lieu de deux colonnes. `x` = horizontal, `y` = vertical, point.

`rotate` est un `*int` (`Screen.RotateDeg()`) précisément pour que `rotate: 0` soit exprimable :
avec un `int` nu, un 0 explicite était indistinguable de « non renseigné » et se retrouvait
silencieusement remplacé par 90, rendant le mode portrait impossible.

En cas de doute sur une modification géométrique : `make preview` et **regarder l'image**. La
géométrie de ce projet ne se valide pas au raisonnement seul.

### Modèle de layout : 2 colonnes, pas de sections, pas de bandeau

La page **n'a pas de header** : `Canvas` appelle directement `drawColumns` sur toute la surface
utile, et il n'y a plus de bloc `header:` dans le YAML (`config.Header` a été supprimé). L'heure,
la date et la batterie du Kindle sont portées par une tuile `clock` (`show_date`, `show_battery`),
positionnable comme n'importe quelle autre tuile. Les cadres de tuiles sont tracés par
`strokeRoundRect` (coins arrondis, rayon `tileRadius`, réduit tout seul sur une petite tuile).

```yaml
columns:            # exactement 2, validé strictement ; la 1re est à GAUCHE
  - width: 1.5      # poids relatif (flex-grow), pas des pixels ; défaut 1
    rows:
      - tiles: [ A ]        # 1 tuile  -> pleine largeur de colonne
      - tiles: [ B, C ]     # 2 tuiles -> côte à côte, demi-largeur chacune
```

`Config.Columns[].Rows[].Tiles[]` — une ligne accepte **1 ou 2 tuiles**, jamais 0 ni 3+
(`Validate()` le refuse). Chaque colonne répartit la hauteur disponible entre **ses propres**
lignes, indépendamment de l'autre colonne : ajouter une tuile ne demande jamais de recalculer des
pixels. La notion de « section » (titre de groupe + grille à N colonnes) a été retirée ; s'il en
reste une trace quelque part, c'est un oubli.

Types de tuiles : `state`, `binary`, `weather`, `sparkline`, `text`, `clock`. Chaque
`draw*Tile` dimensionne ses polices **proportionnellement à la hauteur de la boîte reçue**
(`clampSize(inner.Dy()*k, lo, hi)`), ce qui permet à une même tuile d'être lisible en grand comme
en demi-largeur. Toute nouvelle tuile doit suivre cette convention plutôt que des tailles fixes.

Corollaire à ne pas oublier : une taille déduite de la **hauteur** déborde en **largeur** dans une
tuile étroite (demi-largeur de colonne en portrait, ~110 px). Tout texte centré doit donc passer
par `r.fitFace(kind, s, inner.Dx(), size, min)`, qui réduit la police jusqu'à ce qu'elle tienne —
`truncate` seul ne suffit pas et n'est qu'un garde-fou. Même logique pour les blocs juxtaposés
(cf. le garde de `drawWeatherTile` qui abandonne les prévisions plutôt que de les empiler sur la
température courante).

Ajouter un type de tuile = 4 points de contact : la constante `Tile*` et la validation dans
`config.go`, le `switch` de `drawTile` dans `tiles.go`, la fonction de dessin, et — si le type
consomme de l'historique ou des prévisions — le `switch` de collecte dans `server.Fetch`.

### Serveur : paresseux et dégradable

Le Kindle ne se réveille que quelques secondes toutes les N minutes. D'où deux partis pris :

- **Aucune goroutine de fond.** Rien n'est calculé tant que personne ne demande `/dash.png` ; la
  consommation au repos est nulle. Les données HA sont mises en cache pendant `CACHE_TTL`, le PNG
  est mémorisé sous une clé `(dataAt, battery, cfgMod)`.
- **Ne jamais laisser le Kindle sans réponse exploitable.** Hiérarchie des modes dégradés :

| Situation | Réponse |
|---|---|
| HA injoignable, un rendu antérieur existe | `200` + bandeau « Données du … » (`StaleBadge` sur un `Clone`) |
| HA injoignable, aucun rendu n'a jamais abouti | `503` → `dash.sh` laisse l'écran inchangé |
| Entité absente ou `unavailable` | la tuile affiche `—`, le reste s'affiche |
| YAML devenu invalide | la config précédente est conservée, erreur journalisée |

Le `503` est indissociable de `--check-status` côté Kindle : sans lui, `xh` sortirait en code 0 et
écrirait la page d'erreur dans `dash.png`, que `eips` afficherait telle quelle.

`s.lastCanvas` conserve une copie **non quantifiée** du dernier bon rendu, parce que `Finalize`
modifie l'image en place. `/healthz` ne contacte jamais HA : la probe teste le processus, pas une
dépendance externe dont la panne ne doit pas tuer le pod.

### Concurrence

Les `font.Face` de `x/image` **ne sont pas sûres en concurrence**. Le mutex du `Renderer` protège
donc à la fois le cache de faces et leur utilisation : toutes les méthodes publiques de dessin
(`Canvas`, `ErrorCanvas`, `StaleBadge`) prennent le lock, et les fonctions internes (`drawTile`,
`drawColumns`…) supposent qu'il est **déjà pris**. Ne pas verrouiller à nouveau depuis une
fonction interne, et ne pas exposer une nouvelle entrée de dessin sans lock. La CI tourne avec
`-race`.
