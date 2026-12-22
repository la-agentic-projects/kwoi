---
name: gitops-e2e
description: Set up, run and troubleshoot KWOI's end-to-end tests with real Argo CD and Sveltos Addon Controller on a kind management cluster (environment setup, scenario and scale stages, image reload, known pitfalls). Use when asked to run or debug Argo CD/Sveltos integration, GitOps scale stages, or to validate a change against real management components.
---

# GitOps end-to-end (Argo CD, Sveltos)

Never mock GitOps results: sync/health come from Argo CD's Application status, Sveltos results
from ClusterSummary/SveltosCluster/ClassifierReport status.

## Environment

```bash
scripts/e2e-argocd.sh setup      # kind "kwoi-mgmt", KWOI in-cluster, Argo CD (pinned), git server, port-forward
scripts/e2e-argocd.sh sveltos    # Sveltos Addon Controller, centralized agent mode
scripts/e2e-argocd.sh sveltos-pull  # 2 pull-mode clusters, real sveltos-applier in kwoi-pull (hybrid)
scripts/e2e-argocd.sh flux       # Flux CD (upstream install.yaml); FLUX_CONCURRENT=N for more workers
```

- KWOI runs in `kwoi-system` (`deploy/kwoi.yaml`); Argo CD/Sveltos reach clusters at
  `https://kwoi.kwoi-system.svc:6443/clusters/<name>`.
- The harness uses the admin API via port-forward `https://127.0.0.1:16444`
  (`KWOI_DATA_DIR=.e2e/data`). If it died: rerun `setup` (idempotent).
- After code changes: `setup` rebuilds `kwoi:dev`, loads it into kind and restarts KWOI.
  **KWOI state is in memory: a restart deletes all simulated clusters**; stale Argo CD
  Applications/Secrets then point at missing clusters (clean them, see below).
- Git server: `kubectl -n kwoi-e2e exec deploy/git-server -c git-daemon -- sh -c 'cd /git/repo && ...'`;
  content comes from `examples/argocd/repo`. Tests reset the repo (`gitReset`).

## Run

```bash
ARGOCD_VERSION=v3.6.4 scripts/e2e-argocd.sh test -run TestArgoCDScenarios     # functional scenarios
scripts/e2e-argocd.sh test -run TestSveltos
scripts/e2e-argocd.sh test -run 'TestFlux$'; KWOI_E2E_STAGE=3 scripts/e2e-argocd.sh test -run 'TestFluxScale$'
for s in 1 2 3; do KWOI_E2E_STAGE=$s scripts/e2e-argocd.sh test -run TestArgoCDScale; done
scripts/e2e-argocd.sh tune && KWOI_E2E_STAGE=4 scripts/e2e-argocd.sh test -run TestArgoCDScale   # ~25 min
```

Stage results: `docs/benchmarks/results/*-argocd-stage<N>.json`; regenerate
`docs/benchmarks/summary.md` with `scripts/bench-summary.py`. Run long stages in the background.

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
- A Docker/OrbStack VM restart restarts both kind nodes: KWOI loses all simulated clusters and
  the harness port-forward dies. Symptom: every client reports 404 "could not find the requested
  resource". Rerun `setup` and the install steps.
- Argo CD at scale is bounded by its controller (≈7.6 GiB at 1,000 clusters); Sveltos
  centralized mode runs one agent pod per cluster (≈29 MiB each). Docker VM: 15.7 GiB.
- Distinguish simulator problems from management-plane limits: check `kwoi_api_requests_total`
  (non-2xx), `kwoi_watch_terminated_total`, KWOI CPU/memory vs. the controller's.

## Diagnose

```bash
curl -sk https://127.0.0.1:16444/metrics | grep -E '^kwoi_(api_requests_total|watch_)'
kubectl --context kind-kwoi-mgmt -n argocd logs argocd-application-controller-0 --since=5m | grep -i error
kubectl --context kind-kwoi-mgmt -n projectsveltos logs deploy/addon-controller --since=5m | grep -i error
KWOI_DATA_DIR=.e2e/data bin/kwoi kubeconfig <cluster> > c.kubeconfig
kubectl --kubeconfig c.kubeconfig --server https://127.0.0.1:16444/clusters/<cluster> get all -A
```
