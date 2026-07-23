# Build multi-stage : le binaire est statique (CGO désactivé) et toutes les
# ressources — polices DejaVu, police Material Design Icons, table de
# codepoints, base de fuseaux horaires — sont embarquées via go:embed.
# L'image finale n'a donc besoin d'aucun paquet système.

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build

# Fournis par buildx ; permet de compiler pour arm64 (le rpi5) depuis
# n'importe quelle machine, sans émulation QEMU du compilateur.
ARG TARGETOS
ARG TARGETARCH

WORKDIR /src

# Couche de dépendances séparée : elle n'est réinvalidée que si go.mod/go.sum
# changent, pas à chaque modification du code.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# -trimpath rend la compilation reproductible, -s -w retirent la table des
# symboles et les infos DWARF (~30 % de binaire en moins).
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/kindle-dash-render .

# distroless/static : ni shell ni gestionnaire de paquets, surface d'attaque
# minimale. Contient les certificats CA, suffisants si HA_URL est en HTTPS.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/kindle-dash-render /kindle-dash-render

# 65532 = utilisateur `nonroot` de l'image distroless. Le processus n'écrit
# jamais sur disque, ce qui autorise readOnlyRootFilesystem côté k8s.
USER 65532:65532
EXPOSE 8080

ENTRYPOINT ["/kindle-dash-render"]
