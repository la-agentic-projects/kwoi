# Flux CD integration

Date: 2026-12-22. Flux v2.10.2 (upstream `install.yaml`, unmodified; kustomize-controller
v1.10.3) on the kind management cluster `kwoi-mgmt`, managing KWOI-simulated clusters served by
the in-cluster KWOI (`deploy/kwoi.yaml`). Every result was read from Flux status conditions
(`Ready`) and from the simulated clusters' API.

## How Flux reaches simulated clusters

Flux runs only in the management cluster. Each simulated cluster gets a kubeconfig Secret
(key `value`) in `flux-system`; `Kustomization` and `HelmRelease` objects target it with
`spec.kubeConfig.secretRef`. No Flux controller runs inside a simulated cluster.

```mermaid
flowchart LR
  subgraph mgmt["kind management cluster"]
    git["Git server<br>smart HTTP"]
    subgraph flux["flux-system"]
      src["source-controller<br>GitRepository kwoi-repo"]
      ctl["kustomize-controller, helm-controller<br>Kustomization, HelmRelease"]
      sec["Secret cluster-00001-kubeconfig<br>key value"]
    end
    subgraph kwoi["KWOI pod"]
      c1["simulated cluster<br>cluster-00001"]
    end
  end
  git --> src -- "artifact" --> ctl
  ctl -- "spec.kubeConfig.secretRef" --> sec
  ctl -- "apply, health checks<br>kwoi.kwoi-system.svc:6443/clusters/cluster-00001" --> c1
```

- Source: `GitRepository` on the e2e Git server over smart HTTP
  (`http://git-server.kwoi-e2e.svc:8080/cgi-bin/git/repo`). Flux does not support `git://`, so
  the Git server got a `git http-backend` sidecar next to the git daemon used by Argo CD.
- Flux does not create target namespaces for Kustomizations. The repository's
  `flux/app-N` overlays add a Namespace and reference the plain manifests in `apps/app-N`.
- Examples: [examples/flux/](../examples/flux/).

## Scenarios (`TestFlux`, 8/8 pass)

| Scenario | Result |
|---|---|
| Initial sync with health checks (`wait: true`, kstatus) | Ready after 6 s, Deployment 3/3 ready in the simulated cluster |
| Manifest update in Git (replicas 3 → 5) | Applied and healthy 6 s after the source fetched the commit |
| Drift correction (replicas changed in the simulated cluster) | Reverted by the next reconciliation (1 s after a requested reconcile) |
| Pruning (Service removed from Git) | Deleted from the simulated cluster |
| `dependsOn` | Dependent Kustomization stays `DependencyNotReady` and applies nothing until the dependency is Ready (dependency requeue ~30 s) |
| HelmRelease install, upgrade, uninstall (chart from the GitRepository) | Release Secrets `sh.helm.release.v1.web.v1/v2` stored in the simulated cluster; uninstall removes the workload |
| Cluster unavailable (API answers 503) and recovery | `Ready=False ReconciliationFailed` ("the server is currently unable to handle the request"), `Ready=True` after recovery |
| Cluster deleted (404 for every path) | `Ready=False ReconciliationFailed`; deleting the Kustomization completes despite the missing cluster |

No KWOI changes were needed.

## Scale stages (`TestFluxScale`)

One remote Kustomization (`./flux/app-0`: Namespace, ConfigMap, Deployment with 3 replicas,
Service; `wait: true`) per simulated cluster, default Flux settings (kustomize-controller
`--concurrent=4`). Time is measured from registration until every Kustomization reports
`Ready=True`. Raw results: `docs/benchmarks/results/*-flux-stage*.json`.

| Stage | Clusters | All Ready | Flux pods MiB | kustomize-controller MiB / CPU | KWOI working set / CPU |
|---|---|---|---|---|---|
| 1 | 1 | 10.0 s | 285 | 87 / 0.009 | 61 MiB / 0.002 |
| 2 | 10 | 20.1 s | 261 | 85 / 0.018 | 66 MiB / 0.007 |
| 3 | 100 | 130.4 s | 240 | 99 / 0.033 | 79 MiB / 0.007 |
| 4 | 1,000 | 1,311 s (21.9 min) | 361 | 203 / **1.000** | 140 MiB / 0.057 |

**Limiting component at 1,000 clusters: the kustomize-controller.** It ran at exactly its CPU
limit from the upstream install (`limits.cpu: 1`, `--concurrent=4`) and reconciled a steady
~47 Kustomizations per minute (240 Ready after 5 min, 712 after 15 min). KWOI used 0.057 cores
and 140 MiB for 1,000 clusters with 26,000 objects. The obvious levers are a higher CPU limit,
more workers (`FLUX_CONCURRENT`) or sharding (`sharding.fluxcd.io/key`). Their effect has not
been measured yet.

Simulator API errors during stage 4: 4,000 `404 get`, the normal "does it exist" checks
before server-side apply creates objects. 6,237 requests went to unknown clusters, from
Kustomizations of an earlier run that was aborted by a Docker VM restart. They were retried
until the test's cleanup removed them. No 5xx.

Reproduction:
```bash
scripts/e2e-argocd.sh setup && scripts/e2e-argocd.sh flux
scripts/e2e-argocd.sh test -run 'TestFlux$'
for s in 1 2 3 4; do KWOI_E2E_STAGE=$s scripts/e2e-argocd.sh test -run 'TestFluxScale$'; done
FLUX_CONCURRENT=20 scripts/e2e-argocd.sh flux   # optional: more kustomize/helm workers
```
