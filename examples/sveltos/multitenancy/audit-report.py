#!/usr/bin/env python3
"""Secret access per pod from the management cluster's audit log (scripts/sveltos-multitenancy.sh audit).

stdin: audit.log (JSON lines); argv[1]: `kubectl get pods -A -o json` to map source IPs to pods.
Pods sharing one ServiceAccount (e.g. all grouped sveltos-agent instances) are told apart by IP.
"""
import collections, json, sys

pods = {}
for p in json.load(open(sys.argv[1]))["items"]:
    ip = p.get("status", {}).get("podIP")
    if ip:
        pods[ip] = p["metadata"]["name"]

reads = collections.defaultdict(collections.Counter)    # (who) -> Counter(namespace/secret)
for line in sys.stdin:
    try:
        e = json.loads(line)
    except ValueError:
        continue
    ref = e.get("objectRef", {})
    if ref.get("resource") != "secrets" or e.get("verb") not in ("get", "list", "watch"):
        continue
    user = e["user"]["username"].replace("system:serviceaccount:", "")
    imp = e.get("impersonatedUser", {}).get("username", "").replace("system:serviceaccount:", "")
    src = (e.get("sourceIPs") or ["?"])[0]
    who = pods.get(src, src)
    if imp:
        who += f" as {imp}"
    code = e.get("responseStatus", {}).get("code", 0)
    target = f"{ref.get('namespace', '*')}/{ref.get('name', '*')} {e['verb']}{'' if code < 400 else f' -> {code}'}"
    reads[f"{who} ({user})"][target] += 1

def tenant_of(target):
    ns = target.split("/")[0]
    return ns if ns.startswith("tenant-") else "other"

print(f"{'pod (service account)':70s} secrets read, by namespace")
for who in sorted(reads):
    by_ns = collections.Counter()
    for t, n in reads[who].items():
        by_ns[t.split("/")[0]] += n
    print(f"{who[:70]:70s} {dict(sorted(by_ns.items()))}")
