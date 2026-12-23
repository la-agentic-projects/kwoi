#!/usr/bin/env bash
# Runs simulator benchmark scenarios on the etcd storage profile (task 23, ADR 0017): a fresh
# etcd container (the version kind/Kubernetes v1.37 uses), a KWOI binary built with
# -tags etcd writing every change to it, `kwoi bench`, and etcd metrics sampled every 5 s
# (DB size, keys, latencies). After the run it compacts and defragments etcd and records the
# sizes. Only the container and server started here are stopped.
#
# Usage: scripts/benchmark-etcd.sh <scenario>... (see `kwoi bench --help`)
# Env:   KWOI_BENCH_OUT (docs/benchmarks/results), ETCD_IMAGE (registry.k8s.io/etcd:3.7.0-0),
#        ETCD_QUOTA (8589934592), KWOI_ETCD_PORT (23791), KWOI_BENCH_PORT (16447),
#        KWOI_SERVE_ARGS, KWOI_BENCH_ARGS
set -euo pipefail
cd "$(dirname "$0")/.."
OUT=${KWOI_BENCH_OUT:-docs/benchmarks/results}
IMAGE=${ETCD_IMAGE:-registry.k8s.io/etcd:3.7.0-0}
QUOTA=${ETCD_QUOTA:-8589934592}
EPORT=${KWOI_ETCD_PORT:-23791}
PORT=${KWOI_BENCH_PORT:-16447}
NAME=kwoi-bench-etcd
BIN=bin/kwoi-etcd
mkdir -p "$OUT" bin
go build -tags etcd -o "$BIN" ./cmd/kwoi
DATA=$(mktemp -d)
cleanup() {
  kill "${PID:-0}" "${SAMPLER:-0}" 2>/dev/null || true
  docker rm -f "$NAME" >/dev/null 2>&1 || true
}
trap cleanup EXIT
etcdctl() { docker exec "$NAME" etcdctl "$@"; }
now() { perl -MTime::HiRes=time -e 'printf "%.3f", time'; }
metric() { # metric <name> [label filter]: sum of matching samples from etcd /metrics
  curl -s "http://127.0.0.1:$EPORT/metrics" | awk -v m="$1" -v f="${2:-}" '$1 ~ "^"m"({|$)" && index($1, f) { s += $2 } END { printf "%.0f", s }'
}
for sc in "$@"; do
  stamp=$(date -u +%Y%m%dT%H%M%SZ)
  base="$OUT/$stamp-$sc-etcd"
  docker rm -f "$NAME" >/dev/null 2>&1 || true
  docker run -d --name "$NAME" -p "127.0.0.1:$EPORT:2379" "$IMAGE" etcd --name kwoi --data-dir /var/lib/etcd \
    --listen-client-urls http://0.0.0.0:2379 --advertise-client-urls "http://127.0.0.1:$EPORT" \
    --quota-backend-bytes "$QUOTA" --snapshot-count 10000 >/dev/null
  for _ in $(seq 1 50); do curl -sf "http://127.0.0.1:$EPORT/health" >/dev/null && break; sleep 0.2; done
  KWOI_DATA_DIR="$DATA" "$BIN" serve --listen "127.0.0.1:$PORT" --log-level warn \
    --etcd-endpoints "http://127.0.0.1:$EPORT" --etcd-reset ${KWOI_SERVE_ARGS:-} >"$base-server.log" 2>&1 &
  PID=$!
  for _ in $(seq 1 100); do [ -f "$DATA/admin.json" ] && break; sleep 0.1; done
  sleep 0.5
  echo "time_s,db_size_bytes,db_in_use_bytes,keys,revision" >"$base-samples.csv"
  ( t0=$(date +%s); while true; do
      rev=$(etcdctl endpoint status -w json 2>/dev/null | sed -n 's/.*"revision":\([0-9]*\).*/\1/p')
      echo "$(( $(date +%s) - t0 )),$(metric etcd_mvcc_db_total_size_in_bytes),$(metric etcd_mvcc_db_total_size_in_use_in_bytes),$(metric etcd_debugging_mvcc_keys_total),${rev:-0}" >>"$base-samples.csv"
      sleep 5
    done ) &
  SAMPLER=$!
  echo "== scenario $sc on etcd (server pid $PID, etcd $IMAGE)"
  KWOI_DATA_DIR="$DATA" "$BIN" bench --scenario "$sc" --server-pid "$PID" -o "$base.json" ${KWOI_BENCH_ARGS:-}
  kill "$SAMPLER" 2>/dev/null || true
  # KWOI-side request latencies and etcd-side totals at the end of the run.
  tok=$(sed -n 's/.*"token": *"\([^"]*\)".*/\1/p' "$DATA/admin.json")
  curl -sk -H "Authorization: Bearer $tok" "https://127.0.0.1:$PORT/metrics" | grep -E '^kwoi_etcd_' >"$base-kwoi-metrics.txt" || true
  curl -s "http://127.0.0.1:$EPORT/metrics" | grep -E '^etcd_(mvcc_db_total_size|debugging_mvcc_keys_total|mvcc_(put|delete|txn|range)_total|disk_(wal_fsync|backend_commit)_duration_seconds_(sum|count)|server_proposals_committed_total|network_client_grpc_(received|sent)_bytes_total)' >"$base-etcd-metrics.txt" || true
  # Compaction and defragmentation after the run (the bench deleted its clusters at the end).
  rev=$(etcdctl endpoint status -w json | sed -n 's/.*"revision":\([0-9]*\).*/\1/p')
  before=$(metric etcd_mvcc_db_total_size_in_bytes); inuse=$(metric etcd_mvcc_db_total_size_in_use_in_bytes)
  t=$(now); etcdctl --command-timeout=30m compaction --physical "$rev" >/dev/null; tc=$(echo "$(now) - $t" | bc)
  afterc=$(metric etcd_mvcc_db_total_size_in_use_in_bytes)
  t=$(now); etcdctl --command-timeout=30m defrag >/dev/null; td=$(echo "$(now) - $t" | bc)
  after=$(metric etcd_mvcc_db_total_size_in_bytes)
  printf 'revision=%s db_size_before=%s db_in_use_before=%s compaction_s=%s db_in_use_after_compaction=%s defrag_s=%s db_size_after_defrag=%s\n' \
    "$rev" "$before" "$inuse" "$tc" "$afterc" "$td" "$after" | tee "$base-compaction.txt"
  kill "$PID"; wait "$PID" 2>/dev/null || true
  rm -f "$DATA/admin.json"
  docker rm -f "$NAME" >/dev/null
done
