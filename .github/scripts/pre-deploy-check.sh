#!/usr/bin/env bash
# release.yml deploy-gate — runs just before `helm upgrade`:
#
#   1. Records the currently deployed revision as PRE_REV (empty on a first
#      install) in GITHUB_ENV, so release-rollback.sh rolls back to exactly
#      that revision rather than "the previous one" (which, on a second call
#      or a re-run, may be the failed release itself).
#   2. Refuses a downgrade: production runs one release, and a backport tag
#      (1.2.5 after 1.3.0) would otherwise replace the newer version with
#      older code over a forward-only schema. ALLOW_DOWNGRADE=true (the
#      allow_downgrade dispatch input) overrides, loudly.
#
# Only "release: not found" means a first install; any other helm error
# (cluster unreachable, auth) fails the job before anything is deployed.
#
# Env: NAMESPACE, VERSION (X.Y.Z being deployed), ALLOW_DOWNGRADE, GITHUB_ENV.
set -euo pipefail

semver_core() {
  local v="${1#v}"
  if [[ "$v" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)(-.*)?$ ]]; then
    echo "${BASH_REMATCH[1]} ${BASH_REMATCH[2]} ${BASH_REMATCH[3]}"
  fi
}

# semver_lt a b → exit 0 when a < b (compares X.Y.Z; pre-release ignored).
semver_lt() {
  local a b i
  read -r -a a <<<"$(semver_core "$1")"
  read -r -a b <<<"$(semver_core "$2")"
  for i in 0 1 2; do
    if [ "${a[$i]}" -lt "${b[$i]}" ]; then return 0; fi
    if [ "${a[$i]}" -gt "${b[$i]}" ]; then return 1; fi
  done
  return 1
}

if ! status=$(helm status group-mapping --namespace="$NAMESPACE" -o json 2>&1); then
  if grep -q 'release: not found' <<<"$status"; then
    echo "First install — no deployed revision."
    echo "PRE_REV=" >> "$GITHUB_ENV"
    exit 0
  fi
  echo "::error::Could not read the deployed release (not a first install):"
  echo "$status"
  exit 1
fi

pre_rev=$(jq -r '.version' <<<"$status")
echo "PRE_REV=${pre_rev}" >> "$GITHUB_ENV"
deployed=$(helm get values group-mapping --namespace="$NAMESPACE" --all -o json | jq -r '.image.tag // empty')
echo "Deployed: revision ${pre_rev}, image.tag=${deployed:-unknown}; deploying ${VERSION}."

if [ -z "$(semver_core "${deployed:-}")" ] || [ -z "$(semver_core "$VERSION")" ]; then
  echo "::warning title=Downgrade check skipped::cannot compare '${deployed:-}' with '${VERSION}' as X.Y.Z versions."
  exit 0
fi
if semver_lt "$VERSION" "$deployed"; then
  if [ "${ALLOW_DOWNGRADE:-false}" = "true" ]; then
    echo "::warning title=DOWNGRADE::Deploying ${VERSION} over the newer ${deployed} (allow_downgrade=true). Migrations are forward-only: the older code must be compatible with the current schema."
    exit 0
  fi
  echo "::error title=Downgrade refused::${VERSION} is older than the deployed ${deployed}. A backport tag must not replace a newer production release; re-run with allow_downgrade=true only if that is intended."
  exit 1
fi
