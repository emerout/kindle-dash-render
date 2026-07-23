GO      ?= go
BIN     ?= kindle-dash-render
MDI_VER ?= 7.4.47

.PHONY: build test vet run once preview docker regen-mdi clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) .

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

# Serveur local. HA_URL et HA_TOKEN doivent être exportés.
run:
	$(GO) run . -config examples/dashboard.yaml

# Rendu unique dans /tmp/dash.png, puis contrôle du format attendu par eips.
once:
	$(GO) run . -config examples/dashboard.yaml -once -out /tmp/dash.png
	file /tmp/dash.png

# Rendu d'un dashboard de démonstration, sans Home Assistant : pratique pour
# itérer sur la mise en page. Produit /tmp/dash.png via les tests.
preview:
	KDR_DUMP=/tmp/dash.png $(GO) test ./internal/render/ -run TestPNGFormat -count=1
	file /tmp/dash.png

docker:
	docker buildx build --platform linux/arm64 -t $(BIN):test .

# Régénère la table nom -> codepoint depuis le CSS officiel de @mdi/font, à la
# même version que le TTF vendored dans assets/. À relancer si l'on met à jour
# la police.
regen-mdi:
	curl -sL "https://cdn.jsdelivr.net/npm/@mdi/font@$(MDI_VER)/fonts/materialdesignicons-webfont.ttf" \
		-o assets/materialdesignicons.ttf
	curl -sL "https://cdn.jsdelivr.net/npm/@mdi/font@$(MDI_VER)/css/materialdesignicons.css" -o /tmp/mdi.css
	python3 -c "import re, json; \
css = open('/tmp/mdi.css', encoding='utf-8').read(); \
pairs = re.findall(r'\.mdi-([a-z0-9-]+)::before\s*\{\s*content:\s*\"\\\\\\\\([0-9A-Fa-f]+)\"', css); \
json.dump({n: int(c, 16) for n, c in pairs}, open('assets/mdi-codepoints.json', 'w'), separators=(',', ':'), sort_keys=True)"
	@echo "table MDI régénérée ($(MDI_VER))"

clean:
	rm -f $(BIN)
