# syntax=docker/dockerfile:1
# Build on the runner's own architecture and cross-compile; Go needs no QEMU.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/azulejo . \
 && mkdir -p /out/data/icons

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title="Azulejo" \
      org.opencontainers.image.description="Self-hosted app portal with tiles, SSO and internal/external links" \
      org.opencontainers.image.licenses="GPL-3.0-only"
COPY --from=build /out/azulejo /azulejo
COPY --from=build --chown=65532:65532 /out/data /data
ENV AZULEJO_DATA=/data AZULEJO_LISTEN=:8080
VOLUME /data
EXPOSE 8080
USER 65532:65532
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/azulejo", "-healthcheck"]
ENTRYPOINT ["/azulejo"]
