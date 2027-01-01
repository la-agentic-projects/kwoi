#!/usr/bin/env python3
"""Break down the memory of a kind node: where does the node's working set go?

Reads, without estimating:
  - the kubelet's /stats/summary: node, system containers (kubelet, runtime = containerd and its
    shims, misc), every pod at pod level (includes the pause container) and per container;
  - the node container's cgroup v2 memory.stat (anon, page cache, kernel memory) and the working
    set (memory.current - inactive_file, the kubelet's definition) of the largest cgroups;
  - the RSS of the node's processes, summed per program.

Usage: scripts/node-memory-breakdown.py <kube-context> <node-container> [label] > out.json
Prints a JSON document and a human-readable summary on stderr.
"""
import collections
import json
import subprocess
import sys

MIB = 1 << 20


def run(*cmd):
    return subprocess.run(cmd, check=True, capture_output=True, text=True).stdout


def node_sh(node, script):
    return run("docker", "exec", node, "sh", "-c", script)


def main():
    ctx, node = sys.argv[1], sys.argv[2]
    label = sys.argv[3] if len(sys.argv) > 3 else ""
    kube_node = run("kubectl", "--context", ctx, "get", "nodes", "-o", "jsonpath={.items[0].metadata.name}")
    summary = json.loads(run("kubectl", "--context", ctx, "get", "--raw",
                             f"/api/v1/nodes/{kube_node}/proxy/stats/summary"))

    out = {"label": label, "node": {}, "systemContainers": {}, "namespaces": {}, "kubeSystemPods": {},
           "cgroupRoot": {}, "cgroups": [], "processes": {}}
    out["node"]["workingSetMiB"] = summary["node"]["memory"]["workingSetBytes"] / MIB
    for sc in summary["node"].get("systemContainers", []):
        out["systemContainers"][sc["name"]] = sc.get("memory", {}).get("workingSetBytes", 0) / MIB

    ns = collections.defaultdict(lambda: {"pods": 0, "podLevelMiB": 0.0, "containersMiB": 0.0})
    for p in summary.get("pods", []):
        n = p["podRef"]["namespace"]
        pod_ws = (p.get("memory") or {}).get("workingSetBytes", 0) / MIB
        cont_ws = sum((c.get("memory") or {}).get("workingSetBytes", 0) for c in p.get("containers", [])) / MIB
        ns[n]["pods"] += 1
        ns[n]["podLevelMiB"] += pod_ws
        ns[n]["containersMiB"] += cont_ws
        if n == "kube-system":
            out["kubeSystemPods"][p["podRef"]["name"]] = round(pod_ws, 1)
    out["namespaces"] = {k: {kk: round(vv, 1) for kk, vv in v.items()} for k, v in sorted(ns.items())}

    stat = dict(line.split() for line in node_sh(node, "cat /sys/fs/cgroup/memory.stat").splitlines())
    current = int(node_sh(node, "cat /sys/fs/cgroup/memory.current"))
    keys = ["anon", "file", "active_file", "inactive_file", "shmem", "kernel", "kernel_stack",
            "pagetables", "sec_pagetables", "percpu", "sock", "slab", "slab_reclaimable", "slab_unreclaimable"]
    out["cgroupRoot"] = {k: int(stat[k]) / MIB for k in keys if k in stat}
    out["cgroupRoot"]["current"] = current / MIB
    out["cgroupRoot"]["workingSet"] = (current - int(stat["inactive_file"])) / MIB

    # Working set of every cgroup up to depth 3 above 64 MiB.
    script = r'''for f in $(find /sys/fs/cgroup -mindepth 1 -maxdepth 3 -name memory.current); do
  d=${f%/memory.current}; c=$(cat $f); i=$(awk '$1=="inactive_file"{print $2}' $d/memory.stat)
  echo "$((c-i)) ${d#/sys/fs/cgroup/}"; done'''
    for line in node_sh(node, script).splitlines():
        ws, path = line.split(maxsplit=1)
        if int(ws) >= 64 * MIB:
            out["cgroups"].append({"path": path, "workingSetMiB": round(int(ws) / MIB, 1)})
    out["cgroups"].sort(key=lambda c: -c["workingSetMiB"])

    # PSS (shared pages split between the processes that map them), anonymous and file-backed part,
    # from /proc/<pid>/smaps_rollup; RSS for comparison.
    script = r'''for d in /proc/[0-9]*; do
  [ -r $d/smaps_rollup ] || continue
  c=$(cat $d/comm 2>/dev/null) || continue
  awk -v c="$c" '$1=="Rss:"{r=$2} $1=="Pss_Anon:"{a=$2} $1=="Pss_File:"{f=$2} $1=="Pss_Shmem:"{s=$2} END{print r, a, f, s, c}' $d/smaps_rollup
done'''
    procs = collections.defaultdict(lambda: {"count": 0, "rssMiB": 0.0, "pssAnonMiB": 0.0, "pssFileMiB": 0.0})
    for line in node_sh(node, script).splitlines():
        parts = line.split(maxsplit=4)
        if len(parts) < 5 or not parts[0].isdigit():
            continue
        rss, anon, fil, shm, comm = parts
        procs[comm]["count"] += 1
        procs[comm]["rssMiB"] += int(rss) / 1024
        procs[comm]["pssAnonMiB"] += int(anon or 0) / 1024
        procs[comm]["pssFileMiB"] += (int(fil or 0) + int(shm or 0)) / 1024
    out["processes"] = {k: {kk: (round(vv, 1) if isinstance(vv, float) else vv) for kk, vv in v.items()}
                        for k, v in sorted(procs.items(), key=lambda kv: -(kv[1]["pssAnonMiB"] + kv[1]["pssFileMiB"]))
                        if v["pssAnonMiB"] + v["pssFileMiB"] >= 5}
    out["processTotals"] = {k: round(sum(v[k] for v in procs.values()), 1) for k in ("rssMiB", "pssAnonMiB", "pssFileMiB")}

    json.dump(out, sys.stdout, indent=1)
    print(file=sys.stdout)
    r = out["cgroupRoot"]
    print(f"[{label}] node working set {out['node']['workingSetMiB']:.0f} MiB "
          f"(anon {r['anon']:.0f}, file {r['file']:.0f} of which inactive {r['inactive_file']:.0f}, "
          f"kernel {r.get('kernel', 0):.0f}, sock {r.get('sock', 0):.0f})", file=sys.stderr)
    for k, v in out["systemContainers"].items():
        print(f"  system container {k}: {v:.0f} MiB", file=sys.stderr)
    for k, v in out["namespaces"].items():
        print(f"  ns {k}: {v['pods']} pods, pod level {v['podLevelMiB']:.0f} MiB, containers {v['containersMiB']:.0f} MiB", file=sys.stderr)
    for k, v in out["kubeSystemPods"].items():
        print(f"    {k}: {v} MiB", file=sys.stderr)
    for k, v in list(out["processes"].items())[:12]:
        print(f"  proc {k}: {v['count']} x, PSS anon {v['pssAnonMiB']:.0f} + file {v['pssFileMiB']:.0f} MiB (RSS {v['rssMiB']:.0f})", file=sys.stderr)
    t = out["processTotals"]
    print(f"  all processes: PSS anon {t['pssAnonMiB']:.0f} + file {t['pssFileMiB']:.0f} MiB", file=sys.stderr)


if __name__ == "__main__":
    main()
