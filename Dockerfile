# syntax=docker/dockerfile:1.7
#
# group-mapping-jit-config
#
# Multi-stage build producing a minimal, non-root, distroless runtime image
# for the group-mapping HTTP service.

########################################
# Stage: builder
########################################
# go.mod declares a `tool` dependency (golangci-lint/v2, see the `tool (...)`
# block and Makefile's `lint` target) — that directive requires Go >= 1.24 to
# even parse go.mod, so the builder must track go.mod's `go 1.26.5` line, not
# lag behind it. 1.26.6 additionally carries the go1.26.6 stdlib security
# fixes (crypto/tls, net/http, encoding/xml, encoding/asn1, html/template,
# net/url — see `make vuln-check`).
FROM golang:1.26.6-bookworm@sha256:116d58cbd88c1297624acc6e967a060012422bacf9930927e23fb719189c6f36 AS builder

ARG BUILD_VERSION=dev
ARG SOURCE_DATE_EPOCH
ENV SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH}

WORKDIR /src

# Copy go.mod/go.sum first so dependency resolution is cached independently
# of application source changes.
COPY go.mod go.sum ./

# The module's go.mod contains `replace` directives pointing at ./third_party/*
# (platform-gincommon, platform-pgcommon, platform-events). These are local
# modules, not fetched from a module proxy, so they must be present in the
# build context before `go mod download` / `go build` can resolve them.
COPY third_party/ ./third_party/

RUN go mod download

# Now copy the remainder of the source tree.
COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.buildVersion=${BUILD_VERSION}" \
    -o /out/group-mapping \
    ./cmd/group-mapping

########################################
# Stage: runtime
########################################
# distroless/static-debian12:nonroot ships no shell, no package manager, and
# already includes a minimal set of CA certificates plus a preconfigured
# "nonroot" user/group (uid/gid 65532). This is sufficient for a statically
# linked (CGO_ENABLED=0) Go binary that only needs outbound TLS.
#
# If a fallback base image without bundled CA certs is ever substituted here
# (e.g. gcr.io/distroless/base-debian12 without the "-nonroot" cert bundle,
# or a scratch image), CA certificates would need to be copied explicitly:
#   COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
FROM gcr.io/distroless/static-debian12:nonroot@sha256:1b7b9f0f0e0a1d2155f531db587cc48ec26aaf97ab64364225f5bf18a054e66a AS runtime

LABEL org.opencontainers.image.title="group-mapping-jit-config" \
      org.opencontainers.image.description="Keycloak-group to department/tenant role JIT provisioning service for the IAM stack" \
      org.opencontainers.image.source="https://github.com/bcbp/group-mapping-jit-config" \
      org.opencontainers.image.vendor="BCBP Solutions" \
      org.opencontainers.image.licenses="Proprietary" \
      org.opencontainers.image.base.name="gcr.io/distroless/static-debian12:nonroot"

WORKDIR /

COPY --from=builder /out/group-mapping /group-mapping

USER nonroot:nonroot

EXPOSE 8080 9090

ENTRYPOINT ["/group-mapping"]
