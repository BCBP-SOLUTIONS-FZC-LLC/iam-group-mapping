#!/usr/bin/env python3
"""Gate: the Enterprise Platform Observability Standard.

Checks, and fails CI on any violation:

  1. deploy/monitoring/metrics-inventory.yaml against the registry mirror
     deploy/monitoring/metrics-registry.yaml:
       - namespace classification: platform_* is Tier 1 and registered and
         canonical (a proposed metric needs ratification first); <domain>_*
         is Tier 2 and registered; everything this service owns is
         <domain>_<service>_*; nothing but a library metric sits outside
         these tiers
       - naming: counters end in _total, histograms in _seconds, gauges do
         not look like either
       - required labels: every tier's required labels are injected
         centrally (inventory const_labels)
       - label vocabulary: labels on a shared metric are in the registry
         vocabulary and in that metric's allowed_labels, and fixed-vocabulary
         values are allowed ones; no metric carries a prohibited label
       - compatibility: each legacy metric names an active replacement with
         the same type and labels, and the sunset date has not passed
       - library-owned platform_* metrics (the shared libraries emit only
         platform_* names) are in the registry mirror with the same type,
         approved labels and registry_status
  2. every metric referenced by the alert and SLO rules (flat copies, which
     check-monitoring-drift.py proves equal the chart), the promtool rule
     tests, both Grafana dashboards, the prometheus-adapter rule, the HPA and
     the CI health scripts: it must be in the inventory (or be a recording
     rule, synthetic or external series), must not be deprecated, and its
     selectors may only use its labels with allowed values. Recording rules
     follow <service_prefix>:<metric>:<operation>. A legacy recording rule
     may only be a deprecated alias of its replacement. An alert that
     reads a registry-"proposed" metric must carry the label
     metric_status: proposed. A pre-standard library name (removed from
     every platform library, no compatibility period) is an error anywhere,
     comments included.

cmd/group-mapping/metrics_contract_test.go checks the other direction:
what /metrics really serves against the inventory.

Usage: check-metrics-standard.py   (run from the repository root)
"""
import datetime
import glob
import json
import re
import sys

import yaml

REGISTRY = "deploy/monitoring/metrics-registry.yaml"
INVENTORY = "deploy/monitoring/metrics-inventory.yaml"
RULE_FILES = ["deploy/monitoring/app-alerts.yml", "deploy/monitoring/slo-rules.yml"]
RULE_TESTS = sorted(glob.glob("deploy/monitoring/tests/*.test.yml"))
DASHBOARDS = [
    "deploy/monitoring/grafana-dashboard.json",
    "deploy/helm/group-mapping/dashboards/group-mapping.json",
]
ADAPTER = "deploy/monitoring/prometheus-adapter-rule.yaml"
HPA = "deploy/helm/group-mapping/templates/hpa.yaml"
# Scanned as text only (Helm templating / shell): no deprecated name, and
# every service or platform metric token must be an active inventory entry.
TEXT_SCANS = [
    "deploy/helm/group-mapping/templates/prometheusrule.yaml",
    "deploy/helm/group-mapping/templates/hpa.yaml",
    "deploy/monitoring/app-alerts.yml",
    "deploy/monitoring/slo-rules.yml",
    "deploy/monitoring/grafana-dashboard.json",
    "deploy/helm/group-mapping/values.yaml",
    "deploy/helm/group-mapping/values-production.yaml",
    ".github/scripts/health-gate.sh",
    ".github/scripts/health-baseline.sh",
    ".github/scripts/smoke-tests.sh",
]

SNAKE = re.compile(r"^[a-z][a-z0-9_]*$")
# Pre-standard names the platform libraries no longer emit (central
# registry status "removed"; platform-gincommon docs/observability/
# migration.md). Matched as whole metric names, histogram series included.
REMOVED = re.compile(
    r"(?<![\w:])("
    r"(?:http|grpc_server)_[a-z0-9_]+"
    r"|(?:events|outbox|sqs|pgcommon)_[a-z0-9_]+"
    # [x] keeps each literal name out of this file, so metricslint refs
    # (which flags any removed name, even here) scans it clean.
    r"|(?:platform_events_)?build_inf[o]|(?:grpc_)?rate_limited_request[s]_total"
    r"|grpc_pani[c]_total"
    r")(?![\w])")
PROMQL_WORDS = {
    # operators / modifiers
    "and", "or", "unless", "by", "without", "on", "ignoring", "group_left",
    "group_right", "offset", "bool", "inf", "nan", "atan2",
    # aggregations
    "sum", "min", "max", "avg", "group", "stddev", "stdvar", "count",
    "count_values", "bottomk", "topk", "quantile", "limitk", "limit_ratio",
    # functions
    "abs", "absent", "absent_over_time", "ceil", "changes", "clamp",
    "clamp_max", "clamp_min", "day_of_month", "day_of_week", "day_of_year",
    "days_in_month", "delta", "deriv", "exp", "floor", "histogram_avg",
    "histogram_count", "histogram_fraction", "histogram_quantile",
    "histogram_stddev", "histogram_stdvar", "histogram_sum", "holt_winters",
    "hour", "idelta", "increase", "irate", "label_join", "label_replace",
    "ln", "log2", "log10", "minute", "month", "predict_linear", "rate",
    "resets", "round", "scalar", "sgn", "sort", "sort_desc", "sort_by_label",
    "sort_by_label_desc", "sqrt", "time", "timestamp", "vector", "year",
    "avg_over_time", "min_over_time", "max_over_time", "sum_over_time",
    "count_over_time", "quantile_over_time", "stddev_over_time",
    "stdvar_over_time", "last_over_time", "present_over_time",
    "mad_over_time", "double_exponential_smoothing", "info",
    "acos", "acosh", "asin", "asinh", "atan", "atanh", "cos", "cosh", "sin",
    "sinh", "tan", "tanh", "deg", "rad", "pi",
}
STRING = r'"(?:[^"\\]|\\.)*"'
SELECTOR = re.compile(r"([A-Za-z_:][A-Za-z0-9_:]*)?\s*\{((?:[^{}\"]|" + STRING + r")*)\}")
MATCHER = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)\s*(=~|!~|!=|=)\s*(" + STRING + ")")
LITERAL_ALTERNATION = re.compile(r"^[A-Za-z0-9_:./-]+(\|[A-Za-z0-9_:./-]+)*$")

errors = []


def err(where, msg):
    errors.append("%s: %s" % (where, msg))


def load_yaml(path):
    with open(path) as f:
        return yaml.safe_load(f)


# 1. inventory vs registry

def check_inventory(reg, inv):
    today = datetime.date.today()
    prohibited = set(reg.get("prohibited_labels", [])) | set(inv.get("additional_prohibited_labels", []))
    vocab = reg.get("labels", {})
    platform = reg.get("platform_metrics", {})
    domain_reg = reg.get("domain_metrics", {}).get(inv["domain"], {})
    tiers = reg["tiers"]
    naming = reg["naming"]
    const_labels = set(inv.get("const_labels", []))
    prefix = inv["service_prefix"]
    where = INVENTORY

    if not re.match(r"^%s_[a-z][a-z0-9]*(_[a-z0-9]+)*_$" % re.escape(inv["domain"]), prefix):
        err(where, "service_prefix %r must be <domain>_<service>_ with domain %r" % (prefix, inv["domain"]))
    if inv["domain"] not in vocab.get("domain", {}).get("values", []):
        err(where, "domain %r is not in the registry's domain vocabulary" % inv["domain"])

    for tier in ("platform", "domain", "service"):
        missing = set(tiers[tier]["required_labels"]) - const_labels
        if missing:
            err(where, "tier %s requires labels %s, which const_labels must inject centrally" % (tier, sorted(missing)))

    by_name = {}
    for m in inv["metrics"]:
        name = m.get("name", "")
        w = "%s: %s" % (where, name)
        if name in by_name:
            err(w, "listed twice")
        by_name[name] = m
        if not SNAKE.match(name):
            err(w, "metric names must be lower snake_case")
        tier, mtype, status = m.get("tier"), m.get("type"), m.get("status")
        if tier not in ("platform", "domain", "service", "legacy", "library"):
            err(w, "unknown tier %r" % tier)
            continue
        if mtype not in ("counter", "gauge", "histogram"):
            err(w, "unknown type %r" % mtype)
        labels = m.get("labels")
        for label in labels or []:
            if not SNAKE.match(label):
                err(w, "label %r must be lower snake_case" % label)
            if label in prohibited:
                err(w, "prohibited high-cardinality label %r" % label)
            if label in const_labels and tier != "library":
                err(w, "label %r is a central const label; do not declare it per metric" % label)
        for label, values in (m.get("label_values") or {}).items():
            if label not in (labels or []):
                err(w, "label_values names %r, which is not one of its labels" % label)
            fixed = vocab.get(label, {}).get("values")
            if isinstance(fixed, list):
                bad = sorted(set(values) - set(fixed))
                if bad:
                    err(w, "%s values %s are not in the registry vocabulary %s" % (label, bad, fixed))

        if tier == "library":
            if not m.get("owner"):
                err(w, "library metric needs an owner")
            if status != "library":
                err(w, "library metric status must be library")
            if REMOVED.fullmatch(name):
                err(w, "pre-standard library name, removed from the platform libraries; inventory its platform_* successor")
            if name.startswith("platform_"):
                spec = platform.get(name)
                if spec is None:
                    err(w, "library platform_* metric is not in the registry mirror %s" % REGISTRY)
                    continue
                if m.get("registry_status") != spec["status"]:
                    err(w, "registry_status %r, registry mirror says %r" % (m.get("registry_status"), spec["status"]))
                check_shared(w, m, spec, vocab)
            continue

        # Naming (all tiers this service controls).
        if mtype == "counter" and not name.endswith(naming["counter_suffix"]):
            err(w, "counter must end in %s" % naming["counter_suffix"])
        if mtype == "histogram" and not name.endswith(naming["histogram_suffix"]):
            err(w, "histogram must end in %s" % naming["histogram_suffix"])
        if mtype == "gauge" and name.endswith(tuple(naming["gauge_forbidden_suffixes"])):
            err(w, "gauge name must not end in a counter/histogram suffix")

        # Namespace classification.
        if name.startswith("platform_") and tier != "platform":
            err(w, "platform_* is Tier 1: tier must be platform")
        if tier == "platform":
            if not re.match(tiers["platform"]["pattern"], name):
                err(w, "does not match the Tier 1 pattern")
            spec = platform.get(name)
            if spec is None:
                err(w, "not in the Platform Observability Registry; services SHALL NOT invent platform_* metrics")
                continue
            if spec["status"] != "canonical":
                err(w, "registry status is %r: submit it for ratification before emitting it" % spec["status"])
            check_shared(w, m, spec, vocab)
        elif tier == "domain":
            if not re.match(tiers["domain"]["pattern"], name) or not name.startswith(inv["domain"] + "_"):
                err(w, "does not match the Tier 2 pattern <%s>_*" % inv["domain"])
            if name.startswith(prefix):
                err(w, "a domain-shared metric must not encode the service name")
            spec = domain_reg.get(name)
            if spec is None:
                err(w, "not in the %s Domain Metric Registry; services SHALL NOT invent domain metrics" % inv["domain"])
                continue
            if spec["status"] != "canonical":
                err(w, "registry status is %r: needs governance approval first" % spec["status"])
            check_shared(w, m, spec, vocab)
        elif tier == "service":
            if not name.startswith(prefix):
                err(w, "a service-specific metric must be %s<metric>" % prefix)
            if not re.match(tiers["service"]["pattern"], name):
                err(w, "does not match the Tier 3 pattern")
            if name in platform or name in domain_reg:
                err(w, "is a registry shared metric; classify it as that tier")
            if status != "active":
                err(w, "service metric status must be active")
            # NAMING RULE 9 / IMPLEMENTATION REQUIREMENT: every Tier 3 metric
            # must carry a tier_rationale so the classification decision is
            # documented and future reviewers can verify it against the standard's
            # decision tree without reading the code.
            if not m.get("tier_rationale"):
                err(w, "service metric must carry tier_rationale (required by NAMING RULE 9 / IMPLEMENTATION REQUIREMENT)")
            # migration_candidate, when present, must have name + governance_ref.
            mc = m.get("migration_candidate")
            if mc:
                if not isinstance(mc, dict):
                    err(w, "migration_candidate must be a mapping with name and governance_ref")
                else:
                    if not mc.get("name"):
                        err(w, "migration_candidate must specify name (the target registry metric)")
                    if not mc.get("governance_ref"):
                        err(w, "migration_candidate must specify governance_ref (tracking reference for ratification)")
        elif tier == "legacy":
            if status != "deprecated":
                err(w, "legacy metric status must be deprecated")
            if name.startswith(prefix) or name.startswith("platform_"):
                err(w, "legacy entries are for pre-standard names only")

    # Legacy <-> replacement.
    for m in inv["metrics"]:
        w = "%s: %s" % (where, m["name"])
        if m.get("tier") == "legacy":
            new = by_name.get(m.get("replaced_by", ""))
            if new is None or new.get("status") != "active":
                err(w, "replaced_by must name an active inventory metric")
            elif new.get("type") != m.get("type") or sorted(new.get("labels") or []) != sorted(m.get("labels") or []):
                err(w, "must have the same type and labels as %s while both are emitted" % new["name"])
            elif new.get("replaces") != m["name"]:
                err(w, "%s must declare replaces: %s" % (new["name"], m["name"]))
        if m.get("replaces") and by_name.get(m["replaces"], {}).get("replaced_by") != m["name"]:
            err(w, "replaces %s, which is not a legacy entry replaced_by it" % m["replaces"])

    has_legacy = any(m.get("tier") == "legacy" for m in inv["metrics"]) or any(
        h.get("status") == "deprecated" for h in inv.get("hpa_metrics", []))
    compat = inv.get("compatibility") or {}
    if has_legacy:
        try:
            sunset = datetime.date.fromisoformat(str(compat.get("sunset")))
        except ValueError:
            err(where, "compatibility.sunset must be an ISO date while legacy metrics exist")
        else:
            if today > sunset:
                err(where, "compatibility.sunset %s has passed: remove the legacy metrics, aliases and HPA names" % sunset)

    for h in inv.get("hpa_metrics", []):
        w = "%s: hpa_metrics %s" % (where, h["name"])
        if h["status"] == "active":
            if not h["name"].startswith(prefix):
                err(w, "an HPA custom metric must be %s<metric>" % prefix)
            src = by_name.get(h.get("source", ""))
            if src is None or src.get("status") == "deprecated":
                err(w, "source must be an inventoried, non-deprecated metric")
        elif h["status"] == "deprecated":
            if not any(x["name"] == h.get("replaced_by") and x["status"] == "active" for x in inv["hpa_metrics"]):
                err(w, "replaced_by must name an active hpa_metrics entry")
        else:
            err(w, "status must be active or deprecated")
    return by_name


def check_shared(w, m, spec, vocab):
    if m.get("type") != spec["type"]:
        err(w, "type %s, registry says %s" % (m.get("type"), spec["type"]))
    allowed = set(spec.get("allowed_labels", []))
    for label in m.get("labels") or []:
        if label not in vocab:
            err(w, "label %r is not in the registry label vocabulary" % label)
        if label not in allowed:
            err(w, "label %r is not approved for this metric (allowed: %s)" % (label, sorted(allowed)))


# 2. references

class Refs:
    def __init__(self, inv, by_name):
        self.inv = inv
        self.by_name = by_name
        self.records = set()
        self.const = set(inv.get("const_labels", []))
        self.target = set(inv.get("target_labels", []))
        self.synthetic = set(inv.get("synthetic_series", []))
        self.runtime = tuple(inv.get("runtime_prefixes", []))
        self.external = tuple(e["name_prefix"] for e in inv.get("external_metrics", []))
        self.legacy_record_prefix = inv.get("legacy_recording_rule_prefix", "\0")
        # Metrics the last check_expr call read (base names).
        self.read = set()

    def lookup(self, name):
        if name in self.by_name:
            return self.by_name[name], False
        for suffix in ("_bucket", "_count", "_sum"):
            base = self.by_name.get(name[: -len(suffix)]) if name.endswith(suffix) else None
            if base and base.get("type") == "histogram":
                return base, True
        return None, False

    def check_expr(self, where, expr):
        # Drop PromQL # comments (a # inside a string literal is kept).
        expr = "\n".join(
            re.sub(r'^((?:[^"#]|' + STRING + r')*)#.*$', r"\1", line) for line in str(expr).splitlines())
        for sel in SELECTOR.finditer(expr):
            name, body = sel.group(1), sel.group(2)
            if not name:
                continue
            matchers = [(m.group(1), m.group(2), m.group(3)[1:-1]) for m in MATCHER.finditer(body)]
            self.check_ref(where, name, matchers)
        bare = re.sub(STRING, '""', expr)
        bare = SELECTOR.sub(lambda s: " " if s.group(1) else " ", bare)
        bare = re.sub(r"\b(by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)", " ", bare)
        bare = re.sub(r"\[[^\]]*\]", " ", bare)
        bare = re.sub(r"\$\{?\w+\}?", " ", bare)
        bare = re.sub(r"\b\d[\w.]*", " ", bare)
        for tok in re.findall(r"[A-Za-z_:][A-Za-z0-9_:]*", bare):
            if tok in PROMQL_WORDS:
                continue
            self.check_ref(where, tok, [])

    def check_ref(self, where, name, matchers):
        if name in self.records or name in self.synthetic:
            return
        if REMOVED.fullmatch(name):
            err(where, "reads %s, a pre-standard name the platform libraries no longer emit; use its platform_* successor" % name)
            return
        if name.startswith(self.legacy_record_prefix):
            err(where, "reads deprecated recording rule %s; use its %s replacement" % (name, self.inv["recording_rule_prefix"]))
            return
        if ":" in name:
            err(where, "unknown recording rule %s" % name)
            return
        if name.startswith(self.runtime) or name.startswith(self.external):
            return
        entry, is_hist_series = self.lookup(name)
        if entry is None:
            err(where, "metric %s is not in %s" % (name, INVENTORY))
            return
        self.read.add(entry["name"])
        if entry.get("status") == "deprecated":
            err(where, "reads deprecated metric %s; use %s" % (name, entry.get("replaced_by")))
        labels = entry.get("labels")
        if labels is None:
            return
        known = set(labels) | self.const | self.target | {"__name__"}
        if is_hist_series:
            known.add("le")
        values = entry.get("label_values") or {}
        for label, op, value in matchers:
            if label not in known:
                err(where, "%s has no label %r (labels: %s)" % (name, label, sorted(labels)))
                continue
            allowed = values.get(label)
            if allowed is None or "$" in value:
                continue
            if op in ("=~", "!~"):
                if not LITERAL_ALTERNATION.match(value):
                    continue
                candidates = value.split("|")
            else:
                candidates = [value]
            bad = [v for v in candidates if v not in allowed]
            if bad:
                err(where, "%s{%s} uses values %s outside its vocabulary %s" % (name, label, bad, allowed))


def check_rules(refs):
    prefix = refs.inv["recording_rule_prefix"]
    record_re = re.compile(r"^%s[a-z0-9_]+:[a-z0-9_]+$" % re.escape(prefix))
    groups = []
    refs.record_reads = {}
    for path in RULE_FILES:
        for g in load_yaml(path)["groups"]:
            groups.append((path, g))
            for r in g["rules"]:
                if "record" in r:
                    refs.records.add(r["record"])
    for path, g in groups:
        for r in g["rules"]:
            w = "%s: %s" % (path, r.get("record") or r.get("alert"))
            record = r.get("record")
            if record and record.startswith(refs.legacy_record_prefix):
                target = str(r["expr"]).strip()
                if not g["name"].endswith("deprecated-aliases"):
                    err(w, "a legacy recording rule may only live in a *.deprecated-aliases group")
                if target not in refs.records or not target.startswith(prefix):
                    err(w, "a deprecated alias's expr must be exactly its %s replacement" % prefix)
                continue
            if record and not record_re.match(record):
                err(w, "recording rule must be %s<metric>:<operation>" % prefix)
            refs.read = set()
            refs.check_expr(w, r["expr"])
            if record:
                refs.record_reads[record] = set(refs.read)
            else:
                read = set(refs.read)
                # Follow recording rules to the metrics they read.
                for tok in re.findall(r"[a-z_]+:[a-z0-9_]+:[a-z0-9_]+", str(r["expr"])):
                    read |= refs.record_reads.get(tok, set())
                proposed = sorted(n for n in read if refs.by_name[n].get("registry_status") == "proposed")
                if proposed and (r.get("labels") or {}).get("metric_status") != "proposed":
                    err(w, "reads registry-proposed %s: label the alert metric_status: proposed" % ", ".join(proposed))


def check_rule_tests(refs):
    for path in RULE_TESTS:
        doc = load_yaml(path)
        for i, t in enumerate(doc.get("tests", [])):
            for s in t.get("input_series", []):
                series = s["series"]
                name = re.match(r"[A-Za-z_:][A-Za-z0-9_:]*", series)
                sel = SELECTOR.match(series)
                matchers = [(m.group(1), m.group(2), m.group(3)[1:-1]) for m in MATCHER.finditer(sel.group(2))] if sel else []
                if name:
                    refs.check_ref("%s: test %d input %s" % (path, i, name.group(0)), name.group(0), matchers)
            for p in t.get("promql_expr_test", []):
                refs.check_expr("%s: test %d promql_expr_test" % (path, i), p["expr"])


def walk_exprs(node):
    if isinstance(node, dict):
        for k, v in node.items():
            if k == "expr" and isinstance(v, str):
                yield v
            else:
                yield from walk_exprs(v)
    elif isinstance(node, list):
        for v in node:
            yield from walk_exprs(v)


def check_dashboards(refs):
    for path in DASHBOARDS:
        with open(path) as f:
            dash = json.load(f)
        for expr in walk_exprs(dash.get("panels", [])):
            refs.check_expr("%s: %s" % (path, expr[:60]), expr)


def check_hpa(refs):
    names = {h["name"]: h for h in refs.inv.get("hpa_metrics", [])}
    config = yaml.safe_load(load_yaml(ADAPTER)["data"]["config.yaml"])
    exposed = set()
    for rule in config.get("rules", []):
        refs.check_expr("%s: seriesQuery" % ADAPTER, rule["seriesQuery"])
        served = rule.get("name", {}).get("as")
        exposed.add(served)
        if served not in names:
            err(ADAPTER, "custom metric %s is not in the inventory's hpa_metrics" % served)
    with open(HPA) as f:
        hpa = f.read()
    for used in re.findall(r"metric:\s*\n\s*name:\s*([A-Za-z_:][\w:]*)", hpa):
        h = names.get(used)
        if h is None or h["status"] != "active":
            err(HPA, "scales on %s, which is not an active hpa_metrics entry" % used)
        if used not in exposed:
            err(HPA, "scales on %s, which the prometheus-adapter rule does not serve" % used)


def check_text(refs):
    # name -> replacement. A line may read a deprecated name only as an
    # explicit fallback: it also reads the replacement and carries the
    # "compat-fallback" marker (e.g. a pre-deploy baseline taken from the
    # release being replaced, which may emit only the legacy name).
    deprecated = {m["name"]: m.get("replaced_by") for m in refs.inv["metrics"] if m.get("status") == "deprecated"}
    deprecated.update({h["name"]: h.get("replaced_by") for h in refs.inv.get("hpa_metrics", []) if h["status"] == "deprecated"})
    token = re.compile(r"(?<![\w:])(%s[a-z0-9_]+|platform_[a-z0-9_]+)(?![\w])" % re.escape(refs.inv["service_prefix"]))
    for path in TEXT_SCANS:
        try:
            text = open(path).read()
        except FileNotFoundError:
            continue
        for n, line in enumerate(text.splitlines(), 1):
            for name in REMOVED.findall(line):
                err("%s:%d" % (path, n), "names %s, a pre-standard metric the platform libraries no longer emit" % name)
            for name, new in deprecated.items():
                if not re.search(r"(?<![\w:])%s(?![\w])" % re.escape(name), line):
                    continue
                if "compat-fallback" in line and new and re.search(r"(?<![\w:])%s(?![\w])" % re.escape(new), line):
                    continue
                err("%s:%d" % (path, n), "reads deprecated %s" % name)
            # A "- record: group_mapping:..." line defines a deprecated alias,
            # which check_rules validates structurally.
            if re.search(r"(?<![\w:])%s" % re.escape(refs.legacy_record_prefix), line) and not re.match(
                    r"^\s*- record:\s*%s" % re.escape(refs.legacy_record_prefix), line):
                err("%s:%d" % (path, n), "reads a deprecated %s recording rule" % refs.legacy_record_prefix)
            for name in token.findall(line):
                entry, _ = refs.lookup(name)
                if entry is None and name not in {h["name"] for h in refs.inv.get("hpa_metrics", [])}:
                    err("%s:%d" % (path, n), "metric %s is not in %s" % (name, INVENTORY))


def main():
    reg = load_yaml(REGISTRY)
    inv = load_yaml(INVENTORY)
    for name, spec in reg.get("platform_metrics", {}).items():
        for label in spec.get("allowed_labels", []):
            if label not in reg["labels"]:
                err(REGISTRY, "%s allows label %r, which the vocabulary does not define" % (name, label))
    by_name = check_inventory(reg, inv)
    refs = Refs(inv, by_name)
    check_rules(refs)
    check_rule_tests(refs)
    check_dashboards(refs)
    check_hpa(refs)
    check_text(refs)
    if errors:
        for e in errors:
            print("::error title=Observability standard::%s" % e)
        print("%d observability-standard violation(s)" % len(errors))
        sys.exit(1)
    print("observability standard: %d inventoried metrics OK" % len(inv["metrics"]))


if __name__ == "__main__":
    main()
