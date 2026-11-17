#!/usr/bin/env python3
"""Drift gate: deploy/monitoring/{app-alerts,slo-rules}.yml vs the chart.

The flat rule files are hand-kept copies of the PrometheusRule the Helm
chart renders (templates/prometheusrule.yaml), for a Prometheus that is not
run by prometheus-operator. They scope every selector to job="group-mapping"
only, while the chart adds namespace="<release namespace>". This script
parses the rendered chart (release "group-mapping"), strips that namespace
matcher from every expr, and compares the rule groups semantically (comments
and YAML formatting are ignored) against the two flat files: groups named
"*.slo.*" belong in slo-rules.yml, every other group in app-alerts.yml.

Usage: check-monitoring-drift.py <rendered-chart.yaml> <namespace>
Exits 1 and prints the first differing rule on drift.
"""
import re
import sys

import yaml

APP = "deploy/monitoring/app-alerts.yml"
SLO = "deploy/monitoring/slo-rules.yml"


def norm_expr(expr, ns):
    # Drop the chart-only namespace matcher, then collapse whitespace so a
    # reflowed-but-identical expression is not reported as drift.
    expr = re.sub(r',\s*namespace="%s"' % re.escape(ns), "", expr)
    return " ".join(expr.split())


def norm_groups(groups, ns):
    out = []
    for g in groups:
        g = dict(g)
        rules = []
        for r in g.get("rules", []):
            r = dict(r)
            r["expr"] = norm_expr(str(r["expr"]), ns)
            if "annotations" in r:
                r["annotations"] = {
                    k: " ".join(str(v).split()) for k, v in r["annotations"].items()
                }
            rules.append(r)
        g["rules"] = rules
        out.append(g)
    return out


def main():
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    rendered, ns = sys.argv[1], sys.argv[2]
    rules = [
        d
        for d in yaml.safe_load_all(open(rendered))
        if d and d.get("kind") == "PrometheusRule"
        # platform-audit's vendored rules have no flat copy here: the
        # library's own file is the source (validate-chart.sh checks them).
        and not d["metadata"]["name"].endswith("-platform-audit")
    ]
    if len(rules) != 1:
        sys.exit("expected exactly one PrometheusRule in %s, got %d" % (rendered, len(rules)))
    chart = norm_groups(rules[0]["spec"]["groups"], ns)
    want = {
        APP: [g for g in chart if ".slo." not in g["name"]],
        SLO: [g for g in chart if ".slo." in g["name"]],
    }
    drift = False
    for path, groups in want.items():
        flat = norm_groups(yaml.safe_load(open(path))["groups"], ns)
        if flat == groups:
            continue
        drift = True
        print("DRIFT: %s does not match the rendered chart" % path)
        fnames = [g["name"] for g in flat]
        cnames = [g["name"] for g in groups]
        if fnames != cnames:
            print("  groups: flat=%s chart=%s" % (fnames, cnames))
            continue
        for fg, cg in zip(flat, groups):
            fr = {r.get("alert") or r.get("record"): r for r in fg["rules"]}
            cr = {r.get("alert") or r.get("record"): r for r in cg["rules"]}
            for name in sorted(set(fr) | set(cr)):
                if fr.get(name) != cr.get(name):
                    print("  %s / %s:" % (fg["name"], name))
                    print("    flat : %s" % fr.get(name))
                    print("    chart: %s" % cr.get(name))
            if {k: v for k, v in fg.items() if k != "rules"} != {
                k: v for k, v in cg.items() if k != "rules"
            }:
                print("  %s: group attributes differ" % fg["name"])
    if drift:
        print("Update deploy/monitoring/*.yml to match templates/prometheusrule.yaml.")
        sys.exit(1)
    print("deploy/monitoring/*.yml match the rendered PrometheusRule.")


if __name__ == "__main__":
    main()
