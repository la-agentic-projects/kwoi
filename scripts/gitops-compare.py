#!/usr/bin/env python3
"""Print Markdown tables comparing Argo CD, Flux and Sveltos on KWOI from the newest
docs/benchmarks/results/*-gitops-<tool>-<label>.json files (written by TestGitOpsStack).

usage: scripts/gitops-compare.py [label ...]   (default: podinfo-max stack-10-100)
"""
import glob
import json
import os
import sys

ROOT = os.path.join(os.path.dirname(__file__), "..", "docs", "benchmarks", "results")
TOOLS = ("argocd", "flux", "sveltos")
NAMES = {"argocd": "Argo CD", "flux": "Flux", "sveltos": "Sveltos"}


def newest(tool, label):
    files = sorted(glob.glob(os.path.join(ROOT, f"*-gitops-{tool}-{label}.json")))
    return (json.load(open(files[-1])), os.path.basename(files[-1])) if files else (None, None)


def gib(mib):
    return f"{mib / 1024:.1f} GiB" if mib >= 1024 else f"{mib:.0f} MiB"


def heap(st):
    s = st.get("simulatorStats") or {}
    return s.get("heapAllocBytes", 0) / 2**20


def top_components(st, n=3):
    comps = sorted((st.get("componentPeaks") or {}).items(), key=lambda kv: -kv[1]["workingSetMiB"])
    return ", ".join(f"{k} {gib(v['workingSetMiB'])}" for k, v in comps[:n] if v["workingSetMiB"] >= 20)


def summary(label):
    print(f"\n### {label}: most clusters per tool\n")
    print("| Tool | Version | Most clusters (all apps deployed) | Next step | Tool memory at max | Tool CPU peak | KWOI working set / heap at max | Largest components |")
    print("|---|---|---:|---|---:|---:|---:|---|")
    for t in TOOLS:
        run, f = newest(t, label)
        if not run:
            print(f"| {NAMES[t]} | – | not run | | | | | |")
            continue
        ok = [s for s in run["steps"] if s["success"]]
        bad = [s for s in run["steps"] if not s["success"]]
        last = ok[-1] if ok else None
        nxt = f"{bad[0]['clusters']:,}: {bad[0]['stopReason']}" if bad else "not reached (no failure)"
        ver = run["version"].rsplit(":", 1)[-1]
        if last:
            print(f"| {NAMES[t]} | {ver} | {last['clusters']:,} | {nxt} | {gib(last['toolPeakMiB'])} | {last['toolPeakCores']:.1f} | "
                  f"{gib(last['kwoiPeakMiB'])} / {gib(heap(last))} | {top_components(last)} |")
        else:
            print(f"| {NAMES[t]} | {ver} | 0 | {nxt} | | | | |")


def per_step(label):
    runs = {t: newest(t, label)[0] for t in TOOLS}
    steps = sorted({s["clusters"] for r in runs.values() if r for s in r["steps"]})
    print(f"\n### {label}: resources per step\n")
    hdr = "| Clusters | Apps |"
    sep = "|---:|---:|"
    for t in TOOLS:
        hdr += f" {NAMES[t]} memory | {NAMES[t]} CPU | {NAMES[t]} time | KWOI ({NAMES[t]} run) |"
        sep += "---:|---:|---:|---:|"
    print(hdr)
    print(sep)
    for n in steps:
        row = f"| {n:,} |"
        apps = ""
        cells = ""
        for t in TOOLS:
            st = next((s for s in (runs[t] or {"steps": []})["steps"] if s["clusters"] == n), None)
            if not st:
                cells += " – | – | – | – |"
                continue
            apps = f"{st['applications']:,}"
            if st["success"]:
                tm = f"{st['allReadySeconds']:.0f} s"
            else:
                tm = f"❌ {st['ready']}/{st['applications']}"
            cells += (f" {gib(st['toolPeakMiB'])} | {st['toolPeakCores']:.1f} | {tm} | "
                      f"{gib(st['kwoiPeakMiB'])} (heap {gib(heap(st))}) |")
        print(row + f" {apps} |" + cells)


def components(label):
    print(f"\n### {label}: peak memory per component at the last successful step\n")
    for t in TOOLS:
        run, _ = newest(t, label)
        if not run:
            continue
        ok = [s for s in run["steps"] if s["success"]]
        if not ok:
            continue
        st = ok[-1]
        comps = sorted((st.get("componentPeaks") or {}).items(), key=lambda kv: -kv[1]["workingSetMiB"])
        print(f"- **{NAMES[t]}** ({st['clusters']:,} clusters): " +
              ", ".join(f"{k} {gib(v['workingSetMiB'])} / {v['cpuCores']:.2f} cores" for k, v in comps))


labels = sys.argv[1:] or ["podinfo-max", "stack-10-100"]
for lb in labels:
    summary(lb)
    per_step(lb)
    components(lb)
