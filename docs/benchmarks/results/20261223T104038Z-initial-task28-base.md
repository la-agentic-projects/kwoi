### Scenario `initial`: 1000 clusters, 5000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T10:40:40Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.06 | 1000 | 0 | 18072 |  |  |  |  |
| cluster-bootstrap-settled | 0.67 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 0.52 | 15000 | 0 | 28644 | 2.03 | 3.60 | 5.06 | 5000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 2.20 | 5000 | 0 | 2276 |  |  |  | all 5000 Deployments available (15000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 1000 | 0 |  | 3.29 | 6.36 | 7.15 |  |
| get | 10.00 | 218987 | 0 | 21899 | 1.92 | 2.92 | 3.60 |  |
| list-pods | 10.00 | 72647 | 0 | 7265 | 2.78 | 3.94 | 4.99 |  |
| watch-open | 0.06 | 1000 | 0 | 17182 | 3.40 | 6.09 | 6.81 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.05 | 1000 | 0 | 20845 | 2.33 | 6.75 | 8.81 |  |
| watch-delivery | 0.05 | 1000 | 0 | 20807 | 2.14 | 6.20 | 6.81 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.00% of one core while idle |
| cluster-delete | 0.00 | 1000 | 0 | 1533056 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 72.7 | 11.1 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 1.1 |
| empty-clusters | 156.2 | 96.1 | 18 | 16000 | 1000 | 0 | 1 | 11 | 0.6 | 28 | 1.7 |
| workloads-ready | 489.1 | 205.2 | 20 | 51000 | 1000 | 0 | 2 | 12 | 16.7 | 63 | 10.4 |
| after-reads | 489.2 | 206.5 | 20 | 51000 | 1000 | 0 | 2 | 12 | 48.0 | 101 | 15.8 |
| watches-open | 489.2 | 215.9 | 1020 | 51000 | 1000 | 1000 | 2 | 12 | 48.3 | 102 | 15.8 |
| after-idle | 501.6 | 306.7 | 22 | 51000 | 1000 | 0 | 3 | 13 | 48.9 | 104 | 16.5 |
| after-cleanup | 501.6 | 51.4 | 22 | 0 | 0 | 0 | 3 | 13 | 49.0 | 105 | 16.6 |

