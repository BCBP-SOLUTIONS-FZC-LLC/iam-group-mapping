# group-mapping-jit-config
#
# Multi-stage build producing a minimal, non-root, distroless runtime image
# for the group-mapping HTTP service.

########################################
# Stage: builder
########################################
# go.mod declares a `tool` dependency (golangci-lint/v2, see the `tool (...)`
# block and Makefile's `lint` target) — that directive requires Go >= 1.24 to
# even parse go.mod, so the builder must track go.mod's `go 1.26.10` line, not
# lag behind it. 1.26.10 additionally carries the go1.26.10 stdlib security
# fixes (crypto/x509 GO-2026-6809, on top of 1.26.9's crypto/tls, net/http,
# encoding/xml, encoding/asn1, html/template, net/url — see `make vuln-check`).
FROM golang:1.26.10-bookworm@sha256:fe3da92a5cb2881e4aa75e625cb0b7c50571632fb4cf340cbe53e6ccdcffdd51 AS builder

ARG BUILD_VERSION=dev
ARG SOURCE_DATE_EPOCH=0
ENV SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH}

WORKDIR /src

# hadolint ignore=DL3064
ENV GOPRIVATE="github.com/BCBP-SOLUTIONS-FZC-LLC/*"
# hadolint ignore=DL3064
ENV GONOSUMDB="github.com/BCBP-SOLUTIONS-FZC-LLC/*"

# Copy go.mod/go.sum first so dependency resolution is cached independently
# of application source changes.
COPY go.mod go.sum ./

# platform-events/platform-gincommon/platform-pgcommon are private
# github.com/BCBP-SOLUTIONS-FZC-LLC modules — go mod download needs a PAT
# with read access, passed as a build secret (never baked into a layer):
#   docker build --secret id=go_private_token,src=<token-file> .
RUN --mount=type=secret,id=go_private_token \
    TOKEN=$(cat /run/secrets/go_private_token 2>/dev/null || true) && \
    if [ -z "$TOKEN" ]; then echo "ERROR: go_private_token secret is missing or empty — pass --secret id=go_private_token,src=<token-file>"; exit 1; fi && \
    git config --global url."https://x-access-token:${TOKEN}@github.com/".insteadOf "https://github.com/" && \
    go mod download && \
    git config --global --unset url."https://x-access-token:${TOKEN}@github.com/".insteadOf

# Now copy the remainder of the source tree. --link decouples this layer
# from the previous one so BuildKit can reuse the go.mod/go.sum download
# layer's cache independent of source-tree churn.
COPY --link . .

RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.buildVersion=${BUILD_VERSION}" \
    -o /out/group-mapping \
    ./cmd/group-mapping

########################################
# Stage: runtime
########################################
# distroless/static-debian13:nonroot ships no shell, no package manager, and
# already includes a minimal set of CA certificates plus a preconfigured
# "nonroot" user/group (uid/gid 65532). This is sufficient for a statically
# linked (CGO_ENABLED=0) Go binary that only needs outbound TLS.
#
# Debian 13, not 12: the newest static-debian12 image still ships tzdata
# 2026b, which fails CI's Trivy gate on the fixed advisory DLA-4792-1
# (UNKNOWN severity counts there). platform-events made the same move.
#
# If a fallback base image without bundled CA certs is ever substituted here
# (e.g. gcr.io/distroless/base-debian13 without the "-nonroot" cert bundle,
# or a scratch image), CA certificates would need to be copied explicitly:
#   COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
FROM gcr.io/distroless/static-debian13:nonroot@sha256:e2e927ec666bae08560abb3c55d0659eceabb657f56b6782ab500a9fc7f555e3 AS runtime

ARG BUILD_VERSION=dev
ENV BUILD_VERSION=${BUILD_VERSION}

LABEL org.opencontainers.image.title="group-mapping-jit-config" \
      org.opencontainers.image.description="Keycloak-group to department/tenant role JIT provisioning service for the IAM stack" \
      org.opencontainers.image.source="https://github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping" \
      org.opencontainers.image.vendor="BCBP Solutions" \
      org.opencontainers.image.licenses="Proprietary" \
      org.opencontainers.image.base.name="gcr.io/distroless/static-debian13:nonroot" \
      org.opencontainers.image.revision="${BUILD_VERSION}"

WORKDIR /

COPY --from=builder /out/group-mapping /group-mapping
# Patched CA bundle over distroless's. The pinned distroless static-debian13
# image (still the latest upstream, checked 2026-10-21) ships ca-certificates
# 20250419; 20250419+deb13u1 (DSA-6572-1, Debian 12 equivalent DLA-4845-1)
# removes two distrusted roots, Comodo "AAA Certificate Services" and
# "emSign ECC Root CA - G3", and the Go binary trusts exactly this file for
# every outbound TLS connection. The golang:1.26.10-bookworm builder already
# ships ca-certificates 20250419~deb12u2 with both roots removed (verified:
# 148 certs, vs distroless's 150). Drop this COPY and the .trivyignore entry
# once distroless ships deb13u1.
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

USER nonroot:nonroot

# 8080 public API + probes, 8081 internal GM-I1 listener (INTERNAL_HTTP_PORT),
# 9090 /metrics.
EXPOSE 8080 8081 9090

ENTRYPOINT ["/group-mapping"]
