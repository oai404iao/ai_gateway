# syntax=docker/dockerfile:1.7

ARG NODE_VERSION=24
ARG GO_VERSION=1.27.5

# Static Console assets are architecture-independent; build them natively.
FROM --platform=$BUILDPLATFORM node:${NODE_VERSION}-bookworm-slim AS console-builder
ARG PNPM_VERSION=12.23.0
ENV PNPM_HOME=/pnpm
ENV PATH="${PNPM_HOME}:${PATH}"
WORKDIR /workspace

RUN npm install --global "pnpm@${PNPM_VERSION}"
COPY web/console/package.json web/console/pnpm-lock.yaml web/console/pnpm-workspace.yaml ./web/console/
RUN --mount=type=cache,target=/pnpm/store \
    pnpm config set store-dir /pnpm/store \
    && pnpm --dir web/console install --frozen-lockfile
COPY web/console ./web/console
RUN pnpm --dir web/console build \
    && pnpm --dir web/console list --prod --depth Infinity --json \
        > web/console/production-dependencies.json

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-bookworm AS builder
WORKDIR /workspace
ENV GOTOOLCHAIN=local CGO_ENABLED=0
RUN apt-get update \
    && apt-get install --yes --no-install-recommends python3 \
    && rm -rf /var/lib/apt/lists/*
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download && go mod verify
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
COPY docs/reference ./docs/reference
COPY --from=console-builder /workspace/web/console ./web/console
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -tags console \
      -o /out/ai-gateway ./cmd/gateway
COPY scripts/generate-third-party-notices.py ./scripts/
COPY LICENSE ./
COPY LICENSES ./LICENSES
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download \
    && python3 scripts/generate-third-party-notices.py --output /out/licenses --binary /out/ai-gateway

FROM debian:bookworm-slim AS runtime
ARG VERSION=dev
ARG REVISION=unknown
ARG SOURCE_URL=unknown

LABEL org.opencontainers.image.title="ai-gateway" \
      org.opencontainers.image.description="OpenAI-compatible LLM request forwarding gateway" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.source="${SOURCE_URL}" \
      org.opencontainers.image.licenses="AGPL-3.0-only"

RUN apt-get update \
    && apt-get install --yes --no-install-recommends \
      ca-certificates \
      curl \
      gosu \
      libgcc-s1 \
      tini \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 ai-gateway \
    && useradd \
      --uid 10001 \
      --gid ai-gateway \
      --home-dir /var/lib/ai-gateway \
      --shell /usr/sbin/nologin \
      ai-gateway \
    && install -d -m 0755 /run/config \
    && install -d -m 0700 -o ai-gateway -g ai-gateway \
      /var/lib/ai-gateway/image-edit-spool \
      /var/lib/ai-gateway/diagnostics

COPY --from=builder /out/ai-gateway /usr/local/bin/ai-gateway
COPY deploy/docker/entrypoint.sh /usr/local/bin/ai-gateway-entrypoint
COPY LICENSE /usr/share/doc/ai-gateway/LICENSE
COPY --from=builder /out/licenses/ /usr/share/doc/ai-gateway/

WORKDIR /var/lib/ai-gateway
EXPOSE 3000 3001
STOPSIGNAL SIGTERM

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/ai-gateway-entrypoint"]
CMD ["serve", "--config", "/run/ai-gateway/config.toml"]
