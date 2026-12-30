# Maximal Argo CD and Flux tests: podinfo via Helm with drift correction

These are the Argo CD and Flux counterparts of the [maximal Sveltos test](sveltos-max.md). The
question: how many simulated clusters can each tool manage on one machine when it installs the same
Helm chart into every cluster and corrects drift? The method, machine, chart, pass criteria and
memory guard are the same as for Sveltos. Measured on 2026-12-29/30. Everything below was measured
unless it is marked *computed*.

## Result

| Run | Tool and setup | Largest passing stage | Next stage | Limited by |
|---|---|---:|---|---|
| A1 | **Argo CD**, 1 application controller, defaults | **3,000 clusters / 3,000 apps** | 4,000: stopped (memory), 3,059 deployed | application controller (27.3 GiB at 3,000) |
| A2 | Argo CD, 3 controller shards (round-robin), defaults | **3,000 / 3,000** | 4,000: stopped (memory), 3,152 deployed | 3 shards with 8.6–9.0 GiB each |
| A3 | Argo CD, 3 shards + [scale tuning](../../examples/argocd/scale-tuning.yaml) | **4,000 / 4,000** | 5,000: stopped (memory), 4,235 deployed | 3 shards with 10.1–10.8 GiB each |
| F1 | **Flux**, 1 helm-controller, interval 5m | **15,000 / 15,000** (largest stage tested) | not tested | not reached: node at 8.9 of 47 GiB |
| F2 | Flux, 3 helm-controller shards, interval 5m | **15,000 / 15,000** (largest stage tested) | not tested | not reached: node at 9.7 of 47 GiB |

Compared with Sveltos on the same machine ([sveltos-max.md](sveltos-max.md)):

| Tool | Best setup | Largest passing stage | Tool memory there | per cluster (*computed*) | Drift reverted (p50 / max of the largest stage) |
|---|---|---:|---:|---:|---|
| Flux 2.10.2 | 1 helm-controller | **15,000** (no limit reached) | 1.4 GiB | 0.1 MiB | 205 / 301 s |
| Sveltos 1.19.1 | agent grouping 100, without `sveltos-agent` | 10,000 | 21.6 GiB | 2.2 MiB | 9.0 / 11.1 s |
| Argo CD 3.6.4 | 3 shards + tuning | 4,000 | 31.4 GiB | 8.0 MiB | 1.0 / 7.1 s |
| Sveltos 1.19.1 | agent grouping 100, with `sveltos-agent` | 2,000 | 36.8 GiB | 18.8 MiB | 13.2 / 13.2 s |
| Sveltos 1.19.1 | 1:1 | 750 | 28.2 GiB | 38.5 MiB | 10.1 / 14.1 s |

- **Flux reached the 15,000-cluster target and was not at a limit.** At 15,000 clusters with
  15,000 Helm releases (375,000 objects in KWOI), all of Flux used 1.4 GiB and 1.2 cores; the kind
  node used 8.9 of 47 GiB. The series ended at 15,000 because that is the project's target, not
  because of a failure.
- **Argo CD is bounded by its application controller's cluster cache.** The controller keeps a
  cache of every watched resource type in every cluster: 9 GiB per 1,000 clusters with defaults.
  Sharding spreads that memory but does not reduce it (A1 and A2 both stop at 4,000 at the same
  memory level). Sharding made deployment 2.7× faster (3,000 clusters in 119 s instead of 320 s).
  The scale tuning (`resource.inclusions` limited to 6 built-in kinds) cut memory by 26 % and gave
  one more stage.
- **The tools trade memory for drift latency.** Argo CD watches every cluster and reverts drift
  in about 1 s. Sveltos' drift-detection watches the deployed resources and reverts them in
  6–15 s. Flux watches nothing in the managed clusters: it finds drift at the next reconcile of
  the HelmRelease (`interval: 5m`), so drift stayed for 2.5–5 min. A shorter interval would
  correct faster and cost more API calls; that was not measured.
- **Not a KWOI limit.** KWOI used 3.4 GiB and 0.21 cores at 15,000 clusters (Flux) and 4.8 GiB at
  3,000 clusters (Argo CD defaults, which watch every resource type in every cluster).
- **Every stage that passed passed fully.** The tool reported every app deployed; the podinfo
  Deployment had 2 of 2 replicas available in every simulated cluster (checked in KWOI, not taken
  from the tool); drift in 12 sampled clusters was reverted within 10 minutes; no tool pod was
  OOMKilled or restarted.

## Setup

| Item | Value |
|---|---|
| Machine | MacBook, Apple M-series, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB |
| Management cluster | kind, one node (`kwoi-max`), `maxPods` 2,000, pod range /20 (same as the Sveltos test) |
| KWOI | in the kind cluster (`deploy/kwoi.yaml`, image built from the working tree at commit 020b005, no simulator changes), no memory limit |
| Argo CD | v3.6.4 (upstream install manifest), no resource limits. `timeout.reconciliation` and jitter left at Argo CD's defaults; sharding algorithm `round-robin` |
| Argo CD tuning (A3) | `examples/argocd/scale-tuning.yaml`: `resource.inclusions` of 6 built-in kinds, `controller.status.processors` 50, `controller.operation.processors` 25, `timeout.reconciliation` 180s |
| Argo CD sharding (A2, A3) | application controller StatefulSet with 3 replicas, `ARGOCD_CONTROLLER_REPLICAS=3`, explicit `shard` field in every cluster Secret (round-robin over the fleet) |
| Flux | v2.10.2 (helm-controller v1.7.3, source-controller), upstream install manifest, CPU/memory limits of helm-controller and source-controller removed |
| Flux sharding (F2) | two extra Deployments `helm-controller-shard-1/2` with `--watch-label-selector=sharding.fluxcd.io/key in (shard-N)`, the default helm-controller with `!sharding.fluxcd.io/key`; HelmReleases labelled round-robin; source-controller unsharded. Each instance holds its own leader-election lease |
| Application | Helm chart `podinfo/podinfo` 7.1.0 from https://stefanprodan.github.io/podinfo, `replicaCount: 2`, release name `podinfo`, namespace `podinfo` |
| Argo CD app | one ApplicationSet with a cluster generator (label `kwoi.dev/gitops-max=true`), automated sync with prune and `selfHeal`, `CreateNamespace`, `ServerSideApply`, retry 5 |
| Flux app | one HelmRepository; per cluster a kubeconfig Secret and a HelmRelease (`interval: 5m`, `driftDetection.mode: enabled`, `install.createNamespace`, `install/upgrade.disableWait`, `install.remediation.retries: 3`) |

## Method

`scripts/gitops-max.sh argocd|flux stage N...` runs `TestArgoCDMax` or `TestFluxMax`
(`tests/e2e/gitops_max_test.go`) once per stage. Stages grow the fleet cumulatively: a stage
creates the missing clusters (`acm-*` for Argo CD, `flm-*` for Flux) in KWOI, registers them with
the tool and times only the new clusters. A stage passes when all of the following hold:

1. The tool reports every app deployed. Argo CD: every Application `Synced`, `Healthy` and its
   last operation `Succeeded`. Flux: every HelmRelease `Ready=True`. Timeout: 20 min + 15 min per
   1,000 clusters.
2. The podinfo Deployment exists with `spec.replicas` 2 and `availableReplicas` 2 in every
   simulated cluster. The test reads this from KWOI.
3. Drift: after 30 s, podinfo is scaled to 0 in 12 clusters spread over the fleet (and so over all
   shards). Each must be back at 2 within 10 minutes.
4. No tool pod was OOMKilled.

The **machine guard** is the same as for Sveltos: a stage stops while it waits for deployment when
the kind node uses more than 40,000 MiB or the host's swap grows by more than 2 GiB. Memory is the
container working set from the kubelet; "node" is the kind node's working set.

Flux uses `disableWait`, so `Ready` means "Helm release installed", not "podinfo available".
Argo CD's `Healthy` waits for the Deployment. Criterion 2 checks the same thing for both tools,
so the pass criteria are equal; only the "deployed" times are measured against different signals.

## Runs

"Deployed" is the time from the start of the stage until the tool reported all apps deployed.

### A1: Argo CD, 1 application controller, defaults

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

### A2: Argo CD, 3 controller shards, defaults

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

### A3: Argo CD, 3 shards + scale tuning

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

### F1: Flux, 1 helm-controller, interval 5m

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Flux MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|
| 100 | 15 s | 100/100 | 12/12 (261 / 270 s) | 312 / 0.07 | 133 / 0.03 | 1,388 |
| 1,000 | 53 s | 1,000/1,000 | 12/12 (242 / 261 s) | 387 / 0.25 | 340 / 0.06 | 2,271 |
| 2,000 | 55 s | 2,000/2,000 | 12/12 (223 / 272 s) | 510 / 0.25 | 580 / 0.06 | 2,728 |
| 3,000 | 55 s | 3,000/3,000 | 12/12 (206 / 255 s) | 546 / 0.29 | 783 / 0.06 | 3,022 |
| 5,000 | 98 s | 5,000/5,000 | 12/12 (172 / 252 s) | 666 / 0.33 | 1,194 / 0.08 | 4,237 |
| 7,500 | 121 s | 7,500/7,500 | 12/12 (195 / 270 s) | 842 / 0.57 | 1,805 / 0.12 | 5,658 |
| 10,000 | 140 s | 10,000/10,000 | 12/12 (147 / 265 s) | 1,015 / 0.61 | 2,342 / 0.13 | 6,596 |
| 12,500 | 143 s | 12,500/12,500 | 12/12 (225 / 293 s) | 1,235 / 1.06 | 2,877 / 0.27 | 7,740 |
| 15,000 | 146 s | 15,000/15,000 | 12/12 (205 / 301 s) | 1,434 / 1.16 | 3,439 / 0.21 | 8,856 |

At 15,000, helm-controller used 760 MiB and 1.0 core, source-controller 422 MiB.

### F2: Flux, 3 helm-controller shards, interval 5m

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Flux MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|
| 100 | 15 s | 100/100 | 12/12 (263 / 274 s) | 340 / 0.09 | 141 / 0.03 | 1,426 |
| 1,000 | 38 s | 1,000/1,000 | 12/12 (250 / 267 s) | 453 / 0.31 | 347 / 0.07 | 2,358 |
| 2,000 | 39 s | 2,000/2,000 | 12/12 (233 / 263 s) | 614 / 0.35 | 572 / 0.07 | 2,884 |
| 3,000 | 40 s | 3,000/3,000 | 12/12 (213 / 248 s) | 732 / 0.33 | 786 / 0.08 | 3,611 |
| 5,000 | 82 s | 5,000/5,000 | 12/12 (208 / 247 s) | 955 / 0.41 | 1,225 / 0.09 | 4,575 |
| 7,500 | 105 s | 7,500/7,500 | 12/12 (156 / 284 s) | 1,180 / 0.12 | 1,791 / 0.01 | 5,967 |
| 10,000 | 108 s | 10,000/10,000 | 12/12 (165 / 292 s) | 1,417 / 0.44 | 2,331 / 0.10 | 8,069 |
| 12,500 | 110 s | 12,500/12,500 | 12/12 (166 / 296 s) | 1,648 / 0.32 | 2,836 / 0.07 | 8,994 |
| 15,000 | 113 s | 15,000/15,000 | 12/12 (162 / 288 s) | 1,897 / 0.79 | 3,364 / 0.14 | 9,656 |

At 15,000 the three helm-controller instances used 401, 399 and 399 MiB and wrote about 17,000
HelmRelease log lines each in the last 30 minutes, so the load was spread evenly.

## Findings

1. **Memory per managed cluster** at the largest passing stage (*computed*: tool memory / clusters):
   Flux 0.1 MiB, Sveltos 2.2–38.5 MiB depending on the agent setup, Argo CD 8.0 MiB with tuning and
   9.3 MiB without. On top of this comes the management cluster's kube-apiserver, which stores the
   tool's per-cluster objects; it is part of "node" and was not measured separately here.
2. **Argo CD sharding helps speed, not capacity.** Three shards deployed 3,000 clusters in 119 s
   instead of 320 s, but the sum of the shards' memory equalled the single controller's. On one node
   both stop at the same point. On several nodes sharding would raise the limit, but that was not
   tested.
3. **Argo CD's `resource.inclusions` is the lever for capacity.** It hides CRDs and all other kinds
   from Argo CD (see the [gitops-e2e pitfalls](../../.agents/skills/gitops-e2e/SKILL.md)), so it
   only fits fleets whose apps use the listed kinds.
4. **Flux sharding helps speed a little and costs memory.** Three helm-controllers deployed the
   15,000 stage in 113 s instead of 146 s, using 0.5 GiB more. A single helm-controller was not at a
   limit at 15,000.
5. **Drift latency differs by design.** Argo CD reverted drift in about 1 s in every passing stage
   (7.1 s max at 4,000 with tuning). Flux reverted it only at the next reconcile, within one
   interval (5 min) plus queueing: 147–263 s at p50, at most 301 s. Sveltos took 6–15 s.
6. **KWOI is not the limit** in any run. Its memory grows with the objects and watches the tool
   creates: 3.4 GiB for 375,000 objects at 15,000 clusters (Flux), 4.8 GiB for 72,000 objects and
   Argo CD's watches on every resource type at 3,000 clusters.

## Not measured

- More than one node. All limits are for one kind node in a 47 GiB VM.
- Flux beyond 15,000 clusters, and Flux with a shorter interval (faster drift correction, more load).
- Argo CD with sharding over several nodes, or with other sharding algorithms.
- Argo CD in "app of apps" or with one Application per cluster without an ApplicationSet.
- Versions other than Argo CD 3.6.4 and Flux 2.10.2, and other applications than podinfo.

## Reproduction

```bash
# A1: Argo CD defaults
scripts/gitops-max.sh argocd setup && scripts/gitops-max.sh argocd stage 100 500 1000 2000 3000 4000
scripts/gitops-max.sh down
# A2: 3 shards
GM_SHARDS=3 scripts/gitops-max.sh argocd setup && GM_SHARDS=3 scripts/gitops-max.sh argocd stage 100 500 1000 2000 3000 4000
scripts/gitops-max.sh down
# A3: 3 shards + scale tuning
export GM_SHARDS=3 GM_ARGO_TUNE=1
scripts/gitops-max.sh argocd setup && scripts/gitops-max.sh argocd stage 100 500 1000 2000 3000 4000 5000
scripts/gitops-max.sh down; unset GM_ARGO_TUNE
# F1: Flux, one helm-controller
GM_SHARDS=1 scripts/gitops-max.sh flux setup
GM_SHARDS=1 scripts/gitops-max.sh flux stage 100 1000 2000 3000 5000 7500 10000 12500 15000
scripts/gitops-max.sh down
# F2: Flux, 3 helm-controller shards
GM_SHARDS=3 scripts/gitops-max.sh flux setup
GM_SHARDS=3 scripts/gitops-max.sh flux stage 100 1000 2000 3000 5000 7500 10000 12500 15000
scripts/gitops-max.sh down
```

A stage stops the series at the first failure. Logs go to `.e2e-max/logs/<tool>-stage-N.log`,
which is not committed. Environment knobs: `GM_TIMEOUT_MIN`, `GM_DRIFT_SAMPLE` (12),
`GM_DRIFT_TIMEOUT_MIN` (10), `FLM_INTERVAL` (5m).

Raw results (`results/*-<tool>-max-<clusters>.json`, one per stage; `shards` and `config` tell the
runs apart):

| Run | Files |
|---|---|
| A1 | `20261229T234726Z-…-100`, `…T234829Z-…-500`, `…T235048Z-…-1000`, `…T235340Z-…-2000`, `…T235856Z-…-3000`, `20261230T000452Z-…-4000` |
| A2 | `20261230T000848Z-…-100`, `…T000936Z-…-500`, `…T001056Z-…-1000`, `…T001216Z-…-2000`, `…T001427Z-…-3000`, `…T001701Z-…-4000` |
| A3 | `20261230T002028Z-…-100`, `…T002116Z-…-500`, `…T002236Z-…-1000`, `…T002357Z-…-2000`, `…T002607Z-…-3000`, `…T002820Z-…-4000`, `…T003101Z-…-5000` |
| F1 | `20261230T003422Z-…-100`, `…T003948Z-…-1000`, `…T004534Z-…-2000`, `…T005133Z-…-3000`, `…T005715Z-…-5000`, `…T010336Z-…-7500`, `…T011039Z-…-10000`, `…T011756Z-…-12500`, `…T012545Z-…-15000` |
| F2 | `20261230T013520Z-…-100`, `…T014041Z-…-1000`, `…T014617Z-…-2000`, `…T015151Z-…-3000`, `…T015711Z-…-5000`, `…T020312Z-…-7500`, `…T021013Z-…-10000`, `…T021727Z-…-12500`, `…T022448Z-…-15000` |

F1's 100 stage ran in a separate smoke run before the rest of the F1 series, on the same setup.
