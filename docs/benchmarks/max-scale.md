# Maximum scale on one machine (measured 2026-12-23)

How many simulated clusters does one `kwoi serve` process sustain on the reference MacBook?
Two series, cluster count and workload count benchmarked separately, each stage on a fresh
server, until the first stage fails.

| | |
|---|---|
| Machine | Apple M-series (arm64), 18 CPU cores, 64 GiB RAM, macOS (Darwin 27.0); the normal desktop applications kept running (browsers, draw.io, OrbStack with the kind reference cluster) |
| Simulator | `kwoi serve` v0.4.0 (`v0.4.0-1-g5458fb7`), native process, default flags (objects compressed, no memory limit) |
| Load generator | `kwoi bench --scenario custom`, same host, concurrency 64, 1,000 clusters with an open watch |
| `empty` series | clusters with 3 nodes each, no workloads |
| `loaded` series | 5 workloads per cluster (Deployment with 3 replicas + Service + ConfigMap), all replicas available before the read phase |

A stage **fails** when `kwoi bench` reports a failure (e.g. readiness timeout), a request phase
has errors, GET/LIST/WATCH/PATCH p99 exceeds 1 s, the server's RSS exceeds 45 GiB, or the
system's swap use grows by more than 2 GiB (the watchdog then stops the server, to keep the
desktop usable).

## Results

| Series | Clusters | Workloads | Result | Clusters created /s | Bootstrap s | Workloads ready s | Heap at ready MiB | Peak RSS MiB | GET p99 ms | Watch p99 ms | Idle CPU |
|---|---:|---:|---|---:|---:|---:|---:|---:|---:|---:|---|
| empty | 15,000 | 0 | PASS | 17,915 | 1.7 | – | 369 | 680 | 2.183 | – | 0.20% of a core |
| empty | 30,000 | 0 | PASS | 17,451 | 2.8 | – | 692 | 1,237 | 2.296 | – | 0.00% of a core |
| empty | 60,000 | 0 | PASS | 18,036 | 4.9 | – | 1,329 | 2,266 | 2.419 | – | 0.10% of a core |
| empty | 120,000 | 0 | PASS | 16,519 | 10.2 | – | 2,573 | 4,368 | 2.804 | – | 1.90% of a core |
| empty | 250,000 | 0 | PASS | 16,510 | 20.4 | – | 5,277 | 8,882 | 5.588 | – | 3.60% of a core |
| empty | 350,000 | 0 | PASS | 17,101 | 27.4 | – | 7,320 | 12,401 | 6.329 | – | 1.90% of a core |
| empty | 500,000 | 0 | FAIL | 15,368 | 42.9 | – | 10,400 | 14,751 | 3.106 | – | – |
| loaded | 15,000 | 75,000 | PASS | 18,803 | 1.6 | 27.5 | 2,550 | 4,500 | 4.552 | 6.868 | 0.00% of a core |
| loaded | 30,000 | 150,000 | PASS | 18,540 | 2.7 | 57.4 | 5,212 | 9,078 | 4.437 | 6.581 | 0.10% of a core |
| loaded | 50,000 | 250,000 | PASS | 18,187 | 4.3 | 101.1 | 8,031 | 13,375 | 5.14 | 6.534 | 0.90% of a core |
| loaded | 75,000 | 375,000 | PASS | 18,035 | 6.2 | 154.4 | 9,787 | 14,936 | 5.397 | 9.016 | 0.90% of a core |
| loaded | 100,000 | 500,000 | PASS | 17,720 | 8.0 | 216.7 | 11,749 | 17,500 | 4.361 | 18.432 | 4.80% of a core |
| loaded | 125,000 | 625,000 | PASS | 17,239 | 10.2 | 279.8 | 13,439 | 19,629 | 5.38 | 16.075 | 1.70% of a core |
| loaded | 150,000 | 750,000 | FAIL | 17,135 | 12.4 | 478.7 | 15,417 | 21,737 | 9.075 | – | – |

Raw results: `docs/benchmarks/results/*-max-*` (JSON, Markdown, bench and server logs, one
series log each). Heap at ready = Go heap in use at the sample after all clusters (and
workloads) are ready; peak RSS = maximum sampled every 2 s by the watchdog.

## Findings

- **Largest passing stages: 350,000 empty clusters and 125,000 clusters with 625,000
  workloads (1.875 million simulated pods)** in one process.
- **Neither series hit a KWOI limit.** Both stopped on the swap guard, i.e. on memory of the
  whole machine: at the failing stages KWOI used 14.8 GiB (500,000 empty) and 21.7 GiB
  (150,000 loaded) RSS while macOS kept ~22 GiB in its memory compressor for all applications.
  The 150,000 stage had all 750,000 workloads ready (479 s) before the guard fired in the read
  phase; the 500,000 stage had all clusters created and bootstrapped (43 s).
- **Cost scales linearly with clusters and objects:** ~21 KiB heap per empty cluster
  (3 nodes, namespaces, default ServiceAccounts/ConfigMaps) and ~110 KiB per cluster with 5
  workloads and 15 pods at the larger stages. Cluster creation stays at 15,000–19,000 clusters/s,
  workload readiness at 1.8–2.2 s per 1,000 loaded clusters up to 125,000.
- **Latency stays flat:** GET p99 2–6 ms and watch delivery p99 7–18 ms at every passing stage,
  idle CPU below 5 % of one core.
- **RSS under-reports under memory pressure on macOS:** at the 150,000 stage the heap in use
  (15.4 GiB) exceeded the sampled RSS (14.3 GiB) because macOS compressed part of KWOI's memory.
  On a dedicated machine (or Linux without swap) more memory is available to KWOI; the stages
  above are the limit of this desktop, not of KWOI.
- Not measured: restart time (KWOI keeps clusters in memory; there is no disk persistence to
  reload), admin API operations over all clusters at these sizes, real clients (Argo CD,
  Flux, Sveltos) at these sizes (see [gitops-comparison.md](gitops-comparison.md)).

## Reproduction

```bash
make build
scripts/benchmark-max.sh empty                 # 15k 30k 60k 120k 250k 500k, ends at the first failing stage
scripts/benchmark-max.sh empty 350000          # a single stage
scripts/benchmark-max.sh loaded                # 15k 30k 50k 75k 100k 150k (5 workloads per cluster)
KWOI_MAX_SWAP_GROWTH_MIB=8192 scripts/benchmark-max.sh loaded 150000   # looser guard on a dedicated machine
```
