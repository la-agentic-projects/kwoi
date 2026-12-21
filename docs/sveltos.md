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
(Enterprise, `agent-clusters-per-instance`) for this. Larger Sveltos stages were therefore not
attempted. The simulator itself was not a limiting factor.

## Limitations relevant to Sveltos users

- Features that require code running *inside* managed clusters need centralized agent mode.
- Custom resources are not schema-validated (ADR 0008); Sveltos' report CRs are stored as sent.
- Sveltos pull mode and Sveltos Enterprise features were not evaluated.
