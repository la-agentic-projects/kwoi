#!/usr/bin/env python3
"""Render docs/benchmarks/kwok-vs-kwoi-baseline-{dark,light}.svg: most clusters on one MacBook
(47 GiB container VM) without any GitOps tool, empty and with podinfo, KWOK vs KWOI.

Values come from the newest docs/benchmarks/results/*-baseline-{kwok,kwoi}-{empty,podinfo}.json
(scripts/sim-baseline.sh, tests/baseline). Style and font follow docs/benchmarks/kwok-vs-kwoi-*.svg,
whose embedded font is reused. No dependencies (plain SVG).
"""
import glob
import json
import math
import os
import re

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "docs", "benchmarks")

THEMES = {
    "dark": dict(text="#a5a7d6", strong="#ffffff", bg="#0f0e2a", grid="#1f1d47", axis="#3a3870",
                 kwok="#ff6b4a", kwoi="#3fd9ea"),
    "light": dict(text="#5b5d8a", strong="#1b1a4b", bg="#ffffff", grid="#eeeff7", axis="#c3c5dc",
                  kwok="#ff6b4a", kwoi="#4b63e6"),
}


def result(sim, mode):
    files = sorted(glob.glob(os.path.join(ROOT, "results", f"*-baseline-{sim}-{mode}.json")))
    if not files:
        raise SystemExit(f"no result for {sim} {mode}")
    run = json.load(open(files[-1]))
    ok = [s for s in run["steps"] if s["success"]]
    bad = [s for s in run["steps"] if not s["success"]]
    best = ok[-1]["clusters"] if ok else 0
    if bad:
        why = "VM full" if "machine guard" in bad[0].get("stopReason", "") else "failed"
        note = f"({bad[0]['clusters']:,}: {why})"
    else:
        note = "(largest stage tested, not at the limit)"
    return best, note, os.path.basename(files[-1])


def font_face():
    s = open(os.path.join(ROOT, "kwok-vs-kwoi-dark.svg")).read()
    m = re.search(r"@font-face\{[^}]*\}", s)
    return m.group(0) if m else ""


data = {(sim, mode): result(sim, mode) for sim in ("kwok", "kwoi") for mode in ("empty", "podinfo")}

W, H = 960, 640
L, R, T, B = 90, 40, 160, 90
PW, PH = W - L - R, H - T - B
YMIN = 10
_top = max(v[0] for v in data.values()) * 1.3
YMAX = min(m * 10 ** e for e in range(1, 10) for m in (1, 2, 5) if m * 10 ** e >= _top)
XS = {"empty": L + PW * 0.36, "podinfo": L + PW * 0.64}


def Y(v):
    return T + PH - (math.log10(v) - math.log10(YMIN)) / (math.log10(YMAX) - math.log10(YMIN)) * PH


def render(theme):
    c = THEMES[theme]
    css = f"""
  {font_face()}
  text{{font-family:"KWOI Nunito",Nunito,ui-rounded,system-ui,-apple-system,"Segoe UI",sans-serif;font-size:14px;font-weight:600;fill:{c['text']}}}
  .title{{font-size:25px;font-weight:800;letter-spacing:-.3px;fill:{c['strong']}}}
  .name{{font-size:16px;font-weight:800;fill:{c['strong']}}}
  .num{{font-size:17px;font-weight:800;fill:{c['strong']}}}
  .tick{{font-size:13px}}
  .cat{{font-size:15px;font-weight:800;fill:{c['strong']}}}
  .halo{{paint-order:stroke;stroke:{c['bg']};stroke-width:7;stroke-linejoin:round}}
  .grid{{stroke:{c['grid']}}}
  .axis{{stroke:{c['axis']}}}
  .kwok{{fill:{c['kwok']};stroke:{c['kwok']}}}
  .kwoi{{fill:{c['kwoi']};stroke:{c['kwoi']}}}
  .line{{fill:none;stroke-width:3.5;stroke-linecap:round;stroke-linejoin:round}}
  .dot{{stroke:{c['bg']};stroke-width:3}}
"""
    s = [f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" role="img" '
         f'aria-label="Most clusters on one MacBook without GitOps, empty and with podinfo: KWOK versus KWOI">',
         f"<style>{css}</style>",
         f'<rect x=".5" y=".5" width="{W - 1}" height="{H - 1}" rx="20" fill="{c["bg"]}" stroke="{c["grid"]}"/>',
         '<text class="title" x="40" y="52">Clusters on one MacBook (47 GiB VM), no GitOps tool</text>',
         '<text x="40" y="77">Most clusters reached · log scale · all measured · data: docs/benchmarks/kwok-vs-kwoi-baseline.md</text>']
    for i, (cls, name, desc) in enumerate((("kwok", "KWOK", "kube-apiserver + etcd + controllers per cluster"),
                                           ("kwoi", "KWOI", "all clusters in one process"))):
        y = 107 + i * 25
        s.append(f'<circle class="{cls}" cx="46" cy="{y}" r="5.5"/>')
        s.append(f'<text x="62" y="{y + 5}"><tspan class="name">{name}</tspan><tspan dx="8">{desc}</tspan></text>')
    for e in range(int(math.log10(YMIN)), int(math.log10(YMAX)) + 1):
        for m in (1, 2, 5):
            v = m * 10 ** e
            if v < YMIN or v > YMAX:
                continue
            y = Y(v)
            cls = "axis" if v == YMIN else "grid"
            s.append(f'<line class="{cls}" x1="{L}" x2="{L + PW}" y1="{y:.1f}" y2="{y:.1f}"/>')
            s.append(f'<text class="tick" x="{L - 12}" y="{y + 4.5:.1f}" text-anchor="end">{v:,}</text>')
    s.append(f'<text class="tick" x="26" y="{T + PH / 2:.0f}" transform="rotate(-90 26 {T + PH / 2:.0f})" text-anchor="middle">Clusters (log scale)</text>')
    for mode, name, sub in (("empty", "Empty", "1 node per cluster"),
                            ("podinfo", "With podinfo", "Deployment (2 replicas) + Service")):
        s.append(f'<text class="cat" x="{XS[mode]:.1f}" y="{T + PH + 25}" text-anchor="middle">{name}</text>')
        s.append(f'<text class="tick" x="{XS[mode]:.1f}" y="{T + PH + 44}" text-anchor="middle">{sub}</text>')
    s.append(f'<text class="tick" x="{L + PW / 2:.0f}" y="{H - 16}" text-anchor="middle">Created directly through each cluster\'s API; a stage passes when every cluster is ready</text>')
    for sim in ("kwok", "kwoi"):
        pts = [(XS[m], Y(max(data[(sim, m)][0], YMIN)), data[(sim, m)]) for m in ("empty", "podinfo")]
        s.append(f'<path class="line {sim}" d="M{pts[0][0]:.1f},{pts[0][1]:.1f} L{pts[1][0]:.1f},{pts[1][1]:.1f}"/>')
        for k, (x, y, (v, note, _)) in enumerate(pts):
            s.append(f'<circle class="{sim} dot" cx="{x:.1f}" cy="{y:.1f}" r="8"/>')
            anchor, dx = ("end", -16) if k == 0 else ("start", 16)
            s.append(f'<text class="halo" x="{x + dx:.1f}" y="{y + 5:.1f}" text-anchor="{anchor}"><tspan class="num">{v:,}</tspan> <tspan>{note}</tspan></text>')
    s.append("</svg>")
    out = os.path.join(ROOT, f"kwok-vs-kwoi-baseline-{theme}.svg")
    open(out, "w").write("\n".join(s) + "\n")
    return out


for t in THEMES:
    print("wrote", render(t))
print("from", ", ".join(v[2] for v in data.values()))
