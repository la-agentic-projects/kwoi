# KWOK vs. KWOI with an infrastructure stack and Argo CD

How many clusters fit on one workstation when every cluster runs a typical infrastructure
stack, and where Argo CD runs into trouble. Both setups use the same machine, the same
Argo CD and ApplicationSets deploying the same charts. The difference is the spoke
clusters: KWOK runs a real kube-apiserver and etcd per cluster, KWOI simulates all
clusters in one process.

## Environment

| | |
|---|---|
| Machine | MacBook, Apple M5 Pro (18 cores), 64 GiB RAM, macOS 27.0.1 |
| Container VM | OrbStack, 47 GiB memory, 18 CPUs |
| Management cluster | kind v1.37.0, single node; Argo CD v3.6.4 (upstream install) |
| Stack per cluster | podinfo 7.1.0, kube-prometheus-stack 96.9.1, external-secrets 3.0.0, cert-manager v1.22.0 (41 CRDs, ~230 objects); four ApplicationSets with a cluster generator ([examples/argocd/stack](../../examples/argocd/stack/applicationsets.yaml)) |
| Date | 2026-12-22 |

## KWOK (one kube-apiserver and etcd per cluster)

Measured by the maintainer on the machine above, outside this repository's test harness.
✅ = measured, all other values are projections from the measured points.

| Clusters | Empty / small app (~0.45 GiB per cluster) | With kps + ESO + cert-manager (~0.95 GiB per cluster) |
|---:|---|---|
| 10 | 🟢 ~8 GiB ✅ | 🟢 ~18 GiB ✅ |
| 20 | 🟢 ~13 GiB ✅ | 🟢 ~29 GiB ✅ (3 controller replicas) |
| 30 | 🟢 ~17 GiB | 🟡 ~38 GiB, getting tight |
| 40 | 🟢 ~22 GiB | 🔴 ~48 GiB, VM full |
| 50 | 🟢 ~26 GiB ✅ | 🔴 not feasible (test stopped ✅) |
| 75 | 🟡 ~38 GiB, getting tight | 🔴 |
| 80 | 🟠 ~40 GiB, reserve almost gone | 🔴 |
| ~95 | 🔴 VM full | 🔴 |

- 300–450 MiB per cluster for empty clusters or clusters with a small app such as podinfo.
  50 such clusters ran: 25.9 GiB of 47 GiB in use, Argo CD 0.7 GiB.
- With kube-prometheus-stack the large CRDs grow every cluster to ~950 MiB. At 34 of 50
  clusters the VM was at 42.5 GiB and the emergency stop triggered.
- Argo CD controller: 2 GiB are enough for 50 clusters with light apps. With the
  infrastructure stack it needs one replica with ~4–6 GiB per ~10 clusters.
- Docker networks: the default address pools end at 28 clusters (fixed with an additional
  pool). CPU is not a bottleneck: ~1 core at 50 idle clusters.

## KWOI (same stack, same Argo CD)

Measured with `TestArgoCDStack` ([tests/e2e/argocd_stack_test.go](../../tests/e2e/argocd_stack_test.go)).
Clusters are added step by step; a step passes when every Application is Synced (sync
operation Succeeded). Memory is the container working set from the kubelet, sampled every
15–20 s during the step and through one reconciliation cycle (3 min) afterwards; "peak" is
the largest sample. Short spikes between samples are not captured, the kubelet's OOMKilled
status is authoritative. KWOI heap is the live Go heap after a forced GC at the end of the
step; the working set also contains memory the Go runtime has not returned to the OS yet.

#### B: one controller, no memory limit

Result: `results/20261222T055747Z-argocd-stack-limit-none-shards-1-legacy.json`

| Clusters | Applications | Synced | Healthy | All synced s | Controller peak MiB (sum) | Largest shard MiB | Controller CPU cores | repo-server MiB | KWOI heap MiB | KWOI working set MiB | KWOI CPU cores | Node available min MiB | Result |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|
| 10 | 40 | 40 | 30 | 40 | 4016 | 4016 | 7.0 | 214 | 126 | 1278 | 1.09 | 39532 | ✅ |
| 25 | 100 | 100 | 75 | 61 | 6956 | 6956 | 7.5 | 132 | 226 | 845 | 1.23 | 35826 | ✅ |
| 50 | 200 | 200 | 150 | 102 | 11646 | 11646 | 7.5 | 165 | 403 | 1314 | 1.03 | 30600 | ✅ |
| 75 | 300 | 300 | 225 | 102 | 15981 | 15981 | 7.6 | 289 | 574 | 1764 | 1.06 | 27355 | ✅ |
| 100 | 400 | 400 | 300 | 144 | 18708 | 18708 | 8.4 | 216 | 711 | 2266 | 1.27 | 20684 | ✅ |

#### A: one controller, 2 GiB limit

Result: `results/20261222T044751Z-argocd-stack-limit-2gi-shards-1.json` — stopped at 8 clusters: controller restarted 1 times (OOMKilled=true)

| Clusters | Applications | Synced | Healthy | All synced s | Controller peak MiB (sum) | Largest shard MiB | Controller CPU cores | repo-server MiB | KWOI heap MiB | KWOI working set MiB | KWOI CPU cores | Node available min MiB | Result |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|
| 2 | 8 | 8 | 6 | 20 | 563 | 563 | 1.8 | 81 | 143 | 438 | 0.24 | 42941 | ✅ |
| 4 | 16 | 16 | 12 | 20 | 943 | 943 | 2.3 | 100 | 187 | 561 | 0.27 | 42429 | ✅ |
| 6 | 24 | 24 | 18 | 20 | 1284 | 1284 | 3.1 | 100 | 231 | 631 | 0.20 | 42039 | ✅ |
| 8 | 32 | 30 | 24 |  | 1109 | 1109 | 0.0 | 91 | 298 | 770 | 0.02 | 42076 | ❌ OOMKilled |

#### C: three shards (legacy hash sharding), 6 GiB limit each

Result: `results/20261222T053523Z-argocd-stack-limit-6gi-shards-3.json` — stopped at 45 clusters: controller restarted 1 times (OOMKilled=true)

| Clusters | Applications | Synced | Healthy | All synced s | Controller peak MiB (sum) | Largest shard MiB | Controller CPU cores | repo-server MiB | KWOI heap MiB | KWOI working set MiB | KWOI CPU cores | Node available min MiB | Result |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|
| 30 | 120 | 120 | 90 | 81 | 7901 | 4396 | 10.7 | 456 | 1576 | 4175 | 1.65 | 28478 | ✅ |
| 45 | 180 | 172 | 135 |  | 8174 | 4142 | 10.0 | 276 | 1685 | 4350 | 1.26 | 30246 | ❌ OOMKilled |

#### C2: three shards (round-robin sharding), 6 GiB limit each

Result: `results/20261222T054821Z-argocd-stack-limit-6gi-shards-3-round-robin.json` — stopped at 60 clusters: controller restarted 1 times (OOMKilled=true)

| Clusters | Applications | Synced | Healthy | All synced s | Controller peak MiB (sum) | Largest shard MiB | Controller CPU cores | repo-server MiB | KWOI heap MiB | KWOI working set MiB | KWOI CPU cores | Node available min MiB | Result |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|
| 30 | 120 | 120 | 90 | 81 | 11123 | 4434 | 12.4 | 534 | 254 | 1020 | 2.19 | 29261 | ✅ |
| 45 | 180 | 180 | 135 | 41 | 10728 | 4129 | 9.2 | 187 | 342 | 1131 | 1.75 | 29877 | ✅ |
| 60 | 240 | 233 | 185 |  | 10028 | 4028 | 4.4 | 392 | 458 | 1368 | 1.18 | 30221 | ❌ OOMKilled |

Runs A and C were measured before the OpenAPI cache fix (`68a2026`): their KWOI heap and
working set include retained OpenAPI documents and are too high; the Argo CD numbers are
not affected. An earlier unlimited run with the same defect
(`results/20261222T045853Z-argocd-stack-limit-none-shards-1.json`) is superseded by B.

## Comparison

| | KWOK | KWOI |
|---|---|---|
| Spoke memory with the stack | ~950 MiB per cluster | ~7 MiB live heap per cluster (711 MiB at 100 clusters; 2.3 GiB working set) |
| Most clusters with the stack on the 47 GiB VM | 20 measured; emergency stop at 34 | 100 measured, all 400 Applications Synced; 20.7 GiB still available |
| What runs out first | memory of the spoke API servers | memory of the Argo CD application controller |
| Argo CD controller with the stack | ~4–6 GiB per ~10 clusters (one replica each) | one replica: 4.0 GiB at 10, 11.6 GiB at 50, 18.7 GiB at 100 clusters (sampled peaks); 2 GiB limit OOMKilled at 8 clusters; 3 × 6 GiB round-robin: 45 clusters ok, OOMKilled at 60 |
| Simulator CPU | ~1 core at 50 idle clusters | ≤ 1.3 cores peak while 100 clusters sync |

Both setups lead to the same conclusion about Argo CD: with this stack the controller
needs several GiB per ten clusters and must be sharded early. With KWOK the spokes exhaust
the machine before that can be explored beyond ~30 clusters; with KWOI the spokes cost
little, so the controller's own limits become measurable.

### Sizing the controller for this stack (measured, Argo CD v3.6.4)

- Sampled peaks grow by ~110–200 MiB per cluster on one shard. Spikes during initial sync
  are larger: a 2 GiB limit was OOMKilled at 8 clusters although the largest sample at 6
  clusters was 1.3 GiB, and 6 GiB shards were OOMKilled with ~20 clusters each although
  samples stayed below 4.5 GiB.
- Plan for ~400 MiB of limit per cluster and shard: 6 GiB carried 15 clusters per shard
  (C2, 45 clusters on 3 shards), not 20.
- Use `round-robin` sharding (`controller.sharding.algorithm`). With the default `legacy`
  hash sharding one of three 6 GiB shards was OOMKilled at 45 clusters (C), with
  round-robin all 180 Applications synced (C2).
- The repo-server stayed below 0.6 GiB; Helm rendering was not a bottleneck.

## Deviations and limits

- Helm hook Jobs never complete in KWOI (Jobs are stored, not run), so the kps admission
  webhooks/operator TLS and cert-manager's startupapicheck are disabled
  ([applicationsets.yaml](../../examples/argocd/stack/applicationsets.yaml)). The KWOK run
  used its own values; they are not recorded here.
- kube-prometheus-stack stays Progressing in KWOI: DaemonSet status is not simulated, and
  Prometheus/Alertmanager custom resources get no status because no operator runs.
  podinfo, external-secrets and cert-manager are Healthy.
- Webhook configurations are stored but webhooks are never called.
- KWOI was not pushed beyond 100 clusters here: one unlimited controller already used
  18.7 GiB. The simulator itself serves 15,000 clusters with light workloads in 8.4 GiB
  ([summary](summary.md)).

## Defects found in KWOI by this comparison (fixed)

| Commit | Defect |
|---|---|
| `17ef24c` | `admissionregistration.k8s.io/v1` webhook configurations were not served; Argo CD could not sync cert-manager, ESO or kps |
| `aba86b1` | server-side apply built its type converter from OpenAPI v2 (no defaults): re-applying container ports without `protocol` duplicated them and broke Argo CD's server-side diff |
| `bd7882b` | CRD schemas were not published in `/openapi/v2` and `/openapi/v3`: Argo CD could not resolve custom kinds, `kubectl explain` failed |
| `68a2026` | the shared OpenAPI cache retained documents of every intermediate CRD set (1.3 GB after the test) |

## Reproduce

```bash
scripts/e2e-argocd.sh setup
# B: one controller without limit
KWOI_STACK_STEPS=10,25,50,75,100 KWOI_STACK_MEMORY_LIMIT=none scripts/e2e-argocd.sh test -run TestArgoCDStack -v -timeout 4h
# A: simple 2 GiB limit, until OOMKilled
KWOI_STACK_STEPS=2,4,6,8,10,12,15,20 KWOI_STACK_MEMORY_LIMIT=2Gi scripts/e2e-argocd.sh test -run TestArgoCDStack -v -timeout 3h
# C2: three round-robin shards with 6 GiB each
KWOI_STACK_STEPS=30,45,60,75 KWOI_STACK_MEMORY_LIMIT=6Gi KWOI_STACK_SHARDS=3 KWOI_STACK_SHARDING=round-robin \
  scripts/e2e-argocd.sh test -run TestArgoCDStack -v -timeout 4h
```
