### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T04:18:41Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 110.93 | 15000 | 0 | 135 |  |  |  |  |
| cluster-bootstrap-settled | 111.35 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 19.75 | 225000 | 0 | 11390 | 4.57 | 9.70 | 17.96 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 409.86 | 75000 | 0 | 183 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.29 | 4.46 | 7.00 |  |
| get | 10.00 | 221153 | 0 | 22115 | 1.89 | 2.91 | 4.27 |  |
| list-pods | 10.00 | 73378 | 0 | 7338 | 2.67 | 4.07 | 6.03 |  |
| watch-open | 0.05 | 1000 | 0 | 18979 | 3.29 | 4.01 | 4.97 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.15 | 1000 | 0 | 6496 | 5.67 | 14.93 | 17.76 |  |
| watch-delivery | 0.15 | 1000 | 0 | 6490 | 5.11 | 14.34 | 16.17 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.00% of one core while idle |
| cluster-delete | 13.44 | 15000 | 0 | 1116 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 83.1 | 12.2 | 30 | 0 | 0 | 0 | 1 | 12 | 0.2 | 20 | 1.0 |
| empty-clusters | 589.3 | 380.5 | 30 | 240000 | 15000 | 0 | 1 | 12 | 39.8 | 97 | 8.5 |
| workloads-ready | 2420.7 | 1385.7 | 32 | 765000 | 15000 | 0 | 2 | 13 | 491.1 | 232 | 26.1 |
| after-reads | 2596.6 | 1384.4 | 32 | 765000 | 15000 | 0 | 2 | 13 | 526.5 | 239 | 27.3 |
| watches-open | 2596.6 | 1392.9 | 1032 | 765000 | 15000 | 1000 | 2 | 13 | 527.6 | 240 | 27.4 |
| after-idle | 2596.7 | 1483.6 | 34 | 765000 | 15000 | 0 | 3 | 14 | 529.1 | 241 | 27.6 |
| after-cleanup | 2596.7 | 344.2 | 34 | 0 | 0 | 0 | 3 | 14 | 531.1 | 242 | 27.7 |

