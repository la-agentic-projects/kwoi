### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T02:42:01Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.51 | 15000 | 0 | 29205 |  |  |  |  |
| cluster-bootstrap-settled | 1.14 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.44 | 225000 | 0 | 26651 | 2.17 | 4.07 | 6.05 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 22.34 | 75000 | 0 | 3358 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.23 | 3.75 | 5.27 |  |
| get | 10.00 | 222586 | 0 | 22259 | 1.90 | 2.81 | 3.93 |  |
| list-pods | 10.00 | 73881 | 0 | 7388 | 2.69 | 3.89 | 5.29 |  |
| watch-open | 0.05 | 1000 | 0 | 19398 | 3.21 | 3.93 | 5.22 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.04 | 1000 | 0 | 26019 | 2.14 | 5.53 | 6.15 |  |
| watch-delivery | 0.04 | 1000 | 0 | 25965 | 2.00 | 4.87 | 5.71 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 0.00% of one core while idle |
| cluster-delete | 0.00 | 15000 | 0 | 3259748 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 71.0 | 11.4 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 1.6 |
| empty-clusters | 637.6 | 489.6 | 18 | 240000 | 15000 | 0 | 1 | 11 | 4.8 | 41 | 5.5 |
| workloads-ready | 7933.1 | 5403.5 | 20 | 765000 | 15000 | 0 | 2 | 12 | 223.1 | 83 | 20.0 |
| after-reads | 9216.9 | 5402.7 | 20 | 765000 | 15000 | 0 | 2 | 12 | 254.1 | 85 | 20.3 |
| watches-open | 9217.0 | 5412.2 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 256.6 | 86 | 20.4 |
| after-idle | 9006.8 | 5412.2 | 22 | 765000 | 15000 | 0 | 3 | 13 | 259.2 | 87 | 21.2 |
| after-cleanup | 8966.1 | 374.8 | 22 | 0 | 0 | 0 | 3 | 13 | 259.9 | 88 | 21.4 |

