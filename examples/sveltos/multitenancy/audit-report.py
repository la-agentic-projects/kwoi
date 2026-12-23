#!/usr/bin/env python3
"""Reads per pod from the management cluster's audit log (scripts/sveltos-multitenancy.sh audit).

  audit-report.py PODS_JSON                  Secrets read per pod, by namespace
  audit-report.py --impersonation PODS_JSON  ConfigMaps read by Sveltos pods as a tenant

stdin: audit.log (JSON lines). PODS_JSON: `kubectl get pods -A -o json`, to map source IPs to
pods: pods sharing one ServiceAccount (e.g. all grouped sveltos-agent instances) are told
apart by IP.
"""
import collections
import json
import sys

impersonation = sys.argv[1] == "--impersonation"
pods = {}
for p in json.load(open(sys.argv[-1]))["items"]:
    ip = p.get("status", {}).get("podIP")
    if ip:
        pods[ip] = p["metadata"]["name"]


def events():
    for line in sys.stdin:
        try:
            yield json.loads(line)
        except ValueError:
            continue


def short(user):
    return user.replace("system:serviceaccount:", "")


if impersonation:
    seen = collections.Counter()
    for e in events():
        ref, imp = e.get("objectRef", {}), e.get("impersonatedUser")
        if ref.get("resource") != "configmaps" or not imp:
            continue
        pod = pods.get((e.get("sourceIPs") or ["?"])[0], "?")
        code = e.get("responseStatus", {}).get("code", 0)
        seen[f"{pod} ({short(e['user']['username'])}) as {short(imp['username'])} "
             f"{e['verb']} {ref.get('namespace')}/{ref.get('name')} -> {code}"] += 1
    for line, n in sorted(seen.items()):
        print(f"{line} x{n}")
    sys.exit(0)

reads = collections.defaultdict(collections.Counter)
for e in events():
    ref = e.get("objectRef", {})
    if ref.get("resource") != "secrets" or e.get("verb") not in ("get", "list", "watch"):
        continue
    who = pods.get((e.get("sourceIPs") or ["?"])[0], "?")
    imp = e.get("impersonatedUser", {}).get("username")
    if imp:
        who += f" as {short(imp)}"
    reads[f"{who} ({short(e['user']['username'])})"][ref.get("namespace", "*")] += 1

print(f"{'pod (service account)':75s} secrets read, by namespace ('*' = all namespaces)")
for who in sorted(reads):
    print(f"{who[:75]:75s} {dict(sorted(reads[who].items()))}")
