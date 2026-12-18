# One small, non-root image with all four binaries. The manifests choose
# the binary by command: /app/portfolio (web), /app/sync (CronJob),
# /app/migrate (init container), /app/extract (document extraction worker).
FROM golang:1.26.12-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN for b in portfolio sync migrate extract; do \
      CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/$b ./cmd/$b || exit 1; \
    done

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/portfolio /out/sync /out/migrate /out/extract ./
# Numeric (distroless nonroot = 65532): Kubernetes' runAsNonRoot can only
# verify a numeric USER and refuses to start a named one (first deploy,
# 2026-12-08). TestDockerfile_NumericUser keeps it that way.
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/portfolio"]
