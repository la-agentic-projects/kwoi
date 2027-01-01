# Maximal GitOps tests: Argo CD, Flux and Sveltos compared

How many simulated clusters can each GitOps tool manage on one machine when it installs the same
Helm chart into every cluster and corrects drift? This page compares the results; the runs, setups
and findings per tool are in:

- [argocd-max.md](argocd-max.md): Argo CD 3.6.4, 1 controller, 3 shards, 3 shards + scale tuning
- [flux-max.md](flux-max.md): Flux 2.10.2, 1 helm-controller, 3 helm-controller shards
- [sveltos-max.md](sveltos-max.md): Sveltos 1.19.1 in centralized, local and pull mode; agent
  grouping, 1:1, with and without the optional `sveltos-agent`, 3 shards

**Series 2026-12-30.** All runs on this page were measured on 2026-12-30 with the same test
(`tests/e2e/gitops_max_test.go`); later series get their own date. Everything below was measured
unless it is marked *computed*. The older Sveltos grouping study (2026-12-24, different harness) is
in [sveltos-agent-grouping.md](sveltos-agent-grouping.md) and not part of this comparison.

![Max test: one GitOps tool installs podinfo into N simulated clusters](../diagrams/gitops-max-harness.png)

## Result

| Tool | Setup | Largest passing stage | Tool memory there | per cluster (*computed*) | Drift reverted (p50 / max, largest stage) | Limited by |
|---|---|---:|---:|---:|---|---|
| Flux | F1: 1 helm-controller | **15,000** (target, no limit reached) | 1.4 GiB | 0.1 MiB | 205 / 301 s | not reached (node 8.9 of 47 GiB) |
| Flux | F2: 3 helm-controller shards | **15,000** (no limit reached) | 1.9 GiB | 0.1 MiB | 162 / 288 s | not reached (node 9.7 of 47 GiB) |
| Sveltos | S1: centralized, agent grouping 100; drift-detection on, `sveltos-agent` off | 10,000 | 18.6 GiB | 1.9 MiB | 7.0 / 7.0 s | memory: drift-detection instances + management kube-apiserver |
| Sveltos | S2: as S1, 3 shards | 7,500 | 15.5 GiB | 2.1 MiB | 9.1 / 12.1 s | memory during deployment |
| Argo CD | A3: 3 shards + scale tuning | 4,000 | 31.4 GiB | 8.0 MiB | 1.0 / 7.1 s | application controller shards |
| Argo CD | A1 / A2: 1 controller or 3 shards, defaults | 3,000 | 27.3 / 26.4 GiB | 9.3 / 9.0 MiB | 1.0 / 1.0 s | application controller |
| Sveltos | S3: centralized, agent grouping 100; both agents on | 1,000 | 14.7 GiB | 15.0 MiB | 11.1 / 11.1 s | grouped `sveltos-agent`s |
| Sveltos | S4: centralized, both agents, one pod each per cluster | 500 | 18.2 GiB | 37.2 MiB | 6.1 / 6.1 s | 2 agent pods per cluster |

"Tool memory there" is the last *passing* stage; the runs stopped at the next one, when the whole
kind node crossed the guard: Sveltos S3 at 35.2 GiB (20 grouped `sveltos-agent`s for 2,000
registered clusters, about 1.7 GiB each) and S4 at 27.4 GiB plus 13.1 GiB outside Sveltos. That
part is ordinary cost per pod, measured at about 9 MiB per agent pod (containerd shim 5.2 MiB,
management kube-apiserver 2.0 MiB, containerd, kubelet); see
[sveltos-max.md](sveltos-max.md#where-the-nodes-memory-goes).

Sveltos in local mode (S5) and pull mode (S6) runs drift detection inside the managed clusters,
where simulated pods run no process, so criterion 3 cannot pass in KWOI. Without it, local mode
deployed 2,000 clusters (stopped at 3,000 by an OOMKilled `classifier-manager` at its 512Mi chart
limit) and pull mode 750 (stopped at 1,000 by the guard, one applier process per cluster); see [sveltos-max.md](sveltos-max.md).

- **Flux needs the least memory per cluster by far** and was the only tool to reach the
  15,000-cluster target on this machine. Sveltos comes second with 10,000, but only with agent
  grouping (license) and with its optional `sveltos-agent` off, i.e. without Classifier,
  HealthCheck and EventTrigger (drift correction stays on). With every Sveltos feature on it ends
  at 1,000 (grouped) or 500 (one agent pair per cluster). The two agents are explained in
  [sveltos-max.md](sveltos-max.md#two-agents-three-setups).
- **The tools trade memory for drift latency.** Argo CD watches every resource type in every
  cluster and reverts drift in about 1 s, which costs about 9 GiB per 1,000 clusters. Sveltos'
  drift-detection watches only the deployed resources and reverts in 3–13 s. Flux watches nothing
  between reconciles and finds drift at the next one (`interval: 5m`), so drift stays for
  2.5–5 minutes.
- **Sharding** made all three tools faster to deploy but did not raise the limit on one node: the
  shards together used as much memory as one controller (Argo CD) or more (Flux, Sveltos; Sveltos
  with 3 shards was stopped one stage earlier, at 10,000).
- **KWOI was not the limit in any run.** At the largest stage per tool it used 3.4 GiB / 0.21 cores
  (Flux, 15,000 clusters), 3.0 GiB / 0.11 cores (Sveltos, 10,000) and 4.8 GiB / 0.18 cores (Argo CD
  defaults, 3,000, with watches on every resource type).

## What is the same in all three tests

| Item | Value |
|---|---|
| Machine | MacBook, Apple M-series, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB |
| Management cluster | kind, one node (`kwoi-max`), KWOI inside (`deploy/kwoi.yaml`, no memory limit); controller limits removed for Argo CD and Flux; Sveltos controllers at chart limits, agent limits per run (see sveltos-max.md) |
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
- **Sveltos modes:** only centralized agent mode (S1–S4) can be checked for drift in KWOI; local
  and pull mode are listed separately above.

## Not measured

- Realistic clusters: every simulated cluster holds ~24 objects and nothing changes after the
  sync, so the limits above are for minimal clusters. How Argo CD's cost grows with objects, CRDs
  and change rate is measured in [argocd-load.md](argocd-load.md) (at 100 clusters; a cluster with
  large operator CRDs can cost several times as much). Flux and Sveltos under load: not measured.
- More than one node; all limits are for one kind node in a 47 GiB VM.
- Flux beyond 15,000 clusters; drift correction with a shorter Flux interval.
- Sveltos drift correction in local and pull mode (simulator limit: needs processes inside the
  managed clusters), and the agents' cost on real managed clusters.
- Other applications than podinfo, and other versions than Argo CD 3.6.4, Flux 2.10.2 and
  Sveltos 1.19.1.
