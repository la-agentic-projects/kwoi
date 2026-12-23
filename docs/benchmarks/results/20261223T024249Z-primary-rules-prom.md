### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T02:42:50Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.53 | 15000 | 0 | 28235 |  |  |  |  |
| cluster-bootstrap-settled | 1.15 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.26 | 225000 | 0 | 27242 | 2.13 | 3.85 | 5.55 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 22.28 | 75000 | 0 | 3366 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.20 | 3.31 | 4.32 |  |
| get | 10.00 | 220698 | 0 | 22070 | 1.91 | 2.81 | 3.88 |  |
| list-pods | 10.00 | 73254 | 0 | 7325 | 2.74 | 3.91 | 5.22 |  |
| watch-open | 0.05 | 1000 | 0 | 19841 | 3.11 | 3.85 | 5.01 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.09 | 1000 | 0 | 11374 | 2.08 | 4.79 | 6.14 |  |
| watch-delivery | 0.09 | 1000 | 0 | 11357 | 1.95 | 4.58 | 5.89 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.10% of one core while idle |
| cluster-delete | 0.00 | 15000 | 0 | 3388618 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 79.3 | 11.4 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 0.8 |
| empty-clusters | 681.1 | 493.7 | 18 | 240000 | 15000 | 0 | 1 | 11 | 4.6 | 43 | 4.3 |
| workloads-ready | 8178.2 | 5424.6 | 20 | 765000 | 15000 | 0 | 2 | 12 | 226.0 | 86 | 17.6 |
| after-reads | 9544.8 | 5425.5 | 20 | 765000 | 15000 | 0 | 2 | 12 | 257.3 | 88 | 18.0 |
| watches-open | 9544.8 | 5434.4 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 259.7 | 89 | 18.0 |
| after-idle | 9545.0 | 5434.1 | 22 | 765000 | 15000 | 0 | 3 | 13 | 262.3 | 90 | 18.3 |
| after-cleanup | 9545.0 | 391.5 | 22 | 0 | 0 | 0 | 3 | 13 | 262.9 | 91 | 18.4 |

