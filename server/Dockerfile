# Build context is the repo ROOT (see docker-compose.yml), because the app
# binary embeds the Vue SPA built from frontend/ and typed against docs/.

# --- Stage 1: build the Vue SPA static bundle -------------------------------
# Plain `-alpine` (not `-alpine3.NN`): images stop being published for an Alpine
# minor once it ages out, which silently froze Renovate updates on alpine3.22.
# Both build stages run on the builder's own platform: the SPA bundle is
# arch-neutral and Go cross-compiles (CGO off), so multi-arch needs no QEMU.
FROM --platform=$BUILDPLATFORM node:26.15.1-alpine AS web
WORKDIR /app
COPY frontend/package.json frontend/package-lock.json* ./
RUN npm ci --ignore-scripts
COPY frontend ./
COPY docs/openapi.yaml /openapi/openapi.yaml
# Build identity must reach Vite (process.env.BUILD_*) so the SPA bakes the real
# version into the About page. Declared here (after npm ci) so a version bump
# doesn't bust the dependency-install cache layer.
ARG BUILD_VERSION=dev
ARG BUILD_COMMIT=dev
ENV BUILD_VERSION=$BUILD_VERSION
ENV BUILD_COMMIT=$BUILD_COMMIT
RUN npx openapi-typescript /openapi/openapi.yaml -o src/lib/api/schema.d.ts \
 && npm run build

# --- Stage 2: build the Go binary with the SPA embedded ---------------------
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
WORKDIR /src
ARG BUILD_VERSION=dev
ARG BUILD_COMMIT=dev
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
# Drop the SPA bundle into the embed dir so //go:embed picks up the real
# assets instead of the committed .gitkeep placeholder.
COPY --from=web /app/dist/ ./internal/webui/dist/
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w -X main.version=${BUILD_VERSION} -X main.commit=${BUILD_COMMIT}" \
      -o /out/server ./cmd/server
# Pre-create the SQLite data dir owned by the distroless nonroot uid so a fresh
# named volume mounted at /data inherits that ownership (Docker seeds an empty
# volume from the image path). The distroless runtime has no shell to mkdir it.
RUN mkdir -p /data

# --- Stage 3: distroless runtime --------------------------------------------
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/server /dothesplit
COPY server/migrations /migrations
# nonroot in distroless is uid:gid 65532; owning /data lets the SQLite
# deployment write dts.db + WAL there. Postgres deployments ignore it.
COPY --from=build --chown=65532:65532 /data /data
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/dothesplit"]
