# syntax=docker/dockerfile:1
#
# Build from the repository root:
#   docker build -f docker/Dockerfile -t file2consul .
#
# Base images come from Docker Hub. REGISTRY can be overridden to use a
# mirror of Docker Hub's library images.
ARG REGISTRY=docker.io/library
ARG GO_VERSION=1.27.4
ARG ALPINE_VERSION=3.24

# ----------------------------------------------------------------
# Build stage (runs natively on the build host, cross-compiles)
# ----------------------------------------------------------------
FROM --platform=$BUILDPLATFORM ${REGISTRY}/golang:${GO_VERSION}-alpine${ALPINE_VERSION} AS build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ENV CGO_ENABLED=0 GOTOOLCHAIN=local

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY internal/ internal/
COPY pkg/ pkg/
RUN --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags="-s -w -X github.com/netdata-be/file2consul/internal/cli.version=${VERSION}" \
      -o /out/ ./cmd/...

# ----------------------------------------------------------------
# Final image
# ----------------------------------------------------------------
FROM ${REGISTRY}/alpine:${ALPINE_VERSION}

RUN apk add --no-cache ca-certificates

COPY --from=build /out/file2consul /out/consul2file /out/consul_to_json /bin/
# get_vault_token is the vault-login mode of consul_to_json.
RUN ln -s consul_to_json /bin/get_vault_token
