# GitOps integrations

Argo CD, Flux and the Sveltos Addon Controller run unmodified in a kind cluster next to a
single KWOI pod and register each simulated cluster like a real one, with its own kubeconfig.

```mermaid
flowchart LR
  subgraph kind["kind management cluster"]
    direction LR
    engine["GitOps engine<br>Argo CD, Flux or Sveltos"]
    subgraph kwoi["KWOI pod"]
      direction TB
      c1["cluster-00000"]
      c2["cluster-00001"]
      cn["… cluster-N"]
    end
  end
  engine -- "one kubeconfig per cluster<br>kwoi.kwoi-system.svc:6443/clusters/NAME" --> kwoi
```

## Setup

All three engines run in the same kind setup. From a repository checkout (Docker, kind,
kubectl and Go; Helm for Sveltos):

```bash
scripts/e2e-argocd.sh setup              # kind cluster kwoi-mgmt with KWOI, Argo CD and a Git server
kubectl config use-context kind-kwoi-mgmt
export KWOI_DATA_DIR=$PWD/.e2e/data      # kwoi reaches the in-cluster KWOI via port-forward
kwoi create clusters --replicas 3        # cluster-00000 … cluster-00002
```

## [Argo CD](https://github.com/argoproj/argo-cd)

A real [Argo CD](https://argo-cd.readthedocs.io/) installation manages simulated clusters through standard declarative cluster
Secrets. Validated end to end: sync, health, self-heal, drift, scaling, rollout, pruning,
deletion and outage recovery. See [examples/argocd/](../examples/argocd/).

Argo CD is installed by `setup`. Add the clusters and deploy an app to each:

```bash
kwoi argocd clusters | kubectl apply -f -              # one cluster Secret per simulated cluster
kwoi argocd apps --apps-per-cluster 1 \
  --repo http://git-server.kwoi-e2e.svc:8080/cgi-bin/git/repo | kubectl apply -f -
kubectl -n argocd get applications                     # Synced, Healthy
```

## [Flux CD](https://github.com/fluxcd/flux2)

A real [Flux](https://fluxcd.io/) installation manages simulated clusters remotely: `Kustomization`
and `HelmRelease` objects target each cluster through `spec.kubeConfig.secretRef`. Validated:
sync with health checks, updates, drift correction, pruning, `dependsOn`, Helm install, upgrade
and uninstall, outage recovery and cluster deletion. See [docs/flux.md](flux.md) and
[examples/flux/](../examples/flux/).

Start Flux, add a cluster as kubeconfig Secret and sync an app to it:

```bash
scripts/e2e-argocd.sh flux
kwoi kubeconfig cluster-00001 > cluster-00001.kubeconfig
kubectl -n flux-system create secret generic cluster-00001-kubeconfig \
  --from-file=value=cluster-00001.kubeconfig
kubectl apply -f examples/flux/gitrepository.yaml -f examples/flux/kustomization.yaml
kubectl -n flux-system get kustomization cluster-00001-app-0   # Ready
```

## [Sveltos Addon Controller](https://github.com/projectsveltos/addon-controller)

The [Sveltos Addon Controller](https://projectsveltos.github.io/sveltos/) manages simulated clusters in its centralized agent mode
(`--set agent.managementCluster=true`): add-ons from ConfigMaps and Helm charts, drift
detection and classifiers. Measured up to 1,000 clusters, including sharding, `maxUpdate`
rollouts and ClusterPromotion pipelines with failing clusters. Pull mode works with the real
sveltos-applier running next to the hub. See [docs/sveltos.md](sveltos.md) and
[examples/sveltos/](../examples/sveltos/).

Start Sveltos, register a cluster (kubeconfig Secret + `SveltosCluster`) and deploy an add-on:

```bash
scripts/e2e-argocd.sh sveltos
kwoi kubeconfig cluster-00002 > cluster-00002.kubeconfig
kubectl create namespace kwoi
kubectl -n kwoi create secret generic cluster-00002-sveltos-kubeconfig \
  --from-file=kubeconfig=cluster-00002.kubeconfig
kubectl apply -f - <<EOF
apiVersion: lib.projectsveltos.io/v1beta1
kind: SveltosCluster
metadata: {name: cluster-00002, namespace: kwoi, labels: {env: sim}}
EOF
kubectl -n kwoi get sveltoscluster cluster-00002       # READY true
kubectl apply -f examples/sveltos/policy-configmap.yaml -f examples/sveltos/clusterprofile-policy.yaml
kubectl -n kwoi get clustersummary web-sveltos-cluster-00002 \
  -o jsonpath='{.status.featureSummaries[*].status}'    # Provisioned
```

Scale stages, troubleshooting and the full scenario list: [tests/e2e](../tests/e2e/) and the
`gitops-e2e` skill in `.agents/skills/`. Measured comparisons:
[benchmarks/gitops-comparison.md](benchmarks/gitops-comparison.md).
