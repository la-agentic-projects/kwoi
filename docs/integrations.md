# Integrations: which multi-cluster tools work with KWOI

KWOI simulates the Kubernetes API of many clusters; pods have a status but run no process. A tool
therefore works with KWOI when it manages clusters **from outside, through their API** (push, or a
puller that runs in the management cluster). It does not work where it needs **its own agent
running inside each managed cluster**.

Every "tested" entry below has an end-to-end test in [tests/e2e](../tests/e2e/) that runs the
unmodified tool in the kind management cluster of `scripts/e2e.sh` and checks the result in the
simulated clusters' APIs. Entries without a test say so.

## Matrix

| Tool | Status | What was tested | Test |
|---|---|---|---|
| Argo CD | ✅ tested | sync, health, self-heal, sharding, ApplicationSets; up to 4,000 clusters | `TestArgoCDScenarios`, `TestArgoCDMax` ([docs/gitops.md](gitops.md), [argocd-max](benchmarks/argocd-max.md)) |
| Flux | ✅ tested | Kustomization and HelmRelease with `spec.kubeConfig`, drift detection, sharding; up to 15,000 clusters | `TestFlux`, `TestFluxMax` ([docs/flux.md](flux.md), [flux-max](benchmarks/flux-max.md)) |
| Sveltos | ✅ tested (centralized), 🟡 local / pull mode | add-ons, drift detection, classifier, rollouts, grouping, sharding; up to 10,000 clusters. Local and pull mode deploy, but their in-cluster drift detection cannot run | `TestSveltos*` ([docs/sveltos.md](sveltos.md), [sveltos-max](benchmarks/sveltos-max.md)) |
| **Kratix** | ✅ tested | simulated clusters as Destinations; Promise dependencies to every Destination; resource request through a real pipeline Job, scheduled to one Destination; deletion; 1,000 Destinations | `TestKratix`, `TestKratixScale` (below) |
| **Crossplane** provider-kubernetes, provider-helm | ✅ tested | one ClusterProviderConfig per simulated cluster; Object create, drift revert, delete; Helm release of podinfo and uninstall; 1,000 clusters | `TestCrossplane`, `TestCrossplaneScale` (below) |
| Crossplane cloud providers (AWS, GCP, Azure …) | ❌ not a fit | they talk to cloud APIs, not to a Kubernetes cluster | – |
| Open Cluster Management | not tested | the klusterlet normally runs in each managed cluster (❌); its hosted mode runs it outside and may work | – |
| Karmada | not tested | push mode works through the member cluster's API and may work; pull mode needs an agent in each cluster (❌) | – |
| Rancher Fleet | ❌ not a fit | needs the fleet-agent inside each downstream cluster | – |
| MultiKueue | not tested | the worker clusters' Kueue must admit workloads; that would have to be simulated | – |
| Cluster UIs (Skyhook Radar, Headlamp, Lens, k9s) | not tested | read-only clients of the API; whether they handle thousands of contexts was not evaluated | – |

## Kratix (measured 2026-12-30)

**Setup** (`scripts/e2e.sh setup && scripts/e2e.sh flux && scripts/e2e.sh kratix`): cert-manager
v1.22.0, Kratix from the release manifest (rolling `latest` release of 2026-12-30, image
`syntasso/kratix-platform@sha256:f3ec6c0a…`), Flux v2.10.2, and an S3 bucket as
BucketStateStore (single-node SeaweedFS 4.59, [examples/kratix/state-store.yaml](../examples/kratix/state-store.yaml)).

**How simulated clusters become Destinations:** Kratix writes every Destination's documents to
`destinations/<cluster>/dependencies` and `…/resources` in the bucket. Flux in the management
cluster reads the bucket (one `Bucket` source) and applies both paths to the simulated cluster
with two Kustomizations per cluster (`spec.kubeConfig.secretRef`). This replaces the Flux
instance that would normally run inside each worker cluster.

**`TestKratix`** (3 simulated clusters, 4/4 passed):

1. Destinations become `Ready`, their Flux Kustomizations `Ready`.
2. A Promise with dependencies (Namespace + ConfigMap) is `Available`, and the dependencies exist
   in all 3 simulated clusters.
3. A resource request (`Demo`) runs the Promise's pipeline as a real Job in the management
   cluster (busybox writing a ConfigMap); Kratix schedules the output to exactly one Destination,
   where it appears; the request reports `ConfigureWorkflowCompleted` and `WorksSucceeded`.
4. Deleting the request removes the ConfigMap from that simulated cluster.

**`TestKratixScale`** (one Promise with dependencies to N Destinations):

| Destinations | Registered in | Dependencies in every cluster after | Kratix controller | Flux kustomize-controller |
|---:|---:|---:|---:|---:|
| 100 | 3 s | 24 s | – | 132 MiB / 1.00 core |
| 1,000 | 46 s | 485 s | 65 MiB / 0.00 cores | 184 MiB / 1.00 core |

With 1,000 Destinations Flux reconciles 2,000 Kustomizations; its kustomize-controller ran at its
upstream CPU limit of 1 core (default `--concurrent` 4), while Kratix used 65 MiB. The 485 s are
therefore probably bounded by Flux, not by Kratix; a run with a higher Flux limit or more
concurrency was not made. Memory is a single sample after the stage (the 100 run predates the
Kratix namespace in the sampler).

## Crossplane (measured 2026-12-30)

**Setup** (`scripts/e2e.sh setup && scripts/e2e.sh crossplane`): Crossplane 2.5.0 (Helm chart),
provider-kubernetes v1.5.0, provider-helm v1.6.0, namespaced managed resources
(`kubernetes.m.crossplane.io`, `helm.m.crossplane.io`). Each simulated cluster is one
`ClusterProviderConfig` per provider with its kubeconfig in a Secret.

**`TestCrossplane`** (2 simulated clusters, 5/5 passed):

1. provider-kubernetes `Object`s (Namespace + ConfigMap) per cluster become `Ready` and `Synced`;
   each simulated cluster holds its own content.
2. A ConfigMap changed by hand in the simulated cluster is reverted at the next reconcile (the
   test triggers the reconcile with an annotation instead of waiting for the poll interval).
3. Deleting the `Object` deletes the ConfigMap in the simulated cluster.
4. provider-helm `Release` of podinfo 7.1.0 (`replicaCount: 2`) becomes `Ready`; the Deployment
   has 2 of 2 replicas available in each simulated cluster. provider-helm names the Helm release
   after the managed resource (`<name>`, not `podinfo`).
5. Deleting the `Release` uninstalls podinfo from the simulated cluster.

**`TestCrossplaneScale`** (one ClusterProviderConfig and one Object per cluster):

| Clusters | All Objects `Ready`, ConfigMap in every cluster | provider-kubernetes |
|---:|---:|---:|
| 100 | 4 s | 102 MiB / 0.06 cores |
| 1,000 | 61 s | 645 MiB / 0.47 cores |

## Not tested

- Kratix with a Git state store (it accepts basic auth only over HTTPS; the e2e Git server is
  plain HTTP), Kratix compound Promises, health checks.
- Crossplane Compositions (XRDs with functions) that fan out to many clusters, and drift
  correction without a triggered reconcile.
- More than 1,000 clusters for Kratix and Crossplane, and the tools in the matrix marked
  "not tested".

## Reproduction

```bash
scripts/e2e.sh setup && scripts/e2e.sh flux && scripts/e2e.sh kratix && scripts/e2e.sh crossplane
scripts/e2e.sh test -run '^TestKratix$'
scripts/e2e.sh test -run '^TestCrossplane$'
KWOI_KRATIX_CLUSTERS=1000 scripts/e2e.sh test -run '^TestKratixScale$' -timeout 120m
KWOI_CROSSPLANE_CLUSTERS=1000 scripts/e2e.sh test -run '^TestCrossplaneScale$' -timeout 120m
```

Versions: `CERT_MANAGER_VERSION`, `KRATIX_MANIFEST`, `CROSSPLANE_VERSION`,
`PROVIDER_KUBERNETES_VERSION`, `PROVIDER_HELM_VERSION` (see `scripts/e2e.sh`).
