# Profiling and optimizations

How to profile: start the server with `--pprof`; profiles require the admin token.

```bash
TOKEN=$(jq -r .token ~/.kwoi/admin.json)
curl -sk -H "Authorization: Bearer $TOKEN" "https://127.0.0.1:6443/debug/pprof/heap?gc=1" -o heap.pb.gz
curl -sk -H "Authorization: Bearer $TOKEN" "https://127.0.0.1:6443/debug/pprof/profile?seconds=30" -o cpu.pb.gz
go tool pprof -sample_index=inuse_space -top heap.pb.gz
```

## 1. HTTP/2 framer buffers (fixed)

**Observation** (Argo CD stage 3: 100 clusters, 500 Applications, 3,219 watches; in-cluster
KWOI): heap in use 346 MiB, working set 532 MiB for only 7,286 objects. Heap profile:

```text
132.77MB 56.19%  golang.org/x/net/http2.(*Framer).startWriteDataPadded
 32.05MB 13.57%  kwoi.dev/kwoi/internal/storage.(*Object).Finalize
 10.54MB  4.46%  bufio.NewWriterSize
```

**Cause:** Go's HTTP/2 server writes one DATA frame per handler write (bounded by the peer's
max frame size, 16 MiB for Go clients). Each connection's framer keeps a write buffer as large
as the largest frame written. Argo CD opens many connections and downloads multi-MB documents
(OpenAPI protobuf, lists), so each connection retained ~1–3 MB.

**Fix:** response bodies are written in 32 KiB chunks (`internal/apiserver/responses.go`).

**Result** (same stage re-run, measured): heap in use 346 → 162 MiB, KWOI working set
532 → 282 MiB; framer buffers 132.8 → 8.7 MB.

## 2. Watch history retained previous object versions (fixed)

**Observation** (simulator-only `initial`, 1,000 clusters / 5,000 workloads): heap 370 MiB for
51,000 live objects right after readiness. Every MODIFIED event in the per-cluster history ring
kept both the new and the previous object version (the previous one is needed only for live
selector-transition filtering), and history entries lived 120 s.

**Fix:** history entries drop `Prev` (replays use conservative selector semantics: matching
object → MODIFIED, non-matching → DELETED; informers treat both idempotently); history TTL
lowered to kube-apiserver's 75 s watch-cache freshness.

**Result (measured, `initial`):** heap at readiness 369.9 → 357.8 MiB (history still within its
TTL at that moment); steady-state heap after TTL expiry 268.8 MiB. History size per cluster was
then lowered from 256 to 128 events, which bounds the readiness peak at large cluster counts.

## 3. OpenAPI document size (fixed)

Definitions of unserved API groups were published (624 definitions, 1.7 MB JSON). Pruned to
schemas reachable from served paths: 381 definitions, 1.28 MB JSON / 1.12 MB protobuf. Every
client (Argo CD per cluster) downloads and parses this document.

## 4. Remaining cost centers (not optimized)

- Live objects: ~1.5 KB JSON per object plus map/header overhead (heap profile at steady
  state: `Object.Finalize` 62%, `putLocked` 11%). Primary scenario (765,000 objects):
  steady-state heap 3.8 GiB (includes allocator fragmentation; RSS is not returned to the OS
  promptly by the Go runtime; use `--memory-limit` to cap peaks, §7). Addressed by §6.
- Peak memory during mass rollout is dominated by watch history of superseded versions (bounded
  by `--watch-history-size`, default 128 events per cluster, and `--watch-history-ttl` 75 s).
- Candidate next optimization: compressing stored JSON (e.g. zstd with a shared dictionary);
  trades read CPU for memory. Implemented in §6.

## 5. Lifecycle rules (task 20, measured 2026-12-23)

`scripts/benchmark.sh primary` (15,000 clusters, 75,000 workloads, 225,000 pods), Apple M5 Pro,
64 GiB, go1.27.5, one fresh server per run; rules set for every cluster with
`--config` (`spec.clusters.lifecycleRules`):

| Rules | workload-ready s | GET p99 ms | LIST pods p99 ms | Heap at workloads-ready MiB | Idle CPU | Result |
|---|---:|---:|---:|---:|---:|---|
| none | 22.34 | 3.93 | 5.29 | 5,403 | 0.00 % | [md](results/20261223T024200Z-primary-rules-none.md) |
| Prometheus Operator rules (kinds not present: idle rules) | 22.28 | 3.88 | 5.22 | 5,425 | 0.10 % | [md](results/20261223T024249Z-primary-rules-prom.md) |
| `examples/lifecycle-rules.yaml` (pod rules replace the simulated kubelet) | 34.57 | 4.19 | 5.78 | 5,586 | 0.00 % | [md](results/20261223T024338Z-primary-rules-pods.md) |

Rules for kinds without objects cost nothing measurable (differences within run-to-run noise;
idle CPU is one 10 s sample). Pod rules make the mass rollout 55 % slower (+12 s for 450,000
transitions) and use 3 % more heap. `BenchmarkPodStartRule` (internal/simulation): 69 µs and
1,115 allocations per transition; ~60 % of the CPU is `sigs.k8s.io/yaml` parsing the
template output (YAML → JSON → map), the rest template execution and the typed ↔ map
conversion. Not optimized: a faster YAML decoder changes number types for the converter, and
the built-in pod simulation stays the fast default.

## 6. Compressed object storage (task 22, measured 2026-12-23)

**Profile** (`initial` method above, primary scenario, 20 s after readiness): heap in use
4.05 GB, of which `storage.(*Object).Finalize` (stored object JSON) 3.29 GB = 81 %;
`literalStore` 4.8 %, `putLocked` 4.5 %, everything else below 3 %. Options and the
decision: ADR 0016 (zstd, fastest level, with a 28 KB built-in dictionary: ~10x on typical
objects vs ~2x without dictionary or with protobuf).

**First implementation** used zstd's concurrent Encoder/Decoder: RSS −52 %, but the mass
rollout took 30.5 s instead of 21.8 s. CPU profile of the rollout: `zstd.(*Decoder).DecodeAll`
21.9 s of 254 s samples, of which decoding itself 5.8 s, the rest channel hand-over between
goroutines (`runtime.lock2` 29.7 s total). Fixes: encoders/decoders pooled per P (28.1 s), one
decode per update instead of two plus pooled decode buffers (27.0 s). Remaining overhead in a
20 s rollout profile: encode 6.0 s + decode 4.4 s, GC +13.7 s (the halved heap triggers GC
cycles about twice as often at GOGC=100 while the pointer graph to scan stays the same).

**Result**, `scripts/benchmark.sh primary` (15,000 clusters, 75,000 workloads, 225,000 pods),
same binary, `--compress-objects=false` vs default, Apple M5 Pro, 64 GiB, go1.27.5, one fresh
server per run:

| | off | on | Δ |
|---|---:|---:|---:|
| RSS at empty clusters (240,000 objects) MiB | 696 | 536 | −23 % |
| RSS at workloads-ready MiB | 8,188 | 4,037 | **−51 %** |
| RSS after reads MiB | 9,554 | 4,345 | −55 % |
| Heap at workloads-ready MiB | 5,544 | 2,473 | −55 % |
| workload-create p99 ms | 5.23 | 6.18 | +18 % |
| workload-ready s | 22.12 | 26.95 | +22 % |
| GET p99 ms | 4.08 | 4.35 | **+7 %** |
| LIST pods p99 ms | 5.50 | 6.00 | +9 % |
| watch-open p99 ms (1,000 LIST+WATCH) | 5.08 | 4.37 | −14 % |
| watch-delivery p99 ms | 6.48 | 6.78 | **+5 %** |
| server CPU until after-idle s | 262 | 331 | +26 % |
| Result | [md](results/20261223T032927Z-primary-compress-off.md) | [md](results/20261223T032825Z-primary-compress-on.md) | |

Acceptance (task 22: ≥ 25 % lower RSS, GET/watch p99 within +20 %) is met; compression is the
default. Cost: CPU for writes (~4–6 µs per object, outside the store lock) and reads
(~0.3–1.5 µs per object, no allocation when writing a response) and more GC cycles, visible
as a 22 % slower mass rollout. `--compress-objects=false` restores the previous
representation. `BenchmarkObjectRead` (internal/storage) measures the codec per object.


## 7. Process memory vs. live heap, soft memory limit (measured 2026-12-23)

Primary scenario (15,000 clusters, 75,000 workloads, 765,000 objects), compression on, same
binary, one run each (M5 Pro, 64 GiB, go1.27.5, macOS). Memory sampled every 5 s with
`footprint` (macOS physical footprint, what Activity Monitor shows) besides `ps` RSS; heap
figures from `kwoi get stats` style samples after a forced GC (`runtime.MemStats`, new fields
`heapIdleMiB`, `heapReleasedMiB`, `nextGCMiB`, `sysMiB` in the bench samples).

Where the memory goes without a limit, at readiness: live objects (HeapAlloc after GC)
1,942 MiB, heap in use 2,613 MiB (span fragmentation), unused heap kept by the runtime
(HeapIdle − HeapReleased) 1,302 MiB, next GC target 3,885 MiB, RSS 4,012 MiB. With GOGC=100 the heap grows to
twice the live data between collections; that headroom, not leaked or retained objects, is
the difference between ~1.9 GiB of data and ~4.3 GiB of process memory.

| | no limit | `--memory-limit=3Gi` | `--memory-limit=2500Mi` |
|---|---:|---:|---:|
| limit / live heap | – | 1.6× | 1.3× |
| peak footprint MiB | 4,353 | 3,035 (−30 %) | 2,460 (−43 %) |
| peak RSS MiB | 4,499 | 3,126 | 2,519 |
| GC cycles until readiness | 105 | 127 | 194 |
| server CPU until readiness s | 285 | 331 (+16 %) | 443 (+55 %) |
| workload-ready s | 26.9 | 29.5 | 35.8 |
| GET p99 ms | 4.54 | 5.44 | 7.10 |
| LIST pods p99 ms | 6.30 | 7.51 | 9.66 |
| watch-delivery p99 ms | 6.11 | 6.66 | 11.06 |
| Result | [md](results/20261223T123009Z-primary-memlimit-base.md), [footprint](results/20261223T123009Z-primary-memlimit-base-footprint.csv) | [md](results/20261223T123110Z-primary-memlimit-lim3g.md), [footprint](results/20261223T123110Z-primary-memlimit-lim3g-footprint.csv) | [md](results/20261223T123211Z-primary-memlimit-lim2500m.md), [footprint](results/20261223T123211Z-primary-memlimit-lim2500m-footprint.csv) |

Conclusions:
- No default limit: the live heap scales with clusters and objects, so a fixed value would
  either do nothing (small setups) or make the GC run constantly (large ones).
- Rule of thumb: `--memory-limit` (or `GOMEMLIMIT`) at about 1.5× the live heap at full load
  (`heapAllocBytes` of `kwoi get stats`, which collects first) cuts peak memory by about a
  third for about 15 % more CPU; closer to the live heap the CPU and latency cost rises
  steeply. Below the live heap the GC runs continuously (Go caps it at about 50 % CPU).
- `deploy/kwoi.yaml` sets `GOMEMLIMIT` from the container's memory limit (downward API, bytes),
  so a limit added there is honored by the GC instead of ending in an OOM kill; `kwoi serve`
  logs the effective limit at startup.
- macOS: `ps` RSS keeps counting memory the runtime has returned (after cleanup: 1,148 MiB
  released, RSS still 4,499 MiB, footprint 3,348 MiB). Compare runs by footprint (or
  the container working set on Linux), not by RSS after a peak.
