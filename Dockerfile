# syntax=docker/dockerfile:1

# ---- base: módulos y código ----
FROM golang:1.27 AS base
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .

# ---- test: docker build --target test . ----
FROM base AS test
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go vet ./... && go test -race -count=1 ./...

# ---- build: binario estático ----
FROM base AS build
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/atc ./cmd/atc \
 && mkdir -p /out/data

# ---- runtime: distroless, sin shell, usuario 65532 ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/atc /atc
# /data nace del usuario nonroot para que el volumen nombrado herede el dueño.
COPY --from=build --chown=65532:65532 /out/data /data
ENV DATA_DIR=/data
EXPOSE 8787
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/atc", "healthcheck"]
ENTRYPOINT ["/atc"]
CMD ["serve"]
