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

Style: sketch shapes, Comic Sans MS, a purple title bar, pastel fills
(blue = API/core, orange = controllers, green = simulated clusters/results,
red = engine/failures, yellow = storage/state), dashed boxes for
clusters, namespaces and processes.

Each diagram sits on a white card (the bottom-most shape, a rounded rectangle
with a light grey border). Exporting with a transparent background (`-t`)
gives the PNGs rounded corners in the rendered Markdown and keeps the black
text readable in GitHub's dark mode.
