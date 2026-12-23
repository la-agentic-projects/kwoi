### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T12:31:11Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.86 | 15000 | 0 | 17407 |  |  |  |  |
| cluster-bootstrap-settled | 1.69 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.80 | 225000 | 0 | 25557 | 2.21 | 4.50 | 6.60 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 29.48 | 75000 | 0 | 2545 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.28 | 3.56 | 4.92 |  |
| get | 10.00 | 204932 | 0 | 20493 | 1.97 | 3.65 | 5.44 |  |
| list-pods | 10.00 | 68024 | 0 | 6802 | 2.79 | 5.18 | 7.50 |  |
| watch-open | 0.06 | 1000 | 0 | 16185 | 3.46 | 6.09 | 6.65 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.09 | 1000 | 0 | 10828 | 2.29 | 5.68 | 7.13 |  |
| watch-delivery | 0.09 | 1000 | 0 | 10816 | 2.15 | 4.76 | 6.66 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.00% of one core while idle |
| cluster-delete | 0.00 | 15000 | 0 | 3406736 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 86.5 | 12.6 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 1.0 |
| empty-clusters | 564.9 | 414.1 | 18 | 240000 | 15000 | 0 | 1 | 11 | 7.2 | 37 | 3.4 |
| workloads-ready | 3065.4 | 2301.6 | 20 | 765000 | 15000 | 0 | 2 | 12 | 331.1 | 127 | 28.4 |
| after-reads | 3125.4 | 2301.5 | 20 | 765000 | 15000 | 0 | 2 | 12 | 376.6 | 137 | 30.1 |
| watches-open | 3125.5 | 2310.0 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 378.5 | 138 | 30.2 |
| after-idle | 3125.5 | 2399.7 | 22 | 765000 | 15000 | 0 | 3 | 13 | 380.7 | 139 | 30.8 |
| after-cleanup | 3125.5 | 305.7 | 22 | 0 | 0 | 0 | 3 | 13 | 381.1 | 140 | 30.9 |

