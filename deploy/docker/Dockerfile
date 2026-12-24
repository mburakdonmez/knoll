# Build from the repo root: docker buildx build -f deploy/docker/Dockerfile --platform linux/amd64,linux/arm64 --build-arg VERSION=v0.1.0 .
# UI and Go stages run on BUILDPLATFORM and cross-compile: no emulation needed.
# Base images are pinned by the digest of their multi-arch index; Dependabot updates tag and digest together.
# The golang tag is the Go of the other release files: scripts/release-ghcr.sh stops when it differs.

# Vite writes to ../internal/web/dist, which the Go build embeds. Bun only, no Node.js.
FROM --platform=$BUILDPLATFORM oven/bun:1.4.4@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS ui
WORKDIR /src/ui
COPY ui/package.json ui/bun.lock ./
RUN --mount=type=cache,target=/root/.bun/install/cache \
	bun install --frozen-lockfile
COPY ui/ ./
RUN mkdir -p /src/internal/web/dist && bun run build

# Stage 2: the knoll binary, static (CGO_ENABLED=0).
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
	go mod download
COPY . .
COPY --from=ui /src/internal/web/dist/ ./internal/web/dist/
RUN --mount=type=cache,target=/go/pkg/mod \
	--mount=type=cache,target=/root/.cache/go-build \
	GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false \
		-ldflags "-s -w -X github.com/mburakdonmez/knoll/internal/buildinfo.Version=${VERSION}" \
		-o /out/knoll ./cmd/knoll

# Stage 3: the runtime image.
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS runtime
ARG VERSION=dev
LABEL org.opencontainers.image.title="knoll" \
	org.opencontainers.image.description="Knoll server: runner, relay, web UI and API" \
	org.opencontainers.image.source="https://github.com/mburakdonmez/knoll" \
	org.opencontainers.image.version="${VERSION}"
RUN apk add --no-cache ca-certificates tzdata \
	&& addgroup -g 10001 -S knoll \
	&& adduser -u 10001 -S -D -G knoll -h /data -s /sbin/nologin knoll \
	&& mkdir -p /data && chown knoll:knoll /data && chmod 0700 /data
COPY --from=build /out/knoll /usr/local/bin/knoll
COPY deploy/docker/healthcheck.sh /usr/local/bin/knoll-healthcheck
COPY LICENSE NOTICE THIRD_PARTY_LICENSES /usr/share/doc/knoll/
COPY deploy/docker/knoll-sources /usr/local/sbin/knoll-sources
RUN chmod 0755 /usr/local/sbin/knoll-sources && knoll-sources

# Inside the container the relay listens on every interface; the published ports decide who reaches it.
ENV KNOLL_HOME=/data KNOLL_CONTAINER=1 KNOLL_RELAY_LISTEN=0.0.0.0:7780
VOLUME /data
WORKDIR /data
USER 10001:10001
EXPOSE 7777 7780

HEALTHCHECK --interval=15s --timeout=5s --start-period=30s --retries=3 \
	CMD ["/usr/local/bin/knoll-healthcheck"]

ENTRYPOINT ["knoll", "serve"]
