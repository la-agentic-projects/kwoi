#!/usr/bin/env bash
# Finds the largest scale one machine sustains: runs `kwoi bench` stages with growing cluster
# counts, each on a fresh `kwoi serve` (native, not in a container), and ends a series at the
# first stage that fails.
#
# Usage: scripts/benchmark-max.sh empty|loaded [CLUSTERS...]
#   empty:  clusters with 3 nodes each, no workloads
#   loaded: 5 workloads (Deployment with 3 replicas + Service + ConfigMap) per cluster
# A stage fails when: bench reports failure (e.g. readiness timeout), any request phase has
# errors, GET/LIST/WATCH/PATCH p99 > 1 s, server RSS exceeds KWOI_MAX_RSS_GIB, or swap use grows
# by more than KWOI_MAX_SWAP_GROWTH_MIB (the watchdog then stops the server).
# Env: KWOI_MAX_RSS_GIB (45), KWOI_MAX_SWAP_GROWTH_MIB (2048), KWOI_BENCH_TIMEOUT (30m),
#      KWOI_BENCH_PORT (16443), KWOI_BENCH_OUT (docs/benchmarks/results), KWOI_SERVE_ARGS.
set -uo pipefail
cd "$(dirname "$0")/.."
series=${1:?usage: $0 empty|loaded [CLUSTERS...]}
shift
case "$series" in
empty) per=0; stages=${*:-15000 30000 60000 120000 250000 500000} ;;
loaded) per=5; stages=${*:-15000 30000 50000 75000 100000 150000} ;;
*) echo "unknown series $series" >&2; exit 2 ;;
esac
BIN=${BIN:-bin/kwoi}
[ -x "$BIN" ] || make build
OUT=${KWOI_BENCH_OUT:-docs/benchmarks/results}
PORT=${KWOI_BENCH_PORT:-16443}
MAX_RSS_KIB=$(( ${KWOI_MAX_RSS_GIB:-45} * 1024 * 1024 ))
MAX_SWAP_MIB=${KWOI_MAX_SWAP_GROWTH_MIB:-2048}
mkdir -p "$OUT"
DATA=$(mktemp -d)
log="$OUT/$(date -u +%Y%m%dT%H%M%SZ)-max-$series.log"
PID=0 WD=0
trap 'kill "$WD" "$PID" 2>/dev/null || true; rm -rf "$DATA"' EXIT

swap_mib() { sysctl -n vm.swapusage | sed -E 's/.*used = ([0-9.]+)M.*/\1/' | cut -d. -f1; }
say() { echo "$(date +%H:%M:%S) $*" | tee -a "$log"; }

# watchdog PID FILE: samples RSS and swap every 2 s, records peaks, stops the server at a limit.
watchdog() {
  local peak=0 swap0 swap peakswap=0 rss
  swap0=$(swap_mib)
  while kill -0 "$1" 2>/dev/null; do
    rss=$(ps -o rss= -p "$1" | tr -d ' ')
    [ -n "$rss" ] && [ "$rss" -gt "$peak" ] && peak=$rss
    swap=$(( $(swap_mib) - swap0 ))
    [ "$swap" -gt "$peakswap" ] && peakswap=$swap
    echo "peakRSSMiB=$((peak / 1024)) swapGrowthMiB=$peakswap" >"$2"
    if [ "${rss:-0}" -gt "$MAX_RSS_KIB" ]; then echo "abort=rss>${KWOI_MAX_RSS_GIB:-45}GiB" >>"$2"; kill "$1"; break; fi
    if [ "$swap" -gt "$MAX_SWAP_MIB" ]; then echo "abort=swap+${swap}MiB" >>"$2"; kill "$1"; break; fi
    sleep 2
  done
}

say "series $series, stages: $stages ($("$BIN" --version), $(sysctl -n hw.ncpu) CPUs, $(( $(sysctl -n hw.memsize) / 1073741824 )) GiB)"
for n in $stages; do
  w=$(( n * per ))
  stamp=$(date -u +%Y%m%dT%H%M%SZ)
  name="$stamp-max-$series-$n"
  KWOI_DATA_DIR="$DATA" KWOI_NO_UPDATE_NOTIFIER=1 "$BIN" serve --listen "127.0.0.1:$PORT" --log-level warn --persist-clusters=false ${KWOI_SERVE_ARGS:-} >"$OUT/$name-server.log" 2>&1 &
  PID=$!
  for _ in $(seq 1 50); do [ -f "$DATA/admin.json" ] && break; sleep 0.1; done
  sleep 0.5
  wdf=$(mktemp)
  watchdog "$PID" "$wdf" &
  WD=$!
  say "stage $n clusters, $w workloads (server pid $PID)"
  KWOI_DATA_DIR="$DATA" KWOI_NO_UPDATE_NOTIFIER=1 "$BIN" bench --scenario custom --clusters "$n" --workloads "$w" \
    --server-pid "$PID" --timeout "${KWOI_BENCH_TIMEOUT:-30m}" -o "$OUT/$name.json" >"$OUT/$name-bench.log" 2>&1
  rc=$?
  kill "$WD" 2>/dev/null; wait "$WD" 2>/dev/null
  kill "$PID" 2>/dev/null; wait "$PID" 2>/dev/null
  rm -f "$DATA/admin.json"
  wd=$(cat "$wdf"); rm -f "$wdf"
  verdict=$(python3 - "$OUT/$name.json" "$rc" "$wd" <<'PY'
import json, sys
path, rc, wd = sys.argv[1], int(sys.argv[2]), sys.argv[3]
problems = [w for w in wd.split() if w.startswith("abort=")]
try:
    r = json.load(open(path))
except (OSError, ValueError):
    r = None
    problems.append("no result")
if r:
    if not r.get("success"):
        problems.append("bench: " + (r.get("failure") or "failed")[:160])
    for p in r.get("phases") or []:
        if p.get("errors"):
            problems.append(f"{p['name']}: {p['errors']} errors")
        lat = p.get("latency") or {}
        if p["name"].split("-")[0] in ("get", "list", "watch", "patch") and lat.get("p99ms", 0) > 1000:
            problems.append(f"{p['name']}: p99 {lat['p99ms']:.0f} ms")
elif rc == 0:
    problems.append("bench exit 0 without result")
print("PASS" if not problems else "FAIL " + "; ".join(problems))
PY
)
  say "stage $n: $verdict ($wd, bench exit $rc)"
  case "$verdict" in PASS*) ;; *) say "series $series ends at stage $n"; break ;; esac
done
