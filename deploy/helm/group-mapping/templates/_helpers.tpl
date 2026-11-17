{{/*
Expand the name of the chart.
*/}}
{{- define "group-mapping.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to
this (by the DNS naming spec).
*/}}
{{- define "group-mapping.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "group-mapping.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels applied to every resource.
*/}}
{{- define "group-mapping.labels" -}}
helm.sh/chart: {{ include "group-mapping.chart" . }}
{{ include "group-mapping.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels — used by Deployment, Service, HPA, PDB, and ServiceMonitor.
*/}}
{{- define "group-mapping.selectorLabels" -}}
app.kubernetes.io/name: {{ include "group-mapping.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use.
*/}}
{{- define "group-mapping.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "group-mapping.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Image tag: prefer .Values.image.tag; fall back to chart appVersion.
*/}}
{{- define "group-mapping.imageTag" -}}
{{- .Values.image.tag | default .Chart.AppVersion }}
{{- end }}

{{/*
Full image reference: repository@digest when .Values.image.digest is set
(the tag is then ignored — a digest pins the exact scanned/signed
artifact), else repository:tag. Shared by the Deployment and the
migration hook Job so both always run the same image.
*/}}
{{- define "group-mapping.image" -}}
{{- if .Values.image.digest }}
{{- if not (hasPrefix "sha256:" .Values.image.digest) }}
{{- fail (printf "image.digest must look like sha256:<hex>, got %q" .Values.image.digest) }}
{{- end }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository (include "group-mapping.imageTag" .) }}
{{- end }}
{{- end }}

{{/*
Name of the Secret holding application secrets: either a pre-existing,
externally-managed Secret (.Values.existingSecret), or the one this chart
renders itself from .Values.secretValues (see templates/secret.yaml).
*/}}
{{- define "group-mapping.secretName" -}}
{{- default (printf "%s-secrets" (include "group-mapping.fullname" .)) .Values.existingSecret }}
{{- end }}

{{/*
Migration hook Job — labels deliberately do NOT include the app's selector
labels: the Service, PDB and app NetworkPolicy select on those, and a
running migration pod (no readiness probe, so Ready as soon as it starts)
would otherwise be added to the Service's endpoints and receive traffic.
*/}}
{{- define "group-mapping.migrationSelectorLabels" -}}
app.kubernetes.io/name: {{ include "group-mapping.name" . }}-migrate
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: migration
{{- end }}

{{- define "group-mapping.migrationLabels" -}}
helm.sh/chart: {{ include "group-mapping.chart" . }}
{{ include "group-mapping.migrationSelectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Secret holding MIGRATION_DATABASE_URL: migration.existingSecret, or the
chart-managed hook Secret rendered from migration.databaseURL.
*/}}
{{- define "group-mapping.migrationSecretName" -}}
{{- default (printf "%s-migration" (include "group-mapping.fullname" .)) .Values.migration.existingSecret }}
{{- end }}

{{/*
ServiceAccount for the migration hook Job. The chart's own ServiceAccount is
a normal release resource, created only AFTER pre-install hooks finish, so
the Job cannot use it on a first install; a dedicated hook ServiceAccount is
rendered instead (see migration-job.yaml).
*/}}
{{- define "group-mapping.migrationServiceAccountName" -}}
{{- if .Values.migration.serviceAccountName }}
{{- .Values.migration.serviceAccountName }}
{{- else if .Values.serviceAccount.create }}
{{- printf "%s-migrate" (include "group-mapping.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
PromQL label matchers scoping every alert/recording rule to this release.
prometheus-operator sets job to the scraped Service's name (the chart
fullname) and adds the namespace target label; the app's own const label
"service" collides with the operator's target label and is exported as
exported_service, so it is not used here.
*/}}
{{- define "group-mapping.promSelector" -}}
job="{{ include "group-mapping.fullname" . }}", namespace="{{ .Release.Namespace }}"
{{- end }}

{{/*
Ingress auth guard — included by httproute.yaml and ingress.yaml. The app
trusts x-user-id / x-tenant-id / x-tenant-roles verbatim, so exposing it
without gateway JWT validation lets any client forge a tenant_admin
identity. Fails unless a JWT provider is configured (HTTPRoute only — the
classic Ingress path has no JWT filter this chart can attach) or
ingress.gateway.allowUnauthenticated is explicitly set.
*/}}
{{- define "group-mapping.validateIngressAuth" -}}
{{- $gw := .Values.ingress.gateway }}
{{- if not $gw.allowUnauthenticated }}
{{- if ne (.Values.ingress.type | default "Ingress") "HTTPRoute" }}
{{- fail "ingress.type=Ingress has no gateway JWT validation in this chart, and the service trusts x-user-id/x-tenant-id/x-tenant-roles verbatim. Use type: HTTPRoute with ingress.gateway.jwt.providers, or set ingress.gateway.allowUnauthenticated=true only if an external auth layer strips and sets those headers." }}
{{- end }}
{{- if not $gw.jwt.providers }}
{{- fail "ingress.enabled with type HTTPRoute requires ingress.gateway.jwt.providers (issuer, remoteJWKS.uri, claimToHeaders for x-user-id/x-tenant-id/x-tenant-roles). Set ingress.gateway.allowUnauthenticated=true to override explicitly." }}
{{- end }}
{{- range $gw.jwt.providers }}
{{- $p := . }}
{{- if or (not $p.name) (not $p.issuer) (not (and $p.remoteJWKS $p.remoteJWKS.uri)) }}
{{- fail "each ingress.gateway.jwt.providers entry needs name, issuer and remoteJWKS.uri" }}
{{- end }}
{{- if not $p.audiences }}
{{- fail (printf "jwt provider %q needs audiences — without an audience check Envoy accepts any token the realm signs, including one minted for another client whose mappers also emit tenant_id / tenant_roles" $p.name) }}
{{- end }}
{{- $mapped := list }}
{{- range $p.claimToHeaders }}{{- $mapped = append $mapped (lower .header) }}{{- end }}
{{- range list "x-user-id" "x-tenant-id" "x-tenant-roles" }}
{{- if not (has . $mapped) }}
{{- fail (printf "jwt provider %q must map header %q in claimToHeaders — jwt_authn only sanitizes client-supplied headers it sets, so an unmapped trusted header could be forged" $p.name .) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Exposure guard — included by httproute.yaml and ingress.yaml. Only the
public GM-1..GM-6 API (/api/...) may ever be routed from outside the
cluster: the backend is the http port, which no longer serves /internal/*,
but a "/" or "/docs" prefix would still publish the docs surface and the
probe endpoints. Every path must start with "/api/".
*/}}
{{- define "group-mapping.validateIngressPaths" -}}
{{- range .Values.ingress.hosts }}
{{- $host := .host }}
{{- range .paths }}
{{- if not (hasPrefix "/api/" (toString .path)) }}
{{- fail (printf "ingress.hosts[%s].paths: %q does not start with /api/ — only the public GM-1..GM-6 API may be exposed through the gateway (never /, /internal, /docs, /swagger, /healthz or /readyz)." $host (toString .path)) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Render-time value guards, included once from deployment.yaml (the one
template that always renders). Produces no output; fails the render.

Always on:
  - env.SQS_QUEUE_URL / env.CATALOG_SERVICE_BASE_URL empty — the binary's
    loadConfig() fails fast on both, so the pods would crash-loop.
  - any value still containing REPLACE_ME — values-production.yaml ships
    with placeholder tokens that an operator must fill before a release.
strictProduction (values-production.yaml) additionally — see values.yaml.
*/}}
{{- define "group-mapping.validateValues" -}}
{{- if not .Values.env.SQS_QUEUE_URL }}
{{- fail "env.SQS_QUEUE_URL is empty — the TenantMembershipsPurged consumer cannot start (cmd/group-mapping/config.go fails fast). Set it (values-production.yaml for releases)." }}
{{- end }}
{{- if not .Values.env.CATALOG_SERVICE_BASE_URL }}
{{- fail "env.CATALOG_SERVICE_BASE_URL is empty — GM-4 department validation cannot run (cmd/group-mapping/config.go fails fast). Set it (values-production.yaml for releases)." }}
{{- end }}
{{- $placeholders := list }}
{{- range (splitList "\n" (toYaml .Values)) }}
{{- if contains "REPLACE_ME" . }}
{{- $placeholders = append $placeholders (trim .) }}
{{- end }}
{{- end }}
{{- if hasKey .Values.env "INTERNAL_HTTP_PORT" }}
{{- fail "env.INTERNAL_HTTP_PORT must not be set — the chart renders it from service.internalPort (so the containerPort, Service, NetworkPolicy and AuthorizationPolicy all agree)." }}
{{- end }}
{{- if and (hasKey .Values.env "METRICS_PORT") (ne (toString .Values.env.METRICS_PORT) (toString .Values.service.metricsPort)) }}
{{- fail (printf "env.METRICS_PORT (%v) must not differ from service.metricsPort (%v) — the chart renders METRICS_PORT from service.metricsPort (so the listener, containerPort, ServiceMonitor, NetworkPolicy and the PeerAuthentication metrics exemption agree); drop env.METRICS_PORT." .Values.env.METRICS_PORT .Values.service.metricsPort) }}
{{- end }}
{{- if ne (toString .Values.env.HTTP_PORT) (toString .Values.service.httpPort) }}
{{- fail (printf "env.HTTP_PORT (%v) must equal service.httpPort (%v)." .Values.env.HTTP_PORT .Values.service.httpPort) }}
{{- end }}
{{- if or (eq (int .Values.service.internalPort) (int .Values.service.httpPort)) (eq (int .Values.service.internalPort) (int .Values.service.metricsPort)) }}
{{- fail "service.internalPort must differ from service.httpPort and service.metricsPort — GM-I1 is isolated on its own listener." }}
{{- end }}
{{- if $placeholders }}
{{- fail (printf "unfilled REPLACE_ME placeholder(s) in the supplied values — fill every one in values-production.yaml (or the PRODUCTION_VALUES_FILE overlay) before deploying: %s" (join " | " $placeholders)) }}
{{- end }}
{{- if .Values.strictProduction }}
{{- if and (not .Values.ingress.enabled) (not .Values.ingress.externallyManaged.owner) }}
{{- fail "strictProduction: the tenant-admin API (/api/v1) has no route owner — set ingress.enabled with ingress.gateway.jwt.providers (the chart renders the HTTPRoute + JWT SecurityPolicy), or ingress.externallyManaged.owner naming who owns a route that satisfies the same JWT/claimToHeaders contract (values.yaml)." }}
{{- end }}
{{- if and .Values.ingress.enabled (not (and .Values.ingress.securityPolicy.enabled .Values.ingress.securityPolicy.rateLimit.enabled)) (not .Values.ingress.securityPolicy.rateLimit.acknowledgeDisabled) }}
{{- fail "strictProduction: ingress.securityPolicy.enabled and ingress.securityPolicy.rateLimit.enabled must be true (a per-tenant gateway rate limit; needs Envoy Gateway's global rate-limit service), or set ingress.securityPolicy.rateLimit.acknowledgeDisabled=true explicitly." }}
{{- end }}
{{- if eq (toString (index .Values.env "VALKEY_ALLOW_NO_AUTH" | default "false")) "true" }}
{{- fail "strictProduction: env.VALKEY_ALLOW_NO_AUTH must not be \"true\" — production requires Valkey auth (VALKEY_PASSWORD) and VALKEY_TLS." }}
{{- end }}
{{- if and .Values.ingress.enabled .Values.ingress.gateway.allowUnauthenticated }}
{{- fail "strictProduction: ingress.gateway.allowUnauthenticated must be false — production routes must validate the JWT at the gateway." }}
{{- end }}
{{- if and .Values.serviceMonitor.enabled (not .Values.serviceMonitor.additionalLabels) (not .Values.serviceMonitor.allowNoSelectorLabels) }}
{{- fail "strictProduction: serviceMonitor.additionalLabels is empty — set your Prometheus serviceMonitorSelector/ruleSelector label(s) (e.g. release: kube-prometheus-stack), or serviceMonitor.allowNoSelectorLabels=true if it selects without labels. Unscraped, the release's health gate uninstalls the first install." }}
{{- end }}
{{- if not .Values.networkPolicy.enabled }}
{{- fail "strictProduction: networkPolicy.enabled must be true." }}
{{- end }}
{{- range $dep := list "dns" "postgres" "valkey" "catalog" "auditLog" "otel" "aws" }}
{{- if not (index $.Values.networkPolicy.egress $dep).to }}
{{- fail (printf "strictProduction: networkPolicy.egress.%s.to is empty — an empty \"to\" leaves that port open to every destination. List the peer(s)." $dep) }}
{{- end }}
{{- end }}
{{- if .Values.migration.enabled }}
{{- if .Values.migration.databaseURL }}
{{- fail "strictProduction: migration.databaseURL is set — production must use migration.existingSecret (a pre-provisioned Secret), so the DDL-role DSN never lands in Helm values or release history." }}
{{- end }}
{{- if not .Values.migration.existingSecret }}
{{- fail "strictProduction: migration.existingSecret is required (the pre-provisioned Secret holding the DDL-role MIGRATION_DATABASE_URL)." }}
{{- end }}
{{- end }}
{{- if not .Values.image.digest }}
{{- fail "strictProduction: image.digest is empty — production must be pinned to the scanned and cosign-signed digest (release.yml passes it)." }}
{{- end }}
{{- if not .Values.existingSecret }}
{{- fail "strictProduction: existingSecret is required — app credentials (DATABASE_URL, VALKEY_PASSWORD, VALKEY_USERNAME) must come from a pre-provisioned Secret (External Secrets Operator / Secrets Manager CSI), never from secretValues." }}
{{- end }}
{{- range $k, $v := .Values.secretValues }}
{{- if $v }}
{{- fail (printf "strictProduction: secretValues.%s is set — Helm would store it in release history. Put it in the existingSecret Secret instead and leave secretValues empty." $k) }}
{{- end }}
{{- end }}
{{- $m := .Values.mesh }}
{{- /* The internal port is always STRICT (mesh.yaml renders it so at port
level regardless of mode); mode STRICT keeps every other port STRICT by
default. mesh.peerAuthentication.httpPortMode (PERMISSIVE by default — a
non-injected Envoy Gateway sends plaintext) and gatewayPrincipals (optional)
govern only the public /api/* port, which relies on gateway JWT +
NetworkPolicy. */ -}}
{{- $meshOK := and $m.authorizationPolicy.enabled $m.peerAuthentication.enabled (eq (toString $m.peerAuthentication.mode) "STRICT") $m.authorizationPolicy.internalCallerPrincipals }}
{{- if and (not $meshOK) (not $m.acknowledgeNoMesh) }}
{{- fail "strictProduction: GM-I1 (internal group resolution) has no in-process authorization, so production requires mesh.authorizationPolicy.enabled and mesh.peerAuthentication.enabled (mode STRICT — the internal port is always STRICT) with non-empty internalCallerPrincipals. Without Istio, set mesh.acknowledgeNoMesh=true to explicitly accept NetworkPolicy-only protection (see values.yaml)." }}
{{- end }}
{{- end }}
{{- if include "group-mapping.meshEnabled" . }}
{{- $httpMode := toString (.Values.mesh.peerAuthentication.httpPortMode | default "PERMISSIVE") }}
{{- if not (has $httpMode (list "STRICT" "PERMISSIVE")) }}
{{- fail (printf "mesh.peerAuthentication.httpPortMode must be STRICT or PERMISSIVE, got %q." $httpMode) }}
{{- end }}
{{- $drain := include "group-mapping.proxyDrainSeconds" . | int }}
{{- $grace := .Values.terminationGracePeriodSeconds | int }}
{{- $appBudget := add (.Values.preStopSleepSeconds | default 5 | int) 65 }}
{{- if lt $drain $appBudget }}
{{- fail (printf "mesh.proxy.terminationDrainDuration (%ds) is shorter than the app's worst-case graceful shutdown (preStopSleepSeconds + 65s = %ds: 20s HTTP shutdown + 35s SQS drain + 10s pool drain) — Envoy would exit while the app is still answering / deleting SQS messages." $drain $appBudget) }}
{{- end }}
{{- if le $grace $drain }}
{{- fail (printf "terminationGracePeriodSeconds (%d) must exceed mesh.proxy.terminationDrainDuration (%ds) — otherwise the kubelet SIGKILLs the pod mid-drain." $grace $drain) }}
{{- end }}
{{- end }}
{{- end }}

{{/*
mesh.proxy.terminationDrainDuration as whole seconds. Only the "<n>s" form
is accepted so the grace-period guard above can compare it.
*/}}
{{- define "group-mapping.proxyDrainSeconds" -}}
{{- $d := toString .Values.mesh.proxy.terminationDrainDuration }}
{{- if not (regexMatch "^[0-9]+s$" $d) }}
{{- fail (printf "mesh.proxy.terminationDrainDuration must be whole seconds like \"75s\", got %q." $d) }}
{{- end }}
{{- trimSuffix "s" $d }}
{{- end }}

{{/*
Value of the proxy.istio.io/config pod annotation (Istio ProxyConfig YAML):
mesh.proxy.extraConfig, overridden by the two lifecycle fields the chart
owns.
*/}}
{{- define "group-mapping.proxyConfig" -}}
{{- $p := .Values.mesh.proxy }}
{{- $cfg := deepCopy ($p.extraConfig | default dict) }}
{{- $_ := set $cfg "holdApplicationUntilProxyStarts" (ne (toString $p.holdApplicationUntilProxyStarts) "false") }}
{{- $_ := set $cfg "terminationDrainDuration" (printf "%ss" (include "group-mapping.proxyDrainSeconds" .)) }}
{{- toYaml $cfg | trim }}
{{- end }}

{{/*
True ("true") when the pods run an Istio sidecar: mesh.enabled, or either
mesh policy (both only make sense with a sidecar).
*/}}
{{- define "group-mapping.meshEnabled" -}}
{{- if or .Values.mesh.enabled .Values.mesh.authorizationPolicy.enabled .Values.mesh.peerAuthentication.enabled }}true{{- end }}
{{- end }}
