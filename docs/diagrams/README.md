# Diagrams

The `.drawio` files are the source; the `.png` files next to them are what the
Markdown documents embed. Edit a diagram in draw.io (desktop app or
app.diagrams.net), then re-export its PNG:

```bash
# macOS draw.io desktop app; on Linux the binary is `drawio`
DRAWIO=/Applications/draw.io.app/Contents/MacOS/draw.io
for f in docs/diagrams/*.drawio; do
  "$DRAWIO" -x -f png -s 1.5 -t -b 2 -o "${f%.drawio}.png" "$f"
done
```

`readme-gitops-setup.drawio` and `readme-overview.drawio` hold two copies each:
the upper one for GitHub's dark mode, the lower one for light mode. The root
README embeds both with `#gh-dark-mode-only` / `#gh-light-mode-only`. Export
them as separate PNGs instead of one (skip them in the loop above):

```bash
S=$(mktemp -d)
for spec in readme-gitops-setup:550 readme-overview:970; do
  n=${spec%%:*}; y=${spec##*:}
  python3 docs/diagrams/split-variants.py docs/diagrams/$n.drawio $y $S/$n-dark.drawio $S/$n-light.drawio
  for v in dark light; do
    "$DRAWIO" -x -f png -s 1.5 -t -b 2 -o docs/diagrams/$n-$v.png $S/$n-$v.drawio
  done
done
```

Style: sketch shapes, Comic Sans MS, a purple title bar, pastel fills
(blue = API/core, orange = controllers, green = simulated clusters/results,
red = engine/failures, yellow = storage/state), dashed boxes for
clusters, namespaces and processes.

Each diagram sits on a card (the bottom-most shape, a rounded rectangle with a
grey border; white, or a solid #f5f5f5 in the two README diagrams). Keep the
card's fill solid (`fillStyle=solid`): a sketch fill is hatched and looks
see-through. Exporting with a transparent background (`-t`)
gives the PNGs rounded corners in the rendered Markdown and keeps the black
text readable in GitHub's dark mode.
