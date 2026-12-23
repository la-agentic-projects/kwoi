### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T02:43:39Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.72 | 15000 | 0 | 20861 |  |  |  |  |
| cluster-bootstrap-settled | 1.13 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.41 | 225000 | 0 | 26757 | 2.15 | 4.15 | 6.05 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 34.57 | 75000 | 0 | 2170 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.24 | 3.53 | 4.43 |  |
| get | 10.00 | 210271 | 0 | 21027 | 2.01 | 2.98 | 4.19 |  |
| list-pods | 10.00 | 69796 | 0 | 6980 | 2.82 | 4.09 | 5.78 |  |
| watch-open | 0.05 | 1000 | 0 | 19466 | 3.17 | 3.84 | 4.29 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.09 | 1000 | 0 | 10884 | 2.30 | 5.54 | 6.81 |  |
| watch-delivery | 0.09 | 1000 | 0 | 10871 | 2.17 | 5.50 | 6.70 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.00% of one core while idle |
| cluster-delete | 0.00 | 15000 | 0 | 3224651 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 79.3 | 11.2 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 0.9 |
| empty-clusters | 643.7 | 463.7 | 18 | 240000 | 15000 | 0 | 1 | 11 | 5.1 | 48 | 4.9 |
| workloads-ready | 8417.1 | 5585.9 | 20 | 765000 | 15000 | 0 | 2 | 12 | 351.9 | 113 | 28.3 |
| after-reads | 8864.0 | 5584.0 | 20 | 765000 | 15000 | 0 | 2 | 12 | 383.6 | 115 | 29.0 |
| watches-open | 8864.4 | 5592.8 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 386.3 | 116 | 29.1 |
| after-idle | 8864.6 | 5592.9 | 22 | 765000 | 15000 | 0 | 3 | 13 | 389.1 | 117 | 30.0 |
| after-cleanup | 8864.6 | 374.8 | 22 | 0 | 0 | 0 | 3 | 13 | 389.8 | 118 | 30.1 |

