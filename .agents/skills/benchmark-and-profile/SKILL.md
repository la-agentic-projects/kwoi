---
name: benchmark-and-profile
description: Run, profile and report KWOI simulator benchmarks reproducibly (scenario matrix up to 15,000 clusters, pprof heap/CPU analysis, before/after optimization evidence, summary generation). Use when asked to benchmark, measure memory/CPU/latency, investigate a performance regression, optimize, or update docs/benchmarks.
---

# Benchmarks and profiling

Rules (AGENTS.md §10, SPECIFICATION §19): report **measured** values only, never estimates as
results; record environment and commands; separate simulator performance from Argo CD/Sveltos.

## Run

```bash
make build
docker stop kwoi-mgmt-control-plane kwoi-ref-control-plane 2>/dev/null   # quiet host (restart after)
KWOI_BENCH_ARGS="--steady-wait 90s" scripts/benchmark.sh initial          # one scenario
scripts/benchmark.sh smoke small baseline medium initial                   # make benchmark
scripts/benchmark.sh large extended primary empty-15000                    # make benchmark-scale
scripts/benchmark.sh empty-1000 dense-1000 wide-5000                       # independent scaling
python3 scripts/bench-summary.py -v                                        # regenerates summary.md
docker start kwoi-mgmt-control-plane kwoi-ref-control-plane
```

Each scenario starts a fresh `kwoi serve` (clean RSS). Results land in
`docs/benchmarks/results/<UTC>-<scenario>.{json,md}`. Long runs (>10 min) should run in the
background. `primary` needs ~8 GiB RAM on the host.

Interpretation:
- "Heap steady" (after the 75 s watch-history TTL) is live data; RSS does not shrink because
  the Go runtime keeps freed memory. Peak RSS is dominated by watch history during rollouts
  (`--watch-history-size`, `--watch-history-ttl`); `--memory-limit` caps peaks.
- GET/LIST throughput includes the load generator on the same host.

## Profile

```bash
export KWOI_DATA_DIR=$(mktemp -d)
bin/kwoi serve --listen 127.0.0.1:17443 --pprof &
bin/kwoi bench --scenario initial --cleanup=false --read-duration 0
TOKEN=$(jq -r .token $KWOI_DATA_DIR/admin.json)
curl -sk -H "Authorization: Bearer $TOKEN" "https://127.0.0.1:17443/debug/pprof/heap?gc=1" -o heap.pb.gz
curl -sk -H "Authorization: Bearer $TOKEN" "https://127.0.0.1:17443/debug/pprof/profile?seconds=30" -o cpu.pb.gz
go tool pprof -sample_index=inuse_space -top -nodecount=20 heap.pb.gz
```

For the in-cluster server (Argo CD/Sveltos runs) use the e2e port-forward
(`https://127.0.0.1:16444`, token in `.e2e/admin-token`).

## Optimize

1. Profile first; name the dominant allocation/CPU site.
2. Change one thing; keep API behavior identical (run `go test -race ./...` and
   `make test-compatibility`).
3. Re-run the same scenario; add a section to `docs/benchmarks/profiling.md` with
   observation → cause → fix → measured before/after (cite result file names).
4. Update `PROGRESS.md` benchmark lines and `docs/REPORT.md` if headline numbers change.

Go micro-benchmarks: `make benchmark-go` (storage create/get/list).
