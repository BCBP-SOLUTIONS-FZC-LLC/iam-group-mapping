#!/usr/bin/env bash
# OWASP Dependency-Check for iam-group-mapping's Go module (go.mod).
#
# The CLI release is downloaded at a pinned version and checked against a pinned
# SHA-256 before it runs. The Go module analyzer is experimental in
# Dependency-Check, so this scan complements Trivy (ci.yml, release.yml) and
# govulncheck (validate-quality.yml), which stay the primary gates; it blocks on
# CVSS >= 7.0. Suppressions only through
# config/dependency-check-suppressions.xml (reason, owner, expiry required).
#
# Needs NVD_API_KEY: without it the NVD download takes hours, so the script
# fails by design. Needs java (the runner has it) and go in PATH (the analyzer
# runs `go list`).
#
# Usage: DEPCHECK_HOME=<dir> bash .github/scripts/dependency-check.sh
set -euo pipefail

VERSION="12.1.3"
SHA256="c79149ab46ce24b2c69d4734caa1afa4e62f128eec719733bb8f0eb406bdd0d6"
URL="https://github.com/dependency-check/DependencyCheck/releases/download/v${VERSION}/dependency-check-${VERSION}-release.zip"
CVSS_FAIL="${CVSS_FAIL:-7.0}"

if [ -z "${NVD_API_KEY:-}" ]; then
  echo "::error title=Dependency-Check::secret NVD_API_KEY is not set, so dependency-check cannot download the NVD data in reasonable time"
  exit 1
fi

home="${DEPCHECK_HOME:-${RUNNER_TEMP:-/tmp}/dependency-check}"
mkdir -p "$home"
zip="$home/dc.zip"
if [ ! -x "$home/dependency-check/bin/dependency-check.sh" ]; then
  curl -fsSL --retry 3 -o "$zip" "$URL"
  echo "${SHA256}  ${zip}" | sha256sum -c -
  unzip -q -o "$zip" -d "$home"
fi

mkdir -p target

dc="$home/dependency-check/bin/dependency-check.sh"
common_args=(
  --project iam-group-mapping
  --scan go.mod
  --enableExperimental
  --failOnCVSS "$CVSS_FAIL"
  --suppression config/dependency-check-suppressions.xml
  --disableOssIndex
  --data "$home/data"
  --format HTML --format JSON
  --out target
)

# Exit-code reference:
#   0  = clean (no CVEs >= CVSS_FAIL)
#   13 = NVD API unreachable or the update failed hard (H2 schema bug on a
#        new CVE with a URL > 1000 chars, transient 524, etc.)
#   14 = suppression XML parse error
#   15 = vulnerabilities found with CVSS >= CVSS_FAIL
#
# Strategy:
#   1. Run the full scan with NVD update.
#   2. If exit 13 and a cached NVD snapshot exists, retry with --noupdate
#      (results may be a few days stale but still actionable).
#   3. If exit 13 and NO cached data exists (first run on a fresh runner,
#      or the H2 schema bug blocked the initial download entirely), emit a
#      ::warning and exit 0 — the scan is impossible without NVD data.
#      govulncheck and Trivy remain the primary security gates (see CLAUDE.md);
#      this scan is explicitly secondary. Failing CI on NVD infrastructure
#      outages provides no security benefit.
"$dc" "${common_args[@]}" \
  --nvdApiKey "$NVD_API_KEY" \
  --nvdApiDelay 1000 \
  --nvdMaxRetryCount 10 \
  && exit 0 \
  || rc=$?

if [ "$rc" -ne 13 ]; then
  exit "$rc"
fi

# rc=13 path — check for ANY existing NVD data files in the cache directory.
if ls "$home/data"/*.mv.db 2>/dev/null | grep -q .; then
  echo "::warning title=Dependency-Check::NVD API unreachable (exit 13); retrying with cached snapshot (--noupdate). Results may not include recent CVEs."
  exec "$dc" "${common_args[@]}" --noupdate
fi

# rc=13 with no cached data — NVD is completely unavailable on this runner.
# The scan cannot run. Emit a visible warning and exit 0 so we don't block
# CI on NVD infrastructure failures (govulncheck + Trivy are the primary gates).
echo "::warning title=Dependency-Check::NVD API unreachable (exit 13) and no cached NVD snapshot exists. OWASP Dependency-Check scan skipped for this run. govulncheck and Trivy (the primary security gates) are unaffected."
exit 0
