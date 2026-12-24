SHELL := /bin/sh
.SHELLFLAGS := -eu -c

# ---------------------------------------------------------------------------
# group-mapping-jit-config build tooling
#
# Structured to mirror the sibling iam-org-membership service's Makefile
# conventions (config block, .env sourcing, tidy/fmt-check/vet/lint/test-ci
# pipeline, per-suite test targets, coverage, docker-up/down, godoc,
# pin-base-images, swag, schema-gov, metrics-lint) so switching between IAM
# repos feels the same. What does not apply here is omitted: there is no
# reconciler binary, no mock servers, and no Glue registration
# (schema-register/verify/prune), because this service publishes no events —
# see README.md for what it does and does not do.
# ---------------------------------------------------------------------------

# -----------------------------
# CONFIG
# -----------------------------
-include .env

APP_NAME      ?= group-mapping
APP_ENV       ?= dev
GO            ?= go
BUILD_VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

# Private modules (platform-gincommon/-events/-pgcommon) — resolved via SSH
# (git@github.com:) using the global URL rewrite. No tokens needed for local
# dev; an SSH key registered with the BCBP-SOLUTIONS-FZC-LLC org is required.
export GOPRIVATE  ?= github.com/BCBP-SOLUTIONS-FZC-LLC/*
export GONOSUMDB  ?= github.com/BCBP-SOLUTIONS-FZC-LLC/*

# Docker socket for testcontainers-go (Mac Docker Desktop uses a user socket).
DOCKER_SOCKET     := $(shell [ -S /Users/$(USER)/.docker/run/docker.sock ] && echo unix:///Users/$(USER)/.docker/run/docker.sock || echo unix:///var/run/docker.sock)
export DOCKER_HOST ?= $(DOCKER_SOCKET)

export APP_NAME APP_ENV BUILD_VERSION

MODULE    := github.com/bcbp/group-mapping-jit-config
BINARY    := group-mapping
CMD_PKG   := ./cmd/group-mapping
BUILD_DIR := bin
GOFLAGS   ?=
LDFLAGS   := -s -w -X main.buildVersion=$(BUILD_VERSION)
IMAGE     ?= group-mapping-jit-config:latest

ALL_TEST_TAGS := integration,rls,e2e

# Test package groups — this service separates suites by build tag/
# directory (integration / rls / e2e) rather than by name pattern.
TEST_INTEGRATION_PKGS := ./test/integration/...
TEST_RLS_PKGS         := ./test/rls/...
TEST_E2E_PKGS         := ./test/e2e/...

# Unlike iam-org-membership there is no separate test/unit/ directory here:
# every white-box (package-internal) test is colocated under internal/**,
# so plain "./..." already IS the unit-test surface — integration/rls/e2e
# contribute "no test files" to an untagged run since their *_test.go files
# are all //go:build-gated.
TEST_UNIT_PKGS := ./...

COVER_PKG_LIST := $(shell $(GO) list ./internal/... 2>/dev/null | tr '\n' ',' | sed 's/,$$//')

.PHONY: all setup install-hooks help godoc pin-base-images \
        tidy fmt fmt-check vet mod-verify vuln-check trivy lint \
        build run clean \
        test test-unit test-integration test-rls test-e2e test-smoke \
        _test-unit-plain _test-integration-plain _test-rls-plain \
        race _race-unit _race-integration _race-rls _race-e2e \
        test-ci _test-unit-cov _test-integration-cov _test-rls-cov _merge-coverage \
        cover cover-func \
        docker-build docker-push docker-up docker-down compose-up compose-down \
        swag swag-check metrics-check metrics-inventory metrics-lint schema-pull extract-schemas schema-validate docs-serve \
        generate ci

all: build

# -----------------------------
# SETUP
# -----------------------------

setup:
	@test -f .env || cp .env.example .env
	@mkdir -p .git/hooks
	@test -f .githooks/pre-commit && cp .githooks/pre-commit .git/hooks/pre-commit && chmod +x .git/hooks/pre-commit || true
	@test -f .githooks/pre-push && cp .githooks/pre-push .git/hooks/pre-push && chmod +x .git/hooks/pre-push || true
	@echo "Environment ready (.env)"

install-hooks:
	@mkdir -p .git/hooks
	@cp .githooks/pre-commit .git/hooks/pre-commit
	@cp .githooks/pre-push .git/hooks/pre-push
	@chmod +x .git/hooks/pre-commit .git/hooks/pre-push
	@echo "Installed git hooks"

godoc:
	@echo "Starting pkgsite at http://localhost:8080 — press Ctrl-C to stop"
	$(GO) run golang.org/x/pkgsite/cmd/pkgsite@latest -open .

# pin-base-images: fetch and pin the current SHA digests for Dockerfile base
# images. Writes the digests both to the Dockerfile FROM lines and to
# .docker-digests (a checked-in provenance record). CI can verify the two
# match.
pin-base-images:
	@echo "Fetching SHA digests for Dockerfile base images..."
	@GOLANG_DIGEST=$$(docker buildx imagetools inspect golang:1.27.5-bookworm --format '{{.Manifest.Digest}}') && \
	 DISTROLESS_DIGEST=$$(docker buildx imagetools inspect gcr.io/distroless/static-debian13:nonroot --format '{{.Manifest.Digest}}') && \
	 sed -E -i.bak \
	   -e "s|FROM golang:1\.27\.5-bookworm(@sha256:[a-f0-9]+)?|FROM golang:1.27.5-bookworm@$$GOLANG_DIGEST|" \
	   -e "s|FROM gcr\.io/distroless/static-debian13:nonroot(@sha256:[a-f0-9]+)?|FROM gcr.io/distroless/static-debian13:nonroot@$$DISTROLESS_DIGEST|" \
	   Dockerfile && rm -f Dockerfile.bak && \
	 echo "golang:1.27.5-bookworm $$GOLANG_DIGEST" > .docker-digests && \
	 echo "gcr.io/distroless/static-debian13:nonroot $$DISTROLESS_DIGEST" >> .docker-digests && \
	 echo "Digests written to .docker-digests — commit both Dockerfile and .docker-digests"

help:
	@echo "Available commands:"
	@echo "  make setup           - copy .env.example to .env if missing; install .githooks/pre-commit + pre-push"
	@echo "  make install-hooks   - install .githooks/pre-commit + pre-push into .git/hooks"
	@echo "  make tidy            - go mod tidy"
	@echo "  make fmt             - format source with gofmt"
	@echo "  make fmt-check       - verify gofmt formatting (mirrors CI)"
	@echo "  make vet             - go vet (default build + every test build tag)"
	@echo "  make lint            - run golangci-lint (via go tool)"
	@echo "  make audit-typecheck - platform-audit audittypecheck: emitted entry types vs Audit Log's taxonomy (warnings)"
	@echo "  make arch-lint       - run go-arch-lint against .go-arch-lint.yml"
	@echo "  make mod-verify      - go mod verify"
	@echo "  make vuln-check      - govulncheck on cmd/ + internal/"
	@echo "  make trivy           - build the image and Trivy-scan it like CI (CRITICAL/HIGH/UNKNOWN, fixed only); run by .githooks/pre-push"
	@echo "  make test            - unit + integration + rls tests, in parallel (requires Docker)"
	@echo "  make test-unit       - unit tests only (no Docker required)"
	@echo "  make test-integration- integration tests: Postgres+Valkey via Testcontainers (requires Docker)"
	@echo "  make test-rls        - Postgres Row-Level-Security tests via Testcontainers (requires Docker)"
	@echo "  make test-e2e        - end-to-end tests: Postgres+Valkey via Testcontainers (requires Docker)"
	@echo "  make test-smoke      - CI-only image gate: size <=200MB + startup checks (requires a local docker image tagged group-mapping-ci-test)"
	@echo "  make race            - all four suites with -race, in parallel (requires Docker)"
	@echo "  make test-ci         - race + coverage, merged into coverage.out (used in CI, requires Docker)"
	@echo "  make cover           - coverage HTML report"
	@echo "  make cover-func      - coverage summary by function"
	@echo "  make run             - run the service locally (go run), sourcing .env if present"
	@echo "  make build           - compile the group-mapping binary to bin/"
	@echo "  make ci              - tidy + fmt-check + vet + lint + arch-lint + test-ci + build"
	@echo "  make docker-build    - build the container image (IMAGE=repo:tag to override)"
	@echo "  make docker-push     - push the container image"
	@echo "  make docker-up       - start local Postgres + Valkey + floci + floci-ui (for \`make run\` against a live stack)"
	@echo "  make docker-down     - stop containers started by docker-up/compose-up"
	@echo "  make compose-up      - start the full local dev stack (postgres, valkey, service — migrations run in-process at startup)"
	@echo "  make compose-down    - stop and remove the local dev stack, including volumes"
	@echo "  make swag            - regenerate docs/swagger/ from handler annotations"
	@echo "  make swag-check      - fail if Swagger regeneration would change docs/swagger/ (CI drift gate)"
	@echo "  make metrics-check   - observability-standard gate: metric inventory vs registry, and every rule/dashboard/HPA reference"
	@echo "  make metrics-lint    - platform-gincommon metricslint: a real /metrics scrape + rule/dashboard references (same script CI runs)"
	@echo "  make metrics-inventory - regenerate docs/observability/metric-registry.md from the inventory, registry mirror and rules"
	@echo "  make schema-pull     - pull the schema-gov Docker image"
	@echo "  make extract-schemas - derive internal/adapter/inbound/consumer/schemas/*.json from api/asyncapi.yaml (schema-gov)"
	@echo "  make schema-validate - extract, then validate AsyncAPI + embedded schemas (schema-gov; Docker, no AWS)"
	@echo "  make docs-serve      - run the service and print the doc URLs (/, /swagger, /asyncapi.yaml)"
	@echo "  make godoc           - serve local godoc/pkgsite at http://localhost:8080"
	@echo "  make pin-base-images - fetch + pin SHA digests for Dockerfile base images"
	@echo "  make generate        - run any go:generate directives (currently none)"
	@echo "  make clean           - remove build artifacts and coverage output"

# -----------------------------
# GO BASICS
# -----------------------------

tidy:
	$(GO) mod tidy

fmt:
	gofmt -s -w .

fmt-check:
	@unformatted=$$(gofmt -l cmd/ internal/ test/ 2>/dev/null); \
	if [ -n "$$unformatted" ]; then \
		echo "FAIL: unformatted files:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi
	@echo "gofmt: all files formatted"

vet:
	$(GO) vet ./...
	$(GO) vet -tags=$(ALL_TEST_TAGS) ./...

mod-verify:
	$(GO) mod verify

vuln-check:
	$(GO) tool govulncheck ./cmd/... ./internal/...

# trivy: local mirror of ci.yml's "Trivy CVE scan" gate — build the amd64
# image, then fail on CRITICAL/HIGH/UNKNOWN CVEs that have a fix (.trivyignore
# applies automatically). The Dockerfile needs the go_private_token build
# secret: GO_PRIVATE_TOKEN from the environment, else `gh auth token`.
TRIVY_IMAGE ?= group-mapping-trivy
GO_PRIVATE_TOKEN ?= $(shell gh auth token 2>/dev/null)
export GO_PRIVATE_TOKEN

trivy:
	@command -v trivy >/dev/null || { echo "trivy not found (brew install trivy)"; exit 1; }
	@test -n "$$GO_PRIVATE_TOKEN" || { echo "GO_PRIVATE_TOKEN is empty: export it or run 'gh auth login'"; exit 1; }
	docker build --platform linux/amd64 \
	  --secret id=go_private_token,env=GO_PRIVATE_TOKEN \
	  -t $(TRIVY_IMAGE) .
	trivy image --severity CRITICAL,HIGH,UNKNOWN --ignore-unfixed --exit-code 1 $(TRIVY_IMAGE)

lint:
	$(GO) tool golangci-lint run ./...
	$(GO) tool golangci-lint run --build-tags=$(ALL_TEST_TAGS) ./...

# metrics-lint: platform-gincommon's metricslint over a real /metrics scrape
# and the alert/dashboard references (same script CI runs; mirrors
# iam-org-membership).
metrics-lint:
	bash .github/scripts/metricslint.sh

# validate-metrics: namespace classification, naming conventions, required
# gincommon constructors, prohibited high-cardinality labels, canonical names
# in monitoring YAML. Mirrors iam-tender-acl's own gate.
.PHONY: validate-metrics
validate-metrics:
	bash scripts/validate_metrics.sh

# validate-events: no raw AWS SDK calls, events.NewSQSConsumer wiring,
# codec injection, handler signatures, inbox dedup via platform-events, zero
# outbound publishing (GM-EVT-1). Mirrors iam-tender-acl's own gate.
.PHONY: validate-events
validate-events:
	bash scripts/validate_events.sh

# platform-audit's audittypecheck (go.mod tool): every audit entry type the
# code emits against Audit Log's taxonomy as the library pins it. Offline;
# warnings (GitHub annotations), exit 0 — audittest.RequireKnownTypes in the
# integration suite is the blocking check.
.PHONY: audit-typecheck
audit-typecheck:
	go tool audittypecheck -source-service iam-group-mapping ./...

# arch-lint: enforce .go-arch-lint.yml component boundaries — the same script
# CI runs (validate-test.yml).
.PHONY: arch-lint
arch-lint:
	bash .github/scripts/arch-lint.sh

# -----------------------------
# BUILD / RUN
# -----------------------------

build:
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 $(GO) build $(GOFLAGS) -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) $(CMD_PKG)
	$(GO) build -tags=$(ALL_TEST_TAGS) ./...

run:
	@-lsof -ti :$${HTTP_PORT:-8080} | xargs kill -9 2>/dev/null; true
	@if [ -f .env ]; then set -a && . ./.env && set +a && $(GO) run $(CMD_PKG); else $(GO) run $(CMD_PKG); fi

clean:
	rm -rf $(BUILD_DIR) .coverage
	rm -f coverage.out coverage.html

# -----------------------------
# TESTS
# -----------------------------

.coverage:
	@mkdir -p .coverage

test:
	$(MAKE) -j3 _test-unit-plain _test-integration-plain _test-rls-plain

_test-unit-plain:
	$(GO) test $(TEST_UNIT_PKGS) -count=1 -timeout 120s
_test-integration-plain:
	$(GO) test $(TEST_INTEGRATION_PKGS) -tags=integration -count=1 -timeout 600s
_test-rls-plain:
	$(GO) test $(TEST_RLS_PKGS) -tags=rls -count=1 -timeout 600s

test-unit:
	$(GO) test $(TEST_UNIT_PKGS) -count=1 -timeout 120s -v

test-integration:
	$(GO) test $(TEST_INTEGRATION_PKGS) -tags=integration -count=1 -timeout 600s -v

test-rls:
	$(GO) test $(TEST_RLS_PKGS) -tags=rls -count=1 -timeout 600s -v

test-e2e:
	$(GO) test $(TEST_E2E_PKGS) -tags=e2e -count=1 -timeout 600s -v

test-smoke:
	bash .github/scripts/smoke-tests.sh

race:
	$(MAKE) -j4 _race-unit _race-integration _race-rls _race-e2e

_race-unit:
	$(GO) test $(TEST_UNIT_PKGS) -race -count=1 -timeout 120s
_race-integration:
	$(GO) test $(TEST_INTEGRATION_PKGS) -tags=integration -race -count=1 -timeout 600s
_race-rls:
	$(GO) test $(TEST_RLS_PKGS) -tags=rls -race -count=1 -timeout 600s
_race-e2e:
	$(GO) test $(TEST_E2E_PKGS) -tags=e2e -race -count=1 -timeout 600s

_test-unit-cov: | .coverage
	$(GO) test $(TEST_UNIT_PKGS) -race -count=1 -timeout 120s -coverpkg=$(COVER_PKG_LIST) -coverprofile=.coverage/unit.out
_test-integration-cov: | .coverage
	$(GO) test $(TEST_INTEGRATION_PKGS) -tags=integration -race -count=1 -timeout 600s -coverpkg=$(COVER_PKG_LIST) -coverprofile=.coverage/integration.out
_test-rls-cov: | .coverage
	$(GO) test $(TEST_RLS_PKGS) -tags=rls -race -count=1 -timeout 600s -coverpkg=$(COVER_PKG_LIST) -coverprofile=.coverage/rls.out

# Merge the three per-suite profiles into a single coverage.out (max-count
# strategy — any suite covering a block wins). Mirrors iam-org-membership.
_merge-coverage:
	@python3 scripts/merge_coverage.py \
	  .coverage/unit.out .coverage/integration.out .coverage/rls.out \
	  > coverage.out
	@echo "==> coverage.out merged from all suites (max-count strategy)"

test-ci: | .coverage
	$(MAKE) -j3 _test-unit-cov _test-integration-cov _test-rls-cov
	$(MAKE) _merge-coverage

cover: test-ci
	$(GO) tool cover -html=coverage.out

cover-func: test-ci
	$(GO) tool cover -func=coverage.out

# -----------------------------
# DOCKER
# -----------------------------

docker-build:
	docker build -t $(IMAGE) .

docker-push: docker-build
	docker push $(IMAGE)

docker-up:
	docker compose up -d postgres valkey floci floci-ui catalog-admin

docker-down:
	docker compose down

seed:
	@bash scripts/seed-master.sh

compose-up:
	docker compose up --build -d

compose-down:
	docker compose down -v

# Migrations live under internal/adapter/outbound/postgres/migrations/,
# embedded into the binary and applied in-process at startup via
# platform-pgcommon's migrate.Runner (see cmd/group-mapping/main.go) —
# there is no separate `make migrate-up`/`migrate-down` step. Add a new
# migration pair by hand: NNNN_description.up.sql / .down.sql.

# -----------------------------
# DOCS
# -----------------------------
# The AsyncAPI spec is hand-maintained at api/asyncapi.yaml — the single
# source of truth. The service binary embeds it exactly once via //go:embed
# in api/embed.go (mirrors iam-tender-acl's api/embed.go pattern) and every
# HTTP handler that needs it imports api.AsyncAPISpec — there is no second,
# hand-synced copy under internal/adapter/inbound/http/ to keep current, so
# there is no `docs-sync` step: editing api/asyncapi.yaml and rebuilding is
# the whole workflow. Serves:
#   /              landing page (linking every doc surface)
#   /docs          same landing page
#   /swagger       Swagger UI rendering handler-annotation-generated docs (REST — Try it out enabled; the only REST API doc surface)
#   /asyncapi.yaml raw hand-maintained AsyncAPI 3.0 spec (receive-only — TenantOffboarded)

# swag: generate the Swagger 2.0 spec from // @… annotations on handlers
# under cmd/group-mapping and internal/adapter/inbound/http, served
# interactively at /swagger via gin-swagger — the only REST API doc surface
# this service exposes (there is no hand-maintained OpenAPI spec).
# The output under docs/swagger/ is checked into the repo; CI's swag-check
# target fails a PR whose annotations drift from what's on disk.
swag:
	@echo "Generating Swagger docs..."
	$(GO) tool swag init \
	  -g swagger_info.go \
	  -d cmd/group-mapping,internal/adapter/inbound/http \
	  --output docs/swagger \
	  --parseDependency \
	  --parseInternal
	@python3 scripts/patch-swagger-extensions.py
	@echo "Swagger docs written to docs/swagger/"

swag-check:
	bash .github/scripts/check-swagger-stale.sh

# -----------------------------
# EVENT SCHEMAS (platform-schemagov)
# -----------------------------
# This service only CONSUMES TenantMembershipsPurged, so nothing is
# registered in Glue. extract derives the JSON Schema of each AsyncAPI
# *Payload into the consumer package, which embeds it to validate every
# decoded payload before Handle (validateConsumed). Never hand-edit the
# extracted JSON: change api/asyncapi.yaml, then run make schema-validate.
SCHEMA_GOV_IMAGE ?= ghcr.io/bcbp-solutions-fzc-llc/platform-schemagov:0.4
# Image is published linux/amd64 only; Apple Silicon needs this for pull/run.
SCHEMA_GOV_PLATFORM ?= linux/amd64
CONSUMED_SCHEMA_DIR := internal/adapter/inbound/consumer/schemas

schema-pull:
	docker pull --platform "$(SCHEMA_GOV_PLATFORM)" "$(SCHEMA_GOV_IMAGE)"

extract-schemas:
	docker run --rm --platform "$(SCHEMA_GOV_PLATFORM)" \
	  -v "$(CURDIR)":/workspace \
	  "$(SCHEMA_GOV_IMAGE)" extract \
	  --asyncapi   api/asyncapi.yaml \
	  --schema-dir $(CONSUMED_SCHEMA_DIR)

schema-validate: extract-schemas
	docker run --rm --platform "$(SCHEMA_GOV_PLATFORM)" \
	  -v "$(CURDIR)":/workspace \
	  "$(SCHEMA_GOV_IMAGE)" validate \
	  --asyncapi   api/asyncapi.yaml \
	  --schema-dir $(CONSUMED_SCHEMA_DIR)
	@git diff --exit-code -- $(CONSUMED_SCHEMA_DIR) || { \
	  echo "extract changed $(CONSUMED_SCHEMA_DIR): commit the regenerated schemas"; exit 1; }

# Enterprise Platform Observability Standard (docs/observability/). Also
# runs in CI via validate-chart.sh; the runtime half is
# cmd/group-mapping/metrics_contract_test.go (make test-unit). Needs PyYAML.
metrics-check:
	python3 .github/scripts/check-metrics-standard.py
	python3 .github/scripts/render-metric-registry.py --check

# Regenerate docs/observability/metric-registry.md (never hand-edit it).
metrics-inventory:
	python3 .github/scripts/render-metric-registry.py

docs-serve: run
	@echo "Docs will be available at:"
	@echo "  http://localhost:$${HTTP_PORT:-8080}/            — landing page"
	@echo "  http://localhost:$${HTTP_PORT:-8080}/swagger      — Swagger UI (REST API, the only REST doc surface)"
	@echo "  http://localhost:$${HTTP_PORT:-8080}/asyncapi.yaml — raw AsyncAPI 3.0 spec"

# -----------------------------
# CI
# -----------------------------

ci: tidy fmt-check vet lint arch-lint validate-metrics metrics-lint validate-events test-ci build

generate:
	$(GO) generate ./...
