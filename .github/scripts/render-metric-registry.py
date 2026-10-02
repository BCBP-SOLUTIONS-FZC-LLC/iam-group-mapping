#!/usr/bin/env python3
"""Render docs/observability/metric-registry.md from the observability contract.

Sources (never edit the output by hand):
  - deploy/monitoring/metrics-inventory.yaml  every family /metrics serves
  - deploy/monitoring/metrics-registry.yaml   the registry mirror (status,
                                              label vocabulary, prohibited labels)
  - deploy/monitoring/{app-alerts,slo-rules}.yml  recording rules and alerts

Usage (from the repository root):
  render-metric-registry.py          rewrite the document (make metrics-inventory)
  render-metric-registry.py --check  fail if the document is out of date (CI)
"""
import sys

import yaml

INVENTORY = "deploy/monitoring/metrics-inventory.yaml"
REGISTRY = "deploy/monitoring/metrics-registry.yaml"
RULE_FILES = ["deploy/monitoring/app-alerts.yml", "deploy/monitoring/slo-rules.yml"]
OUTPUT = "docs/observability/metric-registry.md"
LIBRARY_ORDER = ["platform-gincommon", "platform-events", "platform-pgcommon"]


def cell(text):
    return " ".join(str(text).split()).replace("|", "\\|")


def code_list(names):
    return ", ".join("`%s`" % n for n in names) if names else "-"


def labels_cell(m):
    out = code_list(m.get("labels") or [])
    for label, values in (m.get("label_values") or {}).items():
        out += "<br>`%s` ∈ %s" % (label, code_list(values))
    return out


def load(path):
    with open(path) as f:
        return yaml.safe_load(f)


def render():
    inv, reg = load(INVENTORY), load(REGISTRY)
    metrics = inv["metrics"]
    domain_reg = (reg.get("domain_metrics") or {}).get(inv["domain"], {})
    out = []
    w = out.append

    w("# Metric registry: %s" % inv["service"])
    w("")
    w("<!-- Generated from %s, %s and the flat rule files by `make metrics-inventory`. Do not edit. -->"
      % (INVENTORY, REGISTRY))
    w("")
    w("Every series served on this service's `/metrics` carries the centrally injected const labels %s "
      "(`domain=\"%s\"`, `service=\"%s\"`). `version` exists only on `platform_build_info`. "
      "Service-specific metrics use the prefix `%s` and recording rules `%s`."
      % (code_list(inv["const_labels"]), inv["domain"], inv["service"],
         inv["service_prefix"], inv["recording_rule_prefix"]))
    w("")
    w("The semantic definitions of shared (`platform_*`, `%s_*`) metrics are the central registry's: "
      "platform-gincommon `docs/observability/metric-registry.md`." % inv["domain"])
    w("")

    w("## Tier 1: platform-shared metrics emitted by this service")
    w("")
    own_platform = [m for m in metrics if m["tier"] == "platform"]
    if own_platform:
        w("| Metric | Type | Labels | Meaning |")
        w("|---|---|---|---|")
        for m in own_platform:
            w("| `%s` | %s | %s | %s |" % (m["name"], m["type"], labels_cell(m), cell(m.get("description", ""))))
    else:
        w("None. Every `platform_*` family on `/metrics` is emitted by a shared library "
          "(see [Library metrics](#library-metrics)).")
    w("")

    w("## Tier 2: domain-shared metrics")
    w("")
    own_domain = [m for m in metrics if m["tier"] == "domain"]
    if own_domain:
        w("| Metric | Type | Labels | Meaning |")
        w("|---|---|---|---|")
        for m in own_domain:
            w("| `%s` | %s | %s | %s |" % (m["name"], m["type"], labels_cell(m), cell(m.get("description", ""))))
    else:
        w("None adopted. The `%s` domain registry lists the metrics below; this service emits none of them."
          % inv["domain"])
        w("")
        w("| Metric | Type | Registry status | Labels | Meaning |")
        w("|---|---|---|---|---|")
        for name, spec in domain_reg.items():
            w("| `%s` | %s | %s | %s | %s |" % (name, spec["type"], spec["status"],
                                              code_list(spec.get("allowed_labels") or []),
                                              cell(spec.get("definition", ""))))
    w("")

    w("## Tier 3: service-specific metrics")
    w("")
    w("| Metric | Type | Labels | Meaning |")
    w("|---|---|---|---|")
    for m in metrics:
        if m["tier"] == "service":
            meaning = cell(m.get("description", ""))
            if m.get("source"):
                meaning += " Source: `%s`." % cell(m["source"])
            w("| `%s` | %s | %s | %s |" % (m["name"], m["type"], labels_cell(m), meaning))
    w("")

    w("## Library metrics")
    w("")
    w("Emitted by the shared libraries on this service's `/metrics` under the same identity. "
      "The service cannot rename them. An alert that reads a `proposed` one carries `metric_status: proposed`.")
    w("")
    w("| Metric | Owner | Type | Registry status | Labels |")
    w("|---|---|---|---|---|")
    lib = [m for m in metrics if m["tier"] == "library"]
    order = {o: i for i, o in enumerate(LIBRARY_ORDER)}
    for m in sorted(lib, key=lambda m: order.get(m["owner"], len(order))):
        w("| `%s` | %s | %s | %s | %s |" % (m["name"], m["owner"], m["type"],
                                          m.get("registry_status", "-"), labels_cell(m)))
    w("")

    legacy = [m for m in metrics if m["tier"] == "legacy"]
    if legacy:
        w("## Legacy metrics (deprecated)")
        w("")
        w("| Metric | Type | Replaced by |")
        w("|---|---|---|")
        for m in legacy:
            w("| `%s` | %s | `%s` |" % (m["name"], m["type"], m.get("replaced_by", "-")))
        w("")

    w("## Recording rules and alerts")
    w("")
    w("| Rule | Kind | Group | Severity | Metric status |")
    w("|---|---|---|---|---|")
    for path in RULE_FILES:
        for g in load(path)["groups"]:
            for r in g["rules"]:
                labels = r.get("labels") or {}
                if "record" in r:
                    w("| `%s` | recording | `%s` | - | %s |" % (r["record"], g["name"],
                                                          labels.get("metric_status", "-")))
                else:
                    anchor = r["annotations"].get("runbook_url", "").partition("#")[2]
                    name = "[`%s`](runbooks.md#%s)" % (r["alert"], anchor) if anchor else "`%s`" % r["alert"]
                    w("| %s | alert | `%s` | %s | %s |" % (name, g["name"], labels.get("severity", "-"),
                                                       labels.get("metric_status", "-")))
    w("")

    w("## HPA metrics")
    w("")
    w("Served by prometheus-adapter (`deploy/monitoring/prometheus-adapter-rule.yaml`).")
    w("")
    w("| Metric | Status | Derived from |")
    w("|---|---|---|")
    for h in inv.get("hpa_metrics", []):
        derived = "`%s`" % h["source"] if h.get("source") else "alias of `%s`" % h.get("replaced_by", "-")
        w("| `%s` | %s | %s |" % (h["name"], h["status"], derived))
    w("")

    w("## External metrics")
    w("")
    w("Read by this service's alerts but exported by other systems, not by `/metrics`.")
    w("")
    w("| Prefix | Exported by |")
    w("|---|---|")
    for e in inv.get("external_metrics", []):
        w("| `%s*` | %s |" % (e["name_prefix"], e["owner"]))
    w("")

    w("## Label vocabulary")
    w("")
    w("Labels of the shared metrics above, from the registry mirror.")
    w("")
    w("| Label | Allowed values | Cardinality | Meaning |")
    w("|---|---|---|---|")
    for name in sorted(reg["labels"]):
        spec = reg["labels"][name]
        values = spec.get("values", "any")
        values = code_list(values) if isinstance(values, list) else values
        w("| `%s` | %s | %s | %s |" % (name, values, cell(spec.get("cardinality", "-")),
                                      cell(spec.get("meaning", ""))))
    w("")

    w("## Prohibited labels")
    w("")
    w("Registry: %s. This service adds: %s." % (code_list(reg["prohibited_labels"]),
                                                code_list(inv.get("additional_prohibited_labels") or [])))
    return "\n".join(out) + "\n"


def main():
    text = render()
    if sys.argv[1:] == ["--check"]:
        try:
            current = open(OUTPUT).read()
        except FileNotFoundError:
            current = ""
        if current != text:
            print("::error title=Metric registry doc::%s is out of date: run `make metrics-inventory`" % OUTPUT)
            sys.exit(1)
        print("%s is up to date" % OUTPUT)
        return
    if sys.argv[1:]:
        sys.exit(__doc__)
    with open(OUTPUT, "w") as f:
        f.write(text)
    print("wrote %s" % OUTPUT)


if __name__ == "__main__":
    main()
