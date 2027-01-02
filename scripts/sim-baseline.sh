#!/usr/bin/env bash
# KWOK vs. KWOI without GitOps (docs/benchmarks/kwok-vs-kwoi-baseline.md): how many empty clusters
# and how many clusters with podinfo one machine holds. Both simulators run as Docker containers in
# the same container VM (OrbStack/Docker Desktop); tests/baseline creates clusters in cumulative
# stages, creates podinfo directly through each cluster's API (no GitOps tool), checks every
# cluster and stops when the VM has less than MIN_FREE_MIB available or swaps.
#
#   scripts/sim-baseline.sh kwoi empty   1000,10000,50000,100000,200000,350000
#   scripts/sim-baseline.sh kwoi podinfo 1000,10000,25000,50000,100000,150000
#   scripts/sim-baseline.sh kwok empty   10,25,50,75,100,125,150,200
#   scripts/sim-baseline.sh kwok podinfo 10,25,50,75,100,125,150,200
#   scripts/sim-baseline.sh down
#
# Each run starts from a clean simulator (KWOI container restarted, KWOK clusters deleted) and
# removes it at the end. Needs docker, kwokctl (kwok runs), helm (podinfo chart).
# Env: MIN_FREE_MIB (4096), MAX_SWAP_MIB (1024), KWOK_PARALLEL (4), CONCURRENCY (64),
#      KWOI_IMAGE (kwoi:dev, built from the working tree), BASELINE_PORT (16460)
set -euo pipefail
cd "$(dirname "$0")/.."
DIR="$PWD/.e2e-baseline"
PORT=${BASELINE_PORT:-16460}
IMAGE=${KWOI_IMAGE:-kwoi:dev}

probe() {
  docker inspect simbase-probe >/dev/null 2>&1 || docker run -d --name simbase-probe alpine:3 sleep infinity >/dev/null
}

kwoi_down() { docker rm -f simbase-kwoi >/dev/null 2>&1 || true; }

kwok_down() {
  local c
  for c in $(kwokctl get clusters 2>/dev/null | grep '^bl-' || true); do
    kwokctl delete cluster --name "$c" >/dev/null 2>&1 || true
  done
}

kwoi_up() {
  kwoi_down
  rm -rf "$DIR/ca" "$DIR/data"; mkdir -p "$DIR/ca" "$DIR/data"
  docker build -q --build-arg VERSION="$(git describe --tags --always --dirty)" -t "$IMAGE" . >/dev/null
  make -s build >/dev/null
  bin/kwoi init-ca --data-dir "$DIR/ca" >/dev/null
  local tok; tok=$(openssl rand -hex 24)
  docker run -d --name simbase-kwoi -p "127.0.0.1:$PORT:6443" -v "$DIR/ca:/var/lib/kwoi" "$IMAGE" \
    serve --listen :6443 --data-dir /var/lib/kwoi --admin-token "$tok" --workers 16 --persist-clusters=false \
    --external-url "https://127.0.0.1:$PORT" --host 127.0.0.1 --log-level warn >/dev/null
  python3 - "$DIR" "$PORT" "$tok" <<'PY'
import base64, json, sys
d, port, tok = sys.argv[1:4]
ca = open(d + "/ca/ca.crt", "rb").read()
json.dump({"server": "https://127.0.0.1:" + port, "caData": base64.b64encode(ca).decode(), "token": tok},
          open(d + "/data/admin.json", "w"))
PY
  for _ in $(seq 1 100); do KWOI_DATA_DIR="$DIR/data" bin/kwoi get stats >/dev/null 2>&1 && return; sleep 0.2; done
  KWOI_DATA_DIR="$DIR/data" bin/kwoi get stats
}

manifest() {
  mkdir -p "$DIR"
  helm repo add podinfo https://stefanprodan.github.io/podinfo >/dev/null 2>&1 || true
  helm template podinfo podinfo/podinfo --version 7.1.0 --namespace podinfo --set replicaCount=2 --skip-tests > "$DIR/podinfo.yaml"
}

run() {
  local sim=$1 mode=$2 steps=$3
  probe
  kwoi_down; kwok_down
  [ "$mode" = podinfo ] && manifest
  [ "$sim" = kwoi ] && kwoi_up
  local rc=0
  BASELINE=1 SIM="$sim" MODE="$mode" STEPS="$steps" PROBE=simbase-probe PODINFO_MANIFEST="$DIR/podinfo.yaml" \
    KWOI_DATA_DIR="$DIR/data" KWOI_CONTAINER=simbase-kwoi \
    go test -count=1 -timeout 8h -v -run '^TestBaseline$' ./tests/baseline/ || rc=$?
  kwoi_down; kwok_down
  return $rc
}

case "${1:-}" in
  kwoi|kwok) run "$1" "${2:?mode: empty|podinfo}" "${3:?steps}" ;;
  down) kwoi_down; kwok_down; docker rm -f simbase-probe >/dev/null 2>&1 || true; rm -rf "$DIR" ;;
  *) echo "usage: $0 kwoi|kwok empty|podinfo STEPS | down"; exit 2 ;;
esac
