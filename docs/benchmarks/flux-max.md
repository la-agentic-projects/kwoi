# Maximal Flux test: podinfo via HelmRelease with drift detection and sharding

How many simulated clusters can Flux manage on one machine when it installs a Helm chart into every
cluster and corrects drift? The test was run with one helm-controller and with three
helm-controller shards. **Series 2026-12-30** (later series get their own date). Everything
below was measured unless it is marked *computed*. Same method as for [Argo CD](argocd-max.md) and
[Sveltos](sveltos-max.md); the comparison of the three tools is in [gitops-max.md](gitops-max.md).

## Result

| Run | Flux setup | Largest passing stage | Next stage | Limited by |
|---|---|---:|---|---|
| F1 | 1 helm-controller, interval 5m | **15,000 clusters / 15,000 apps** (largest stage tested) | not tested | not reached: node at 8.9 of 47 GiB |
| F2 | 3 helm-controller shards, interval 5m | **15,000 / 15,000** (largest stage tested) | not tested | not reached: node at 9.7 of 47 GiB |

- **Flux reached the 15,000-cluster target and was not at a limit.** At 15,000 clusters with
  15,000 Helm releases (375,000 objects in KWOI), all of Flux used 1.4 GiB and 1.2 cores
  (0.1 MiB per cluster, *computed*). The series ended at 15,000 because that is the project's
  target, not because of a failure.
- **Drift is corrected at the next reconcile**, not by a watch: 147–263 s at p50 and at most 301 s
  with `interval: 5m`.
- **Sharding** made deployment a little faster (15,000 clusters in 113 s instead of 146 s) and cost
  0.5 GiB more. A single helm-controller was not at a limit.
- **Not a KWOI limit.** KWOI used 3.4 GiB and 0.21 cores at 15,000 clusters.

## Setup

| Item | Value |
|---|---|
| Machine | MacBook, Apple M-series, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB |
| Management cluster | kind, one node (`kwoi-max`), `maxPods` 2,000, pod range /20 |
| KWOI | in the kind cluster (`deploy/kwoi.yaml`, image built from the working tree at commit 020b005, no simulator changes), no memory limit |
| Flux | v2.10.2 (helm-controller v1.7.3), upstream install manifest, CPU/memory limits of helm-controller and source-controller removed |
| Sharding (F2) | two extra Deployments `helm-controller-shard-1/2` with `--watch-label-selector=sharding.fluxcd.io/key in (shard-N)`, the default helm-controller with `!sharding.fluxcd.io/key`; HelmReleases labelled round-robin; source-controller unsharded. Each instance holds its own leader-election lease |
| Application | Helm chart `podinfo/podinfo` 7.1.0 from https://stefanprodan.github.io/podinfo, `replicaCount: 2`, release name `podinfo`, namespace `podinfo` |
| Flux app | one HelmRepository; per cluster a kubeconfig Secret and a HelmRelease (`interval: 5m`, `driftDetection.mode: enabled`, `install.createNamespace`, `install/upgrade.disableWait`, `install.remediation.retries: 3`) |

## Method

![Max test: one GitOps tool installs podinfo into N simulated clusters](../diagrams/gitops-max-harness.png)

`scripts/gitops-max.sh flux stage N...` runs `TestFluxMax` (`tests/e2e/gitops_max_test.go`) once
per stage. Stages grow the fleet cumulatively: a stage creates the missing clusters `flm-*` in KWOI,
creates their kubeconfig Secrets and HelmReleases and times only the new clusters. A stage passes
when:

1. Every HelmRelease is `Ready=True`. Timeout: 20 min + 15 min per 1,000 clusters.
2. The podinfo Deployment has `spec.replicas` 2 and `availableReplicas` 2 in every simulated
   cluster (read from KWOI).
3. Drift: after 30 s, podinfo is scaled to 0 in 12 clusters spread over the fleet (and so over all
   shards). Each must be back at 2 within 10 minutes.
4. No Flux pod was OOMKilled.

With `disableWait`, `Ready` means "Helm release installed", not "podinfo available"; criterion 2
checks availability. The machine guard stops a stage while it waits for deployment when the kind
node uses more than 40,000 MiB or the host's swap grows by more than 2 GiB. Memory is the container
working set from the kubelet; "node" is the kind node's working set. "Deployed" is the time from the
start of the stage until all HelmReleases were `Ready`.

## Runs

### F1: 1 helm-controller, interval 5m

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

### F2: 3 helm-controller shards, interval 5m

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

1. **Memory per managed cluster** (*computed*): 0.1 MiB at 15,000 clusters with one
   helm-controller. Flux's memory grew from 312 MiB at 100 clusters to 1.4 GiB at 15,000. The
   management cluster's kube-apiserver, which stores 15,000 HelmReleases, Secrets and Helm
   release state, comes on top; it is part of "node" and was not measured separately.
2. **Drift latency follows the interval.** Drift detection compares the cluster with the release
   at each reconcile, so drift stays until the next one: up to one interval (5 min) plus queueing.
   A shorter interval corrects faster and means more API calls per cluster.
3. **Sharding works with separate leases.** Each helm-controller instance holds its own
   leader-election lease and processed about a third of the HelmReleases.
4. **KWOI is not the limit.** 3.4 GiB for 375,000 objects at 15,000 clusters.

## Not measured

- More than 15,000 clusters, and more than one node.
- A shorter interval (faster drift correction, more load).
- Flux Kustomizations at this scale (see [docs/flux.md](../flux.md) for the Kustomization stages).
- Flux versions other than 2.10.2, and other applications than podinfo.

## Reproduction

```bash
# F1: one helm-controller
GM_SHARDS=1 scripts/gitops-max.sh flux setup
GM_SHARDS=1 scripts/gitops-max.sh flux stage 100 1000 2000 3000 5000 7500 10000 12500 15000
scripts/gitops-max.sh down
# F2: 3 helm-controller shards
GM_SHARDS=3 scripts/gitops-max.sh flux setup
GM_SHARDS=3 scripts/gitops-max.sh flux stage 100 1000 2000 3000 5000 7500 10000 12500 15000
scripts/gitops-max.sh down
```

A stage stops the series at the first failure. Logs go to `.e2e-max/logs/flux-stage-N.log`, which
is not committed. Environment knobs: `GM_TIMEOUT_MIN`, `GM_DRIFT_SAMPLE` (12),
`GM_DRIFT_TIMEOUT_MIN` (10), `FLM_INTERVAL` (5m).

Raw results (`results/*-flux-max-<clusters>.json`, one per stage; `shards` tells the runs apart):

| Run | Files |
|---|---|
| F1 | `20261230T003422Z-…-100`, `…T003948Z-…-1000`, `…T004534Z-…-2000`, `…T005133Z-…-3000`, `…T005715Z-…-5000`, `…T010336Z-…-7500`, `…T011039Z-…-10000`, `…T011756Z-…-12500`, `…T012545Z-…-15000` |
| F2 | `20261230T013520Z-…-100`, `…T014041Z-…-1000`, `…T014617Z-…-2000`, `…T015151Z-…-3000`, `…T015711Z-…-5000`, `…T020312Z-…-7500`, `…T021013Z-…-10000`, `…T021727Z-…-12500`, `…T022448Z-…-15000` |

F1's 100 stage ran in a separate smoke run before the rest of the F1 series, on the same setup.
