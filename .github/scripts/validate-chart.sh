#!/usr/bin/env bash
# Helm chart gate (validate-chart.yml, CI job "Validate / Chart") — also
# runnable locally with helm,
# kubeconform, promtool and python3+PyYAML on PATH:
#   bash .github/scripts/validate-chart.sh
#
#   1. helm lint --strict, default, "exposed" (ingress+JWT, mesh, dashboard)
#      and production (values-production.yaml + CI placeholder overrides)
#   2. helm template all three into $OUT
#   3. kubeconform -strict all renders — core kinds from the default
#      schema store, CRDs (Envoy Gateway, Gateway API, Istio,
#      prometheus-operator) from a commit-pinned datreeio/CRDs-catalog
#   4. promtool check rules on the rendered PrometheusRule and on the flat
#      deploy/monitoring/*.yml copies; promtool test rules on
#      deploy/monitoring/tests/*.test.yml (burn-rate / floor behaviour,
#      availability alerts)
#   5. drift check: deploy/monitoring/*.yml == the PrometheusRule rendered
#      with the production values (the flat copies carry production's
#      autoscaling.minReplicas), and every alert's runbook_url anchor exists
#      in docs/observability/runbooks.md; GM-I1 port isolation (Deployment/Service/
#      NetworkPolicy/AuthorizationPolicy) asserted on all three renders
#   6. the chart's fail() guards still fire (each render MUST fail) —
#      including REPLACE_ME on the raw values-production.yaml and every
#      strictProduction guard
#   7. Grafana dashboard: chart copy == deploy/monitoring copy; HELM_VERSION
#      in release.yml == validate-chart.yml
#   8. Enterprise Platform Observability Standard
#      (check-metrics-standard.py): namespace tiers, naming, required labels,
#      registry and label-vocabulary compliance of the metric inventory, and
#      every rule / test / dashboard / HPA metric reference against it
set -euo pipefail

CHART=deploy/helm/group-mapping
KUBE_VERSION="${KUBE_VERSION:-1.32.0}"
# CRD JSON schemas, pinned to a catalog commit so a schema change upstream
# can't flip this gate without a diff here.
CRDS_CATALOG_SHA="${CRDS_CATALOG_SHA:-ad3b08c5045129d7bb1eeffd8e61719b2c8dd1e2}"
# Release name == the fullname deploy/monitoring/*.yml assume
# (job="group-mapping"), so the drift check compares like with like.
RELEASE=group-mapping
NAMESPACE=group-mapping
OUT="${OUT:-$(mktemp -d)}"

CI_VALUES=(-f "$CHART/ci/values-ci.yaml")
EXPOSED_VALUES=("${CI_VALUES[@]}" -f "$CHART/ci/values-ci-exposed.yaml")
# The production path exactly as release.yml layers it: values-production.yaml,
# then (standing in for release-values.json + filled placeholders) the CI
# overrides. Deliberately NOT on top of values-ci.yaml.
PROD_RAW=(-f "$CHART/values-production.yaml")
PROD_VALUES=("${PROD_RAW[@]}" -f "$CHART/ci/values-production-ci-overrides.yaml")

render() {
  helm template "$RELEASE" "$CHART" --namespace "$NAMESPACE" \
    --kube-version "$KUBE_VERSION" "$@"
}

echo "── helm lint"
helm lint "$CHART" --strict --kube-version "$KUBE_VERSION" "${CI_VALUES[@]}"
helm lint "$CHART" --strict --kube-version "$KUBE_VERSION" "${EXPOSED_VALUES[@]}"
helm lint "$CHART" --strict --kube-version "$KUBE_VERSION" "${PROD_VALUES[@]}"

echo "── helm template"
render "${CI_VALUES[@]}" > "$OUT/default.yaml"
render "${EXPOSED_VALUES[@]}" > "$OUT/exposed.yaml"
render "${PROD_VALUES[@]}" > "$OUT/production.yaml"
# mesh policies enabled in the exposed render ⇒ the istiod egress rule exists.
grep -q 'port: 15012' "$OUT/exposed.yaml" || { echo "::error::exposed render (mesh enabled) has no istiod :15012 egress rule"; exit 1; }
if grep -q 'port: 15012' "$OUT/default.yaml"; then echo "::error::default render (mesh off) opened istiod egress"; exit 1; fi

echo "── GM-I1 port isolation"
# The gateway peers may reach ONLY the http port; internalCallers ONLY the
# internal port; the mesh AuthorizationPolicy mirrors the split.
python3 - "$OUT/default.yaml" "$OUT/exposed.yaml" "$OUT/production.yaml" <<'EOF'
import sys, yaml
HTTP, INTERNAL = 8080, 8081
for path in sys.argv[1:]:
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    kinds = {}
    for d in docs:
        kinds.setdefault(d["kind"], []).append(d)
    dep = [d for d in kinds["Deployment"] if d["metadata"]["name"] == "group-mapping"][0]
    c = dep["spec"]["template"]["spec"]["containers"][0]
    ports = {p["name"]: p["containerPort"] for p in c["ports"]}
    env = {e["name"]: e.get("value") for e in c["env"]}
    assert ports.get("internal") == INTERNAL, (path, ports)
    assert env.get("INTERNAL_HTTP_PORT") == str(INTERNAL), (path, "INTERNAL_HTTP_PORT")
    svc = [d for d in kinds["Service"] if d["metadata"]["name"] == "group-mapping"][0]
    assert any(p["port"] == INTERNAL and p["targetPort"] == "internal" for p in svc["spec"]["ports"]), (path, "Service internal port")
    np = [d for d in kinds["NetworkPolicy"] if d["metadata"]["name"] == "group-mapping"][0]
    for rule in np["spec"]["ingress"]:
        rports = sorted(p["port"] for p in rule.get("ports", []))
        frm = rule.get("from", [])
        gateway = any((f.get("namespaceSelector") or {}).get("matchLabels", {}).get("kubernetes.io/metadata.name") == "gateway" for f in frm)
        caller = any("iam-org-membership" in str(f) for f in frm)
        if gateway:
            assert rports == [HTTP], (path, "gateway rule must allow only the http port", rports)
        if caller:
            assert rports == [INTERNAL], (path, "internalCallers rule must allow only the internal port", rports)
        if INTERNAL in rports:
            assert caller and not gateway, (path, "internal port reachable by a non-internalCaller peer", rule)
    for ap in kinds.get("AuthorizationPolicy", []):
        for r in ap["spec"]["rules"]:
            for t in r.get("to", []):
                op = t["operation"]
                if "/internal/*" in op.get("paths", []):
                    assert op["ports"] == [str(INTERNAL)], (path, op)
                if "/api/*" in op.get("paths", []):
                    assert op["ports"] == [str(HTTP)], (path, op)
    print("ok: %s" % path)
EOF

echo "── mesh sidecar injection / lifecycle / port modes"
# Mesh renders (exposed, production) label the app pod for injection and
# carry the proxy lifecycle annotation; the default (mesh off) render does
# neither. The internal port is STRICT in every PeerAuthentication.
python3 - "$OUT/default.yaml" "$OUT/exposed.yaml" "$OUT/production.yaml" <<'EOF2'
import sys, yaml
INTERNAL, HTTP = 8081, 8080
want = {"default": None, "exposed": ("istio.io/rev", "canary"), "production": ("sidecar.istio.io/inject", "true")}
for path in sys.argv[1:]:
    name = path.rsplit("/", 1)[-1].split(".")[0]
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    dep = [d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "group-mapping"][0]
    meta = dep["spec"]["template"]["metadata"]
    labels, ann = meta.get("labels", {}), meta.get("annotations") or {}
    spec = dep["spec"]["template"]["spec"]
    c = spec["containers"][0]
    env = {e["name"]: e.get("value") for e in c["env"]}
    assert list(env).count("METRICS_PORT") == 1 and env["METRICS_PORT"] == "9090", (path, "METRICS_PORT")
    assert dep["spec"]["strategy"]["rollingUpdate"] == {"maxSurge": "25%", "maxUnavailable": 0}, (path, dep["spec"]["strategy"])
    exp = want[name]
    if exp is None:
        assert not any(k in labels for k in ("sidecar.istio.io/inject", "istio.io/rev")), (path, labels)
        assert "proxy.istio.io/config" not in ann, (path, ann)
    else:
        k, v = exp
        assert labels.get(k) == v, (path, labels)
        other = ({"sidecar.istio.io/inject", "istio.io/rev"} - {k}).pop()
        assert other not in labels, (path, labels)
        pc = yaml.safe_load(ann["proxy.istio.io/config"])
        assert pc["holdApplicationUntilProxyStarts"] is True, (path, pc)
        drain = int(pc["terminationDrainDuration"].rstrip("s"))
        assert drain >= 70 and spec["terminationGracePeriodSeconds"] > drain, (path, pc, spec["terminationGracePeriodSeconds"])
    for pa in [d for d in docs if d["kind"] == "PeerAuthentication"]:
        plm = pa["spec"]["portLevelMtls"]
        assert plm[INTERNAL]["mode"] == "STRICT", (path, plm)
        assert plm[HTTP]["mode"] in ("STRICT", "PERMISSIVE"), (path, plm)
    for ap in [d for d in docs if d["kind"] == "AuthorizationPolicy"]:
        for r in ap["spec"]["rules"]:
            for t in r.get("to", []):
                if "/internal/*" in t["operation"].get("paths", []):
                    assert r.get("from"), (path, "GM-I1 rule must require principals")
    print("ok: %s" % path)
EOF2

echo "── kubeconform"
kubeconform -strict -summary -kubernetes-version "$KUBE_VERSION" \
  -schema-location default \
  -schema-location "https://raw.githubusercontent.com/datreeio/CRDs-catalog/${CRDS_CATALOG_SHA}/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json" \
  "$OUT/default.yaml" "$OUT/exposed.yaml" "$OUT/production.yaml"

echo "── promtool check rules"
# PrometheusRule.spec is a plain Prometheus rule file once unwrapped.
python3 - "$OUT/default.yaml" "$OUT/rules.yaml" <<'EOF'
import sys, yaml
# The service's own rule only; platform-audit's vendored rule
# (<fullname>-platform-audit) is checked on its own below.
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d and d.get("kind") == "PrometheusRule"
        and not d["metadata"]["name"].endswith("-platform-audit")]
if len(docs) != 1:
    sys.exit("expected exactly one service PrometheusRule, got %d" % len(docs))
yaml.safe_dump({"groups": docs[0]["spec"]["groups"]}, open(sys.argv[2], "w"), sort_keys=False)
EOF
promtool check rules "$OUT/rules.yaml" deploy/monitoring/app-alerts.yml deploy/monitoring/slo-rules.yml

# platform-audit's rules (files/platform-audit.rules.yml, vendored verbatim
# from the library): rendered with every parameter filled, promtool-valid.
python3 - "$OUT/production.yaml" "$OUT/platform-audit-rules.yaml" <<'EOF'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d and d.get("kind") == "PrometheusRule"
        and d["metadata"]["name"].endswith("-platform-audit")]
if len(docs) != 1:
    sys.exit("expected exactly one platform-audit PrometheusRule, got %d" % len(docs))
text = yaml.safe_dump({"groups": docs[0]["spec"]["groups"]}, sort_keys=False)
for placeholder in ("<service>", "<environment>", "<mode>"):
    if placeholder in text:
        sys.exit("platform-audit rules still carry %s" % placeholder)
open(sys.argv[2], "w").write(text)
EOF
promtool check rules "$OUT/platform-audit-rules.yaml"

echo "── promtool test rules"
# Tests run against the flat copies (the drift check below proves they equal
# the chart's rules); rule_files resolve relative to each test file.
promtool test rules deploy/monitoring/tests/*.test.yml

echo "── deploy/monitoring drift"
python3 .github/scripts/check-monitoring-drift.py "$OUT/production.yaml" "$NAMESPACE"

echo "── observability standard"
# Runs on the flat rule files, which the drift check above just proved equal
# to the chart's.
python3 .github/scripts/check-metrics-standard.py
# docs/observability/metric-registry.md is generated from the same files.
python3 .github/scripts/render-metric-registry.py --check

echo "── runbook anchors"
# Every alert must carry runbook_url = <base>#<anchor>, and <anchor> must be
# the GitHub-generated id of a heading in docs/observability/runbooks.md.
python3 - "$OUT/rules.yaml" docs/observability/runbooks.md <<'EOF'
import re, sys, yaml
def anchor(h):
    # GitHub: lower-case, drop punctuation except "-"/"_", spaces -> "-".
    return re.sub(r"[^\w\- ]", "", h.strip().lower()).replace(" ", "-")
headings = {anchor(m) for m in re.findall(r"^#{1,6} (.+)$", open(sys.argv[2]).read(), re.M)}
bad = []
for g in yaml.safe_load(open(sys.argv[1]))["groups"]:
    for r in g["rules"]:
        if "alert" not in r:
            continue
        url = r.get("annotations", {}).get("runbook_url", "")
        frag = url.partition("#")[2]
        if not frag or frag not in headings:
            bad.append("%s -> %r" % (r["alert"], url))
if bad:
    print("::error title=Runbook anchors::alerts whose runbook_url has no heading in docs/observability/runbooks.md:")
    print("\n".join(bad))
    sys.exit(1)
print("every alert's runbook_url resolves to a docs/observability/runbooks.md heading")
EOF

echo "── fail() guards"
# expect_fail <description> <stderr substring> <helm template args...>
expect_fail() {
  local desc="$1" want="$2"
  shift 2
  local err
  if err=$(render "$@" 2>&1 >/dev/null); then
    echo "::error title=Chart guard::'$desc' rendered successfully — its fail() guard no longer fires"
    exit 1
  fi
  if ! grep -qF -- "$want" <<<"$err"; then
    echo "::error title=Chart guard::'$desc' failed for the wrong reason:"
    echo "$err"
    exit 1
  fi
  echo "ok: $desc"
}

expect_fail "empty networkPolicy.internalCallers" \
  "networkPolicy.internalCallers is empty" \
  "${CI_VALUES[@]}" --set-json 'networkPolicy.internalCallers=[]'
expect_fail "HTTPRoute ingress without a JWT provider" \
  "requires ingress.gateway.jwt.providers" \
  "${CI_VALUES[@]}" --set ingress.enabled=true --set ingress.gateway.name=ci-gateway
expect_fail "classic Ingress without allowUnauthenticated" \
  "ingress.type=Ingress has no gateway JWT validation" \
  "${CI_VALUES[@]}" --set ingress.enabled=true --set ingress.type=Ingress
expect_fail "JWT provider missing a trusted header mapping" \
  "must map header \"x-tenant-roles\"" \
  "${EXPOSED_VALUES[@]}" --set-json 'ingress.gateway.jwt.providers[0].claimToHeaders=[{"header":"x-user-id","claim":"sub"},{"header":"x-tenant-id","claim":"tenant_id"}]'
expect_fail "in-process migrations without a migration DSN" \
  "they get no MIGRATION_DATABASE_URL" \
  "${CI_VALUES[@]}" --set migration.enabled=false --set migration.existingSecret=
expect_fail "missing DATABASE_URL" \
  "Secret key \"DATABASE_URL\" is required" \
  "${CI_VALUES[@]}" --set secretValues.DATABASE_URL=
expect_fail "migration enabled without a DSN" \
  "neither migration.existingSecret nor migration.databaseURL is set" \
  "${CI_VALUES[@]}" --set migration.databaseURL=

expect_fail "empty SQS_QUEUE_URL" \
  "env.SQS_QUEUE_URL is empty" \
  "${CI_VALUES[@]}" --set env.SQS_QUEUE_URL=
expect_fail "empty CATALOG_SERVICE_BASE_URL" \
  "env.CATALOG_SERVICE_BASE_URL is empty" \
  "${CI_VALUES[@]}" --set env.CATALOG_SERVICE_BASE_URL=
# The committed production overlay, with only what release.yml's
# release-values.json adds (the digest): every REPLACE_ME must trip.
expect_fail "raw values-production.yaml (unfilled REPLACE_ME placeholders)" \
  "unfilled REPLACE_ME placeholder(s)" \
  "${PROD_RAW[@]}" --set image.digest=sha256:0000000000000000000000000000000000000000000000000000000000000000
expect_fail "strictProduction: empty egress peer" \
  "networkPolicy.egress.valkey.to is empty" \
  "${PROD_VALUES[@]}" --set-json 'networkPolicy.egress.valkey.to=[]'
expect_fail "strictProduction: migration.databaseURL instead of existingSecret" \
  "strictProduction: migration.databaseURL is set" \
  "${PROD_VALUES[@]}" --set migration.databaseURL=postgres://ci.invalid/db
# (migration-job.yaml's own "neither ... nor" guard may fire first — both
# name migration.existingSecret.)
expect_fail "strictProduction: no migration.existingSecret" \
  "migration.existingSecret" \
  "${PROD_VALUES[@]}" --set migration.existingSecret= --set migration.databaseURL=
expect_fail "strictProduction: no image.digest" \
  "strictProduction: image.digest is empty" \
  "${PROD_VALUES[@]}" --set image.digest=
expect_fail "strictProduction: no existingSecret" \
  "strictProduction: existingSecret is required" \
  "${PROD_VALUES[@]}" --set existingSecret= --set secretValues.DATABASE_URL=postgres://ci.invalid/db
expect_fail "strictProduction: secretValues set alongside existingSecret" \
  "strictProduction: secretValues.DATABASE_URL is set" \
  "${PROD_VALUES[@]}" --set secretValues.DATABASE_URL=postgres://ci.invalid/db
expect_fail "strictProduction: no mesh AuthorizationPolicy" \
  "strictProduction: GM-I1 (internal group resolution) has no in-process authorization" \
  "${PROD_VALUES[@]}" --set mesh.authorizationPolicy.enabled=false
expect_fail "strictProduction: PeerAuthentication not STRICT" \
  "strictProduction: GM-I1 (internal group resolution) has no in-process authorization" \
  "${PROD_VALUES[@]}" --set mesh.peerAuthentication.mode=PERMISSIVE
# The escape hatch must actually render (and drop the mesh policies).
if ! render "${PROD_VALUES[@]}" --set mesh.enabled=false --set mesh.authorizationPolicy.enabled=false \
    --set mesh.peerAuthentication.enabled=false --set mesh.acknowledgeNoMesh=true >/dev/null; then
  echo "::error title=Chart guard::strictProduction with mesh.acknowledgeNoMesh=true failed to render"
  exit 1
fi
echo "ok: strictProduction mesh.acknowledgeNoMesh escape hatch renders"
expect_fail "ingress path outside /api/" \
  "does not start with /api/" \
  "${EXPOSED_VALUES[@]}" --set-json 'ingress.hosts=[{"host":"gm.invalid","paths":[{"path":"/","pathType":"PathPrefix"}]}]'
expect_fail "ingress path /internal" \
  "does not start with /api/" \
  "${EXPOSED_VALUES[@]}" --set-json 'ingress.hosts=[{"host":"gm.invalid","paths":[{"path":"/internal","pathType":"PathPrefix"}]}]'
expect_fail "classic Ingress path outside /api/" \
  "does not start with /api/" \
  "${CI_VALUES[@]}" --set ingress.enabled=true --set ingress.type=Ingress --set ingress.gateway.allowUnauthenticated=true \
  --set-json 'ingress.hosts=[{"host":"gm.invalid","paths":[{"path":"/docs","pathType":"Prefix"}]}]'
expect_fail "env.INTERNAL_HTTP_PORT set by hand" \
  "env.INTERNAL_HTTP_PORT must not be set" \
  "${CI_VALUES[@]}" --set-string env.INTERNAL_HTTP_PORT=9999
expect_fail "env.METRICS_PORT differing from service.metricsPort" \
  "env.METRICS_PORT (9999) must not differ from service.metricsPort" \
  "${CI_VALUES[@]}" --set-string env.METRICS_PORT=9999
expect_fail "mesh: terminationDrainDuration shorter than the app's shutdown" \
  "is shorter than the app's worst-case graceful shutdown" \
  "${EXPOSED_VALUES[@]}" --set mesh.proxy.terminationDrainDuration=30s
expect_fail "mesh: terminationGracePeriodSeconds not above the proxy drain" \
  "must exceed mesh.proxy.terminationDrainDuration" \
  "${EXPOSED_VALUES[@]}" --set terminationGracePeriodSeconds=75
expect_fail "mesh: terminationDrainDuration not in <n>s form" \
  "must be whole seconds" \
  "${EXPOSED_VALUES[@]}" --set mesh.proxy.terminationDrainDuration=1m15s
expect_fail "mesh: invalid httpPortMode" \
  "httpPortMode must be STRICT or PERMISSIVE" \
  "${EXPOSED_VALUES[@]}" --set mesh.peerAuthentication.httpPortMode=DISABLE
expect_fail "mesh: sidecar label set by hand in podLabels" \
  "podLabels.sidecar.istio.io/inject must not be set" \
  "${EXPOSED_VALUES[@]}" --set-json 'podLabels={"sidecar.istio.io/inject":"false"}'
expect_fail "strictProduction: no internalCallerPrincipals" \
  "mesh.authorizationPolicy.internalCallerPrincipals" \
  "${PROD_VALUES[@]}" --set-json 'mesh.authorizationPolicy.internalCallerPrincipals=[]'
expect_fail "strictProduction: tenant-admin API with no route owner" \
  "has no route owner" \
  "${PROD_VALUES[@]}" --set ingress.enabled=false
expect_fail "strictProduction: unauthenticated production route" \
  "allowUnauthenticated must be false" \
  "${PROD_VALUES[@]}" --set ingress.gateway.allowUnauthenticated=true
expect_fail "JWT provider without audiences (accepts any realm token)" \
  "needs audiences" \
  "${PROD_VALUES[@]}" --set-json 'ingress.gateway.jwt.providers=[{"name":"kc","issuer":"https://i","remoteJWKS":{"uri":"https://i/certs"},"claimToHeaders":[{"header":"x-user-id","claim":"sub"},{"header":"x-tenant-id","claim":"tenant_id"},{"header":"x-tenant-roles","claim":"tenant_roles"}]}]'
expect_fail "strictProduction: no per-tenant gateway rate limit" \
  "rateLimit.enabled must be true" \
  "${PROD_VALUES[@]}" --set ingress.securityPolicy.rateLimit.enabled=false
expect_fail "strictProduction: Valkey auth opted out" \
  "VALKEY_ALLOW_NO_AUTH must not be" \
  "${PROD_VALUES[@]}" --set-string env.VALKEY_ALLOW_NO_AUTH=true
expect_fail "strictProduction: no ServiceMonitor selector labels" \
  "serviceMonitor.additionalLabels is empty" \
  "${PROD_VALUES[@]}" --set-json 'serviceMonitor.additionalLabels={}'
# gatewayPrincipals is optional: empty (production default) must render an
# /api/* rule with no "from", and the PeerAuthentication http port at
# httpPortMode — asserted in the mesh block above; STRICT must render too.
render "${PROD_VALUES[@]}" --set mesh.peerAuthentication.httpPortMode=STRICT \
  --set-json 'mesh.authorizationPolicy.gatewayPrincipals=["cluster.local/ns/gateway/sa/envoy-default-gateway"]' >/dev/null
echo "ok: strictProduction with gatewayPrincipals + STRICT http port renders"

echo "── Grafana dashboard copies"
if ! cmp -s deploy/monitoring/grafana-dashboard.json "$CHART/dashboards/group-mapping.json"; then
  echo "::error title=Dashboard drift::deploy/monitoring/grafana-dashboard.json and $CHART/dashboards/group-mapping.json differ — keep them identical"
  exit 1
fi
python3 -m json.tool deploy/monitoring/grafana-dashboard.json >/dev/null

echo "── Helm version pin"
want=$(sed -nE "s/^  HELM_VERSION: *'?([^' ]+)'?.*/\1/p" .github/workflows/validate-quality.yml)
got=$(sed -nE "s/^  HELM_VERSION: *'?([^' ]+)'?.*/\1/p" .github/workflows/release.yml)
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "::error title=Helm pin drift::HELM_VERSION validate-quality.yml=${want:-unset} release.yml=${got:-unset} — deploy with the Helm CI validated"
  exit 1
fi

echo "Chart validation passed."
