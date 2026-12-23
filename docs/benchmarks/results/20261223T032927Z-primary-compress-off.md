### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T03:29:28Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.47 | 15000 | 0 | 31705 |  |  |  |  |
| cluster-bootstrap-settled | 1.10 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.02 | 225000 | 0 | 28046 | 2.08 | 3.74 | 5.23 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 22.12 | 75000 | 0 | 3390 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.22 | 3.50 | 4.30 |  |
| get | 10.00 | 218582 | 0 | 21858 | 1.92 | 2.82 | 4.08 |  |
| list-pods | 10.00 | 72503 | 0 | 7250 | 2.77 | 3.95 | 5.50 |  |
| watch-open | 0.05 | 1000 | 0 | 19213 | 3.22 | 4.00 | 5.08 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.09 | 1000 | 0 | 10903 | 2.18 | 6.04 | 7.05 |  |
| watch-delivery | 0.09 | 1000 | 0 | 10888 | 2.06 | 5.11 | 6.48 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 1.20% of one core while idle |
| cluster-delete | 0.01 | 15000 | 0 | 2903858 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 78.8 | 11.5 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 0.9 |
| empty-clusters | 696.1 | 516.7 | 18 | 240000 | 15000 | 0 | 1 | 11 | 4.5 | 41 | 4.0 |
| workloads-ready | 8187.8 | 5543.7 | 20 | 765000 | 15000 | 0 | 2 | 12 | 225.0 | 82 | 16.1 |
| after-reads | 9553.6 | 5543.3 | 20 | 765000 | 15000 | 0 | 2 | 12 | 256.6 | 84 | 16.5 |
| watches-open | 9553.7 | 5551.5 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 259.1 | 85 | 16.5 |
| after-idle | 9553.9 | 5551.1 | 22 | 765000 | 15000 | 0 | 3 | 13 | 262.0 | 86 | 17.0 |
| after-cleanup | 9553.9 | 409.8 | 22 | 0 | 0 | 0 | 3 | 13 | 262.6 | 87 | 17.1 |

