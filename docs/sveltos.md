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
  369 s. So for ConfigMap content changes, `maxUpdate` limited the status bookkeeping more than
  delivery to clusters. This is a measured observation, not yet compared with real clusters.
- **Sharding** (`SVELTOS_SHARDS=2`, annotation `sharding.projectsveltos.io/key`): the
  shard-controller started one addon-controller, classifier-manager and sc-manager per shard
  (13 pods). Clusters were split 50/50 and all were provisioned. At 100 clusters this costs
  +436 MiB without a measurable time benefit.
- **Profile spec change conflicts**: switching `policyRefs` from one ConfigMap to another with
  the same resources (`SVELTOS_UPDATE=spec`) is rejected by Sveltos' conflict
  detection: "A conflict was detected while deploying resource Namespace:/scale-web ... deployed
  because of ConfigMap default/scale-web-policy". Sveltos decides this from annotations on the
  deployed resources, so this is most likely Sveltos behavior. It is not yet verified against a
  real cluster (result `20261222T001836Z-sveltos-stage1.json`, `success: false`).

Reproduction:
```bash
scripts/e2e-argocd.sh setup
SVELTOS_PROFILE=addon-only scripts/e2e-argocd.sh sveltos
for s in 1 2 3 4; do KWOI_E2E_STAGE=$s scripts/e2e-argocd.sh test -run 'TestSveltosScale$'; done
SVELTOS_SHARDS=2 KWOI_E2E_STAGE=3 scripts/e2e-argocd.sh test -run 'TestSveltosScale$'
```

## Limitations relevant to Sveltos users

- Features that require code running *inside* managed clusters need centralized agent mode.
- Custom resources are not schema-validated (ADR 0008); Sveltos' report CRs are stored as sent.
- Sveltos pull mode and Sveltos Enterprise features were not evaluated.
