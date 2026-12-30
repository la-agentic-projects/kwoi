# Sveltos agent-grouping study: 1:1 compared with grouped agents, with and without `sveltos-agent`

How far does agent grouping (Sveltos Enterprise) push Sveltos on one machine, compared with one
agent per cluster? Measured on 2026-12-24 with the older harness (`TestSveltosMax`,
`scripts/sveltos-max.sh stage`) and different stages and limits per run, so the runs are compared
with each other but not with Argo CD and Flux. The comparable Sveltos runs (same harness, stages
and pass criteria as Argo CD and Flux, all modes) are in [sveltos-max.md](sveltos-max.md) (series
2026-12-30); the tool comparison is in [gitops-max.md](gitops-max.md). Everything below was
measured unless it is marked *computed*.

## Result

| Run | Sveltos setup | Largest passing stage | Next stage | Limited by |
|---|---|---:|---|---|
| 3 | **1:1** (one `sveltos-agent` and one `drift-detection-manager` per cluster) | **750 clusters / 750 apps** | 1,000: stopped (memory) | 2 pods per cluster, 38.5 MiB per cluster |
| 1 | **Agent grouping, 100 clusters per instance**, with `sveltos-agent` | **2,000 / 2,000** | 3,000: agents OOMKilled, no progress for 18 min | grouped `sveltos-agent`s, 18.8 MiB per cluster |
| 4 | Agent grouping, 500 clusters per instance, with `sveltos-agent` | **1,000 / 1,000** | 2,000: stopped (memory) | grouped `sveltos-agent`s, 16 MiB per cluster |
| 2 / 2b | Agent grouping, 100 clusters per instance, **without `sveltos-agent`** | **10,000 / 10,000** | 12,500: stopped (memory) | management kube-apiserver (10 GiB) + 102 drift-detection instances (2.2 MiB per cluster) |

- **Agent grouping compared with 1:1: 2.7× as many clusters and apps** (2,000 instead of 750) with the
  same features. Without `sveltos-agent`, which only Classifier, HealthCheck and EventTrigger need,
  13× as many (10,000).
- **Larger groups do not help.** A grouped `sveltos-agent` needs about 14–15 MiB for each cluster it
  serves, whether the group has 100 or 500 members (instance memory at a 1,000-cluster fleet:
  1.4 GiB for 100 members, 7.3 GiB for 500). Grouping saves the per-pod overhead of 1:1, not the
  per-cluster cost.
- **Not a KWOI limit.** At 10,000 clusters with 10,000 podinfo releases (250,012 objects) KWOI used
  3.1 GiB and 0.10 cores. Its API had 2 open watches per cluster without `sveltos-agent` and
  3 with it, in every stage.
- **Every stage that passed passed fully.** Sveltos reported all ClusterSummaries `Provisioned`;
  the podinfo Deployment had 2 of 2 replicas available in every simulated cluster (checked in KWOI,
  not taken from Sveltos); drift in 12 sampled clusters was reverted within 6–15 s.

The last passing stage of every run ended with the kind node at 42–44 GiB of 47 GiB, so the runs
are compared at the same memory level.

## Setup

| Item | Value |
|---|---|
| Machine | MacBook, Apple M-series, 64 GiB RAM; OrbStack VM with 18 CPUs and 47 GiB; desktop apps running |
| Management cluster | kind v0.33.0, one node (`kwoi-max`) |
| KWOI | in the kind cluster (`deploy/kwoi.yaml`, image built from commit 253c3e0, v0.5.0 plus docs), 16 workers, no memory limit |
| Sveltos | chart 1.19.0 (images v1.19.1), centralized agent mode (`agent.managementCluster=true`), license granting AgentGrouping |
| Grouping | `agent-clusters-per-instance`, `sveltos-agent-clusters-per-instance`, `drift-detection-clusters-per-instance` = group size |
| Sharding | clusters round-robin: one third without shard key (default controllers), one third `shard-1`, one third `shard-2` (shard-controller starts addon-controller, classifier-manager, sc-manager, event-manager and hc-manager per shard) |
| Application | one ClusterProfile, `syncMode: ContinuousWithDriftDetection`, Helm chart `podinfo/podinfo` 7.1.0 from https://stefanprodan.github.io/podinfo, `replicaCount: 2` |
| Agent limits | chart: 512Mi per agent pod. Grouped runs: agent pods 4Gi (run 4: 12Gi), drift-detection 2Gi (run 4: 4Gi), set through Sveltos' agent patch ConfigMaps (`sveltos-agent-config`, `drift-detection-config`). 1:1: chart limits (512Mi) with requests lowered to `cpu: 5m, memory: 16Mi` (see below) |
| Pod limit | runs 1 and 2: kubelet default 110 pods; runs 2b, 3 and 4: `maxPods` 2,000 (run 3: 2,500), pod range /20 |

## Method

`scripts/sveltos-max.sh stage N...` runs `TestSveltosMax` (`tests/e2e/sveltos_max_test.go`) once
per stage. Stages grow the fleet cumulatively: a stage creates the missing clusters `svm-*` in
KWOI, registers them with Sveltos (kubeconfig Secret and SveltosCluster in namespace `sveltos-max`),
and times only the new clusters. A stage passes when all of the following hold:

1. Every ClusterSummary of the profile has all features `Provisioned`. Timeout: 20 min + 15 min
   per 1,000 clusters.
2. The podinfo Deployment exists with `spec.replicas` 2 and `availableReplicas` 2 in every
   simulated cluster. The test reads this from KWOI.
3. Drift: in 12 clusters spread over the fleet, and so over groups and shards, podinfo is scaled to
   0. Each must be back at 2 within 10 minutes.
4. No Sveltos pod was OOMKilled.

The test first waits until drift detection has recorded the deployed state (a ResourceSummary with
hashes) for all sampled clusters, then 30 s more. The first run showed why this matters (finding 4).

**Machine guard.** Runs 2 to 4 stop a stage while it waits for provisioning when the kind node
uses more than 40,000 MiB or the host's swap grows by more than 2 GiB (`SVM_MAX_NODE_MIB`,
`SVM_MAX_SWAP_GROWTH_MIB`). A separate watcher logged host load and swap every minute. Run 1 had
no guard: its 3,000 stage was stopped by hand after 19 minutes, when the VM took 10 CPU cores and
macOS used swap. Host swap did not grow during runs 2 to 4; the host's 1-minute load peaked at 10.9–12.1 (18 cores).

Memory is the container working set from the kubelet (`/stats/summary`); "node" is the kind
node's working set.

## Runs

"Ready" and "Provisioned" are seconds from the start of the stage until all clusters were ready or
provisioned. Only the new clusters of a stage are waiting.

### Run 1: agent grouping (100), with `sveltos-agent`

| Clusters (new) | Ready | Provisioned | podinfo | Drift reverted (p50 / max) | Agent / drift instances | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---:|---|---:|---:|---:|---:|
| 100 (100) | 15 s | 30 s | 100/100 | 12/12 (7.1 / 7.1 s) | 2 / 3 | 1,930 / 0.05 | 152 / 0.00 | 3,505 |
| 500 (400) | 17 s | 78 s | 500/500 | 12/12 (10.1 / 10.1 s) | 6 / 6 | 7,440 / 0.18 | 365 / 0.02 | 10,348 |
| 1,000 (500) | 18 s | 125 s | 1,000/1,000 | 12/12 (12.1 / 12.1 s) | 11 / 12 | 16,576 / 0.25 | 571 / 0.03 | 21,185 |
| 2,000 (1,000) | 39 s | 714 s | 2,000/2,000 | 12/12 (13.2 / 13.2 s) | 21 / 21 | 37,661 / 2.05 | 873 / 0.16 | 43,563 |
| 3,000 (1,000) | – | not reached | – | – | 29 / 21 | 37,373 / 8.77 (snapshot) | 765 / 0.13 | 45,708 |

At 3,000 all clusters were registered and ready, but Sveltos created no ClusterSummary for the
1,000 new clusters in 18 minutes. Three `sveltos-agent` instances were OOMKilled at their 4Gi
limit. The snapshot shows 29 agent instances with 32,266 MiB and 8.3 cores. The stage was stopped
by hand, so it has no result file. The 2,000 stage ended at 43.5 GiB; with the guard of the later
runs it would have been stopped as well.

### Run 2: agent grouping (100), without `sveltos-agent` (kubelet default of 110 pods)

| Clusters (new) | Ready | Provisioned | podinfo | Drift reverted (p50 / max) | Drift instances | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---:|---|---:|---:|---:|---:|
| 100 (100) | 15 s | 30 s | 100/100 | 12/12 (11.1 / 12.1 s) | 3 | 733 / 0.05 | 245 / 0.02 | 2,059 |
| 1,000 (900) | 37 s | 159 s | 1,000/1,000 | 12/12 (12.1 / 12.1 s) | 12 | 2,874 / 0.09 | 513 / 0.03 | 5,290 |
| 2,000 (1,000) | 39 s | 253 s | 2,000/2,000 | 12/12 (11.1 / 15.1 s) | 21 | 5,047 / 0.18 | 823 / 0.05 | 8,614 |
| 3,000 (1,000) | 39 s | 271 s | 3,000/3,000 | 12/12 (7.0 / 13.0 s) | 30 | 7,245 / 0.25 | 1,134 / 0.04 | 12,086 |
| 5,000 (2,000) | 81 s | 488 s | 5,000/5,000 | 12/12 (10.1 / 13.1 s) | 51 | 11,343 / 0.28 | 1,811 / 0.06 | 19,010 |
| 7,500 (2,500) | 87 s | 678 s | 7,500/7,500 | 12/12 (7.0 / 11.1 s) | 75 | 16,402 / 0.33 | 2,551 / 0.08 | 27,803 |
| 10,000 (2,500) | 89 s | 811 s | 10,000/10,000 | **9/12** (6.0 / 10.1 s) | 102 (15 Pending) | 18,596 / 0.33 | 2,704 / 0.09 | 33,205 |

At 10,000, 15 drift-detection instances stayed `Pending` ("Too many pods": 102 instances plus
controllers exceed the kubelet's 110 pods). The three clusters that were not reverted belong to
those groups. Memory was not the limit (33 of 47 GiB).

### Run 2b: same as run 2, with `maxPods` 2,000

| Clusters (new) | Ready | Provisioned | podinfo | Drift reverted (p50 / max) | Drift instances | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---:|---|---:|---:|---:|---:|
| 10,000 (10,000) | 346 s | 1,832 s | 10,000/10,000 | 12/12 (9.0 / 11.1 s) | 102 | 21,590 / 0.47 | 3,087 / 0.10 | 37,035 |
| 12,500 (2,500) | 91 s | stopped after 12 min | 10,264/12,500 | – | 105 | 21,711 / 3.46 | 3,165 / 0.34 | 43,087 |

All 10,000 clusters were registered at once, which is why provisioning took longer than in the
cumulative run 2. At 12,500 Sveltos started on the new clusters only after 11 minutes; then the node
grew from 36 to 43 GiB in 30 s and the guard stopped the stage. Node memory by namespace at that
point: projectsveltos 22.0 GiB, **kube-system 12.1 GiB (kube-apiserver 10.1 GiB, etcd 1.4 GiB)**,
kwoi-system 3.3 GiB. The management cluster's own API server, which stores the SveltosClusters,
Secrets, ClusterSummaries and ResourceSummaries of 12,500 clusters, was the second-largest consumer.

### Run 3: 1:1, no grouping, with `sveltos-agent`

| Clusters (new) | Ready | Provisioned | podinfo | Drift reverted (p50 / max) | Sveltos pods | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---:|---|---:|---:|---:|---:|
| 100 (100) | 15 s | 30 s | 100/100 | 12/12 (8.1 / 12.1 s) | 220 | 4,078 / 0.18 | 205 / 0.03 | 7,123 |
| 250 (150) | 16 s | 46 s | 250/250 | 12/12 (8.1 / 12.1 s) | 520 | 9,495 / 0.20 | 265 / 0.02 | 15,242 |
| 500 (250) | 16 s | 64 s | 500/500 | 12/12 (10.1 / 15.1 s) | 1,020 | 19,267 / 0.31 | 412 / 0.03 | 29,738 |
| 750 (250) | 18 s | 90 s | 750/750 | 12/12 (10.1 / 14.1 s) | 1,520 | 28,887 / 0.86 | 512 / 0.05 | 42,400 |
| 1,000 (250) | – | stopped at once | 750/1,000 | – | 1,572 | 29,040 / 4.09 | 529 / 0.07 | 42,801 |

Sveltos needs 38.5 MiB per cluster (28,887 MiB / 750) in 1:1. Provisioning is fast at every stage
(30–90 s). The limit is memory alone.

### Run 4: agent grouping (500), with `sveltos-agent`

| Clusters (new) | Ready | Provisioned | podinfo | Drift reverted (p50 / max) | Agent / drift instances | Sveltos MiB / cores | KWOI MiB / cores | Node MiB |
|---|---:|---:|---:|---|---:|---:|---:|---:|
| 1,000 (1,000) | 39 s | 175 s | 1,000/1,000 | 12/12 (10.1 / 10.1 s) | 3 / 3 | 16,007 / 0.22 | 591 / 0.04 | 20,661 |
| 2,000 (1,000) | 39 s | stopped after 2.5 min | 1,561/2,000 | – | 5 / 6 | 35,364 / 8.88 | 741 / 0.36 | 44,985 |

The two full agent instances used 7.3 and 5.7 GiB at 1,000 clusters. At 2,000 three instances used
8.6–9.4 GiB each while the fourth was still starting.

## Findings

1. **The management plane runs out of memory first, not KWOI.** KWOI's share of the node was
   1–8 % in every run. Its memory grows linearly with the stored objects (heap 1.9 GiB for
   250,012 objects at 10,000 clusters).
2. **Cost per managed cluster** at the largest passing stage of each setup:

   | Setup | Sveltos | thereof per agent pod overhead |
   |---|---:|---|
   | 1:1 | 38.5 MiB | two pods per cluster |
   | grouping 100, with agent | 18.8 MiB | 21 + 21 pods for 2,000 clusters |
   | grouping 500, with agent | 16.0 MiB | 3 + 3 pods for 1,000 clusters |
   | grouping 100, without agent | 2.2 MiB | 102 pods for 10,000 clusters |

   On top of this comes the management cluster's kube-apiserver and etcd: 11.5 GiB at 12,500
   clusters, about 0.9 MiB per cluster.
3. **A grouped `sveltos-agent` also grows with the size of the whole fleet.** The first instance
   of run 1 always served the same 100 clusters but used 928 MiB at a 100-cluster fleet,
   1,164 MiB at 500, 1,405 MiB at 1,000 and 1,797 MiB at 2,000. The agents opened no extra watches
   on KWOI (3 per cluster in every stage), so the growth comes from what the agents cache from the
   management cluster. The cause inside Sveltos was not investigated.
4. **Drift right after `Provisioned` can become the new baseline.** In the first attempt at 100
   clusters, podinfo was scaled to 0 immediately after Sveltos reported all clusters
   `Provisioned`. drift-detection had not yet recorded the deployed state for 2 of 12 clusters. It
   recorded the drifted state (a different hash in the ResourceSummary) and never reverted it.
   This is Sveltos behavior and would be the same on real clusters. The test now waits for the
   ResourceSummary hashes. That first attempt is not part of the results.
5. **Pod limits matter more than memory for 1:1.**
   - With the kubelet default of 110 pods, one node fits about 45 clusters in 1:1 (*computed*:
     2 pods per cluster, about 20 other pods). Grouped drift detection hit the same limit at
     10,000 clusters (run 2).
   - With the chart's default requests (`cpu: 100m, memory: 128Mi` per agent pod), 1:1 on this
     18-CPU node schedules about 90 clusters (*computed*: 18 cores / 200m per cluster). Run 3
     therefore lowered the requests to measure actual usage.
6. **Without `sveltos-agent`**, Helm deployment and drift detection work unchanged. Classifier,
   HealthCheck and EventTrigger do not run. That trade-off gave the largest fleet: 10,000 clusters
   with 10,000 Helm releases and drift detection, 102 drift-detection instances, 21.6 GiB for
   Sveltos.
7. **Sharding worked at every stage.** Clusters of all three shard assignments were provisioned,
   and the drift sample included all three. Its benefit at this scale was not measured separately.

## Not measured

- More than one node, or a management cluster on real hardware. All numbers are for one kind node
  in a 47 GiB VM, so absolute limits depend on this machine.
- 1:1 with the chart's default requests and the kubelet default of 110 pods. The limits in finding
  5 are computed.
- Whether a single 1:1 agent also grows with the fleet. Its average stayed near 19 MiB per pod
  from 100 to 750 clusters (4,078 / 220 and 28,887 / 1,520).
- Sveltos versions other than 1.19.1, and other applications than podinfo.

## Reproduction

```bash
export SVELTOS_LICENSE_FILE=/path/to/sveltos-license.yaml   # Secret granting AgentGrouping, never committed
# Run 1: grouping 100, with sveltos-agent
scripts/sveltos-max.sh setup && scripts/sveltos-max.sh stage 100 500 1000 2000 3000
scripts/sveltos-max.sh down
# Run 2/2b: grouping 100, without sveltos-agent
SVM_AGENT=0 scripts/sveltos-max.sh setup && SVM_AGENT=0 scripts/sveltos-max.sh stage 1000 2000 3000 5000 7500 10000 12500
scripts/sveltos-max.sh down
# Run 3: 1:1
export SVM_GROUP_SIZE=0 SVM_AGENT_MEMORY=512Mi SVM_DRIFT_MEMORY=512Mi SVM_REQUESTS="cpu: 5m, memory: 16Mi" SVM_MAX_PODS=2500
scripts/sveltos-max.sh setup && scripts/sveltos-max.sh stage 100 250 500 750 1000
scripts/sveltos-max.sh down
# Run 4: grouping 500
SVM_GROUP_SIZE=500 SVM_AGENT_MEMORY=12Gi SVM_DRIFT_MEMORY=4Gi scripts/sveltos-max.sh setup
SVM_GROUP_SIZE=500 scripts/sveltos-max.sh stage 1000 2000 3000
scripts/sveltos-max.sh down
```

The script now always sets `maxPods` 2,000. To reproduce run 1 and run 2 as they ran, pass
`SVM_MAX_PODS=110`. A stage stops the series at the first failure. Logs go to
`.e2e-max/logs/stage-N.log`, which is not committed.

Raw results (`results/*-sveltos-max-<clusters>.json`, one per stage; `sveltosAgent` and
`groupSize` tell the runs apart; run 1's files predate the `sveltosAgent` field and are all with
the agent):

| Run | Files |
|---|---|
| 1 | `20261224T002824Z-…-100`, `…T002953Z-…-500`, `…T003154Z-…-1000`, `…T003444Z-…-2000` |
| 2 | `…T011233Z-…-100`, `…T011353Z-…-1000`, `…T011717Z-…-2000`, `…T012218Z-…-3000`, `…T012735Z-…-5000`, `…T013629Z-…-7500`, `…T014831Z-…-10000` |
| 2b | `…T022518Z-…-10000`, `…T025635Z-…-12500` |
| 3 | `…T031100Z-…-100`, `…T031239Z-…-250`, `…T031429Z-…-500`, `…T031702Z-…-750`, `…T031953Z-…-1000` |
| 4 | `…T032332Z-…-1000`, `…T032711Z-…-2000` |
