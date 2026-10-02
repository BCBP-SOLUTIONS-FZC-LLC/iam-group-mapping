#!/usr/bin/env bash
# release.yml deploy-gate — roll the group-mapping release back after a
# failed post-deploy check. Uses helm rollback so Helm's release history
# stays consistent (kubectl rollout undo bypasses the Helm state machine and
# leaves later helm upgrades working from the wrong baseline).
#
# Rolls back to PRE_REV — the revision recorded by pre-deploy-check.sh just
# before this run's upgrade — not to "the previous revision". A first
# install (PRE_REV empty) is uninstalled, which is what
# --rollback-on-failure does for a failed install.
#
# Idempotent: deploy-gate calls it from the failing check and again from its
# final `if: failure() || cancelled()` step. It does nothing when the
# current revision is no longer this run's (DEPLOYED_REV, recorded after the
# upgrade) or the release is gone. Only helm's "release: not found" counts
# as gone; any other error (cluster unreachable, auth) is retried, then
# fails loudly — a safety net that silently does nothing on a transient
# API error would leave the suspect release serving.
#
# Env: NAMESPACE, PRE_REV, DEPLOYED_REV (recorded after the upgrade; if
# empty, falls back to comparing image.digest with IMAGE_DIGEST).
set -euo pipefail

status=""
for attempt in 1 2 3 4 5; do
  if status=$(helm status group-mapping --namespace="$NAMESPACE" -o json 2>&1); then
    break
  fi
  if grep -q 'release: not found' <<<"$status"; then
    echo "Release group-mapping not found in ${NAMESPACE} — nothing to roll back (already uninstalled)."
    exit 0
  fi
  echo "::warning::helm status failed (attempt ${attempt}/5): ${status}"
  if [ "$attempt" -eq 5 ]; then
    echo "::error title=Rollback could not run::cannot read the release after 5 attempts — ROLL BACK BY HAND: helm rollback group-mapping ${PRE_REV:-<previous>} -n ${NAMESPACE} (or helm uninstall on a first install)."
    exit 1
  fi
  sleep $((attempt * 5))
done

cur_rev=$(jq -r '.version' <<<"$status")
if [ -n "${DEPLOYED_REV:-}" ]; then
  if [ "$cur_rev" != "$DEPLOYED_REV" ]; then
    echo "Current revision ${cur_rev} is not this run's (${DEPLOYED_REV}) — already rolled back; nothing to do."
    exit 0
  fi
else
  : "${IMAGE_DIGEST:?IMAGE_DIGEST is required when DEPLOYED_REV was not recorded}"
  deployed=$(helm get values group-mapping --namespace="$NAMESPACE" --all -o json | jq -r '.image.digest // empty')
  if [ "$deployed" != "$IMAGE_DIGEST" ]; then
    echo "Deployed digest (${deployed:-none}) is not this release's (${IMAGE_DIGEST}) — already rolled back; nothing to do."
    exit 0
  fi
fi

if [ -z "${PRE_REV:-}" ]; then
  echo "::warning title=First install uninstalled::The first install failed a post-deploy check — uninstalling the release. This also removes the chart's ServiceAccount (IRSA binding), NetworkPolicies, PrometheusRule (all GroupMapping* alerts) and ServiceMonitor; the migrated schema stays (migrations are forward-only). Re-run the release once the cause is fixed."
  helm uninstall group-mapping --namespace="$NAMESPACE" --wait --timeout=10m
else
  helm rollback group-mapping "$PRE_REV" --namespace="$NAMESPACE" --wait --timeout=10m
fi
