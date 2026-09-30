#!/usr/bin/env bash
# release.yml deploy-gate — when the mesh is enabled for this release, every
# Running (non-terminating) app pod must carry an istio-proxy container:
# a regular sidecar, or a native sidecar (init container with
# restartPolicy: Always). A pod without one is not covered by the
# PeerAuthentication / AuthorizationPolicy the chart rendered — GM-I1 would
# be reachable without mTLS identity checks. Fails → rollback.
#
# "Mesh enabled" mirrors the chart's group-mapping.meshEnabled helper:
# mesh.enabled OR mesh.authorizationPolicy.enabled OR
# mesh.peerAuthentication.enabled, read from the deployed release's computed
# values.
#
# Env: NAMESPACE.
set -euo pipefail
here=$(dirname "$0")

vals=$(helm get values group-mapping --namespace="$NAMESPACE" --all -o json)
mesh=$(jq -r '(.mesh.enabled // false) or (.mesh.authorizationPolicy.enabled // false) or (.mesh.peerAuthentication.enabled // false)' <<<"$vals")
if [ "$mesh" != "true" ]; then
  echo "Mesh not enabled for this release — no sidecar assertion."
  exit 0
fi

pods=$(kubectl get pods --namespace="$NAMESPACE" \
  -l app.kubernetes.io/name=group-mapping,app.kubernetes.io/instance=group-mapping \
  --field-selector=status.phase=Running -o json)
total=$(jq '[.items[] | select(.metadata.deletionTimestamp == null)] | length' <<<"$pods")
missing=$(jq -r '
  .items[]
  | select(.metadata.deletionTimestamp == null)
  | select(
      ([.spec.containers[]?.name] | index("istio-proxy")) == null
      and ([.spec.initContainers[]? | select(.name == "istio-proxy" and .restartPolicy == "Always")] | length) == 0
    )
  | .metadata.name' <<<"$pods")

if [ "$total" -eq 0 ]; then
  echo "::error::Mesh enabled but no Running group-mapping pods found in ${NAMESPACE} — cannot verify sidecar injection; rolling back"
  bash "$here/release-rollback.sh"
  exit 1
fi
if [ -n "$missing" ]; then
  echo "::error::Mesh enabled but these Running pods have no istio-proxy container (sidecar injection did not happen — check the injector webhook, mesh.revision, and namespace/pod injection labels). The mesh policies do not protect them; rolling back:"
  echo "$missing"
  bash "$here/release-rollback.sh"
  exit 1
fi
echo "All ${total} Running group-mapping pods carry an istio-proxy container."
