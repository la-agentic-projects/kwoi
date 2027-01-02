#!/usr/bin/env bash
# Runs simulator-only benchmark scenarios. Each scenario uses a fresh `kwoi serve` process so
# memory measurements are not influenced by previous runs.
#
# Usage: scripts/benchmark.sh <scenario>... (see `kwoi bench --help`)
# Env:   KWOI_BENCH_OUT (default docs/benchmarks/results), KWOI_BENCH_ARGS (extra bench flags),
#        KWOI_SERVE_ARGS (extra serve flags), KWOI_BENCH_PORT (default 16443)
set -euo pipefail
cd "$(dirname "$0")/.."
BIN=${BIN:-bin/kwoi}
[ -x "$BIN" ] || make build
OUT=${KWOI_BENCH_OUT:-docs/benchmarks/results}
PORT=${KWOI_BENCH_PORT:-16443}
mkdir -p "$OUT"
DATA=$(mktemp -d)
trap 'kill "${PID:-0}" 2>/dev/null || true' EXIT
for sc in "$@"; do
  stamp=$(date -u +%Y%m%dT%H%M%SZ)
  log="$OUT/$stamp-$sc-server.log"
  KWOI_DATA_DIR="$DATA" "$BIN" serve --listen "127.0.0.1:$PORT" --log-level warn --persist-clusters=false ${KWOI_SERVE_ARGS:-} >"$log" 2>&1 &
  PID=$!
  for _ in $(seq 1 50); do [ -f "$DATA/admin.json" ] && break; sleep 0.1; done
  sleep 0.5
  echo "== scenario $sc (server pid $PID, $("$BIN" --version))"
  KWOI_DATA_DIR="$DATA" "$BIN" bench --scenario "$sc" --server-pid "$PID" -o "$OUT/$stamp-$sc.json" ${KWOI_BENCH_ARGS:-}
  kill "$PID"; wait "$PID" 2>/dev/null || true
  rm -f "$DATA/admin.json"
done
