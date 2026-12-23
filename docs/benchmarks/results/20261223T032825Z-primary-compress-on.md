### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T03:28:26Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.78 | 15000 | 0 | 19337 |  |  |  |  |
| cluster-bootstrap-settled | 1.61 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.65 | 225000 | 0 | 26005 | 2.18 | 4.29 | 6.18 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 26.95 | 75000 | 0 | 2783 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.35 | 5.17 | 6.70 |  |
| get | 10.00 | 218144 | 0 | 21814 | 1.92 | 2.99 | 4.35 |  |
| list-pods | 10.00 | 72349 | 0 | 7235 | 2.70 | 4.09 | 6.00 |  |
| watch-open | 0.05 | 1000 | 0 | 19884 | 3.12 | 3.79 | 4.37 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.05 | 1000 | 0 | 19423 | 2.53 | 5.91 | 6.55 |  |
| watch-delivery | 0.05 | 1000 | 0 | 19382 | 2.29 | 6.10 | 6.78 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.10% of one core while idle |
| cluster-delete | 0.00 | 15000 | 0 | 3043317 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 71.7 | 11.3 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 1.0 |
| empty-clusters | 536.3 | 397.7 | 18 | 240000 | 15000 | 0 | 1 | 11 | 6.7 | 37 | 3.2 |
| workloads-ready | 4036.7 | 2472.8 | 20 | 765000 | 15000 | 0 | 2 | 12 | 289.8 | 107 | 23.4 |
| after-reads | 4344.7 | 2472.3 | 20 | 765000 | 15000 | 0 | 2 | 12 | 326.7 | 111 | 24.0 |
| watches-open | 4344.7 | 2479.7 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 328.8 | 112 | 24.1 |
| after-idle | 4344.9 | 2569.8 | 22 | 765000 | 15000 | 0 | 3 | 13 | 331.0 | 113 | 24.3 |
| after-cleanup | 4344.9 | 337.6 | 22 | 0 | 0 | 0 | 3 | 13 | 331.4 | 114 | 24.4 |

