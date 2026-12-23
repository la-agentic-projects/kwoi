### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T12:30:10Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.78 | 15000 | 0 | 19235 |  |  |  |  |
| cluster-bootstrap-settled | 1.62 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.35 | 225000 | 0 | 26954 | 2.10 | 4.30 | 6.24 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 26.93 | 75000 | 0 | 2785 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.28 | 3.66 | 5.35 |  |
| get | 10.00 | 216167 | 0 | 21617 | 1.93 | 2.94 | 4.54 |  |
| list-pods | 10.00 | 71687 | 0 | 7169 | 2.78 | 4.10 | 6.30 |  |
| watch-open | 0.05 | 1000 | 0 | 19343 | 3.19 | 4.00 | 4.47 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.04 | 1000 | 0 | 25323 | 2.22 | 5.29 | 6.29 |  |
| watch-delivery | 0.04 | 1000 | 0 | 25257 | 2.06 | 4.88 | 6.11 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.10% of one core while idle |
| cluster-delete | 0.00 | 15000 | 0 | 3558894 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 86.2 | 12.7 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 0.9 |
| empty-clusters | 562.8 | 412.1 | 18 | 240000 | 15000 | 0 | 1 | 11 | 6.8 | 37 | 3.2 |
| workloads-ready | 4011.6 | 2612.9 | 20 | 765000 | 15000 | 0 | 2 | 12 | 285.5 | 105 | 22.0 |
| after-reads | 4498.6 | 2527.6 | 20 | 765000 | 15000 | 0 | 2 | 12 | 322.4 | 109 | 22.7 |
| watches-open | 4498.7 | 2535.3 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 324.4 | 110 | 22.7 |
| after-idle | 4498.8 | 2624.0 | 22 | 765000 | 15000 | 0 | 3 | 13 | 326.7 | 111 | 23.2 |
| after-cleanup | 4498.8 | 303.6 | 22 | 0 | 0 | 0 | 3 | 13 | 327.1 | 112 | 23.4 |

