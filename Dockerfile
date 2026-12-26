# One image for the server, the collector and the simulator. Everything runs
# as an unprivileged user, on a base without a shell or package manager.
FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npx vite build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY --from=web /src/internal/webui/dist/ internal/webui/dist/
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/ \
      -ldflags "-s -w -X github.com/jvoss/bgpexplorer/internal/version.Version=$VERSION" ./cmd/... \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot AS base
# A volume mounted here starts out writable for the unprivileged user.
COPY --from=build --chown=65532:65532 /out/data /var/lib/bgpx
COPY LICENSE NOTICE /licenses/
LABEL org.opencontainers.image.licenses=Apache-2.0
USER 65532:65532

FROM base AS collector
COPY --from=build /out/bgpx-collector /bgpx-collector
EXPOSE 179 11019 9101
ENTRYPOINT ["/bgpx-collector"]

FROM base AS sim
COPY --from=build /out/bgpx-sim /bgpx-sim
ENTRYPOINT ["/bgpx-sim"]

# The default target.
FROM base AS server
COPY --from=build /out/bgpx-server /bgpx-server
ENV BGPX_METRICS_LISTEN=0.0.0.0:9100
EXPOSE 8080 7443 9100
HEALTHCHECK --interval=10s --timeout=4s --start-period=60s --start-interval=1s CMD ["/bgpx-server", "health"]
ENTRYPOINT ["/bgpx-server"]
