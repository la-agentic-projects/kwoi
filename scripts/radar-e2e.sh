#!/usr/bin/env bash
# Skyhook Radar against simulated clusters (docs/integrations.md): downloads the pinned Radar
# release (checksum verified) into .e2e-tools/, builds KWOI, starts `kwoi serve` with its own data
# dir and runs tests/radar. No management cluster needed.
#
#   scripts/radar-e2e.sh                                  # TestRadar + TestRadarFleetSweep (100)
#   scripts/radar-e2e.sh -run TestRadarFleetSweep         # extra args go to go test
#   RADAR_CONTEXTS=1000 RADAR_FAULTY=20 scripts/radar-e2e.sh -run TestRadarFleetSweep -timeout 2h
#
# Env: RADAR_VERSION (v1.25.1), RADAR_PORT (16490, KWOI's port), HELM (helm binary; default: helm
#      from PATH, the Helm view subtest is skipped without it).
set -euo pipefail
cd "$(dirname "$0")/.."
VER=${RADAR_VERSION:-v1.25.1}
PORT=${RADAR_PORT:-16490}
TOOLS="$PWD/.e2e-tools/radar-$VER"
DATA="$PWD/.e2e-radar/data"

os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m); [ "$arch" = x86_64 ] && arch=amd64; [ "$arch" = aarch64 ] && arch=arm64
asset="radar_${VER}_${os}_${arch}.tar.gz"
if [ ! -x "$TOOLS/kubectl-radar" ]; then
  rm -rf "$TOOLS"; mkdir -p "$TOOLS"
  base="https://github.com/skyhook-io/radar/releases/download/$VER"
  curl -fsSL -o "$TOOLS/$asset" "$base/$asset"
  curl -fsSL -o "$TOOLS/checksums.txt" "$base/checksums.txt"
  (cd "$TOOLS" && grep " $asset\$" checksums.txt | shasum -a 256 -c - >/dev/null)
  tar -xzf "$TOOLS/$asset" -C "$TOOLS" kubectl-radar
  rm "$TOOLS/$asset"
fi

go build -o bin/kwoi ./cmd/kwoi
rm -rf "$DATA"; mkdir -p "$DATA"
KWOI_DATA_DIR="$DATA" bin/kwoi serve --listen "127.0.0.1:$PORT" > "$DATA/../kwoi.log" 2>&1 &
kwoi_pid=$!
trap 'kill $kwoi_pid 2>/dev/null || true' EXIT
for _ in $(seq 1 50); do [ -f "$DATA/admin.json" ] && break; sleep 0.2; done

RADAR=1 RADAR_BIN="$TOOLS/kubectl-radar" KWOI_DATA_DIR="$DATA" HELM="${HELM:-$(command -v helm || true)}" \
  go test ./tests/radar -count=1 -v -timeout 60m "$@"
