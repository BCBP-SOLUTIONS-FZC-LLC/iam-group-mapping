#!/usr/bin/env bash
# release.yml promote — point the release tags at the deployed digest.
#
#   X.Y.Z (the exact version) — always created (the job's previous step has
#       already refused to move an existing X.Y.Z to a different digest).
#   X.Y, X, latest (floating) — moved ONLY when VERSION is semver-greater
#       than (or equal to, i.e. a re-run) the version the tag currently
#       points at, read from that image's org.opencontainers.image.version
#       label (docker/metadata-action sets it on every release build). So a
#       patch on an older line (1.2.5 after 1.3.0) creates 1.2.5 and moves
#       1.2, but leaves 1 and latest on 1.3.0. A floating tag that does not
#       exist yet is created. If the current version cannot be determined
#       (inspect error, no/unparseable label), the tag is left where it is
#       with a ::warning:: — never moved on a guess.
#
# Env: IMAGE_NAME, DIGEST, VERSION (X.Y.Z, no leading v), TAGS (newline-
# separated full refs from docker/metadata-action).
set -euo pipefail

# semver_core <v> → "MAJOR MINOR PATCH" for a plain X.Y.Z (optional leading
# v); empty for anything else (pre-release, build metadata, garbage).
semver_core() {
  local v="${1#v}"
  if [[ "$v" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]; then
    echo "${BASH_REMATCH[1]} ${BASH_REMATCH[2]} ${BASH_REMATCH[3]}"
  fi
}

# semver_ge <a> <b> → exit 0 when a >= b (both plain X.Y.Z).
semver_ge() {
  local a b
  read -r -a a <<<"$(semver_core "$1")"
  read -r -a b <<<"$(semver_core "$2")"
  local i
  for i in 0 1 2; do
    if [ "${a[$i]}" -gt "${b[$i]}" ]; then return 0; fi
    if [ "${a[$i]}" -lt "${b[$i]}" ]; then return 1; fi
  done
  return 0
}

# current_version <ref> → prints the version label of the image <ref> points
# at; returns 2 when the tag does not exist, 1 when undeterminable.
current_version() {
  local out
  if ! out=$(docker buildx imagetools inspect "$1" --format '{{json .Image}}' 2>&1); then
    if grep -qiE 'not found|manifest unknown|name unknown' <<<"$out"; then
      return 2
    fi
    echo "$out" >&2
    return 1
  fi
  # .Image is one config for a single-platform manifest, or a map of
  # platform → config for an index; take the first version label found.
  jq -r '[.. | objects | .config? // empty | .Labels? // empty
          | .["org.opencontainers.image.version"]? // empty] | first // empty' <<<"$out" 2>/dev/null || return 1
}

# A pre-release (X.Y.Z-rc.N) gets only its exact tag from metadata-action;
# should a floating tag ever appear for one, it is not ordered — skipped.
plain=$(semver_core "$VERSION")

exact="${IMAGE_NAME}:${VERSION}"
args=(-t "$exact")
applied=("$exact")
while IFS= read -r tag; do
  [ -n "$tag" ] || continue
  [ "$tag" = "$exact" ] && continue
  if [ -z "$plain" ]; then
    echo "::warning title=Floating tag not moved::${tag} — ${VERSION} is not a plain X.Y.Z release; leaving it unchanged."
    continue
  fi
  rc=0
  cur=$(current_version "$tag") || rc=$?
  if [ "$rc" -eq 2 ]; then
    echo "${tag}: does not exist yet — creating it at ${VERSION}."
  elif [ "$rc" -ne 0 ] || [ -z "$(semver_core "${cur:-}")" ]; then
    echo "::warning title=Floating tag not moved::${tag} — could not determine the version it currently points at (label org.opencontainers.image.version='${cur:-}'); leaving it unchanged. Move it by hand if ${VERSION} should be the newest."
    continue
  elif semver_ge "$VERSION" "$cur"; then
    echo "${tag}: ${cur} -> ${VERSION}"
  else
    echo "::notice title=Floating tag kept::${tag} stays on ${cur} (newer than ${VERSION})."
    continue
  fi
  args+=(-t "$tag")
  applied+=("$tag")
done <<< "$TAGS"

docker buildx imagetools create "${args[@]}" "${IMAGE_NAME}@${DIGEST}"
for tag in "${applied[@]}"; do
  got=$(docker buildx imagetools inspect "$tag" --format '{{json .Manifest}}' | jq -r .digest)
  if [ "$got" != "$DIGEST" ]; then
    echo "::error::Tag ${tag} resolves to ${got}, expected deployed digest ${DIGEST}"
    exit 1
  fi
  echo "${tag} -> ${DIGEST}"
done
