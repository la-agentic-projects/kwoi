# Integrations: which multi-cluster tools work with KWOI

KWOI simulates the Kubernetes API of many clusters; pods have a status but run no process. A tool
therefore works with KWOI when it manages clusters **from outside, through their API** (push, or a
puller that runs in the management cluster). It does not work where it needs **its own agent
running inside each managed cluster**.

Every "tested" entry below has an end-to-end test that runs the unmodified tool, in the kind
management cluster of `scripts/e2e.sh` ([tests/e2e](../tests/e2e/)) or, for Radar, next to a local
`kwoi serve` ([tests/radar](../tests/radar/); Freelens runs its own UI tests), and checks the result in the simulated clusters'
APIs. Entries without a test say so.

## Matrix

| Tool | Status | What was tested | Test |
|---|---|---|---|
| Argo CD | ✅ tested | sync, health, self-heal, sharding, ApplicationSets; up to 4,000 clusters | `TestArgoCDScenarios`, `TestArgoCDMax` ([docs/gitops.md](gitops.md), [argocd-max](benchmarks/argocd-max.md)) |
| Flux | ✅ tested | Kustomization and HelmRelease with `spec.kubeConfig`, drift detection, sharding; up to 15,000 clusters | `TestFlux`, `TestFluxMax` ([docs/flux.md](flux.md), [flux-max](benchmarks/flux-max.md)) |
| Sveltos | ✅ tested (centralized), 🟡 local / pull mode | add-ons, drift detection, classifier, rollouts, grouping, sharding; up to 10,000 clusters. Local and pull mode deploy, but their in-cluster drift detection cannot run | `TestSveltos*` ([docs/sveltos.md](sveltos.md), [sveltos-max](benchmarks/sveltos-max.md)) |
| **Kratix** | ✅ tested | simulated clusters as Destinations; Promise dependencies to every Destination; resource request through a real pipeline Job, scheduled to one Destination; deletion; 1,000 Destinations | `TestKratix`, `TestKratixScale` (below) |
| **Crossplane** provider-kubernetes, provider-helm | ✅ tested | one ClusterProviderConfig per simulated cluster; Object create, drift revert, delete; Helm release of podinfo and uninstall; 1,000 clusters | `TestCrossplane`, `TestCrossplaneScale` (below) |
| Crossplane cloud providers (AWS, GCP, Azure …) | ❌ not a fit | they talk to cloud APIs, not to a Kubernetes cluster | – |
| **Karmada** (Push mode) | ✅ tested | simulated clusters as Push members; health and node summaries; label-based propagation with aggregated status; weighted replica division; OverridePolicy; outage; deletion; 1,000 members | `TestKarmada`, `TestKarmadaScale` (below) |
| Karmada (Pull mode) | ❌ not a fit | karmada-agent runs inside each member cluster | – |
| **Open Cluster Management** (hosted mode) | ✅ tested, hybrid | klusterlet agent per simulated cluster in the management cluster (hosted mode, by OCM's design); registration, ManifestWork with status feedback, Placement, outage, deletion | `TestOCMHosted`, `TestOCMHostedScale` (below) |
| Open Cluster Management (default mode) | ❌ not a fit | the klusterlet runs inside each managed cluster | – |
| **Skyhook Radar** | ✅ tested | dashboard, issues and read-only MCP tools show KWOI's simulated failures (image pulls, unreachable nodes, outages); Helm view; context switches; sweep through 1,000 contexts | `TestRadar`, `TestRadarFleetSweep` (below) |
| **Headlamp** (backend) | ✅ tested | cluster list from a kubeconfig with 1,000 contexts, per-cluster proxy, Helm release list; the browser views were not driven | `TestHeadlamp` (below) |
| Rancher Fleet | ❌ not a fit | needs the fleet-agent inside each downstream cluster | – |
| MultiKueue | ❌ not a fit (default), hybrid not tested | each worker must run its own Kueue ("acts like a standalone Kueue cluster"), and Kueue relies on admission webhooks, which KWOI never calls. A hybrid with one Kueue per worker in the management cluster (like OCM hosted mode) was not tried | – |
| **Freelens** | ✅ tested | Freelens' own Playwright UI tests (`cluster-pages`, unmodified) against a simulated cluster: catalog, sidebar, every common cluster page, namespace and pod created in the editor and deleted from the context menu; also with 1,000 contexts in the catalog. Found two missing API types in KWOI (fixed) | `scripts/freelens-e2e.sh` (below) |
| **kubara** | ✅ tested | kubara's own local flow (`init`, `cluster add`, `generate`, `bootstrap`) with a real kind hub and simulated spokes: 9 platform apps per spoke synced by the hub's Argo CD, kubara's credential rotator minting tokens in the spokes, self-heal, outage; 3 and 25 spokes. Platform services in the spokes are deployed but do not run | `scripts/kubara-e2e.sh` (below) |
| ConfigHub | not tested yet | candidate: the `cub kubara` plugin ([confighub/kubara-confighub](https://github.com/confighub/kubara-confighub)) hands a kubara hub to ConfigHub, whose Argo CD then delivers approved releases per cluster; would run on the kubara hub with simulated spokes. Needs a ConfigHub organization | – |
| k9s | not tested | interactive terminal client of the same APIs Radar, Headlamp and Freelens use | – |

## Kratix (measured 2026-12-30)

![Kratix: simulated clusters as Destinations](diagrams/kratix-setup.png)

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

![Crossplane: providers manage simulated clusters](diagrams/crossplane-setup.png)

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

## Karmada (measured 2026-12-30)

![Karmada: simulated clusters join in Push mode](diagrams/karmada-setup.png)

**Setup** (`scripts/e2e.sh setup && scripts/e2e.sh karmada`): one Karmada v1.19.2 control plane
from the release Helm chart (its own kube-apiserver and etcd in `karmada-system`; the harness
reaches it through a port-forward). Each simulated cluster joins in **Push** mode: a `Cluster`
object with the cluster's in-cluster endpoint and a Secret with its token and CA, as
`karmadactl join` would create them (without the member-side ServiceAccount it also creates).
`helm --wait` is not used: the chart's `karmada-static-resource` Job deletes itself 10 s after it
finished and Helm 4 then waits for it forever.

**`TestKarmada`** (3 simulated clusters, 6/6 passed):

1. Members become `Ready`; `status.nodeSummary` reports 3 of 3 ready nodes, `kubernetesVersion`
   is set (Karmada's cluster-status controller reads them from the simulated clusters).
2. A Deployment with a PropagationPolicy (label selector `env=prod`) runs 2/2 in both prod
   clusters and not in the dev cluster; Karmada aggregates 4 ready replicas.
3. `Divided` / `Weighted` replica scheduling (weights 1:2) puts 2 and 4 of 6 replicas into two
   clusters.
4. An OverridePolicy replaces the image tag in one member only.
5. A simulated outage turns the member `Ready=False` (after 36 s), recovery `Ready` again (40 s).
6. Deleting the Deployment removes it from the members.

**`TestKarmadaScale`** (N members, one Deployment propagated to all):

| Members | All `Ready` after | Deployment ready in every member after | karmada-apiserver | karmada-controller-manager | etcd |
|---:|---:|---:|---:|---:|---:|
| 100 | 21 s | 21 s | 335 MiB / 0.20 cores | 103 MiB / 0.13 cores | 66 MiB |
| 1,000 | 202 s | 204 s | 1,394 MiB / 0.33 cores | 704 MiB / 0.29 cores | 188 MiB |

The 1,000 run was made twice (202/204 s and 201/204 s); the first run failed only in its cleanup
(timeout 5 min). Karmada removes members at about 3 per second (5 min 28 s for 1,000), so the
cleanup timeout now grows with the member count. Memory is one sample after the stage.

## Open Cluster Management, hosted mode (measured 2026-12-30)

![Open Cluster Management in hosted mode](diagrams/ocm-setup.png)

**Setup** (`scripts/e2e.sh setup && scripts/e2e.sh ocm`): OCM v1.4.0. `clusteradm init` installs
the hub into the management cluster; the klusterlet operator (Helm chart `ocm/klusterlet`, without
a Klusterlet) runs in the same cluster, which is therefore also the hosting cluster. Each
simulated cluster gets a Klusterlet in `SingletonHosted` mode, as the chart's Hosted mode creates
it: namespace `klusterlet-<cluster>` with the hub bootstrap kubeconfig and the simulated cluster's
kubeconfig. Its agent (registration and work in one pod) runs in that namespace and talks to the
simulated cluster through its API. This is a **hybrid**: one real agent pod per managed cluster,
which is how OCM's hosted mode works. `clusteradm join --mode hosted` is not used: with hub and
hosting cluster in one cluster it waits for a klusterlet operator it does not install. The test
accepts clusters as `clusteradm accept` does (approves the CSRs, sets `hubAcceptsClient`).

This integration found a KWOI defect: the klusterlet operator installs its CRDs into the managed
cluster with protobuf request bodies, which KWOI rejected (fixed, [ADR 0008 amendment](adr/0008-custom-resources.md)).

**`TestOCMHosted`** (3 simulated clusters, 5/5 passed):

1. Clusters register, are accepted, become `Joined` and `Available`; the hub shows Kubernetes
   v1.37.0 and the CPU capacity of the simulated nodes. The agent's namespace exists in the
   simulated cluster.
2. A ManifestWork (Namespace, ConfigMap, Deployment with 2 replicas) is `Applied` and `Available`
   in every cluster, with status feedback `readyReplicas=2` from the simulated Deployment.
3. A Placement with a label predicate (`env=prod`) decides for exactly the two prod clusters.
4. A simulated outage: the agent reports `Available=False` with reason
   `ManagedClusterKubeAPIServerUnavailable` (503 from the simulated API server, after 57 s);
   recovery `Available=True` (33 s).
5. Deleting the ManifestWork removes its resources from the simulated cluster.

**`TestOCMHostedScale`** (one ManifestWork per cluster):

| Clusters | Registered and available after | ManifestWorks available with feedback after | Agents (all) | Per cluster | Hub and operators |
|---:|---:|---:|---:|---:|---:|
| 10 | 25 s | 60 s | 236 MiB / 0.03 cores | 23.6 MiB | 322 MiB |
| 50 | 330 s | 95 s | 1,365 MiB / 0.11 cores | 27.3 MiB | 345 MiB |

Registration time includes the test's sequential CSR approval per cluster. The agents' memory
grows linearly with the cluster count (one pod each), unlike the push-based tools above; 50
clusters was the largest run.

## Skyhook Radar (measured 2026-12-30)

![Skyhook Radar against simulated clusters](diagrams/radar-setup.png)

**Setup** (`scripts/radar-e2e.sh`): Radar v1.25.1 (release binary, checksum verified) runs
locally against a local `kwoi serve`, with a kubeconfig that has one context per simulated
cluster; no management cluster. The test drives Radar's HTTP API and its read-only MCP endpoint
(`/mcp-readonly`), which back the dashboard and AI agents.

**`TestRadar`** (3 simulated clusters, 7/7 passed):

1. The dashboard shows the simulated cluster (version, 3 ready nodes, pod counts).
2. A Deployment whose image pull fails (KWOI workload fault `failingImages`) is a critical
   `image_pull_failed` issue; the healthy Deployment is not.
3. An unreachable node (`notReadyNodes: 1`) appears as `node_not_ready` and in the node counts,
   and disappears after recovery.
4. A simulated outage sets Radar's `apiUnreachableSince` (Radar probes `/version` every 15 s,
   5 s while failing); recovery clears it.
5. The Helm view lists a podinfo 7.1.0 release installed with the Helm CLI as deployed and healthy.
6. MCP: `tools/list` has `issues`, `diagnose`, `list_resources`; `issues` reports the failing
   Deployment and `diagnose` carries the pod's simulated pull error.
7. Switching the context to another cluster shows that cluster only (no issue of the first), and
   switching back shows the issue again.

**`TestRadarFleetSweep`**: Radar switches through every context and must find exactly the
clusters with a failing image (random, seed 1).

| Contexts | Faulty | Found | Radar ready after start | Sweep | Switch call p50 / p95 / max | Radar RSS |
|---:|---:|---:|---:|---:|---:|---:|
| 100 | 5 | 5, no false positive | 0.5 s | 14 s | 125 / 127 / 131 ms | 124 MiB |
| 1,000 | 20 | 20, no false positive | 0.5 s | 217 s | 187 / 191 / 215 ms | 148 MiB |

Radar shows one cluster at a time; the sweep is what a person or an agent does to check a fleet
with it.

## Headlamp (measured 2026-12-30)

![Headlamp backend in the management cluster](diagrams/headlamp-setup.png)

**Setup**: the Headlamp v0.47.0 container (`ghcr.io/headlamp-k8s/headlamp`) runs as a Deployment
in the management cluster with one kubeconfig for all simulated clusters (a shared CA file keeps
1,000 contexts inside one Secret) and `-enable-helm`. Headlamp's views run in the browser; the
test checks the backend through the management cluster's service proxy.

**`TestHeadlamp`** (4/4 passed with 3 and with 1,000 contexts, `KWOI_HEADLAMP_CLUSTERS`):
`/config` lists every context; the proxy answers each cluster with its own objects and reaches
all 1,000 clusters (one request each, 3.0 s in sequence); the Helm release list shows podinfo
7.1.0 in one cluster and nothing in another. Backend memory: 16 MiB with 3, 29 MiB with 1,000
contexts.

## Freelens (measured 2026-12-30)

![Freelens runs its own UI tests against a simulated cluster](diagrams/freelens-setup.png)

**Setup**: Freelens v2.2.0 built from source (Node v24.24.0 and pnpm in `.e2e-tools/`), its
Playwright tests `integration/__tests__/cluster-pages.tests.ts` run unchanged against a local
`kwoi serve`. Two harness adaptations, both outside the tests: the tests read the kubeconfig
directory from the OS user database (`os.userInfo().homedir`) and would use the real
`~/.kube/config`, so the local build reads it from `FREELENS_KUBE_DIR` (one line in
`setup-user-directory-paths.injectable.ts`); and the tests gate on `kind get kubeconfig`, so a
`kind` shim prints the context `kind-freelens`, which points at KWOI.

**Result**: 4/4 passed (1 skipped upstream with `it.skip`), no retries, 22 s; with 1,000
contexts in the catalog (one kubeconfig, the other 999 sorted after the test context, since the
catalog table is virtualized and the test clicks the row) 4/4 in 23 s, KWOI 175 MiB.

**Found in KWOI** (fixed, reference-tested, see [compatibility](compatibility.md)): the first run
failed on the "Validating Admission Policies" page, which Freelens hides when the cluster does not
serve `validatingadmissionpolicies`; the next on "Certificate Signing Requests". KWOI now serves
the four admission policy types and CertificateSigningRequests (with `/approval`).

## kubara (measured 2026-12-30)

![kubara: a real kind hub manages simulated spokes](diagrams/kubara-setup.png)

**Setup** (`scripts/kubara-e2e.sh setup`, then `spokes N`): kubara v0.19.0 (release binary,
checksum verified). `kubara init --local` and `bootstrap --local` create the hub as kubara does
it: a kind cluster with Argo CD, OpenBao, External Secrets, Traefik and kubara's
`cluster-credential-rotator` (CronJob every 3 minutes). KWOI and a Git server run as containers
on the kind network. Each spoke is a simulated cluster added with `kubara cluster add`,
`generate` and `bootstrap <spoke>`, so the hub's ApplicationSets deploy kubara's platform
services (cert-manager, External Secrets, kyverno and its policies, Traefik, Loki, kube-prometheus-stack,
oauth2-proxy, …) into it, and the rotator replaces the onboarding token with its own
ServiceAccount token. Adaptations, all outside kubara's code: `cluster add` leaves placeholders
(DNS name, SSO, Terraform) that the script fills with `yq`; external-dns is disabled on spokes
(its webhook provider needs an image); cloud-provider-kind runs without sudo
(`--enable-lb-port-mapping=false`). The container IPs must be routable from the host (Linux,
OrbStack).

**`TestKubara`** (7 subtests; 7/7 with 3 spokes; with 25 spokes 6/7 in the full run, and check 3 passed when re-run alone after the fix below):

1. The rotator's credentials: rotation status `ready`, Argo CD's cluster secret points at KWOI
   with a token that is not the onboarding token, the agent ServiceAccount and binding exist in
   the spoke, and the token works.
2. All platform apps are `Synced` (27 with 3 spokes, 225 with 25). The cert-manager sync waits
   on every spoke for a ClusterIssuer to become Healthy, which needs cert-manager running inside
   the spoke; the test counts these waits (3 and 22) and reports them, it does not hide them.
3. Resource health in Argo CD for up to 10 spokes: Deployments, StatefulSets, DaemonSets, Jobs,
   Pods, Services and PVCs are Healthy; only resources reconciled by a controller inside the
   spoke (Certificate, ExternalSecret, ValidatingPolicy, Prometheus, Ingress, …) and LoadBalancer
   Services may stay Progressing.
4. Self-heal: a Deployment deleted in the spoke is back and available after 5 s.
5. Token rotation: with the expiry moved forward, the rotator issues a new token (lifetime
   10,800 s) and Argo CD's connection stays `Successful`.
6. Outage: with the spoke unavailable, its apps report `Unknown` or a ComparisonError after 5 s;
   after recovery all are reconciled and `Synced` again after 5 s. Argo CD's cluster
   `connectionState` stays `Successful` during the outage (it is served from its cache), so the
   test watches the apps.
7. Hub footprint from the metrics API, plus restarts of Argo CD's pods.

| Spokes | Onboarded (8 in parallel) | Apps `Synced` | Argo CD controller | KWOI |
|---:|---:|---:|---:|---:|
| 3 | 100 s | 27 | 1.3 GiB | – |
| 25 | +22 in 440 s | 225 | 5.6 GiB (limit 16Gi, no restart) | 535 MiB, 1 % CPU |

**Hub sizing, not KWOI**: kubara's local profile (controller 1000Mi, repo-server 512Mi, redis
128Mi) is too small for platform services on several spokes. With 3 spokes the controller
needs 2Gi; an earlier 25-spoke run OOMKilled the controller at 8Gi and the repo-server at 512Mi
(peak sample 11 GiB and 10 cores at a 16Gi limit, while it diffs about 225 apps). The measured run
used 16Gi / 4Gi (`KUBARA_CONTROLLER_MEMORY`, `KUBARA_REPO_SERVER_MEMORY`); its redis was
OOMKilled 3 times at 128Mi while the 25 spokes synced. The script now also sets redis
(`KUBARA_REDIS_MEMORY`, default 256Mi; applied to the running hub, not yet through a full setup).

**Found on the way (Argo CD, not KWOI)**: the first 25-spoke run failed check 3 for 19
`kyverno-policies` apps: Argo CD 3 keeps resource trees only in redis and writes a tree only when
it changes, so after redis lost its cache, apps whose resources never change (only policies)
stayed without a tree. Changing one policy in a spoke brought that app's tree back. The test now
lists such apps as "not checked" instead of failing or passing them; the re-run checked 10 spokes
and listed their 10 `kyverno-policies` apps as not checked.

## Not tested

- Kratix with a Git state store (it accepts basic auth only over HTTPS; the e2e Git server is
  plain HTTP), Kratix compound Promises, health checks.
- Crossplane Compositions (XRDs with functions) that fan out to many clusters, and drift
  correction without a triggered reconcile.
- Karmada Pull mode, failover/eviction and the scheduler estimator; OCM add-ons and
  ManifestWorkReplicaSet; Radar's write tools and AI investigations; Headlamp's browser views.
- More than 1,000 clusters for Kratix, Crossplane, Karmada, Radar and Headlamp, more than 50 for
  OCM hosted mode, and the tools in the matrix marked "not tested".

## Reproduction

```bash
scripts/e2e.sh setup && scripts/e2e.sh flux && scripts/e2e.sh kratix && scripts/e2e.sh crossplane
scripts/e2e.sh test -run '^TestKratix$'
scripts/e2e.sh test -run '^TestCrossplane$'
KWOI_KRATIX_CLUSTERS=1000 scripts/e2e.sh test -run '^TestKratixScale$' -timeout 120m
KWOI_CROSSPLANE_CLUSTERS=1000 scripts/e2e.sh test -run '^TestCrossplaneScale$' -timeout 120m

scripts/e2e.sh karmada
scripts/e2e.sh test -run '^TestKarmada$'
KWOI_KARMADA_CLUSTERS=1000 scripts/e2e.sh test -run '^TestKarmadaScale$' -timeout 120m

scripts/e2e.sh ocm
scripts/e2e.sh test -run '^TestOCMHosted$'
KWOI_OCM_CLUSTERS=25 scripts/e2e.sh test -run '^TestOCMHostedScale$' -timeout 120m

KWOI_HEADLAMP_CLUSTERS=1000 scripts/e2e.sh test -run '^TestHeadlamp$'

scripts/freelens-e2e.sh                  # Freelens cluster-pages UI tests (first build ~10 min)
FREELENS_CONTEXTS=1000 scripts/freelens-e2e.sh

scripts/kubara-e2e.sh setup && scripts/kubara-e2e.sh spokes 3 && scripts/kubara-e2e.sh test
KUBARA_CONTROLLER_MEMORY=16Gi KUBARA_REPO_SERVER_MEMORY=4Gi KUBARA_REDIS_MEMORY=512Mi \
  scripts/kubara-e2e.sh setup && scripts/kubara-e2e.sh spokes 25 && scripts/kubara-e2e.sh test
scripts/kubara-e2e.sh down

scripts/radar-e2e.sh                     # TestRadar + TestRadarFleetSweep (100 contexts)
RADAR_CONTEXTS=1000 RADAR_FAULTY=20 scripts/radar-e2e.sh -run TestRadarFleetSweep -timeout 2h
```

Versions: `CERT_MANAGER_VERSION`, `KRATIX_MANIFEST`, `CROSSPLANE_VERSION`,
`PROVIDER_KUBERNETES_VERSION`, `PROVIDER_HELM_VERSION`, `KARMADA_VERSION`, `OCM_VERSION` (see
`scripts/e2e.sh`), `HEADLAMP_IMAGE`, `RADAR_VERSION` (see `scripts/radar-e2e.sh`), `FREELENS_VERSION`, `NODE_VERSION`
(see `scripts/freelens-e2e.sh`), `KUBARA_VERSION` (see `scripts/kubara-e2e.sh`).
