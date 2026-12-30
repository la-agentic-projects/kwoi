# Maximal GitOps tests: Argo CD, Flux and Sveltos compared

How many simulated clusters can each GitOps tool manage on one machine when it installs the same
Helm chart into every cluster and corrects drift? This page compares the results; the runs, setups
and findings per tool are in:

- [argocd-max.md](argocd-max.md): Argo CD 3.6.4, 1 controller, 3 shards, 3 shards + scale tuning
- [flux-max.md](flux-max.md): Flux 2.10.2, 1 helm-controller, 3 helm-controller shards
- [sveltos-max.md](sveltos-max.md): Sveltos 1.19.1, 1:1, agent grouping, with and without `sveltos-agent`

Measured between 2026-12-24 and 2026-12-30. Everything below was measured unless it is marked
*computed*.

## Result

| Tool | Setup | Largest passing stage | Tool memory there | per cluster (*computed*) | Drift reverted (p50 / max, largest stage) | Limited by |
|---|---|---:|---:|---:|---|---|
| Flux | 1 helm-controller | **15,000** (target, no limit reached) | 1.4 GiB | 0.1 MiB | 205 / 301 s | not reached (node 8.9 of 47 GiB) |
| Flux | 3 helm-controller shards | **15,000** (no limit reached) | 1.9 GiB | 0.1 MiB | 162 / 288 s | not reached (node 9.7 of 47 GiB) |
| Sveltos | agent grouping 100, without `sveltos-agent` | 10,000 | 21.6 GiB | 2.2 MiB | 9.0 / 11.1 s | management kube-apiserver + drift-detection instances |
| Argo CD | 3 shards + scale tuning | 4,000 | 31.4 GiB | 8.0 MiB | 1.0 / 7.1 s | application controller shards |
| Argo CD | 1 controller or 3 shards, defaults | 3,000 | 27.3 / 26.4 GiB | 9.3 / 9.0 MiB | 1.0 / 1.0 s | application controller |
| Sveltos | agent grouping 100, with `sveltos-agent` | 2,000 | 36.8 GiB | 18.8 MiB | 13.2 / 13.2 s | grouped `sveltos-agent`s |
| Sveltos | agent grouping 500, with `sveltos-agent` | 1,000 | 15.6 GiB | 16.0 MiB | 10.1 / 10.1 s | grouped `sveltos-agent`s |
| Sveltos | 1:1 | 750 | 28.2 GiB | 38.5 MiB | 10.1 / 14.1 s | 2 agent pods per cluster |

- **Flux needs the least memory per cluster by far** and was the only tool to reach the
  15,000-cluster target on this machine.
- **The tools trade memory for drift latency.** Argo CD watches every resource type in every
  cluster and reverts drift in about 1 s, which costs about 9 GiB per 1,000 clusters. Sveltos'
  drift-detection watches only the deployed resources and reverts in 6–15 s. Flux watches nothing
  between reconciles and finds drift at the next one (`interval: 5m`), so drift stays for
  2.5–5 minutes.
- **Sharding** made Argo CD and Flux faster to deploy but did not raise the limit on one node: the
  shards together used as much memory as one controller (Argo CD) or slightly more (Flux).
- **KWOI was not the limit in any run.** At the largest stage per tool it used 3.4 GiB / 0.21 cores
  (Flux, 15,000 clusters), 3.1 GiB / 0.10 cores (Sveltos, 10,000) and 4.8 GiB / 0.18 cores (Argo CD
  defaults, 3,000, with watches on every resource type).

## What is the same in all three tests

| Item | Value |
|---|---|
| Machine | MacBook, Apple M-series, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB |
| Management cluster | kind, one node (`kwoi-max`), KWOI inside (`deploy/kwoi.yaml`, no memory limit); controller limits removed for Argo CD and Flux, Sveltos agent limits per run (see sveltos-max.md) |
| Application | Helm chart `podinfo/podinfo` 7.1.0, `replicaCount: 2`, one release per simulated cluster |
| Stages | cumulative; each stage adds clusters, registers them with the tool and times only the new ones |
| Pass criteria | (1) the tool reports every app deployed; (2) podinfo has 2 of 2 replicas available in every simulated cluster, read from KWOI; (3) podinfo scaled to 0 in 12 sampled clusters is back at 2 within 10 min; (4) no tool pod OOMKilled |
| Machine guard | a stage stops when the kind node uses more than 40,000 MiB or host swap grows by more than 2 GiB |
| Memory | container working set from the kubelet; per-cluster values are the tool's memory divided by the clusters (*computed*) |

## What differs

- **"Deployed" signal (criterion 1):** Argo CD `Synced` + `Healthy` + operation `Succeeded`; Flux
  HelmRelease `Ready=True` (with `disableWait`: release installed); Sveltos ClusterSummary features
  `Provisioned`. Criterion 2 checks availability the same way for all tools, so the pass criteria
  are equal; deployment times are measured against different signals.
- **Drift mechanism:** Argo CD `selfHeal` (watch), Sveltos `ContinuousWithDriftDetection`
  (drift-detection-manager watches the deployed resources), Flux `driftDetection.mode: enabled`
  (checked at each reconcile).
- **Test code:** Argo CD and Flux run `TestArgoCDMax` / `TestFluxMax`
  (`tests/e2e/gitops_max_test.go`, `scripts/gitops-max.sh`), Sveltos `TestSveltosMax`
  (`tests/e2e/sveltos_max_test.go`, `scripts/sveltos-max.sh`). The Sveltos test also waits until
  drift-detection has recorded the deployed state before it creates drift (see
  [sveltos-max.md](sveltos-max.md), finding 4).
- **Sveltos runs** used kubelet `maxPods` 110 in runs 1 and 2; all other runs 2,000 or more.

## Not measured

- More than one node; all limits are for one kind node in a 47 GiB VM.
- Flux beyond 15,000 clusters; drift correction with a shorter Flux interval.
- Other applications than podinfo, and other versions than Argo CD 3.6.4, Flux 2.10.2 and
  Sveltos 1.19.1.
