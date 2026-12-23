#!/usr/bin/env python3
"""Agent groups vs. tenants and shards (used by test.sh).

argv[1]: `kubectl get configmaps -n projectsveltos -o json`
argv[2]: `kubectl get sveltosclusters -A -o json`
Prints one line per agent group: name, component, namespace label, shard label, member count,
the shards of its members, and MIXED-TENANT / MIXED-SHARD markers. Members are listed by name
only, so a member counts as belonging to the group's namespace only if a SveltosCluster of
that name exists there.
"""
import json
import sys

clusters = {}  # name -> {namespace: shard}
for c in json.load(open(sys.argv[2]))["items"]:
    md = c["metadata"]
    shard = (md.get("annotations") or {}).get("sharding.projectsveltos.io/key", "-")
    clusters.setdefault(md["name"], {})[md["namespace"]] = shard

for cm in json.load(open(sys.argv[1]))["items"]:
    md, data = cm["metadata"], cm.get("data") or {}
    labels = md.get("labels") or {}
    if "agentgroup.projectsveltos.io/component" not in labels or "members" not in data:
        continue
    ns = labels.get("agentgroup.projectsveltos.io/cluster-namespace")
    names = [m["name"] for m in json.loads(data["members"])]
    shards = [clusters.get(n, {}).get(ns, "?") for n in names]
    flags = []
    if "?" in shards:
        flags.append("MIXED-TENANT")  # a member that is not a cluster of this namespace
    if len(set(shards)) > 1:
        flags.append("MIXED-SHARD")
    print(md["name"], labels["agentgroup.projectsveltos.io/component"], ns,
          "shard-label" if "agentgroup.projectsveltos.io/shard" in labels else "no-shard-label",
          f"members={len(names)}", "shards=" + ",".join(sorted(set(shards))), " ".join(flags))
