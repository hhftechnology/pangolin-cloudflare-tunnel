# syntax=docker/dockerfile:1
# Every base image is pinned by digest. Build stages run on the build
# platform and cross-compile, so multi-arch builds need no emulation.

FROM --platform=$BUILDPLATFORM node:24.22.1-bookworm-slim@sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c AS ui-deps
WORKDIR /src/web
ENV PNPM_HOME=/pnpm COREPACK_ENABLE_DOWNLOAD_PROMPT=0
COPY web/package.json web/pnpm-lock.yaml ./
RUN --mount=type=cache,id=pct-pnpm,target=/pnpm/store corepack pnpm install --frozen-lockfile --store-dir /pnpm/store

FROM ui-deps AS ui
COPY web/ ./
# Vite writes the bundle to ../internal/webui/public, which the binary embeds.
RUN mkdir -p ../internal/webui/public && corepack pnpm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src
COPY go.mod ./
RUN go mod download && go mod verify
COPY main.go tunnel_profiles.go traffic_runtime.go ./
COPY internal/ internal/
COPY --from=ui /src/internal/webui/public/ internal/webui/public/
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
RUN --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -buildvcs=false \
    -ldflags="-s -w -X main.Version=$VERSION" -o /out/pangolin-cloudflare-tunnel .

# Stand-in Cloudflare and Traefik APIs for local testing (compose.dev.yml).
# Not part of the published image, which is the last stage.
FROM build AS fakes-build
COPY cmd/ cmd/
RUN --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w" -o /out/fakes ./cmd/fakes

FROM scratch AS fakes
COPY --from=fakes-build /out/fakes /fakes
USER 65532:65532
EXPOSE 18081 18082
ENTRYPOINT ["/fakes", "-cloudflare", ":18081", "-traefik", ":18082"]

# An empty /data owned by the runtime user, so a fresh named volume is writable.
FROM --platform=$BUILDPLATFORM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS layout
RUN mkdir -p /data && chown 65532:65532 /data && chmod 0700 /data

FROM scratch
ARG VERSION=dev
LABEL org.opencontainers.image.title="pangolin-cloudflare-tunnel" \
      org.opencontainers.image.description="Publishes Pangolin and Traefik routes across Cloudflare tunnels, with a dashboard" \
      org.opencontainers.image.source="https://github.com/hhftechnology/pangolin-cloudflare-tunnel" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="$VERSION"
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=layout --chown=65532:65532 /data /data
COPY --from=build /out/pangolin-cloudflare-tunnel /pangolin-cloudflare-tunnel
ENV DATA_DIR=/data DASHBOARD_ADDR=:8080
USER 65532:65532
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 CMD ["/pangolin-cloudflare-tunnel", "health"]
ENTRYPOINT ["/pangolin-cloudflare-tunnel"]
