#!/usr/bin/env python3
"""Render docs/benchmarks/kwok-vs-kwoi.svg: maximum clusters per MacBook (47 GiB container VM)
by applications per cluster, KWOK vs KWOI (with the real Argo CD managing every cluster).

KWOI values are read from docs/benchmarks/results/*-gitops-argocd-{podinfo-max,stack-10-100}.json, KWOK with one
app from *-kwok-argocd-podinfo-max.json (scripts/kwok-argocd-capacity.py); KWOK with four apps is the
maintainer's measurement on the same machine (docs/benchmarks/kwok-comparison.md).
Filled markers = measured, hollow markers = projected. No dependencies (plain SVG).
"""
import glob
import json
import math
import os

ROOT = os.path.join(os.path.dirname(__file__), "..", "docs", "benchmarks")
OUT = os.path.join(ROOT, "kwok-vs-kwoi.svg")


def gitops_run(label):
    """Newest TestGitOpsStack result of Argo CD with the given label."""
    files = sorted(glob.glob(os.path.join(ROOT, "results", f"*-gitops-argocd-{label}.json")))
    if not files:
        raise SystemExit(f"no Argo CD result for {label}")
    run = json.load(open(files[-1]))
    ok = [s for s in run["steps"] if s["success"]]
    return ok, run.get("stopReason"), os.path.basename(files[-1])


# KWOK, 1 app: newest scripts/kwok-argocd-capacity.py result (same machine, same Argo CD, no limits).
kfiles = sorted(glob.glob(os.path.join(ROOT, "results", "*-kwok-argocd-podinfo-max.json")))
krun = json.load(open(kfiles[-1]))
kok = [st for st in krun["steps"] if st["success"]]
kbad = [st for st in krun["steps"] if not st["success"]]
kwok = [{"x": 1, "y": kok[-1]["clusters"], "measured": True,
         "label": f"{kok[-1]['clusters']} measured" + (f" ({kbad[0]['clusters']}: VM full)" if kbad else "")},
        # 4 apps (kps + ESO + cert-manager): maintainer's run, docs/benchmarks/kwok-comparison.md
        {"x": 4, "y": 34, "measured": True, "label": "34: emergency stop"}]

# KWOI with Argo CD (TestGitOpsStack, one application controller without memory limit).
pod_steps, pod_stop, pod_file = gitops_run("podinfo-max")
stk_steps, stk_stop, stk_file = gitops_run("stack-10-100")


def projection(steps, reserve_mib=4096):
    """Clusters until the node keeps only reserve_mib free: Argo CD + KWOI growth per cluster,
    fitted from the first to the last successful step."""
    a, b = steps[0], steps[-1]
    per = ((b["toolPeakMiB"] - a["toolPeakMiB"]) + (b["kwoiPeakMiB"] - a["kwoiPeakMiB"])) / (b["clusters"] - a["clusters"])
    free = b["nodeAvailableMinMiB"] - reserve_mib
    if per <= 0 or free <= 0:
        return None
    return b["clusters"] + int(free / per / 10) * 10


pod = pod_steps[-1]
kwoi = [{"x": 1, "y": pod["clusters"], "measured": True,
         "label": f"{pod['clusters']:,} measured" + (" (4,000: VM full)" if pod_stop else "")}]
p1 = None if pod_stop else projection(pod_steps)
if p1:
    kwoi.append({"x": 1, "y": p1, "measured": False, "label": f"~{p1:,} (projected)"})
stk = stk_steps[-1]
kwoi.append({"x": 4, "y": stk["clusters"], "measured": True,
             "label": f"{stk['clusters']} measured" + ("" if stk_stop else " (not at the limit)")})
p4 = None if stk_stop else projection(stk_steps)
if p4:
    kwoi.append({"x": 4, "y": p4, "measured": False, "label": f"~{p4} (projected)"})

# ---- layout ---------------------------------------------------------------------------
W, H = 900, 560
L, R, T, B = 78, 30, 112, 92  # plot margins
XLO, XHI = -0.55, 5.55  # x domain: room for point labels left of 1 and right of 4
PW, PH = W - L - R, H - T - B
YMIN, YMAX = 10, 10 ** math.ceil(math.log10(max(p["y"] for p in kwok + kwoi) * 1.3))


def X(x):
    return L + (x - XLO) / (XHI - XLO) * PW


def Y(y):
    return T + PH - (math.log10(y) - math.log10(YMIN)) / (math.log10(YMAX) - math.log10(YMIN)) * PH


css = """
  .surface{fill:#ffffff}.ink{fill:#191919}.ink2{fill:#666666}.grid{stroke:#e7e7e7}.axis{stroke:#c2c2c2}
  .kwok{stroke:#f47230;fill:#f47230}.kwoi{stroke:#257de0;fill:#257de0}.hollow{fill:#ffffff}
  @media (prefers-color-scheme: dark){
    .surface{fill:#191919}.ink{fill:#efefef}.ink2{fill:#9c9c9c}.grid{stroke:#303030}.axis{stroke:#474747}
    .kwok{stroke:#e76624;fill:#e76624}.kwoi{stroke:#338ced;fill:#338ced}.hollow{fill:#191919}
  }
  text{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Helvetica,Arial,sans-serif}
"""
s = [f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" role="img" '
     f'aria-label="Maximum clusters on one MacBook by applications per cluster: KWOK versus KWOI">',
     f"<style>{css}</style>", f'<rect class="surface" width="{W}" height="{H}" rx="8"/>',
     f'<text class="ink" x="{L}" y="32" font-size="18" font-weight="600">Clusters on one MacBook (47 GiB VM), managed by Argo CD</text>',
     f'<text class="ink2" x="{L}" y="54" font-size="13">Most clusters reached · log scale · filled = measured, hollow = projected · data: docs/benchmarks/kwok-comparison.md</text>']
# grid + y ticks (log)
for e in range(int(math.log10(YMIN)), int(math.log10(YMAX)) + 1):
    for m in (1, 2, 5):
        v = m * 10 ** e
        if v < YMIN or v > YMAX:
            continue
        y = Y(v)
        s.append(f'<line class="grid" x1="{L}" x2="{L + PW}" y1="{y:.1f}" y2="{y:.1f}" stroke-width="1"/>')
        s.append(f'<text class="ink2" x="{L - 10}" y="{y + 4:.1f}" font-size="12" text-anchor="end">{v:,}</text>')
s.append(f'<line class="axis" x1="{L}" x2="{L + PW}" y1="{T + PH}" y2="{T + PH}" stroke-width="1"/>')
s.append(f'<text class="ink2" x="22" y="{T + PH / 2:.0f}" font-size="12" transform="rotate(-90 22 {T + PH / 2:.0f})" text-anchor="middle">Clusters (log scale)</text>')
# x ticks
for x, name, sub in ((1, "1 app", "podinfo"), (2, "2", ""), (3, "3", ""), (4, "4 apps", "podinfo, kube-prometheus-stack,")):
    s.append(f'<text class="ink2" x="{X(x):.1f}" y="{T + PH + 20}" font-size="12" text-anchor="middle">{name}</text>')
    if sub:
        s.append(f'<text class="ink2" x="{X(x):.1f}" y="{T + PH + 36}" font-size="11" text-anchor="middle">{sub}</text>')
s.append(f'<text class="ink2" x="{X(4):.1f}" y="{T + PH + 50}" font-size="11" text-anchor="middle">external-secrets, cert-manager</text>')
s.append(f'<text class="ink2" x="{L + PW / 2:.0f}" y="{H - 12}" font-size="12" text-anchor="middle">Applications per cluster (Argo CD ApplicationSets)</text>')


def series(points, cls, name):
    meas = sorted([p for p in points if p["measured"]], key=lambda p: p["x"])
    best = {}
    for p in points:  # line through the highest value per x (measured or projected)
        if p["x"] not in best or p["y"] > best[p["x"]]["y"]:
            best[p["x"]] = p
    tops = [best[k] for k in sorted(best)]
    d = " ".join(f'{"M" if i == 0 else "L"}{X(p["x"]):.1f},{Y(p["y"]):.1f}' for i, p in enumerate(tops))
    dashed = ' stroke-dasharray="6 5"' if any(not p["measured"] for p in tops) else ""
    out = [f'<path class="{cls}" d="{d}" fill="none" stroke-width="2"{dashed}/>']
    if len(meas) > 1:
        dm = " ".join(f'{"M" if i == 0 else "L"}{X(p["x"]):.1f},{Y(p["y"]):.1f}' for i, p in enumerate(meas))
        out.append(f'<path class="{cls}" d="{dm}" fill="none" stroke-width="2"/>')
    for p in points:
        cx, cy = X(p["x"]), Y(p["y"])
        if p["measured"]:
            out.append(f'<circle class="{cls}" cx="{cx:.1f}" cy="{cy:.1f}" r="5"/>')
        else:
            out.append(f'<circle class="{cls} hollow" cx="{cx:.1f}" cy="{cy:.1f}" r="5" stroke-width="2"/>')
        anchor, dx = ("start", 10) if p["x"] == 4 else ("end", -10)
        out.append(f'<text class="ink" x="{cx + dx:.1f}" y="{cy + 4:.1f}" font-size="12" text-anchor="{anchor}">{p["label"]}</text>')
    return out


s += series(kwok, "kwok", "KWOK")
s += series(kwoi, "kwoi", "KWOI")
# legend (below the subtitle)
for i, (cls, name, desc) in enumerate((("kwok", "KWOK", "kube-apiserver + etcd per cluster"),
                                       ("kwoi", "KWOI", "all clusters in one process; limit: Argo CD controller memory"))):
    y = 80 + i * 20
    s.append(f'<line class="{cls}" x1="{L}" x2="{L + 22}" y1="{y - 4}" y2="{y - 4}" stroke-width="2"/>')
    s.append(f'<circle class="{cls}" cx="{L + 11}" cy="{y - 4}" r="4"/>')
    s.append(f'<text class="ink" x="{L + 30}" y="{y}" font-size="12"><tspan font-weight="600">{name}</tspan> <tspan class="ink2">{desc}</tspan></text>')
s.append("</svg>")
open(OUT, "w").write("\n".join(s) + "\n")
print(f"wrote {OUT} (KWOI from {pod_file}, {stk_file}; projections: 1 app {p1}, 4 apps {p4})")
