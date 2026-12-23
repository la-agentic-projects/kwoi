### Scenario `primary`: 15000 clusters, 75000 workloads x 3 replicas, 3 nodes/cluster

Started 2026-12-23T12:32:11Z, result: **success**

| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| cluster-create | 0.78 | 15000 | 0 | 19114 |  |  |  |  |
| cluster-bootstrap-settled | 1.62 | 0 | 0 |  |  |  |  | nodes, namespaces, default ServiceAccounts/ConfigMaps |
| workload-create | 8.68 | 225000 | 0 | 25933 | 2.18 | 4.34 | 6.27 | 75000 workloads (Deployment+Service+ConfigMap), 3 replicas each |
| workload-ready | 35.80 | 75000 | 0 | 2095 |  |  |  | all 75000 Deployments available (225000 pods Ready), verified by LIST |
| list-deployments-verify | 0.00 | 15000 | 0 |  | 2.44 | 5.05 | 6.47 |  |
| get | 10.00 | 172527 | 0 | 17253 | 2.12 | 5.15 | 7.10 |  |
| list-pods | 10.00 | 57391 | 0 | 5739 | 3.07 | 7.27 | 9.66 |  |
| watch-open | 0.06 | 1000 | 0 | 16617 | 3.47 | 6.61 | 7.94 | 1000 concurrent watches (LIST+WATCH deployments) |
| patch | 0.10 | 1000 | 0 | 9585 | 6.06 | 11.91 | 12.73 |  |
| watch-delivery | 0.10 | 1000 | 0 | 9577 | 5.67 | 10.45 | 11.06 | client-observed latency from PATCH send to MODIFIED receipt; 1000/1000 delivered |
| idle | 10.00 | 0 | 0 |  |  |  |  | server CPU 4.90% of one core while idle |
| cluster-delete | 0.00 | 15000 | 0 | 3378822 |  |  |  |  |

| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| start | 83.5 | 12.6 | 18 | 0 | 0 | 0 | 1 | 11 | 0.2 | 21 | 1.0 |
| empty-clusters | 564.3 | 395.0 | 18 | 240000 | 15000 | 0 | 1 | 11 | 6.9 | 37 | 3.1 |
| workloads-ready | 2518.5 | 2156.9 | 20 | 765000 | 15000 | 0 | 2 | 12 | 443.1 | 194 | 55.9 |
| after-reads | 2518.6 | 2157.2 | 20 | 765000 | 15000 | 0 | 2 | 12 | 509.9 | 219 | 60.8 |
| watches-open | 2518.6 | 2165.5 | 1020 | 765000 | 15000 | 1000 | 2 | 12 | 511.9 | 220 | 60.9 |
| after-idle | 2518.8 | 2229.7 | 22 | 765000 | 15000 | 0 | 3 | 13 | 515.9 | 222 | 61.5 |
| after-cleanup | 2518.8 | 283.1 | 22 | 0 | 0 | 0 | 3 | 13 | 516.3 | 223 | 61.7 |

