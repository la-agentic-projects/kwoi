# Sveltos Addon Controller compatibility evaluation

Date: 2026-12-17. Sveltos v1.18.0 (Helm chart `projectsveltos/projectsveltos` 1.18.3,
unmodified) on the kind management cluster `kwoi-mgmt` (Kubernetes v1.37.0), managing
KWOI-simulated clusters served by the in-cluster KWOI (`deploy/kwoi.yaml`). Every result below
was read from Sveltos' own status objects (SveltosCluster, ClusterSummary, ClassifierReport)
and from the simulated cluster's API.

## Summary

| Area | Result |
|---|---|
| Registration (programmatic: kubeconfig Secret + `SveltosCluster`) | **Works.** `ready: true`, `connectionStatus: Healthy`, `version: v1.37.0` within ~1 s |
| Add-ons from ConfigMaps (`policyRefs`), `syncMode: Continuous` | **Works.** ClusterSummary `Resources=Provisioned`; workloads become Ready in the simulated cluster. Sveltos applies with server-side apply |
| Helm charts (`helmCharts`, Helm SDK against the simulated cluster) | **Works.** `Helm=Provisioned`, release `Managing`, release Secret `sh.helm.release.v1.*` stored, chart workloads Ready |
| Update propagation (ConfigMap change) | **Works** (~4–5 s) |
| `ContinuousWithDriftDetection` | **Works in centralized agent mode.** Manual drift in the simulated cluster is reverted (< 10 s) |
| Classifier (Kubernetes version + Lua over Nodes) | **Works in centralized agent mode.** Cluster labeled within seconds |
| Stop matching (`stopMatchingBehavior` default) | **Works.** Deployed resources and the Helm release are removed (the release namespace remains, as with Helm on real clusters) |
| Default agent mode (agents deployed into managed clusters) | **Partially works.** Add-on deployment works and Sveltos' CRDs/agent Deployments are created in the simulated cluster, but the agent pods are simulated and run no process: Classifier, drift detection, health checks, event sources and reloader do not work. **Use centralized agent mode** (`--set agent.managementCluster=true`) |

Automated: `scripts/e2e-argocd.sh sveltos && scripts/e2e-argocd.sh test -run TestSveltos`
(`tests/e2e/sveltos_test.go`): registration, ConfigMap resources + Helm chart, drift detection,
classifier, update propagation, stop-matching cleanup: **6/6 pass**.

## KWOI features Sveltos relies on

- Server-side apply (ADR 0007): Sveltos deploys resources with SSA (field manager
  `application/apply-patch`).
- CustomResourceDefinitions (ADR 0008): in default mode Sveltos installs 9 CRDs
  (`classifiers`, `classifierreports`, `healthchecks`, `eventsources`, ...) into each managed
  cluster.
- Discovery, OpenAPI, Secrets/ConfigMaps (Helm release storage), watches.

No KWOI changes were required to make the scenarios above work beyond the existing SSA and CRD
support. Follow-up made during the evaluation: simulated controllers now record realistic
field managers (`kube-controller-manager`, `kube-scheduler`, `kubelet`) in managedFields of
SSA-managed objects instead of `unknown`.

## Scale probe (measured, centralized agent mode)

50 simulated clusters registered at once with one ClusterProfile (ConfigMap add-on):

| Metric | Value |
|---|---|
| All 50 SveltosClusters ready | < 11 s |
| All 50 ClusterSummaries `Provisioned` | ~31 s |
| Sveltos pods in the management cluster | 61 (one `sveltos-agent` per managed cluster, created because Sveltos' default Classifier exists) |
| Sveltos agents memory | 1,511 MiB total for 51 agents (avg 29 MiB) |
| Other Sveltos controllers | 477 MiB total (11 pods) |
| KWOI working set (serving these clusters) | 52 MiB, 0.004 cores |

**Bottleneck:** in centralized mode Sveltos runs one agent pod per managed cluster in the
management cluster. Extrapolation (estimate, not measured): ~29 MiB × N, i.e. ~29 GiB for
1,000 clusters, beyond this machine's 15.7 GiB Docker VM. Sveltos documents "agent grouping"
(Enterprise, `agent-clusters-per-instance`) for this. Larger stages therefore use the
`addon-only` profile below. The simulator itself was not a limiting factor.

## Scale stages (measured, addon-only profile, task 11)

Date: 2026-12-21/22. Sveltos v1.19.1 (chart 1.19.0, `telemetry.disabled=true`), installed with
`SVELTOS_PROFILE=addon-only`: `agent.managementCluster=true`, `agent.enabled=false`, so there is
no sveltos-agent per cluster (Sveltos then disables Classifier, HealthCheck, EventTrigger and
reloader). One ClusterProfile with a ConfigMap add-on (Namespace, Deployment, Service) matches
every simulated cluster. After all ClusterSummaries are `Provisioned`, `maxUpdate: 10%` is set
and the referenced ConfigMap's content is changed (`SVELTOS_UPDATE=configmap`, default). The update is
done when every simulated cluster serves `replicas: 2` and ClusterProfile
`status.updatingClusters` is empty. Raw results: `docs/benchmarks/results/*-sveltos-stage*.json`.

| Stage | Clusters | Shards | All SveltosClusters ready | All `Provisioned` | Update done | Max concurrent (limit) | Sveltos pods MiB | addon-controller MiB | KWOI working set / CPU |
|---|---|---|---|---|---|---|---|---|---|
| 1 | 1 | – | 5.1 s | 15.1 s | 3.0 s | 0 (1) | 245 | 78 | 31 MiB / 0.001 |
| 2 | 10 | – | 5.0 s | 15.1 s | 96.5 s | 1 (1) | 398 | 186 | 64 MiB / 0.004 |
| 3 | 100 | – | 10.2 s | 30.4 s | 100.2 s | 10 (10) | 367 | 165 | 72 MiB / 0.006 |
| 3 | 100 | 2 | 5.1 s | 20.2 s | 100.0 s | 10 (10) | 803 | 173 | 82 MiB / 0.004 |
| 4 | 1,000 | – | 99.5 s | 249.0 s | 369.0 s | 100 (100) | 966 | 691 | 181 MiB / 0.023 |

Observations:
- **1,000 clusters work** with a single addon-controller (691 MiB). Provisioning took ~4 min;
  KWOI served 157,180 GETs, 6,015 LISTs and 6,009 PATCHes during the stage at 0.023 cores.
- **maxUpdate at 1,000 clusters**: the new ConfigMap content reached all 1,000 simulated
  clusters after 74 s (420 after 31 s, while `updatingClusters` was still empty). After that,
  `updatingClusters` stayed at 100 entries and the update completed in Sveltos' status only after
  369 s. `maxUpdate` limits ClusterProfile spec changes, not content changes of referenced
  ConfigMaps (see rollouts below).
- **Sharding** (`SVELTOS_SHARDS=2`, annotation `sharding.projectsveltos.io/key`): the
  shard-controller started one addon-controller, classifier-manager and sc-manager per shard
  (13 pods). Clusters were split 50/50 and all were provisioned. At 100 clusters this costs
  +436 MiB without a measurable time benefit.
- **Profile spec change conflicts**: switching `policyRefs` from one ConfigMap to another with
  the same resources (`SVELTOS_UPDATE=spec`) is rejected by Sveltos' conflict
  detection: "A conflict was detected while deploying resource Namespace:/scale-web ... deployed
  because of ConfigMap default/scale-web-policy". Sveltos decides this from annotations on the
  deployed resources. **Verified against a real cluster (task 18):**
  `TestSveltosPolicySwitchReference` runs the same switch on the kind reference cluster
  `kwoi-ref` and on a simulated cluster. Both report `Failed` with the identical conflict
  message, and the resources keep the reference to ConfigMap A. So this is Sveltos behavior,
  not a KWOI difference.

Reproduction:
```bash
scripts/e2e-argocd.sh setup
SVELTOS_PROFILE=addon-only scripts/e2e-argocd.sh sveltos
for s in 1 2 3 4; do KWOI_E2E_STAGE=$s scripts/e2e-argocd.sh test -run 'TestSveltosScale$'; done
SVELTOS_SHARDS=2 KWOI_E2E_STAGE=3 scripts/e2e-argocd.sh test -run 'TestSveltosScale$'
```

## Rollouts under cluster failures (measured, task 12)

`TestSveltosRollouts` (`tests/e2e/sveltos_rollout_test.go`, Sveltos v1.19.1 addon-only, 2026-12-22):
**3/3 pass.** Failures are produced by KWOI, never mocked:
- unavailable cluster: `kwoi update cluster <name> --available=false`, so every API request
  returns 503;
- failed deployment: the add-on namespace is held in `Terminating` by a finalizer, so the
  simulated cluster rejects the add-on with 403 "is being terminated", as a real cluster would.

Example pipeline: `examples/sveltos/clusterpromotion.yaml`.

| Scenario | Result |
|---|---|
| `maxUpdate: 3`, 12 clusters, 2 become unavailable right before a ClusterProfile spec change (second add-on) | Limit never exceeded: at most 1 cluster in `status.updatingClusters`, Sveltos updated the clusters one by one, ~10 s each. The 10 available clusters were updated in 91 s. After recovery, the 2 clusters got the add-on within 19 s |
| ClusterPromotion canary (4) → prod (4), `maxFailedClusters: 1`: 1 failed deployment, 1 paused cluster, 1 cluster never reachable | Canary reports `failed=1 [srb-00000]` and waits for the paused cluster (`provisioning`) and the never-ready cluster (not counted in `matching` until ready) for 45 s each. After unpause and recovery: promoted, prod 4/4 provisioned, canary still lists the failed cluster |
| ClusterPromotion, `maxFailedClusters: 1`: 1 failed deployment + 1 cluster that becomes unavailable after registration | Stage reports `2 failed (maxFailedClusters: 1)`, the pipeline stays at canary (held 60 s) and prod receives nothing |

Sveltos behavior these runs showed:
- **`ready` vs. `connectionStatus`:** an unavailable cluster becomes
  `connectionStatus: Down` after `connectionCheckInterval × consecutiveFailureThreshold`, but
  `status.ready` stays `true` once it was reachable. "Clusters which are not ready are always
  waited for" (ClusterPromotion) therefore applies only to clusters that never connected. A
  cluster lost mid-rollout counts as a **failed deployment** and uses up `maxFailedClusters`.
- **Detection time matters for `maxUpdate`:** with default checks (every minute) a rolling
  update with an unavailable cluster in its batch stood still: 1/10 available clusters updated
  after 3 min. With `connectionCheckInterval: 10s`, `consecutiveFailureThreshold: 2` the clusters
  were marked Down after ~20 s and the rollout continued past them.
- **`maxUpdate` limits profile spec changes only.** Changing the content of an already
  referenced ConfigMap reached all clusters without limit (10 clusters in 2 s; 1,000 clusters in
  74 s at stage 4). This matches the field documentation ("when list of add-ons/applications in
  ClusterProfile changes").

Reproduction: `scripts/e2e-argocd.sh test -run 'TestSveltosRollouts$'` (~10 min).

## Pull mode (measured, hybrid, task 13)

**Works in a hybrid setup** (2026-12-22, Sveltos v1.19.1, sveltosctl v1.19.0,
`TestSveltosPullMode` pass). In pull mode the `sveltos-applier` normally runs inside the managed
cluster and pulls its configuration from the management cluster. Simulated clusters run no
containers, so a sveltos-applier Deployment inside a simulated cluster would be a simulated
pod without a process. The applier supports `--kubeconfig` ("Only required if out-of-cluster"),
so the real applier runs as a pod in the management cluster and uses the simulated cluster as
its managed cluster:

```mermaid
flowchart LR
  subgraph mgmt["kind management cluster"]
    api["management cluster API<br>SveltosCluster srp-0000N (pullMode: true)<br>ClusterProfile"]
    addon["addon-controller"]
    applier["real sveltos-applier pod<br>namespace kwoi-pull<br>--kubeconfig: simulated cluster"]
    subgraph kwoi["KWOI pod"]
      subgraph sim["simulated cluster srp-0000N"]
        secret["Namespace, RBAC, Secret with the<br>management kubeconfig<br>(server kubernetes.default.svc)"]
        addons["pulled add-ons<br>Namespace, ConfigMap"]
      end
    end
  end
  addon -- "prepares configuration" --> api
  applier -- "1 reads its Secret" --> secret
  applier -- "2 pulls configuration,<br>reports status" --> api
  applier -- "3 applies add-ons" --> addons
```

1. `sveltosctl register cluster --namespace=sveltos-pull --cluster=srp-0000N --pullmode`
   (unmodified) creates the SveltosCluster (`spec.pullMode: true`) and prints the registration
   YAML.
2. `scripts/sveltos-pullmode.py` splits it:
   - The Namespace, RBAC and the Secret holding the management-cluster kubeconfig go into the
     **simulated** cluster. The kubeconfig server is rewritten to `kubernetes.default.svc`,
     because the applier runs inside kind.
   - The applier Deployment goes into namespace `kwoi-pull` of the **management** cluster, with
     `--kubeconfig` pointing at the simulated cluster and `NAMESPACE=projectsveltos`. With
     these settings the applier finds its Secret in the simulated cluster.

Results (2 clusters, the free-tier limit):

| Check | Result |
|---|---|
| Registration | SveltosCluster `ready: true`, `connectionStatus: Healthy`, `agentLastReportTime` set by the applier |
| Add-on (Namespace + ConfigMap) via ClusterProfile | Pulled into both simulated clusters with Sveltos ownership annotations; ClusterSummaries `Provisioned` |
| Update of the referenced ConfigMap | Applied in both clusters within ~1 s |
| ClusterProfile deletion | Add-on withdrawn from both clusters |
| Applier cost | 16.5 / 17.7 MiB working set, 0.001 cores per applier pod |

Limitations:
- One real applier process per pull-mode cluster. This contradicts KWOI's shared-engine model
  and is acceptable only because pull mode is limited to 2 clusters without an enterprise
  license.
- Version skew: the applier image pinned by sveltosctl v1.19.0 rejects the generated
  `--watch-namespaces=` flag (crash loop "unknown flag"). The script drops the flag when it is
  empty.
- The applier source is not public (no `projectsveltos/sveltos-applier` repository); behavior
  was validated as a black box.

Reproduction:
```bash
SVELTOS_PROFILE=addon-only scripts/e2e-argocd.sh sveltos
scripts/e2e-argocd.sh sveltos-pull
scripts/e2e-argocd.sh test -run 'TestSveltosPullMode$'
```

## Agent grouping with sharding (measured, Enterprise, 2026-12-23)

Agent grouping (`--agent-clusters-per-instance`, centralized agent mode, needs a Sveltos license
granting `AgentGrouping` as Secret `sveltos-license` in `projectsveltos`) lets one
`sveltos-agent` or `drift-detection-manager` serve several clusters instead of one each. Tried
on the e2e environment with Sveltos chart 1.19.0, 50 KWOI clusters in namespace `grouping`,
group size 10: 30 clusters without shard, 10 with `sharding.projectsveltos.io/key: shard-a`,
10 with `shard-b`, and one ClusterProfile with `syncMode: ContinuousWithDriftDetection`.

```yaml
# helm upgrade projectsveltos projectsveltos/projectsveltos --version 1.19.0 -n projectsveltos -f values.yaml
agent: {managementCluster: true}
classifierManager: {manager: {extraArgsAgentMgmtCluster: {agent-clusters-per-instance: 10}}}
addonController: {controller: {extraArgsAgentMgmtCluster: {agent-clusters-per-instance: 10}}}
shardController:
  manager:
    extraArgsAgentMgmtCluster:
      sveltos-agent-clusters-per-instance: 10
      drift-detection-clusters-per-instance: 10
```

| | instances | grouped by | memory per instance (10 clusters) |
|---|---:|---|---:|
| `sveltos-agent-<ns-hash>-N` | 5 | namespace only: groups mix shards (group 2: 7 unsharded + 3 shard-a) | 241–252 MiB |
| `drift-detection-<ns-hash>-N` | 3 + 1 + 1 | namespace and shard: unsharded 3 groups, shard-a and shard-b one each (label `agentgroup.projectsveltos.io/shard`) | 37–42 MiB |
| addon-controller, classifier-manager, sc-manager, event-manager, hc-manager | 1 + 1 per shard | shard (shard-controller) | 62–96 MiB |

Memory is the container working set from `crictl stats` in the kind node; the single-cluster
`sveltos-agent` of the management cluster used 74 MiB. An ungrouped run for comparison was not
done.

- Membership is in a ConfigMap of the same name (`.data.members`); logs say
  `"running in grouped mode"`. All 50 clusters were provisioned in 20 s, and drift (Deployment
  scaled to 1) was reverted within 10–15 s in an unsharded, a shard-a and a shard-b cluster.
- Moving a cluster to another shard (annotation changed from none to `shard-a`): nothing
  happened until the next reconcile of the cluster (a drift). Then the shard-a addon-controller
  took over and a new drift-detection group `…-dd97918a-1` was created for it (the shard-a group
  was full), but the cluster also stayed in its old unsharded group: after 5 minutes both
  drift-detection instances watched it and both reported the next drift. The drift was
  corrected once, by the shard-a addon-controller. Clusters do not move between groups, as
  documented; the stale old membership looks like a Sveltos defect.
- `kubectl logs deploy/addon-controller-shard-a` can show the pod of the default
  addon-controller: the shard Deployments select only `control-plane: addon-controller`, which
  the default pod also carries. Read logs by pod name.

### How shards, agents and groups relate

Three decisions are made per cluster, independently of each other:

1. **Shard: which controllers are responsible.** A SveltosCluster without the annotation
   `sharding.projectsveltos.io/key` belongs to the default controllers (`addon-controller`,
   `classifier-manager`, ...). For every shard key the shard-controller starts a copy of these
   controllers (`addon-controller-shard-a`, ...) that handles only the clusters with that key.
2. **Agent grouping: how many clusters share one agent pod.** Each controller starts the agents
   for its clusters and packs up to `agent-clusters-per-instance` clusters into one pod (first
   fit, in the order the clusters are reconciled). A full group gets a new index.
3. **Which agent.** The two agents are grouped differently:
   - `drift-detection-manager` is started by the addon-controller of the cluster's shard, so a
     group never mixes shards: grouped by namespace **and** shard.
   - `sveltos-agent` is grouped by namespace only. In this run its groups mixed clusters of all
     shards, so the classifier-managers apparently fill the same namespace groups; which
     classifier instance created which group was not determined.

Names are `<agent>-<hash>-<index>`: `c4d17251` is the hash of namespace `grouping`; shard groups
of drift-detection have their own hash and the label `agentgroup.projectsveltos.io/shard`.
`sveltos-agent-74963b32-0` serves the management cluster itself (namespace `mgmt`).

State before `grp-00000` was moved to shard-a (see the shard change above):

```mermaid
flowchart LR
  subgraph S0["default shard: no annotation"]
    direction LR
    c0["addon-controller<br>classifier-manager"] -- starts --> d0["drift-detection<br>c4d17251-0, -1, -2"]
    d0 -- watches --> k0a["grp 0-19"]
    d0 -- watches --> k0b["grp 20-29"]
  end
  subgraph SA["shard-a"]
    direction LR
    ca["addon-controller-shard-a<br>classifier-manager-shard-a"] -- starts --> da["drift-detection<br>dd97918a-0"]
    da -- watches --> ka["grp 30-39"]
  end
  subgraph SB["shard-b"]
    direction LR
    cb["addon-controller-shard-b<br>classifier-manager-shard-b"] -- starts --> db["drift-detection<br>0da6724d-0"]
    db -- watches --> kb["grp 40-49"]
  end
  subgraph AG["sveltos-agent groups: per namespace, across shards"]
    direction TB
    a0["c4d17251-0: grp 0-9"]
    a1["c4d17251-1: grp 10-19"]
    a2["c4d17251-2: grp 20-26 + 30, 32, 34"]
    a3["c4d17251-3: grp 27-29 + 31, 33, 35-39"]
    a4["c4d17251-4: grp 40-49"]
  end
  k0a -. "watched by" .-> a0
  k0a -. "watched by" .-> a1
  k0b -. "watched by" .-> a2
  k0b -. "watched by" .-> a3
  ka -. "watched by" .-> a2
  ka -. "watched by" .-> a3
  kb -. "watched by" .-> a4
```

Observed membership (from the group ConfigMaps):

| Group | Clusters |
|---|---|
| `sveltos-agent-c4d17251-0` / `-1` / `-4` | grp 0–9 / 10–19 / 40–49 |
| `sveltos-agent-c4d17251-2` | grp 20–26 (no shard) and 30, 32, 34 (shard-a) |
| `sveltos-agent-c4d17251-3` | grp 27–29 (no shard) and 31, 33, 35–39 (shard-a) |
| `drift-detection-c4d17251-0` / `-1` / `-2` | the 30 unsharded clusters, 10 each, in reconcile order (not by number) |
| `drift-detection-dd97918a-0` | grp 30–39 (shard-a) |
| `drift-detection-0da6724d-0` | grp 40–49 (shard-b) |

### Namespaces as tenant boundary (measured)

Sveltos describes the namespace of a SveltosCluster as the multi-tenancy boundary that grouping
respects. Tested with two more namespaces next to `grouping`, each with 20 clusters (15 without
shard, 5 in `shard-a`) and a second ClusterProfile with drift detection; all 40 were
provisioned in 20 s. The group sizes were chosen so that crossing the boundary would have been
visible:

| Clusters | Without boundary it could have been | Observed |
|---|---|---|
| 2 × 15 without shard, drift-detection | 10 + 10 + 10 | per namespace 10 + 5 (`fa89778b-0/-1` group-a, `6125ef48-0/-1` group-b) |
| 2 × 5 in shard-a, drift-detection | one group of 10, or filling `dd97918a-1` (shard-a, 1 member, namespace `grouping`) | one group of 5 per namespace (`a8147231-0`, `5bbaa8bc-0`); `dd97918a-1` unchanged |
| 2 × 20, sveltos-agent | mixed groups | per namespace 2 groups of 10, each mixing shards of its own namespace only |

Same cluster name in two tenants: a SveltosCluster `tenant-x` in group-a and one in group-b,
each pointing to a different KWOI cluster. Group members are listed by name only, but each
`tenant-x` went into its own namespace's groups (`sveltos-agent-fa89778b-2` and `-6125ef48-2`,
drift-detection `fa89778b-1` and `6125ef48-1`) and both were provisioned. Drift in tenant B only
(Deployment scaled to 1): the group-b instance logged 5 drift events and restored 3 replicas
after 15 s; the group-a instance logged none and tenant A was not touched.

No group crossed a namespace in this run, so the namespace boundary held for both agents,
with and without shards (as grouping behavior; see below for RBAC).

### Who is responsible for what (two-tenant setup)

- **Namespace = tenant = group boundary.** Every grouped agent instance is started for exactly
  one namespace (`--cluster-namespace=group-a`) and serves only clusters of that namespace
  (members in its ConfigMap). Two tenants never share an agent pod, even with the same cluster
  name.
- **Shard = which controller set reconciles.** A load-distribution setting, not a tenant
  boundary: `addon-controller-shard-a` handles the shard-a clusters of group-a, group-b and
  `grouping` alike. For drift-detection it is an extra split inside a namespace (one group per
  namespace and shard); sveltos-agent ignores it.
- **Group size = how many clusters of one namespace (and, for drift-detection, one shard)
  share a pod.**
- **Not a security boundary by itself:** all grouped instances run with the shared
  ServiceAccounts `sveltos-agent-manager` and `drift-detection-manager`, and
  `kubectl auth can-i get secrets` is `yes` for them in group-a, group-b and `grouping`. The
  separation is by configuration of each instance; RBAC does not enforce it. Both accounts are
  bound only through ClusterRoleBindings (no RoleBinding per namespace): `kubectl auth can-i
  --list -n group-b` shows `secrets` with create, get, list, update and watch for both, and
  `*.*` get, list, watch for `sveltos-agent-manager`; all 12 sveltos-agent pods share one
  account and all 12 drift-detection pods the other. Whether a Sveltos option narrows this was
  not tested. What the agents actually read, and how tenants are isolated end to end:
  [sveltos-multitenancy.md](sveltos-multitenancy.md). Tenant credentials through `RoleRequest`
  work on simulated clusters registered with `kwoi kubeconfig NAME --routing host` (Sveltos
  rejects a server URL with a path).

```mermaid
flowchart LR
  subgraph CTRL["Controllers: shard decides who reconciles"]
    direction TB
    cdef["default set<br>addon-controller<br>classifier-manager"]
    csa["shard-a set<br>addon-controller-shard-a<br>classifier-manager-shard-a"]
  end

  subgraph NA["namespace group-a = tenant A"]
    direction LR
    ka0["ga 0-14 + tenant-x<br>no shard"]
    ka1["ga 15-19<br>shard-a"]
    aA["sveltos-agent<br>fa89778b-0, -1, -2"]
    dA0["drift-detection<br>fa89778b-0, -1"]
    dA1["drift-detection<br>a8147231-0"]
  end

  subgraph NB["namespace group-b = tenant B"]
    direction LR
    kb0["gb 0-14 + tenant-x<br>no shard"]
    kb1["gb 15-19<br>shard-a"]
    aB["sveltos-agent<br>6125ef48-0, -1, -2"]
    dB0["drift-detection<br>6125ef48-0, -1"]
    dB1["drift-detection<br>5bbaa8bc-0"]
  end

  cdef -- reconciles --> ka0
  cdef -- reconciles --> kb0
  csa -- reconciles --> ka1
  csa -- reconciles --> kb1

  ka0 -. "watched by" .-> aA
  ka1 -. "watched by" .-> aA
  ka0 -. "watched by" .-> dA0
  ka1 -. "watched by" .-> dA1

  kb0 -. "watched by" .-> aB
  kb1 -. "watched by" .-> aB
  kb0 -. "watched by" .-> dB0
  kb1 -. "watched by" .-> dB1
```

Agent pods are drawn inside the namespace they serve; they run in `projectsveltos`. Namespace
`grouping` from the first run is set up the same way and left out of the diagram.

## Maximal test: podinfo via Helm, drift detection, grouping and sharding (measured, 2026-12-24)

How many clusters Sveltos manages on one machine (kind node in a 47 GiB VM), each with podinfo
installed by Helm and drift detection on: [benchmarks/sveltos-max.md](benchmarks/sveltos-max.md).

| Sveltos setup | Largest passing stage |
|---|---:|
| 1:1 (agent and drift-detection pod per cluster) | 750 clusters |
| agent grouping, 100 clusters per instance | 2,000 clusters |
| agent grouping, 500 clusters per instance | 1,000 clusters |
| agent grouping, 100 per instance, without `sveltos-agent` | 10,000 clusters |

The management plane (Sveltos agents, the management kube-apiserver) runs out of memory first;
KWOI used 3.1 GiB and 0.10 cores at 10,000 clusters.

## Limitations relevant to Sveltos users

- Features that require code running *inside* managed clusters need centralized agent mode
  (push) or the hybrid applier setup (pull mode).
- Custom resources are not schema-validated (ADR 0008); Sveltos' report CRs are stored as sent.
- Sveltos Enterprise features beyond the free tiers (more than 2 pull-mode clusters or
  ClusterPromotions) were not evaluated. Agent grouping was (sections above and
  [maximal test](benchmarks/sveltos-max.md)).
