#!/usr/bin/env bash
# Image size + startup gate smoke tests for the CI-built Docker image.
# Invoked by ci.yml (keeps shell operators out of inline YAML run blocks).
set -euo pipefail

echo "::group::Image size check (linux/amd64)"
# arm64 is typically within ±5 MB of amd64 for a distroless Go binary; the limit
# is deliberately generous so it catches regressions (e.g. accidentally COPYing
# third_party build artefacts or embedding test assets), not normal arch variance.
MAX_MB=200
size=$(docker image inspect group-mapping-ci-test --format='{{.Size}}')
mb=$((size / 1024 / 1024))
echo "Image size: ${mb} MB (limit: ${MAX_MB} MB)"
echo "::endgroup::"
if [ "${mb}" -gt "${MAX_MB}" ]; then
  echo "::error file=Dockerfile,title=Image size::Image is ${mb} MB, exceeds ${MAX_MB} MB limit — check COPY instructions for accidental inclusions"
  exit 1
fi

echo "::group::Exposed ports"
# The chart, NetworkPolicy and mesh rules assume exactly these listeners:
# HTTP_PORT 8080 (tenant-admin API, health), INTERNAL_HTTP_PORT 8081 (GM-I1
# only), METRICS_PORT 9090. A positive "serves on these ports" check needs
# Postgres/Valkey/SQS, which this job does not run — the e2e suite covers
# the routing split (TestRouter_ListenersAreSeparated, test/e2e).
ports=$(docker image inspect group-mapping-ci-test --format '{{range $p, $_ := .Config.ExposedPorts}}{{$p}} {{end}}')
echo "Exposed: ${ports}"
echo "::endgroup::"
for want in 8080/tcp 8081/tcp 9090/tcp; do
  case " ${ports} " in
    *" ${want} "*) ;;
    *)
      echo "::error file=Dockerfile,title=Exposed ports::image does not EXPOSE ${want} (got: ${ports})"
      exit 1
      ;;
  esac
done

# startup_gate <description> <expected substring>... -- <docker run env args...>
# The binary must exit with EXACTLY 1 (main.go: slog.Error + os.Exit(1)) and
# print the named config-validation errors. A bare "non-zero" check would
# also pass on a crash, a missing binary (126/127), an OOM kill (137) or the
# timeout below (124) — none of which proves loadConfig's validation fired.
# timeout 10s kills the container if it hangs instead of exiting (e.g. it
# got past loadConfig and is dialling Postgres).
startup_gate() {
  local desc="$1"; shift
  local want=()
  while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do want+=("$1"); shift; done
  [ "${1:-}" = "--" ] && shift
  local out rc=0
  out=$(timeout 10s docker run --rm "$@" group-mapping-ci-test 2>&1) || rc=$?
  echo "[$desc] exit code: ${rc} (expected 1)"
  if [ "$rc" -ne 1 ]; then
    echo "::error file=cmd/group-mapping/main.go,title=Startup gate::${desc}: expected exit code 1 from config validation, got ${rc}. Output:"
    echo "$out"
    exit 1
  fi
  local w
  for w in "${want[@]}"; do
    if ! grep -qF -- "$w" <<<"$out"; then
      echo "::error file=cmd/group-mapping/config.go,title=Startup gate::${desc}: exited 1 but the output lacks the expected config-validation message '${w}'. Output:"
      echo "$out"
      exit 1
    fi
  done
  echo "[$desc] ok: ${want[*]}"
}

echo "::group::Startup gate"
# No env at all: loadConfig must reject the missing required settings.
startup_gate "missing required env" \
  "load config" "CATALOG_SERVICE_BASE_URL is required" "SQS_QUEUE_URL is required" --
# Required env present, but an unparseable boolean and an unknown
# ENVIRONMENT: strict parsing must fail startup instead of defaulting.
startup_gate "invalid bool / ENVIRONMENT" \
  "load config" "VALKEY_TLS must be a boolean" "ENVIRONMENT must be one of" -- \
  -e CATALOG_SERVICE_BASE_URL=http://catalog.invalid:8080 \
  -e SQS_QUEUE_URL=https://sqs.us-east-1.amazonaws.com/000000000000/q \
  -e VALKEY_TLS=yes -e ENVIRONMENT=prod
echo "::endgroup::"


{
  echo "### Smoke test results"
  echo "- ✅ Startup gate: binary exits 1 with the expected loadConfig errors (missing required env; invalid bool/ENVIRONMENT)"
  echo "- 📦 Image size (linux/amd64): **${mb} MB** (limit: ${MAX_MB} MB)"
  echo "- 🔍 [Security (Trivy SARIF results)](https://github.com/${GITHUB_REPOSITORY}/security/code-scanning)"
} >> "$GITHUB_STEP_SUMMARY"
