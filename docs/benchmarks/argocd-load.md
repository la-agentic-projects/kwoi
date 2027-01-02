# Argo CD cost per cluster under load: objects, CRDs and change rate

The [maximal Argo CD test](argocd-max.md) measures small, quiet clusters: about 24 objects each,
no node heartbeats, no Events, nothing that changes after the sync. Its 3,000–4,000 clusters
and ~9 MiB per cluster are therefore the **cost of a minimal cluster**, a best case. This test
loads each simulated cluster with what makes real clusters expensive for Argo CD and
measures each factor on its own at 100 clusters. The result is a cost model that can be applied
to other environments. **Series 2027-01-01.** Everything below was measured unless it is marked
*computed*.

## Result

| Factor (per cluster) | Argo CD memory | Argo CD CPU | Measured effect |
|---|---|---|---|
| Objects (unmanaged ConfigMaps) | **+1.5–2.6 KiB per object** | none at rest | 5,000 objects: +7.3 MiB per cluster |
| Object size (1 vs. 10 KiB of data) | **no effect** | none | 1,000 × 10 KiB used the same memory as 1,000 × 1 KiB |
| Resource types (small CRDs, 4 KiB schema) | **+0.11 MiB per type** | none at rest | one more watch per type and cluster |
| Resource types (large CRDs, 200 KiB schema) | **+1.2 MiB per type** | none at rest | 20 such CRDs: +23 MiB per cluster, twice the minimal cluster's cost |
| Changes to watched objects | no effect | **+0.25 cores per 1,000 updates/s** | 1,000 updates/s over 100 clusters: 0.31 instead of 0.06 cores |
| Changes to Leases | no effect | **no effect** | Argo CD excludes Leases by default: 10 of 180,000 updates reached it |

- **Schema size of CRDs is the most expensive factor**, not object count. kube-prometheus-stack
  and similar operators ship CRDs of hundreds of KiB, which is why the
  [infrastructure-stack test](gitops-comparison.md#scenario-2-four-apps-10-to-100-clusters)
  reached ~200 MiB per cluster.
- **Argo CD keeps no data of unmanaged objects.** Object count matters, object size does not
  (for objects no Application manages; see [Not measured](#not-measured)).
- **Churn costs CPU, not memory**, and only for types Argo CD watches. Its default
  `resource.exclusions` drop Leases, Endpoints, EndpointSlices, CSRs and more, so node heartbeats
  and leader elections, the largest sources of churn in real clusters, cost it nothing.
- **KWOI was not the limit in any run:** at most 1.2 GiB and 0.5 cores (1,000 writes/s).

## Cost model

Argo CD memory per cluster, from the measured deltas above (*computed*):

```text
memory per cluster ≈ 12 MiB                          minimal cluster with podinfo (this series, all Argo CD pods / 100)
                   + 2 KiB   × objects of watched types
                   + 0.11 MiB × resource types with small schemas
                   + 1.2 MiB  × resource types with large schemas (~200 KiB)
CPU                ≈ 0.25 cores per 1,000 updates/s to watched types, summed over all clusters
```

To measure your own clusters instead of computing, load their CRDs and objects as a
[seed profile](../testing-with-kwoi.md#realistic-clusters-seed-profiles) and run the max test
against those clusters. The inputs for the model can be read from a real cluster:

```bash
kubectl get --raw /metrics | grep '^apiserver_storage_objects'   # objects per resource type
kubectl get crd -o json | jq -r '.items[] | "\(.metadata.name) \(tostring | length)"' | sort -k2 -n  # CRD sizes in bytes
kubectl api-resources --verbs=list,watch -o name | wc -l        # resource types Argo CD watches (minus exclusions)
```

Example (*computed*, not measured): a cluster with 3,000 objects, 40 small and 20 large CRDs
costs ≈ 12 + 5.9 + 4.4 + 24 ≈ 46 MiB. That is about 4× the minimal cluster, so on the
machine of the max test roughly 700–900 clusters instead of 3,000 per application controller.
These figures apply only within the measured range (up to 5,000 objects and 20 extra CRDs per
cluster, 100 clusters).

## Setup

| Item | Value |
|---|---|
| Machine | MacBook, Apple M5 Pro, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB |
| Management cluster | kind v1.38.0, one node (`kwoi-max`, `scripts/gitops-max.sh argocd setup`) |
| KWOI | in the kind cluster, image built from commit a294119 (no simulator changes) |
| Argo CD | v3.6.4 (upstream install), one application controller, defaults (incl. the default `resource.exclusions`), no tuning |
| Application | podinfo 7.1.0 via Helm with self-heal (ApplicationSet), as in the max test |
| Clusters | 100 per run; KWOI clusters, Applications and cluster Secrets removed and the controller and Redis restarted before every run (`scripts/gitops-max.sh argocd reset`) |

## Method

`TestArgoCDMax` (`tests/e2e/gitops_max_test.go`) with the load knobs of
`tests/e2e/gitops_load_test.go`. Before the clusters are registered in Argo CD, the test creates
the load in every new simulated cluster. It then runs the max test's pass criteria: every
Application synced and healthy, podinfo 2/2 in every cluster, drift reverted in 12 clusters, no
OOMKilled pod. Afterwards it samples Argo CD and KWOI every 15 s for 3 minutes while the churn
keeps running. The table reports the peak working set and mean CPU of these samples.

| Variable | Meaning |
|---|---|
| `GM_LOAD_OBJECTS`, `GM_LOAD_OBJECT_KIB` | ConfigMaps per cluster in namespace `kwoi-load`, data per ConfigMap (KiB) |
| `GM_LOAD_CRDS`, `GM_LOAD_CRD_KIB` | extra CRDs per cluster with one custom resource each, OpenAPI schema size (KiB, padded with property descriptions) |
| `GM_LOAD_CHURN`, `GM_LOAD_CHURN_KIND` | updates per second per cluster to one object: `configmap` (watched by Argo CD) or `lease` (excluded by default) |
| `GM_LOAD_SOAK_MIN` | minutes of steady-state sampling (3); set alone, it measures the baseline the same way |

The load generator runs in the test process, outside KWOI, and reaches the clusters through the
harness's port-forward. Outside the harness, `kwoi simulate churn` produces the same kind of
changes inside KWOI, and seed profiles produce the objects and CRDs
([testing-with-kwoi.md](../testing-with-kwoi.md#realistic-clusters-seed-profiles)). It reached the requested rate in every run (0 errors, 0 dropped updates).

```bash
scripts/gitops-max.sh argocd setup
scripts/gitops-max.sh argocd reset
GM_LOAD_SOAK_MIN=3 GM_LOAD_CRDS=20 GM_LOAD_CRD_KIB=200 GM_VARIANT=crd20x200k scripts/gitops-max.sh argocd stage 100
```

## Runs (100 clusters)

| Run | Load per cluster | Objects in KWOI | Watches | Argo CD peak / mean CPU | Δ memory per cluster | KWOI peak / mean CPU | Result |
|---|---|---:|---:|---:|---:|---:|---|
| base | none | 2,700 | 4,500 | 1,241 MiB / 0.06 | – | 366 MiB / 0.01 | [json](results/20270101T203113Z-argocd-load-100.json) |
| obj250 | 250 ConfigMaps × 1 KiB | 27,700 | 4,500 | 1,305 MiB / 0.05 | +0.6 MiB | 451 MiB / 0.01 | [json](results/20270101T203630Z-argocd-load-100.json) |
| obj1000 | 1,000 × 1 KiB | 102,700 | 4,500 | 1,464 MiB / 0.06 | +2.2 MiB | 484 MiB / 0.01 | [json](results/20270101T204149Z-argocd-load-100.json) |
| obj5000 | 5,000 × 1 KiB | 502,700 | 4,500 | 1,975 MiB / 0.07 | +7.3 MiB | 1,013 MiB / 0.01 | [json](results/20270101T204717Z-argocd-load-100.json) |
| obj1000x10k | 1,000 × 10 KiB | 102,700 | 4,500 | 1,466 MiB / 0.06 | +2.3 MiB | 931 MiB / 0.01 | [json](results/20270101T205407Z-argocd-load-100.json) |
| crd20 | 20 CRDs × 4 KiB schema | 6,700 | 6,500 | 1,460 MiB / 0.07 | +2.2 MiB | 540 MiB / 0.01 | [json](results/20270101T205942Z-argocd-load-100.json) |
| crd20x200k | 20 CRDs × 200 KiB schema | 6,700 | 6,500 | 3,580 MiB / 0.05 | +23.4 MiB | 1,175 MiB / 0.01 | [json](results/20270101T210459Z-argocd-load-100.json) |
| churn1 | 1 ConfigMap update/s | 2,800 | 4,500 | 1,260 MiB / 0.12 | +0.2 MiB | 744 MiB / 0.13 | [json](results/20270101T211024Z-argocd-load-100.json) |
| churn10 | 10 ConfigMap updates/s | 2,800 | 4,500 | 1,199 MiB / 0.31 | −0.4 MiB | 590 MiB / 0.50 | [json](results/20270101T211542Z-argocd-load-100.json) |
| lease10 | 10 Lease updates/s | 2,800 | 4,500 | 1,250 MiB / 0.07 | +0.1 MiB | 572 MiB / 0.50 | [json](results/20270101T212059Z-argocd-load-100.json) |

All runs passed: 100/100 deployed, podinfo 100/100, drift 12/12. Δ memory is (peak − base) / 100.
The watch events KWOI delivered during the 3-minute soak: churn1 18,060, churn10 180,390 (one
per update), lease10 10. Without churn, below 30.

## Not measured

- **Objects managed by an Application.** All load objects here are unmanaged; Argo CD caches the
  full manifest, the diff and the health only of managed resources. The infrastructure-stack test
  (230 managed objects and 41 large CRDs per cluster, ~200 MiB per cluster) shows that this is
  more expensive; this series does not separate it.
- **More than 100 clusters under load**, more than 5,000 objects or 20 extra CRDs per cluster:
  the model is linear within the measured range only.
- **Pod status churn** from real workloads (KWOI's pods reach Running once) and Events streams.
- The application controller's sync and diff cost under churn of managed objects (here only an
  unmanaged ConfigMap changes, so no Application goes OutOfSync).
