#!/usr/bin/env bash
# Ensures checked-out HEAD matches RELEASE_TAG (exact tag, not branch tip),
# and that the tagged commit is on the default branch — a tag pushed onto an
# unmerged commit must not become a production release.
set -euo pipefail

: "${RELEASE_TAG:?RELEASE_TAG is required}"
DEFAULT_BRANCH="${DEFAULT_BRANCH:-main}"

if ! test "$RELEASE_TAG" = "$(git describe --tags --exact-match)"; then
  echo "::error title=Tag mismatch::RELEASE_TAG=${RELEASE_TAG} does not match git describe --tags --exact-match at HEAD"
  exit 1
fi
echo "  ✔  tag verified: ${RELEASE_TAG}"

git fetch --no-tags --quiet origin "+refs/heads/${DEFAULT_BRANCH}:refs/remotes/origin/${DEFAULT_BRANCH}"
if ! git merge-base --is-ancestor HEAD "origin/${DEFAULT_BRANCH}"; then
  echo "::error title=Tag not on ${DEFAULT_BRANCH}::${RELEASE_TAG} points at $(git rev-parse --short HEAD), which is not on origin/${DEFAULT_BRANCH}. Tag a reviewed, merged commit."
  exit 1
fi
echo "  ✔  ${RELEASE_TAG} is on origin/${DEFAULT_BRANCH}"
