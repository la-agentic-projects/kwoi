---
name: gitops-e2e
description: Set up, run and troubleshoot KWOI's end-to-end tests with real Argo CD and Sveltos Addon Controller on a kind management cluster (environment setup, scenario and scale stages, image reload, known pitfalls). Use when asked to run or debug Argo CD/Sveltos integration, GitOps scale stages, or to validate a change against real management components.
---

# GitOps end-to-end (Argo CD, Sveltos)

Never mock GitOps results: sync/health come from Argo CD's Application status, Sveltos results
from ClusterSummary/SveltosCluster/ClassifierReport status.

## Environment

```bash
scripts/e2e.sh setup      # kind "kwoi-mgmt", KWOI in-cluster, Argo CD (pinned), git server, port-forward
scripts/e2e.sh sveltos    # Sveltos Addon Controller, centralized agent mode
scripts/e2e.sh sveltos-pull  # 2 pull-mode clusters, real sveltos-applier in kwoi-pull (hybrid)
scripts/e2e.sh flux       # Flux CD (upstream install.yaml); FLUX_CONCURRENT=N for more workers
scripts/e2e.sh kratix     # after flux: cert-manager, Kratix, S3 state store (SeaweedFS) + Flux Bucket
scripts/e2e.sh crossplane # Crossplane + provider-kubernetes + provider-helm
scripts/e2e.sh karmada    # Karmada control plane (Helm chart) + port-forward (.e2e/karmada.kubeconfig)
scripts/e2e.sh ocm        # OCM hub + klusterlet operator; hosted Klusterlets are created by the test
scripts/radar-e2e.sh      # Skyhook Radar against a local kwoi serve (no kind needed)
```

- KWOI runs in `kwoi-system` (`deploy/kwoi.yaml`); Argo CD/Sveltos reach clusters at
  `https://kwoi.kwoi-system.svc:6443/clusters/<name>`.
- The harness uses the admin API via port-forward `https://127.0.0.1:16444`
  (`KWOI_DATA_DIR=.e2e/data`). If it died: rerun `setup` (idempotent).
- After code changes: `setup` rebuilds `kwoi:dev`, loads it into kind and restarts KWOI.
  **A new KWOI pod starts without clusters** (the data dir is an `emptyDir`; identities in
  `clusters.json` survive only container restarts of the same pod, ADR 0027); stale Argo CD
  Applications/Secrets then point at missing clusters (clean them, see below).
- Git server: `kubectl -n kwoi-e2e exec deploy/git-server -c git-daemon -- sh -c 'cd /git/repo && ...'`;
  content comes from `examples/argocd/repo`. Tests reset the repo (`gitReset`).

## Run

```bash
ARGOCD_VERSION=v3.6.4 scripts/e2e.sh test -run TestArgoCDScenarios     # functional scenarios
scripts/e2e.sh test -run TestSveltos
scripts/e2e.sh test -run 'TestFlux$'; KWOI_E2E_STAGE=3 scripts/e2e.sh test -run 'TestFluxScale$'
for s in 1 2 3; do KWOI_E2E_STAGE=$s scripts/e2e.sh test -run TestArgoCDScale; done
scripts/e2e.sh test -run '^TestKratix$'; scripts/e2e.sh test -run '^TestCrossplane$'   # docs/integrations.md
KWOI_KRATIX_CLUSTERS=1000 scripts/e2e.sh test -run TestKratixScale -timeout 120m      # also KWOI_CROSSPLANE_CLUSTERS
scripts/e2e.sh tune && KWOI_E2E_STAGE=4 scripts/e2e.sh test -run TestArgoCDScale   # ~25 min
```

Stage results: `docs/benchmarks/results/*-argocd-stage<N>.json`; regenerate
`docs/benchmarks/summary.md` with `scripts/bench-summary.py`. Run long stages in the background.

Infrastructure-stack capacity test (Argo CD + ApplicationSets with podinfo, kps, ESO,
cert-manager from upstream Helm repos; needs internet from kind):

```bash
KWOI_STACK_STEPS=10,25,50 KWOI_STACK_MEMORY_LIMIT=none scripts/e2e.sh test -run TestArgoCDStack -v -timeout 4h
KWOI_STACK_MEMORY_LIMIT=6Gi KWOI_STACK_SHARDS=3 KWOI_STACK_SHARDING=round-robin ...   # sharded
```

Results `results/*-argocd-stack-*.json`, write-up docs/benchmarks/kwok-comparison.md.

Load per simulated cluster in the max tests (`GM_LOAD_OBJECTS`, `GM_LOAD_CRDS`,
`GM_LOAD_CRD_KIB`, `GM_LOAD_CHURN`, `GM_LOAD_CHURN_KIND`, `GM_LOAD_SOAK_MIN`;
`tests/e2e/gitops_load_test.go`): load goes only into the clusters a stage adds, so run
`scripts/gitops-max.sh argocd reset` before each load profile. Results `*-argocd-load-N.json`,
write-up docs/benchmarks/argocd-load.md.

Tool comparison on the same charts (`KWOI_GITOPS_TOOL=argocd|flux|sveltos`, needs Flux and
Sveltos addon-only installed; restart KWOI and controllers between runs for a clean baseline):
`KWOI_GITOPS_TOOL=flux KWOI_STACK_LABEL=stack-10-100 scripts/e2e.sh test -run TestGitOpsStack -v -timeout 10h`,
tables with `scripts/gitops-compare.py`, chart with `scripts/kwok-chart.py`
(docs/benchmarks/gitops-comparison.md, kwok-vs-kwoi.svg).

## Pitfalls (seen in practice)

- `tune` sets `resource.inclusions` (6 built-in kinds) for 1,000+ clusters; this **hides CRDs**
  from Argo CD. `setup` removes it again; run `setup` before functional scenarios.
- When patching Argo CD ConfigMaps with server-side apply, use a **dedicated field manager**
  (`--field-manager=...`). Reusing `kubectl` (the install's manager) drops the
  `app.kubernetes.io/part-of: argocd` labels and the controller crash-loops with
  "configmap argocd-cm not found".
- Deleting thousands of Applications: remove finalizers first (target clusters may be gone):
  `kubectl -n argocd get applications -o name | xargs -n 500 kubectl -n argocd patch --type merge -p '{"metadata":{"finalizers":null}}'`
- A deleted simulated cluster returns 404 for every path; Argo CD then shows
  OutOfSync/Missing (not a ComparisonError). Availability=false returns 503 and drops watches.
- Sveltos default agent mode deploys agents into managed clusters; simulated pods run no
  process, so classifier/drift detection need centralized mode (`agent.managementCluster=true`).
- Sveltos `status.ready` stays true after an outage; use `connectionStatus` (Down). Pull mode:
  the applier runs in the management cluster with `--kubeconfig` to the simulated cluster.
- Flux: no `git://` support (use the git server's HTTP port 8080, `/cgi-bin/git/repo`); it does
  not create target namespaces (repo overlays `flux/app-N` add them).
- A Docker/OrbStack VM restart restarts both kind nodes and the harness port-forward dies. KWOI
  restores its cluster identities from `clusters.json` if its pod (and `emptyDir`) survived (objects are redeployed
  by the GitOps tools); if clients report 404 "could not find the requested resource", the pod was
  recreated: rerun `setup` and the install steps.
- Argo CD at scale is bounded by its controller (≈7.6 GiB at 1,000 clusters); Sveltos
  centralized mode runs one agent pod per cluster (≈29 MiB each). Docker VM: 15.7 GiB.
- Distinguish simulator problems from management-plane limits: check `kwoi_api_requests_total`
  (non-2xx), `kwoi_watch_terminated_total`, KWOI CPU/memory vs. the controller's.

- Charts with Helm hook Jobs (kps certgen, cert-manager startupapicheck) never finish in KWOI
  (Jobs are not run): disable the hooks in the Application values. kps stays Progressing
  (DaemonSet status not simulated) – judge stack steps by Synced, not Healthy.
- Controller memory samples (every 15–20 s) miss sync spikes: a limit can be OOMKilled
  well above the largest sample. Trust the kubelet's OOMKilled status. With the stack plan
  ~400 MiB limit per cluster and shard, and use round-robin sharding.
- After a test check `kwoi get stats` with zero clusters: retained heap means a leak (the
  OpenAPI cache leak was found this way).

- kubara (`scripts/kubara-e2e.sh`, separate kind hub, KWOI and Git server as containers on the
  kind network: needs routable container IPs). `kubara cluster add` leaves placeholders (fixed
  with yq); external-dns is disabled on spokes; cloud-provider-kind runs without sudo
  (`--enable-lb-port-mapping=false`). Size the hub: 25 spokes need about 16Gi for the Argo CD
  controller, 4Gi repo-server, more than 128Mi redis. Argo CD's cluster `connectionState` stays
  `Successful` during an outage (watch apps instead); resource trees live only in redis and are
  rewritten only on change, so after a redis restart static apps return "cache: key is missing".

## Diagnose

```bash
curl -sk https://127.0.0.1:16444/metrics | grep -E '^kwoi_(api_requests_total|watch_)'
kubectl --context kind-kwoi-mgmt -n argocd logs argocd-application-controller-0 --since=5m | grep -i error
kubectl --context kind-kwoi-mgmt -n projectsveltos logs deploy/addon-controller --since=5m | grep -i error
KWOI_DATA_DIR=.e2e/data bin/kwoi kubeconfig <cluster> > c.kubeconfig
kubectl --kubeconfig c.kubeconfig --server https://127.0.0.1:16444/clusters/<cluster> get all -A
```
- Kratix: GitStateStore with basic auth needs HTTPS, so the e2e setup uses a BucketStateStore
  (SeaweedFS). Flux in the management cluster replaces the per-worker Flux: two Kustomizations
  per Destination (`destinations/<cluster>/dependencies` and `/resources`) from one Bucket source.
- Crossplane: `kubectl wait provider/...` resolves to Flux's Provider kind when Flux is installed;
  use `providers.pkg.crossplane.io/...`. provider-helm names the Helm release after the managed
  resource.
- Karmada: install the chart without `helm --wait` (its static-resource Job deletes itself and
  Helm 4 waits forever); the Cluster API is an APIService (karmada-aggregated-apiserver), not a
  CRD. Members are removed at ~3/s, so cleanup of 1,000 members takes ~5.5 min.
- OCM hosted mode with hub = hosting cluster: `clusteradm join` waits for a klusterlet operator it
  never installs; use the klusterlet chart (`klusterlet.create=false`) plus one SingletonHosted
  Klusterlet per cluster. During an outage the agent reports Available=False
  (ManagedClusterKubeAPIServerUnavailable), not Unknown. A Klusterlet's finalizer needs its
  managed cluster reachable: restore availability before deleting.
- Don't edit scripts/e2e.sh while a run uses it: bash reads scripts incrementally.
