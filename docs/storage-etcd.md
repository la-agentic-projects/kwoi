# etcd storage profile

The "real storage benchmark" profile of SPECIFICATION §24 (task 23, ADR 0017): simulated API,
controllers, scheduler, nodes and workloads, with every change of every simulated cluster
written to one real etcd the way kube-apiserver writes it (same transactions, key layout and
protobuf encoding). Reads and watches are served from memory, like kube-apiserver's watch
cache. Use it to measure etcd under Kubernetes-shaped load from many clusters: database
growth, write latency and throughput, watch throughput, compaction and quota behavior.
Memory remains the default; the profile needs a binary built with `-tags etcd`.

## Run

```bash
make build-etcd                                   # bin/kwoi-etcd
docker run -d --name kwoi-etcd -p 127.0.0.1:2379:2379 registry.k8s.io/etcd:3.7.0-0 \
  etcd --data-dir /var/lib/etcd --listen-client-urls http://0.0.0.0:2379 \
  --advertise-client-urls http://127.0.0.1:2379 --quota-backend-bytes 8589934592
bin/kwoi-etcd serve --etcd-endpoints http://127.0.0.1:2379 --etcd-reset
```

| Flag | Default | Meaning |
|---|---|---|
| `--etcd-endpoints` | – | etcd client URLs; enables the profile |
| `--etcd-prefix` | `/kwoi` | key prefix (`/` and `/registry` are refused) |
| `--etcd-reset` | false | delete all keys under the prefix at startup (otherwise startup fails if keys exist) |
| `--etcd-compaction-interval` | 5m | compaction like kube-apiserver (0 disables) |
| `--etcd-watch` | true | consume one etcd watch over all keys, like a watch cache |

Keys: `/kwoi/pods/<cluster>/<namespace>/<name>`, `/kwoi/minions/<cluster>/<node>`,
`/kwoi/services/specs/<cluster>/...`, `/kwoi/<group>/<resource>/<cluster>/...` for custom
resources. Inspect with `etcdctl get /kwoi/pods/<cluster>/ --prefix --keys-only`; values are
kube-apiserver's protobuf (`k8s\0` envelope) for built-in types and JSON for custom resources.

Benchmark: `scripts/benchmark-etcd.sh <scenario>...` starts a fresh etcd container, runs
`kwoi bench`, samples etcd's DB size, keys and revision every 5 s, then compacts and
defragments and records sizes and durations (`docs/benchmarks/results/*-etcd*`).

Tests: `KWOI_STORAGE=etcd KWOI_ETCD_ENDPOINTS=http://127.0.0.1:2379 go test -tags etcd
./internal/etcdstore/ ./tests/integration/` (whole integration suite on the profile, plus
`TestEtcdProfile`: etcd holds exactly the stored objects, at the recorded revisions, in
kube-apiserver's encoding). The compatibility comparison against kind runs the same way
(`KWOI_REFERENCE_KUBECONFIG=... go test -tags etcd ./tests/compatibility/`).

## SQL databases through kine

kine (k3s) serves the etcd API on SQLite, PostgreSQL, MySQL or NATS. KWOI's per-object
transactions are the ones kube-apiserver sends, which kine supports; kine rejects range
deletes, so KWOI deletes key by key (list, then one transaction per key) once kine has
refused one (logged once at startup or first cluster deletion; ADR 0023, task 30).

```bash
docker run -d --name kwoi-kine -p 127.0.0.1:2379:2379 rancher/kine:v0.14.14 --listen-address 0.0.0.0:2379
bin/kwoi-etcd serve --etcd-endpoints http://127.0.0.1:2379 --etcd-reset
# PostgreSQL: add --endpoint "postgres://user:pass@host:5432/kine" to kine
```

Validated with kine v0.14.14 and SQLite (its default): the backend tests and the whole
integration suite on the profile. Deleting a cluster costs one round trip per object instead
of one per 100 resource types. The benchmark script starts etcd only; kine was not benchmarked.

## Results

Measured 2026-12-23 with `scripts/benchmark-etcd.sh`: etcd 3.7.0 (`registry.k8s.io/etcd:3.7.0-0`,
the version of Kubernetes v1.37) in one Docker container (OrbStack VM, 18 CPUs; quota 8 GiB),
KWOI on the host (Apple M5 Pro, 64 GiB, go1.27.5), compressed object storage (default).
Raw data: `docs/benchmarks/results/20261223T04*-etcd*` (bench report, 5 s samples of DB size,
keys and revision, KWOI and etcd metrics, compaction).

| | 1,000 clusters / 5,000 workloads | 15,000 / 75,000 | 15,000 / 75,000, compaction every 1 m |
|---|---:|---:|---:|
| Clusters created (16 objects each) | 7.1 s (141/s) | 104.7 s (143/s) | 110.9 s (135/s) |
| All workloads Ready (15,000 / 225,000 pods) | 24.6 s | 375.4 s | 409.9 s |
| etcd writes (revisions) | 136,001 | 2,011,001 | 2,026,001 |
| etcd create latency mean / p99 (KWOI side) | 2.00 / ≤ 10 ms | 2.10 / ≤ 10 ms | 2.35 / ≤ 25 ms |
| etcd update latency mean / p99 | 1.53 / ≤ 5 ms | 1.55 / ≤ 10 ms | 1.72 / ≤ 10 ms |
| WAL fsyncs (mean) | – | 746,934 (0.54 ms) | 748,736 (0.57 ms) |
| Keys at readiness | 51,000 | 765,000 | 765,000 |
| DB size at readiness | – | 974 MB (240 s) | 903 MB (240 s) |
| DB size at end of run | 162 MB | 2,428 MB | 1,546 MB (1,124 MB in use) |
| Watch events consumed (`--etcd-watch`) | – | 2,776,000 | 2,776,000 |
| GET p99 / LIST pods p99 (served from memory) | 3.64 / 5.07 ms | 4.54 / 6.31 ms | 4.27 / 6.03 ms |
| Watch delivery p99 (PATCH through etcd → event) | 10.1 ms | 12.0 ms | 16.2 ms |
| KWOI RSS at readiness | 470 MiB | 2,520 MiB | 2,421 MiB |
| Physical compaction after the run | 3.2 s | – (etcdctl timed out after 5 s) | 29.6 s |

Observations:
- Writes are etcd-bound: about 4,000 transactions/s from 15,000 clusters (2.7 writes per WAL
  fsync thanks to etcd's batching). The 225,000-pod rollout takes 375 s instead of 27 s in
  memory; reads (GET, LIST) are unaffected because the memory store serves them.
- Database growth: about 1.2 KB per revision without compaction, linear in writes, 2.4 GB after 2 million writes. kube-apiserver's default
  compaction interval (5 m) did not trigger within the 6-minute rollout (the first tick only
  records a revision). With 1-minute compaction (each tick compacts to the previous tick's
  revision, so 1–2 minutes of history stay) the file grew to 1.5 GB by 423 s and then only to
  1,546 MB at the end (bbolt reuses freed pages; the file shrinks only with `defrag`).
- The default etcd quota (2 GiB) would have been exceeded by the run without compaction;
  writes then fail. Tested with a 16 MB quota: the 252nd large ConfigMap got
  `500 Internal error occurred: storage: etcdserver: mvcc: database space exceeded` (as from
  kube-apiserver), the object was not stored and reads kept working.
- KWOI's RSS at readiness was lower than in the memory profile at the same scale (2.4–2.5 GiB
  vs 4.0 GiB, ADR 0016); not profiled, presumably because the slower writes leave less garbage
  live at a time.
