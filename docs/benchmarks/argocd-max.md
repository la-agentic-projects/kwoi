# Maximal Argo CD test: podinfo via Helm with self-heal, sharding and scale tuning

How many simulated clusters can Argo CD manage on one machine when it installs a Helm chart into
every cluster and corrects drift? The test was run with one application controller, with three
controller shards, and with three shards plus scale tuning. **Series 2026-12-30** (the first result
files are named 2026-12-29 because file names are in UTC; later series get their own date). Everything
below was measured unless it is marked *computed*. Same method as for [Flux](flux-max.md) and
[Sveltos](sveltos-max.md); the comparison of the three tools is in [gitops-max.md](gitops-max.md).

## Result

| Run | Argo CD setup | Largest passing stage | Next stage | Limited by |
|---|---|---:|---|---|
| A1 | 1 application controller, defaults | **3,000 clusters / 3,000 apps** | 4,000: stopped (memory), 3,059 deployed | application controller (27.3 GiB at 3,000) |
| A2 | 3 controller shards (round-robin), defaults | **3,000 / 3,000** | 4,000: stopped (memory), 3,152 deployed | 3 shards with 8.6–9.0 GiB each |
| A3 | 3 shards + [scale tuning](../../examples/argocd/scale-tuning.yaml) | **4,000 / 4,000** | 5,000: stopped (memory), 4,235 deployed | 3 shards with 10.1–10.8 GiB each |

- **Argo CD is bounded by its application controller's cluster cache.** The controller caches
  every watched resource type in every cluster: about 9 GiB per 1,000 clusters with defaults
  (9.3 MiB per cluster, *computed*).
- **Sharding helps speed, not capacity on one node.** Three shards deployed 3,000 clusters in
  119 s instead of 320 s (2.7× faster), but their memory added up to the single controller's, so
  A1 and A2 stop at the same stage.
- **`resource.inclusions` is the lever for capacity.** Limiting Argo CD to 6 built-in kinds cut its
  memory by 26 % and gave one more stage (8.0 MiB per cluster, *computed*).
- **Drift was reverted in about 1 s** (`selfHeal`) in every passing stage, 7.1 s at most.
- **Not a KWOI limit.** KWOI used 4.8 GiB and 0.18 cores at 3,000 clusters with defaults.
- **These are minimal clusters** (~24 objects, nothing changes after the sync), so 9.3 MiB per
  cluster is a lower bound. Large CRDs, many objects and churn raise it; measured per factor with
  a cost model for other environments in [argocd-load.md](argocd-load.md).

## Setup

| Item | Value |
|---|---|
| Machine | MacBook, Apple M-series, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB |
| Management cluster | kind, one node (`kwoi-max`), `maxPods` 2,000, pod range /20 |
| KWOI | in the kind cluster (`deploy/kwoi.yaml`, image built from the working tree at commit 020b005, no simulator changes), no memory limit |
| Argo CD | v3.6.4 (upstream install manifest), no resource limits; `timeout.reconciliation` and jitter at Argo CD's defaults; sharding algorithm `round-robin` |
| Sharding (A2, A3) | application controller StatefulSet with 3 replicas, `ARGOCD_CONTROLLER_REPLICAS=3`, explicit `shard` field in every cluster Secret (round-robin over the fleet) |
| Tuning (A3) | `examples/argocd/scale-tuning.yaml`: `resource.inclusions` of 6 built-in kinds, `controller.status.processors` 50, `controller.operation.processors` 25, `timeout.reconciliation` 180s |
| Application | Helm chart `podinfo/podinfo` 7.1.0 from https://stefanprodan.github.io/podinfo, `replicaCount: 2`, release name `podinfo`, namespace `podinfo` |
| Argo CD app | one ApplicationSet with a cluster generator (label `kwoi.dev/gitops-max=true`), automated sync with prune and `selfHeal`, `CreateNamespace`, `ServerSideApply`, retry 5 |

## Method

![Max test: one GitOps tool installs podinfo into N simulated clusters](../diagrams/gitops-max-harness.png)

`scripts/gitops-max.sh argocd stage N...` runs `TestArgoCDMax` (`tests/e2e/gitops_max_test.go`)
once per stage. Stages grow the fleet cumulatively: a stage creates the missing clusters `acm-*` in
KWOI, registers them as cluster Secrets and times only the new clusters. A stage passes when:

1. Every Application is `Synced`, `Healthy` and its last operation `Succeeded`. Timeout: 20 min +
   15 min per 1,000 clusters.
2. The podinfo Deployment has `spec.replicas` 2 and `availableReplicas` 2 in every simulated
   cluster (read from KWOI).
3. Drift: after 30 s, podinfo is scaled to 0 in 12 clusters spread over the fleet (and so over all
   shards). Each must be back at 2 within 10 minutes.
4. No Argo CD pod was OOMKilled.

The machine guard stops a stage while it waits for deployment when the kind node uses more than
40,000 MiB or the host's swap grows by more than 2 GiB. Memory is the container working set from
the kubelet; "node" is the kind node's working set. "Deployed" is the time from the start of the
stage until all Applications were deployed.

## Runs

### A1: 1 application controller, defaults

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Argo CD MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|
| 100 | 30 s | 100/100 | 12/12 (1.0 / 1.0 s) | 1,090 / 0.03 | 260 / 0.00 | 2,451 |
| 500 | 107 s | 500/500 | 12/12 (1.0 / 1.0 s) | 4,594 / 0.09 | 997 / 0.03 | 7,021 |
| 1,000 | 138 s | 1,000/1,000 | 12/12 (1.0 / 1.0 s) | 9,076 / 0.36 | 1,805 / 0.03 | 12,307 |
| 2,000 | 282 s | 2,000/2,000 | 12/12 (1.0 / 1.0 s) | 17,188 / 0.48 | 3,324 / 0.13 | 22,342 |
| 3,000 | 320 s | 3,000/3,000 | 12/12 (1.0 / 1.0 s) | 27,993 / 0.72 | 4,843 / 0.18 | 35,390 |
| 4,000 | stopped | 3,059 deployed | – | 33,797 / 9.51 | 4,330 / 0.32 | 40,165 |

At 3,000, the application controller alone used 27,314 MiB. At 4,000 it used 32,952 MiB and 9 cores
when the guard stopped the stage.

### A2: 3 controller shards, defaults

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Argo CD MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|
| 100 | 15 s | 100/100 | 12/12 (1.0 / 1.0 s) | 1,215 / 0.06 | 283 / 0.00 | 2,566 |
| 500 | 46 s | 500/500 | 12/12 (1.0 / 1.0 s) | 4,681 / 0.15 | 982 / 0.02 | 7,050 |
| 1,000 | 47 s | 1,000/1,000 | 12/12 (1.0 / 1.0 s) | 8,683 / 0.22 | 1,745 / 0.03 | 12,135 |
| 2,000 | 97 s | 2,000/2,000 | 12/12 (1.0 / 1.0 s) | 17,956 / 0.31 | 3,489 / 0.06 | 23,580 |
| 3,000 | 119 s | 3,000/3,000 | 12/12 (1.0 / 1.0 s) | 27,081 / 1.46 | 4,818 / 0.16 | 34,120 |
| 4,000 | stopped | 3,152 deployed | – | 35,052 / 10.65 | 4,837 / 0.92 | 42,303 |

The shards used 9,026, 8,810 and 8,557 MiB at 3,000 clusters: round-robin spread the clusters
evenly, but the total stayed the same as with one controller.

### A3: 3 shards + scale tuning

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Argo CD MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|
| 100 | 15 s | 100/100 | 12/12 (1.0 / 1.0 s) | 1,043 / 0.06 | 198 / 0.00 | 2,289 |
| 500 | 46 s | 500/500 | 12/12 (1.0 / 1.0 s) | 3,582 / 0.10 | 426 / 0.02 | 5,461 |
| 1,000 | 47 s | 1,000/1,000 | 12/12 (1.0 / 1.0 s) | 6,899 / 0.19 | 695 / 0.02 | 9,243 |
| 2,000 | 97 s | 2,000/2,000 | 12/12 (1.0 / 1.0 s) | 13,402 / 0.28 | 1,266 / 0.03 | 16,545 |
| 3,000 | 98 s | 3,000/3,000 | 12/12 (1.0 / 1.0 s) | 20,133 / 0.56 | 1,710 / 0.03 | 24,549 |
| 4,000 | 121 s | 4,000/4,000 | 12/12 (1.0 / 7.1 s) | 32,125 / 0.63 | 2,185 / 0.08 | 36,894 |
| 5,000 | stopped | 4,235 deployed | – | 35,853 / 10.71 | 2,127 / 0.31 | 40,843 |

With `resource.inclusions`, KWOI also used 65 % less memory (1.7 GiB instead of 4.8 GiB at 3,000
clusters), because Argo CD watched fewer resource types per cluster.

## Findings

1. **Memory per managed cluster** (*computed*, Argo CD memory / clusters at the largest passing
   stage): 9.3 MiB with defaults, 9.0 MiB with 3 shards, 8.0 MiB with 3 shards and tuning. The
   management cluster's kube-apiserver comes on top; it is part of "node" and was not measured
   separately.
2. **Sharding** spreads the clusters evenly over the controllers (round-robin) and makes
   deployment faster, but each shard still caches its clusters completely. On several nodes
   sharding would raise the limit; that was not tested.
3. **`resource.inclusions` hides CRDs and all other kinds** from Argo CD (see the
   [gitops-e2e pitfalls](../../.agents/skills/gitops-e2e/SKILL.md)), so it only fits fleets whose
   apps use the listed kinds.
4. **Drift correction is watch-based**: `selfHeal` reverted the scaled-down Deployment in about 1 s
   in every passing stage.
5. **KWOI is not the limit.** Its memory follows the watches Argo CD opens: 4.8 GiB for 72,000
   objects at 3,000 clusters with watches on every resource type, 2.2 GiB for 96,000 objects at
   4,000 clusters with `resource.inclusions`.

## Not measured

- More than one node; all limits are for one kind node in a 47 GiB VM.
- Sharding over several nodes, other sharding algorithms, more than 3 shards.
- "App of apps" or one Application per cluster without an ApplicationSet.
- Argo CD versions other than 3.6.4, and other applications than podinfo.

## Reproduction

```bash
# A1: defaults
scripts/gitops-max.sh argocd setup && scripts/gitops-max.sh argocd stage 100 500 1000 2000 3000 4000
scripts/gitops-max.sh down
# A2: 3 shards
GM_SHARDS=3 scripts/gitops-max.sh argocd setup && GM_SHARDS=3 scripts/gitops-max.sh argocd stage 100 500 1000 2000 3000 4000
scripts/gitops-max.sh down
# A3: 3 shards + scale tuning
export GM_SHARDS=3 GM_ARGO_TUNE=1
scripts/gitops-max.sh argocd setup && scripts/gitops-max.sh argocd stage 100 500 1000 2000 3000 4000 5000
scripts/gitops-max.sh down; unset GM_SHARDS GM_ARGO_TUNE
```

A stage stops the series at the first failure. Logs go to `.e2e-max/logs/argocd-stage-N.log`,
which is not committed. Environment knobs: `GM_TIMEOUT_MIN`, `GM_DRIFT_SAMPLE` (12),
`GM_DRIFT_TIMEOUT_MIN` (10).

Raw results (`results/*-argocd-max-<clusters>.json`, one per stage; `shards` and `config` tell the
runs apart):

| Run | Files |
|---|---|
| A1 | `20261229T234726Z-…-100`, `…T234829Z-…-500`, `…T235048Z-…-1000`, `…T235340Z-…-2000`, `…T235856Z-…-3000`, `20261230T000452Z-…-4000` |
| A2 | `20261230T000848Z-…-100`, `…T000936Z-…-500`, `…T001056Z-…-1000`, `…T001216Z-…-2000`, `…T001427Z-…-3000`, `…T001701Z-…-4000` |
| A3 | `20261230T002028Z-…-100`, `…T002116Z-…-500`, `…T002236Z-…-1000`, `…T002357Z-…-2000`, `…T002607Z-…-3000`, `…T002820Z-…-4000`, `…T003101Z-…-5000` |
