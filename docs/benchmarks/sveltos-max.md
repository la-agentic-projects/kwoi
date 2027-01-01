# Maximal Sveltos test: podinfo via Helm in every agent mode, with grouping and sharding

How many simulated clusters can Sveltos manage on one machine when it installs a Helm chart into
every cluster and corrects drift? Same harness, stages and pass criteria as for
[Argo CD](argocd-max.md) and [Flux](flux-max.md); the comparison of the three tools is in
[gitops-max.md](gitops-max.md). Sveltos runs in more modes than the other tools, so this page has
six runs: centralized agent mode (with agent grouping or 1:1, with or without the optional
`sveltos-agent`, sharded), the default local mode, and pull mode.

**Series 2026-12-30.** All runs below were measured on 2026-12-30 (result files are named in UTC);
later series get their own date. Everything below was measured unless it is marked *computed*. An
earlier study of agent grouping with a different harness (2026-12-24) is in
[sveltos-agent-grouping.md](sveltos-agent-grouping.md).

## Two agents, three setups

Sveltos has **two agents**, and the setups below differ in which of them run:

| Agent | Job | S1 / S2 (10,000 / 7,500) | S3 (1,000) | S4 (500) |
|---|---|---|---|---|
| `drift-detection-manager` | notices manual changes in a managed cluster, so that Sveltos reverts them | on, grouped | on, grouped | on, 1 per cluster |
| `sveltos-agent` | evaluates Classifier, HealthCheck and EventTrigger (not needed to deploy or revert drift) | **off** | on, grouped | on, 1 per cluster |

"Grouped" (agent grouping, an enterprise feature that needs a license) means one agent instance
serves 100 clusters instead of each cluster getting its own. So S1's 10,000 clusters are Sveltos
with drift correction (7 s) but **without** Classifier, HealthCheck and EventTrigger; with both
agents the limit was 1,000 clusters grouped and 500 without grouping.

![Two Sveltos agents, three setups in the max test](../diagrams/sveltos-agents.png)

Where the agents run (centralized, local, pull mode) is explained with a diagram in
[sveltos.md](../sveltos.md#agent-modes-at-a-glance).

## Result

| Run | Sveltos setup | Largest passing stage | Next stage | Limited by |
|---|---|---:|---|---|
| S1 | centralized, agent grouping 100; drift-detection on, `sveltos-agent` off | **10,000 clusters / 10,000 apps** | 12,500: stopped by the guard | memory: 102 drift-detection instances + management kube-apiserver |
| S2 | as S1, clusters spread over 3 shards | **7,500 / 7,500** | 10,000: stopped by the guard | memory during the faster deployment |
| S3 | centralized, agent grouping 100; both agents on | **1,000 / 1,000** | 2,000: stopped by the guard | grouped `sveltos-agent`s (1.3 GiB per 100 clusters) |
| S4 | centralized, no grouping: both agents, one pod each per cluster | **500 / 500** | 750: stopped by the guard | 2 pods per cluster, 37 MiB per cluster |
| S5 | **local (Sveltos' default)**, agents in the managed clusters; drift not checked | **2,000 / 2,000** | 3,000: `classifier-manager` OOMKilled at its 512Mi chart limit | classifier-manager limit |
| S6 | **pull mode**, one real `sveltos-applier` per cluster in the management cluster | none: drift not reverted (0/12) at 100 | – | simulator limit: drift-detection runs inside the simulated cluster |
| S6b | as S6, drift not checked | **750 / 750** | 1,000: stopped by the guard | one applier process per cluster, 33 MiB per cluster |

- **Comparable with Argo CD and Flux are S1–S4**: only they meet all four pass criteria,
  including drift correction. S1 is Sveltos' largest comparable setup: 10,000 clusters with drift
  reverted in 7 s. It needs agent grouping (license) and leaves out `sveltos-agent`, which only
  Classifier, HealthCheck and EventTrigger need.
- **With every Sveltos feature on** (S3, S4), `sveltos-agent` sets the limit: 1,000 clusters
  grouped, 500 in 1:1.
- **Local mode and pull mode cannot be measured completely in KWOI.** In both, Sveltos runs its
  agents (local) or drift-detection (pull) inside the managed cluster, where simulated pods run no
  process. Helm deployment works and was measured; drift correction cannot work, which S6
  confirmed. The management-side cost is real; the agents' cost on real managed clusters is not
  part of these numbers.
- **Not a KWOI limit.** KWOI used 3.0 GiB and 0.11 cores at 10,000 clusters (S1, 250,067 objects,
  20,000 watches).

## Setup

| Item | Value |
|---|---|
| Machine | MacBook, Apple M-series, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB |
| Management cluster | kind, one node (`kwoi-max`), `maxPods` 2,000 (S4, S6: 2,500), pod range /20 |
| KWOI | in the kind cluster (`deploy/kwoi.yaml`, image built from the working tree at commit 5598405, no simulator changes), no memory limit |
| Sveltos | chart 1.19.0 (images v1.19.1), `scripts/sveltos-max.sh setup`, license granting AgentGrouping and pull mode beyond 2 clusters (`SVELTOS_LICENSE_FILE`, never committed); shard-controller installed in every run |
| Agent mode | S1–S4 centralized (`agent.managementCluster=true`); S5 local (chart default); S6 pull mode (`sveltosctl register cluster --pullmode` v1.19.0, applier in namespace `kwoi-pull` with `--kubeconfig` to the simulated cluster, requests lowered to `cpu: 5m, memory: 16Mi`) |
| Grouping | S1–S3: `agent-clusters-per-instance`, `sveltos-agent-clusters-per-instance`, `drift-detection-clusters-per-instance` = 100; S4–S6: none |
| Agent limits | grouped agents 4Gi, drift-detection 2Gi; S4: 512Mi each with requests `cpu: 5m, memory: 16Mi` (otherwise the chart's 100m CPU request fits only about 90 clusters on 18 cores); controllers at the chart's limits (`classifier-manager` 512Mi) |
| Sharding | S2: clusters round-robin over the default controllers, `shard-1` and `shard-2` (shard-controller starts addon-controller, classifier-manager, sc-manager, event-manager and hc-manager per shard); all other runs: no shard key |
| Application | one ClusterProfile `podinfo-gm`, `syncMode: ContinuousWithDriftDetection`, Helm chart `podinfo/podinfo` 7.1.0 from https://stefanprodan.github.io/podinfo, `replicaCount: 2`, release `podinfo`, namespace `podinfo`, cluster selector `kwoi.dev/gitops-max=true` |

## Method

![Max test: one GitOps tool installs podinfo into N simulated clusters](../diagrams/gitops-max-harness.png)

`scripts/gitops-max.sh sveltos stage N...` runs `TestSveltosGitOpsMax`
(`tests/e2e/gitops_max_test.go`) once per stage, the same test as `TestArgoCDMax` and
`TestFluxMax` with a Sveltos backend. Stages grow the fleet cumulatively: a stage creates the
missing clusters `sgm-*` in KWOI, registers them in namespace `sveltos-gm` (kubeconfig Secret and
SveltosCluster; in pull mode through `scripts/sveltos-pull-register.sh`) and times only the new
clusters. A stage passes when:

1. Every ClusterSummary of the profile has all features `Provisioned`. Timeout: 20 min + 15 min
   per 1,000 clusters.
2. The podinfo Deployment has `spec.replicas` 2 and `availableReplicas` 2 in every simulated
   cluster (read from KWOI).
3. Drift: podinfo is scaled to 0 in 12 clusters spread over the fleet (and so over groups and
   shards). Each must be back at 2 within 10 minutes. Before that, the test waits until
   drift-detection has recorded the deployed state (ResourceSummary hashes) for the sample, then
   30 s (see [finding 4 of the grouping study](sveltos-agent-grouping.md#findings)). S5 and S6b
   skip this criterion (`GM_DRIFT=0`).
4. No Sveltos pod (namespaces `projectsveltos` and `kwoi-pull`) was OOMKilled.

The machine guard stops a stage while it waits for deployment when the kind node uses more than
40,000 MiB or the host's swap grows by more than 2 GiB. Memory is the container working set from
the kubelet; "node" is the kind node's working set and includes the management kube-apiserver and
etcd. "Deployed" is the time from the start of the stage until all ClusterSummaries were
`Provisioned`. S1 and S2 used stages 100, 1,000, 2,000, … like Flux; S3–S6 started with 100, 250,
500, 750 because their limits were expected lower.

## Runs

### S1: centralized, agent grouping 100, without `sveltos-agent`

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|---:|
| 100 | 30 s | 100/100 | 12/12 (3.0 / 3.0 s) | 8 | 407 / 0.01 | 124 / 0.00 | 1,490 |
| 1,000 | 295 s | 1,000/1,000 | 12/12 (13.1 / 13.1 s) | 17 | 2,373 / 0.14 | 497 / 0.04 | 4,588 |
| 2,000 | 389 s | 2,000/2,000 | 12/12 (10.1 / 10.1 s) | 27 | 4,338 / 0.25 | 777 / 0.05 | 7,599 |
| 3,000 | 468 s | 3,000/3,000 | 12/12 (12.1 / 12.1 s) | 37 | 6,036 / 0.25 | 1,094 / 0.08 | 10,368 |
| 5,000 | 838 s | 5,000/5,000 | 12/12 (9.1 / 10.1 s) | 57 | 9,923 / 0.39 | 1,622 / 0.09 | 16,319 |
| 7,500 | 1,152 s | 7,500/7,500 | 12/12 (7.1 / 7.1 s) | 82 | 14,426 / 0.50 | 2,299 / 0.12 | 24,020 |
| 10,000 | 1,364 s | 10,000/10,000 | 12/12 (7.0 / 7.0 s) | 107 | 19,053 / 0.48 | 2,955 / 0.11 | 32,436 |
| 12,500 ✗ | stopped (12,224/12,500) | 12,279/12,500 | – | 130 | 23,193 / 2.59 | 3,525 / 0.28 | 40,058 |

At 10,000, addon-controller used 952 MiB, classifier-manager 355 MiB and each of the 100
drift-detection instances about 200 MiB. The 12,500 stage was stopped by the guard while Sveltos
was still deploying to the new clusters. The grouping study reached the same limit (10,000, stopped
at 12,500), with the management kube-apiserver at 10.1 GiB there.

### S2: as S1, 3 shards

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|---:|
| 100 | 30 s | 100/100 | 12/12 (10.1 / 10.1 s) | 16 | 714 / 0.03 | 207 / 0.02 | 2,014 |
| 1,000 | 159 s | 1,000/1,000 | 12/12 (9.1 / 10.1 s) | 25 | 2,810 / 0.10 | 547 / 0.04 | 5,170 |
| 2,000 | 268 s | 2,000/2,000 | 12/12 (8.1 / 11.1 s) | 34 | 4,899 / 0.21 | 807 / 0.06 | 8,380 |
| 3,000 | 269 s | 3,000/3,000 | 12/12 (7.1 / 10.1 s) | 43 | 7,011 / 0.28 | 1,122 / 0.08 | 11,588 |
| 5,000 | 497 s | 5,000/5,000 | 12/12 (9.1 / 12.1 s) | 64 | 11,006 / 0.31 | 1,727 / 0.10 | 18,393 |
| 7,500 | 666 s | 7,500/7,500 | 12/12 (9.1 / 12.1 s) | 88 | 15,870 / 0.44 | 2,383 / 0.10 | 26,489 |
| 10,000 ✗ | stopped (8,572/10,000) | 9,817/10,000 | – | 112 | 20,144 / 3.84 | 2,872 / 0.45 | 40,176 |

Sharding deployed faster (7,500 clusters in 666 s instead of 1,152 s) and used about 10 % more
memory at the same fleet size (the three addon-controllers used 516, 459 and 443 MiB at 7,500). At
10,000 the node reached the guard while deploying, at 3.8 cores; S1 ended the same stage at
32.4 GiB.

### S3: centralized, agent grouping 100, with `sveltos-agent`

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|---:|
| 100 | 30 s | 100/100 | 12/12 (3.0 / 3.0 s) | 12 | 1,279 / 0.04 | 144 / 0.00 | 2,642 |
| 250 | 61 s | 250/250 | 12/12 (8.1 / 8.1 s) | 16 | 3,340 / 0.10 | 232 / 0.02 | 5,196 |
| 500 | 91 s | 500/500 | 12/12 (7.1 / 7.1 s) | 20 | 7,075 / 0.17 | 345 / 0.02 | 9,667 |
| 750 | 122 s | 750/750 | 12/12 (6.1 / 6.1 s) | 26 | 11,086 / 0.27 | 463 / 0.04 | 14,506 |
| 1,000 | 137 s | 1,000/1,000 | 12/12 (11.1 / 11.1 s) | 30 | 15,009 / 0.35 | 489 / 0.04 | 18,730 |
| 2,000 ✗ | stopped (1,232/2,000) | 1,232/2,000 | – | 43 | 35,212 / 7.60 | 624 / 0.11 | 41,332 |

At 1,000 each grouped `sveltos-agent` (100 clusters) used about 1.3 GiB; at 2,000 about 1.7 GiB,
so an agent grows with the fleet, not only with its group (as in the grouping study, finding 3).

### S4: centralized, 1:1

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|---:|
| 100 | 31 s | 100/100 | 12/12 (12.1 / 13.1 s) | 210 | 3,694 / 0.13 | 203 / 0.02 | 6,621 |
| 250 | 61 s | 250/250 | 12/12 (11.1 / 12.1 s) | 510 | 9,027 / 0.19 | 263 / 0.03 | 14,704 |
| 500 | 96 s | 500/500 | 12/12 (6.1 / 6.1 s) | 1,010 | 18,615 / 0.34 | 393 / 0.03 | 28,640 |
| 750 ✗ | stopped (739/750) | 750/750 | – | 1,451 | 27,423 / 1.90 | 528 / 0.08 | 41,066 |

Two pods per cluster; the limit is memory alone. The grouping study's 1:1 run passed 750 with the
node at 42.4 GiB; this series stops at 40 GiB, so it ends one stage earlier.

### S5: local mode (Sveltos' default), drift not checked

| Clusters | Deployed | podinfo | Drift reverted | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|---:|
| 100 | 30 s | 100/100 | not checked | 10 | 397 / 0.45 | 259 / 0.29 | 1,578 |
| 250 | 61 s | 250/250 | not checked | 10 | 562 / 0.04 | 374 / 0.00 | 1,953 |
| 500 | 91 s | 500/500 | not checked | 10 | 823 / 0.49 | 460 / 0.10 | 2,433 |
| 750 | 122 s | 750/750 | not checked | 10 | 1,117 / 0.05 | 539 / 0.02 | 2,904 |
| 1,000 | 137 s | 1,000/1,000 | not checked | 10 | 1,253 / 0.47 | 632 / 0.01 | 3,202 |
| 2,000 | 388 s | 2,000/2,000 | not checked | 10 | 1,874 / 0.57 | 999 / 0.04 | 4,526 |
| 3,000 ✗ | 467 s | 3,000/3,000 | not checked | 10 (classifier-manager OOMKilled) | 1,964 / 1.13 | 1,203 / 0.02 | 5,069 |

Sveltos deploys `sveltos-agent` and drift-detection-manager into every managed cluster; in KWOI
those pods are simulated and run no process, so the management cluster carries only the
controllers. All 3,000 clusters were deployed, but `classifier-manager`, which deploys the agents
into the managed clusters, was OOMKilled once at its 512Mi chart limit (it used 508 MiB at the
end), so the stage fails criterion 4. A higher limit was not tried.

### S6: pull mode

| Clusters | Deployed | podinfo | Drift reverted (p50 / max) | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|---:|
| 100 ✗ | 41 s | 100/100 | 0/12 | 107 | not complete (see below) | 103 / 0.04 | 4,367 |

Every cluster got its own `sveltos-applier` in the management cluster and podinfo was deployed,
but no drift was reverted: in pull mode the applier installs drift-detection-manager into the
managed cluster, where it runs no process. This is a simulator limit, as in local mode. This
stage's Sveltos memory (199 MiB) misses the appliers in `kwoi-pull`; the harness counted them for
pod state but not for memory, which was fixed before S6b.

### S6b: pull mode, drift not checked

| Clusters | Deployed | podinfo | Drift reverted | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---|---:|---:|---:|---:|
| 100 | 41 s | 100/100 | not checked | 107 | 2,525 / 2.82 | 163 / 0.18 | 4,604 |
| 250 | 63 s | 250/250 | not checked | 257 | 6,442 / 3.73 | 251 / 0.05 | 10,218 |
| 500 | 146 s | 500/500 | not checked | 507 | 14,933 / 4.04 | 398 / 0.11 | 21,197 |
| 750 | 379 s | 750/750 | not checked | 757 | 24,450 / 4.60 | 516 / 0.17 | 32,142 |
| 1,000 ✗ | stopped (821/1,000) | 838/1,000 | not checked | 1,007 | 31,642 / 7.85 | 567 / 0.33 | 42,531 |

One `sveltos-applier` per cluster in `kwoi-pull` (32 MiB on average at 750, the largest 54 MiB), plus the Sveltos
controllers. The appliers use CPU continuously (2.8 cores at 100 clusters, 4.6 at 750). Applier
containers restarted 14 times at 750 and 130 times at 1,000, without OOMKills; at 1,000, 220
appliers were not ready when the guard stopped the stage. The cause of the restarts was not
investigated (the appliers request only 5m CPU each).

## Where the node's memory goes

**Measured 2027-01-01** (S4 rerun at 250 clusters, same setup and machine; the stage passed:
250/250 deployed, drift 12/12, node 14,673 MiB, as in the 2026-12-30 series at 14,704 MiB).

The stage tables show Sveltos' own memory; the runs stop when the whole **node** crosses the
guard. The *delta* is node working set minus Sveltos minus KWOI. It grows with two drivers
(all max runs, *computed* from the result files):

| Run | smallest stage | largest stage | delta grows with |
|---|---|---|---|
| Flux, 7 pods | 0.9 GiB (100 clusters) | 3.9 GiB (15,000) | ≈ 0.2 GiB per 1,000 clusters |
| Argo CD, 9 pods | 1.0 GiB (100) | 2.8 GiB (5,000) | ≈ 0.4 GiB per 1,000 clusters |
| S1, grouped, 107 pods | 0.9 GiB (100) | 13.0 GiB (12,500) | ≈ 1 GiB per 1,000 clusters |
| S4, 1:1 | 2.7 GiB (210 pods) | 12.8 GiB (1,451 pods) | ≈ 9 MiB per pod |
| S6b, one applier per cluster | 1.9 GiB (107 pods) | 10.1 GiB (1,007 pods) | ≈ 9 MiB per pod |
| S5, local mode, 10 pods | 0.9 GiB (100) | 1.9 GiB (3,000) | ≈ 0.3 GiB per 1,000 clusters |

- **Grouped runs (S1, S2):** the management kube-apiserver grows with the Sveltos objects per
  managed cluster and the watches on them; the grouping study measured kube-apiserver 10.1 GiB
  and etcd 1.4 GiB at 12,500 clusters, 11.5 of the 13.0 GiB delta.
- **One pod per cluster (S4, S6b):** the delta grows with the number of pods. Its breakdown
  was measured:

S4 at 0 and 250 clusters (10 → 510 Sveltos pods), working set per program as PSS (shared
pages split between processes) from `/proc/<pid>/smaps_rollup` on the kind node. The process
total matches the node cgroup's memory exactly (anonymous 14,284 vs. 14,288 MiB); OrbStack
accounts no kernel memory to the node, so nothing is hidden outside the processes.

| | 0 clusters | 250 clusters | growth | per new pod (*computed*) |
|---|---:|---:|---:|---:|
| **node working set** | 1,183 MiB | 14,542 MiB | +13,359 MiB | |
| Sveltos containers | 261 | 8,939 | +8,678 | 17.4 MiB |
| KWOI | 23 | 202 | +179 | |
| **delta** | **899** | **5,401** | **+4,502** | **9.0 MiB** |
| thereof `containerd-shim-runc-v2` (20 → 520 processes, one per pod) | 114 | 2,701 | +2,587 | 5.2 MiB |
| kube-apiserver (management cluster) | 454 | 1,440 | +985 | 2.0 MiB |
| containerd | 81 | 457 | +375 | 0.8 MiB |
| kubelet | 77 | 362 | +285 | 0.6 MiB |
| kube-controller-manager, scheduler, etcd, kindnet, systemd, pause | | | +129 | 0.3 MiB |
| active page cache | 114 | 224 | +110 | 0.2 MiB |

So one agent pod costs about 17 MiB in its container and 9 MiB outside it. The largest share
is the pod's containerd shim (a Go process per pod, 5.2 MiB), then the management
kube-apiserver (pod objects, the agents' watches and the Sveltos objects per cluster, not
separated further), containerd and the kubelet. The pause containers together use 23 MiB.
This is ordinary Kubernetes cost per pod, paid in the management cluster because centralized
mode runs the agents there; in local mode it is paid on the managed clusters instead.

Raw data: `results/20270101T184719Z-sveltos-max-250.json` (stage),
`results/20270101T184000Z-sveltos-s4-node-breakdown-0.json` and
`…T185500Z-sveltos-s4-node-breakdown-250.json` (breakdown, `scripts/node-memory-breakdown.py`).

## Findings

1. **Cost per managed cluster** at the largest passing stage (*computed*: Sveltos memory /
   clusters, management side only):

   | Run | Setup | per cluster |
   |---|---|---:|
   | S5 | local mode (agents on the managed clusters) | 0.9 MiB |
   | S1 | grouping 100, without `sveltos-agent` | 1.9 MiB |
   | S2 | as S1, 3 shards | 2.1 MiB |
   | S3 | grouping 100, with `sveltos-agent` | 15.0 MiB |
   | S6b | pull mode (one applier per cluster) | 32.6 MiB |
   | S4 | 1:1 | 37.2 MiB |

   The management kube-apiserver and etcd come on top (part of "node"; 11.5 GiB at 12,500 clusters
   in the grouping study), and with one pod per cluster about 9 MiB per pod outside the Sveltos
   containers ([where the node's memory goes](#where-the-nodes-memory-goes)).
2. **What sets the limit is where the per-cluster processes run.** Every setup that keeps one
   process per cluster in the management cluster ends at 500 (1:1 agents) or 750 (pull-mode
   appliers) clusters on this machine. Grouping removes the per-pod overhead; leaving
   out `sveltos-agent` removes most of the rest.
3. **Drift correction in 3–13 s** in every centralized run and stage, independent of fleet size
   and sharding. Sveltos watches only the deployed resources.
4. **Sharding** made deployment faster but did not raise the limit on one node (S2 compared
   with S1), the same as for Argo CD and Flux.
5. **KWOI is not the limit.** At most 3.5 GiB (S1 at 12,500 clusters); 2 watches per cluster
   without `sveltos-agent`, 3 with it.

## Not measured

- Drift correction, Classifier, HealthCheck and EventTrigger in local mode and pull mode: they
  need processes inside the managed cluster (simulator limit, see [docs/sveltos.md](../sveltos.md)).
- The agents' cost on the managed clusters in local and pull mode.
- Local mode with a higher `classifier-manager` limit; it may go beyond 2,000.
- Agent grouping in pull mode or local mode; grouping sizes other than 100 (see the grouping
  study for 500).
- More than one node; all limits are for one kind node in a 47 GiB VM.
- Sveltos versions other than 1.19.1, and other applications than podinfo.

## Reproduction

```bash
export SVELTOS_LICENSE_FILE=/path/to/sveltos-license.yaml   # never committed
s() { scripts/gitops-max.sh sveltos "$@"; }
# S1 / S2: centralized, grouping 100, sveltos-agent off (drift-detection on); 1 or 3 shards
GM_SHARDS=1 s setup && GM_SHARDS=1 s stage 100 1000 2000 3000 5000 7500 10000 12500 15000; scripts/gitops-max.sh down
GM_SHARDS=3 s setup && GM_SHARDS=3 s stage 100 1000 2000 3000 5000 7500 10000 12500 15000; scripts/gitops-max.sh down
ST="100 250 500 750 1000 2000 3000 5000 7500 10000 12500 15000"
# S3: grouping 100, with sveltos-agent
(export GM_VARIANT=S3 SVM_AGENT=1; s setup && s stage $ST); scripts/gitops-max.sh down
# S4: 1:1
(export GM_VARIANT=S4 SVM_GROUP_SIZE=0 SVM_AGENT=1 SVM_AGENT_MEMORY=512Mi SVM_DRIFT_MEMORY=512Mi \
   SVM_REQUESTS="cpu: 5m, memory: 16Mi" SVM_MAX_PODS=2500; s setup && s stage $ST); scripts/gitops-max.sh down
# Node memory breakdown (2027-01-01): S4 setup, then before and after "s stage 250":
scripts/node-memory-breakdown.py kind-kwoi-max kwoi-max-control-plane "S4 250" > breakdown.json
# S5: local mode, drift not checked
(export GM_VARIANT=S5 SVM_AGENT_MODE=local SVM_GROUP_SIZE=0 SVM_AGENT=1 GM_DRIFT=0; s setup && s stage $ST); scripts/gitops-max.sh down
# S6 / S6b: pull mode, with and without the drift check
(export GM_VARIANT=S6 SVM_PULL=1 SVM_GROUP_SIZE=0 SVM_AGENT=0 SVM_MAX_PODS=2500; s setup && s stage $ST); scripts/gitops-max.sh down
(export GM_VARIANT=S6b GM_DRIFT=0 SVM_PULL=1 SVM_GROUP_SIZE=0 SVM_AGENT=0 SVM_MAX_PODS=2500; s setup && s stage $ST); scripts/gitops-max.sh down
```

All runs use `GM_SHARDS=1` unless noted. A stage stops the series at the first failure. Logs go to
`.e2e-max/logs/sveltos-stage-N.log`, which is not committed. Environment knobs as for Argo CD and
Flux (`GM_TIMEOUT_MIN`, `GM_DRIFT_SAMPLE`, `GM_DRIFT_TIMEOUT_MIN`) plus the `SVM_*` variables of
`scripts/sveltos-max.sh` and `PULL_PARALLEL` (16) of `scripts/sveltos-pull-register.sh`.

Raw results (`results/*-sveltos-max-<clusters>.json`, one per stage; `variant` tells S3–S6b apart,
S1 and S2 predate the field and differ in `shards`):

| Run | Files |
|---|---|
| S1 | `20261230T041008Z-…-100`, `…T041113Z-…-1000`, `…T041652Z-…-2000`, `…T042403Z-…-3000`, `…T043237Z-…-5000`, `…T044718Z-…-7500`, `…T050710Z-…-10000`, `…T053036Z-…-12500` |
| S2 | `20261230T055211Z-…-100`, `…T055323Z-…-1000`, `…T055644Z-…-2000`, `…T060154Z-…-3000`, `…T060704Z-…-5000`, `…T061607Z-…-7500`, `…T062759Z-…-10000` |
| S3 | `20261230T064648Z-…-100`, `…T064752Z-…-250`, `…T064933Z-…-500`, `…T065143Z-…-750`, `…T065423Z-…-1000`, `…T065725Z-…-2000` |
| S4 | `20261230T070207Z-…-100`, `…T070342Z-…-250`, `…T070542Z-…-500`, `…T070825Z-…-750` |
| S5 | `20261230T071215Z-…-100`, `…T071247Z-…-250`, `…T071349Z-…-500`, `…T071521Z-…-750`, `…T071725Z-…-1000`, `…T071943Z-…-2000`, `…T072613Z-…-3000` |
| S6 | `20261230T075020Z-…-100` |
| S6b | `20261230T080459Z-…-100`, `…T080541Z-…-250`, `…T080647Z-…-500`, `…T080917Z-…-750`, `…T081542Z-…-1000` |

A first S6 attempt failed before any measurement because `sveltosctl register` read its token
Secret before the token controller had filled it (16 registrations in parallel);
`scripts/sveltos-pull-register.sh` now retries. That attempt's result file was discarded.
