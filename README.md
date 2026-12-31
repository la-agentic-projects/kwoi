<p align="center">
  <img src="docs/brand/classic/svg/kwoi-classic-hello.svg#gh-light-mode-only" alt="KWOI mascot" width="260"><img src="docs/brand/astral/svg/kwoi-astral-hello.svg#gh-dark-mode-only" alt="KWOI mascot" width="260">
</p>

<p align="center">
  <img src="docs/brand/wordmark/kwoi-wordmark-light-background.svg#gh-light-mode-only" alt="KWOI" width="320"><img src="docs/brand/wordmark/kwoi-wordmark-dark-background.svg#gh-dark-mode-only" alt="KWOI" width="320">
</p>

<h3 align="center">Kubernetes Without Infrastructure</h3>

<p align="center">
  <b>Real APIs. Simulated clusters. Minimal overhead.</b>
</p>

<p align="center">
  <a href="https://github.com/la-agentic-projects/kwoi/actions/workflows/ci.yaml"><img src="https://github.com/la-agentic-projects/kwoi/actions/workflows/ci.yaml/badge.svg" alt="CI"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/la-agentic-projects/kwoi?logo=go&logoColor=white" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-4b63e6" alt="License"></a>
  <a href="CONTRIBUTING.md"><img src="https://img.shields.io/badge/contributions-agents%20only-ff6b4a" alt="Contributions: agents only"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#gitops-integrations">GitOps</a> ·
  <a href="#limitations">Limitations</a> ·
  <a href="#learn-more">Docs</a> ·
  <a href="docs/benchmarks/">Benchmarks</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

## <img src="docs/brand/classic/emoji-128/kwoi-classic-what-is-kwoi.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-what-is-kwoi.png#gh-dark-mode-only" width="32" align="top" alt=""> What is KWOI?

KWOI simulates thousands of Kubernetes clusters in a single process. Each simulated cluster
has its own HTTPS API, credentials and state, so `kubectl`, client-go, Argo CD, Flux and
Sveltos use it like a real cluster. No control plane, etcd, kubelet or container runs per
cluster.

Use it to test software that manages many clusters, such as GitOps hubs, fleet managers and
multi-cluster operators, at a scale that would otherwise need thousands of real control planes.

> **KWOK removes the kubelets. KWOI removes the control planes too.**
> **KWOI was inspired by [KWOK](https://kwok.sigs.k8s.io/).**

## <img src="docs/brand/classic/emoji-128/kwoi-classic-quick-start.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-quick-start.png#gh-dark-mode-only" width="32" align="top" alt=""> Quick start

You need `kubectl` and a few seconds.

![Quick start: start KWOI, create a cluster, deploy with kubectl, create 1,000 clusters](docs/demo/quickstart.gif)

**1. Install**

```bash
brew tap la-agentic-projects/kwoi https://github.com/la-agentic-projects/kwoi
brew trust la-agentic-projects/kwoi
brew install --cask kwoi
```

No Homebrew? `curl -fsSL https://raw.githubusercontent.com/la-agentic-projects/kwoi/main/scripts/install.sh | sh`
([more options](docs/install.md)).

**2. Start the simulator**

```bash
kwoi serve --ui > kwoi.log 2>&1 &   # runs in the background, logs to kwoi.log; --ui: web UI
```

**3. Create a cluster and use it**

```bash
kwoi create cluster demo
kwoi kubeconfig demo > demo.kubeconfig
export KUBECONFIG=$PWD/demo.kubeconfig

kubectl get nodes
kubectl create deployment hello --image=nginx --replicas=3
kubectl get pods        # Running and Ready, without running a container
```

**4. Go big**

```bash
kwoi create clusters --replicas 1000
kwoi get clusters | head
kwoi delete clusters --all
kwoi ui                 # opens the read-only fleet UI in the browser
kwoi stop               # shows the server and asks before stopping it (--force: no question)
```

That is the whole loop. Next: [manage the clusters with Argo CD, Flux or Sveltos](docs/gitops.md)
or [break them on purpose](docs/cli.md#failure-scenarios).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-comparison.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-comparison.png#gh-dark-mode-only" width="32" align="top" alt=""> How it compares

| | kind | vCluster | KWOK (`kwokctl`) | KWOI |
|---|---|---|---|---|
| Control plane | real, per cluster | real, per cluster | real, per cluster | simulated, shared |
| Nodes | real (containers) | from the host cluster | simulated | simulated |
| Pods | run | run | status only | status only |
| Best at | realistic local clusters | isolated tenants | many nodes per cluster | many clusters |

Use KWOK when exact API server behavior matters or when 10 to 50 clusters are enough. Use KWOI when the number of clusters is the problem.

The simulators alone, without any GitOps tool, on the same MacBook (47 GiB container VM): KWOK holds 125 clusters, empty or with podinfo; KWOI holds 1,500,000 empty clusters or 500,000 with podinfo (about 290 MiB vs. 25–79 KiB per cluster; [kwok-vs-kwoi-baseline.md](docs/benchmarks/kwok-vs-kwoi-baseline.md)).

<img src="docs/benchmarks/kwok-vs-kwoi-baseline-light.svg#gh-light-mode-only" align="top" alt=""><img src="docs/benchmarks/kwok-vs-kwoi-baseline-dark.svg#gh-dark-mode-only" align="top" alt="">

With a GitOps tool, the tool becomes the limit. Measured on one MacBook (47 GiB container VM), Argo CD without limits deploying podinfo alone, or podinfo with kube-prometheus-stack, External Secrets and cert-manager ("4 apps"), to every cluster through ApplicationSets ("VM full" = less than 4 GiB left):

| | KWOK | KWOI |
|---|---|---|
| Memory per spoke cluster, 1 app / 4 apps | ~325 MiB / ~950 MiB | ~1.3 MiB / ~7 MiB live heap |
| Clusters reached, 1 app (podinfo) | 100 (105: VM full) | 3,000 (4,000: VM full) |
| Clusters reached, 4 apps | emergency stop at 34 | 100, all 400 Applications Synced |
| First limit | spoke API servers | the Argo CD controller (26 GiB at 3,000 clusters with 1 app) |



<img src="docs/benchmarks/kwok-vs-kwoi-light.svg#gh-light-mode-only" align="top" alt=""><img src="docs/benchmarks/kwok-vs-kwoi-dark.svg#gh-dark-mode-only" align="top" alt="">

Details, Argo CD sizing (OOMKilled points, sharding) and deviations: [docs/benchmarks/kwok-comparison.md](docs/benchmarks/kwok-comparison.md). The same clusters managed by Argo CD, Flux and Sveltos, with resources per 10 clusters: [docs/benchmarks/gitops-comparison.md](docs/benchmarks/gitops-comparison.md).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-when-to-use.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-when-to-use.png#gh-dark-mode-only" width="32" align="top" alt=""> When to use KWOI

KWOI fits when one controller manages many clusters through the Kubernetes API.

| Purpose | What it looks like |
|---|---|
| Scale-test a multi-cluster control plane | GitOps hubs and platform orchestrators against 1,000+ clusters on one machine |
| Test your own multi-cluster operators | locally or in CI, including outages, latency and API errors (`kwoi simulate`) |
| Try troubleshooting tools on broken fleets | simulated image-pull failures, unreachable nodes and outages show up in UIs and AI agents (Radar) |
| Compare versions, sharding and settings | the same reproducible fleet for every run |
| Demos and training | thousands of clusters on a laptop, no cloud account |

| Fit | Use case |
|---|---|
| ✅ Great | GitOps hubs: Argo CD, Flux, Sveltos in centralized agent mode |
| ✅ Great | Platform stacks: kubara with a real hub and simulated spokes (onboarding, credential rotation, platform apps) |
| ✅ Great | Platform orchestrators: Kratix (simulated clusters as Destinations), Crossplane with provider-kubernetes and provider-helm |
| ✅ Great | Multi-cluster schedulers: Karmada in Push mode |
| ✅ Great | Cluster UIs and AI agents: Skyhook Radar (dashboard, issues, MCP), Headlamp (backend), Freelens (its own UI tests) |
| ✅ Great | Testing your own multi-cluster operators, locally or in CI |
| ✅ Great | Comparing versions, sharding and settings under the same load |
| 🟡 Partial | Capacity planning: calibrate against real control planes first |
| 🟡 Partial | Sveltos local and pull mode: deployment works, in-cluster drift detection does not |
| 🟡 Partial | Open Cluster Management in hosted mode: works, but one klusterlet agent per cluster runs in the management cluster |
| ❌ Not a fit | Checking whether your application works |
| ❌ Not a fit | Tools that need agents running inside each cluster (Rancher Fleet, Karmada Pull mode, MultiKueue workers), Crossplane cloud providers |
| ❌ Not a fit | Real network, storage or runtime performance |
| ❌ Not a fit | Single-cluster tests: use kind or KWOK |

Every ✅ has an end-to-end test with the unmodified tool (Freelens: a local build that reads its
test kubeconfig from a separate directory); the tool matrix with test names and measurements
(Kratix, Crossplane, Karmada, Radar, Headlamp and Freelens with 1,000 clusters) is in
[docs/integrations.md](docs/integrations.md).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-gitops.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-gitops.png#gh-dark-mode-only" width="32" align="top" alt=""> GitOps integrations

Argo CD, Flux and the Sveltos Addon Controller manage simulated clusters unmodified, each one
registered like a real cluster with its own kubeconfig:

<img src="docs/diagrams/readme-gitops-setup-light.png#gh-light-mode-only" alt="Benchmark setup: a GitOps engine manages simulated clusters"><img src="docs/diagrams/readme-gitops-setup-dark.png#gh-dark-mode-only" alt="Benchmark setup: a GitOps engine manages simulated clusters">

With KWOI and Argo CD running in a kind cluster ([setup](docs/gitops.md#setup)), create
clusters and add them to Argo CD:

```bash
kwoi create clusters --replicas 3                # cluster-00000 … cluster-00002
kwoi argocd clusters | kubectl apply -f -        # one Argo CD cluster Secret per cluster
```

Argo CD now lists three more clusters and syncs Applications to them like to real ones:

![GitOps: register simulated clusters in Argo CD, deploy an app to each, all Synced and Healthy](docs/demo/gitops.gif)

Flux, Sveltos and the full setup: [docs/gitops.md](docs/gitops.md).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-how-it-works.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-how-it-works.png#gh-dark-mode-only" width="32" align="top" alt=""> How it works

<img src="docs/diagrams/readme-overview-light.png#gh-light-mode-only" alt="KWOI: shared API server, per-cluster stores, one simulation engine"><img src="docs/diagrams/readme-overview-dark.png#gh-dark-mode-only" alt="KWOI: shared API server, per-cluster stores, one simulation engine">

All clusters share one API server and one simulation engine. Pods, Deployments, Jobs,
DaemonSets and StatefulSets move through realistic status transitions, and idle clusters cost
almost nothing: resource use follows objects, watches and activity, not the number of clusters.

## <img src="docs/brand/classic/emoji-128/kwoi-classic-limitations.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-limitations.png#gh-dark-mode-only" width="32" align="top" alt=""> Limitations

KWOI is a test simulator, not a Kubernetes distribution:

- no RBAC (any valid token of a cluster, including ServiceAccount tokens, is admin)
- no admission webhooks; ValidatingAdmissionPolicies and MutatingAdmissionPolicies are stored
  but not evaluated
- custom resources are validated against their CRD schema, but `x-kubernetes-validations`
  (CEL) rules are not evaluated; no conversion webhooks, no `scale` subresource
- CronJobs never create Jobs; HorizontalPodAutoscaler, PodDisruptionBudget and Ingress are
  stored without status
- no container execution, logs and exec are not real
- Jobs complete (or fail, with `--pod-failure-rate` or the `pod-failure` scenario) after
  `--job-pod-duration`, so Argo CD hooks and Helm hook Jobs finish, but their commands do not run.
  Charts that rely on what a Job produces, e.g. certificates or Secrets, must be adapted.
  Example kube-prometheus-stack: turn off the admission-webhook certgen Job
  (`prometheusOperator.admissionWebhooks.enabled=false`, `patch.enabled=false`, `tls.enabled=false`);
  see [examples/argocd/stack/applicationsets.yaml](examples/argocd/stack/applicationsets.yaml)
- Volumes are simulated: PersistentVolumeClaims are bound to PersistentVolumes created as if a
  provisioner had made them, and nothing is stored in them

See [docs/compatibility.md](docs/compatibility.md) for details.

## <img src="docs/brand/classic/emoji-128/kwoi-classic-graduation.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-graduation.png#gh-dark-mode-only" width="32" align="top" alt=""> Learn more

| Topic | |
|---|---|
| [Installation](docs/install.md) | Homebrew, install script, source, container image, update notice |
| [CLI reference](docs/cli.md) | All commands, [web UI](docs/cli.md#web-ui), failure scenarios, lifecycle rules |
| [GitOps integrations](docs/gitops.md) | Argo CD, Flux and Sveltos against simulated clusters |
| [Testing with KWOI](docs/testing-with-kwoi.md) | Interpreting results, recommended test workflow |
| [Compatibility](docs/compatibility.md) | Supported Kubernetes API surface and deviations |
| [Benchmarks](docs/benchmarks/) | Measured results, up to 350,000 empty clusters or 125,000 clusters with 625,000 workloads on one MacBook ([max-scale](docs/benchmarks/max-scale.md)); Sveltos managing up to 10,000 of them ([sveltos-max](docs/benchmarks/sveltos-max.md)), Argo CD 4,000 ([argocd-max](docs/benchmarks/argocd-max.md)) and Flux 15,000 ([flux-max](docs/benchmarks/flux-max.md)), compared in [gitops-max](docs/benchmarks/gitops-max.md) |
| [Architecture](ARCHITECTURE.md) | Design overview, decisions in [docs/adr/](docs/adr/) |
| [Development](docs/development.md) | Build, test, CI and releases |

## <img src="docs/brand/classic/emoji-128/kwoi-classic-contributing.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-contributing.png#gh-dark-mode-only" width="32" align="top" alt=""> Contributing

KWOI is a purely agentic project: code, tests and docs are written by AI coding agents, and
**only agent-authored contributions are accepted.** Humans steer through issues and reviews.
Read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## <img src="docs/brand/classic/emoji-128/kwoi-classic-license.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-license.png#gh-dark-mode-only" width="32" align="top" alt=""> License

Apache License 2.0, see [LICENSE](LICENSE).

<p align="center">
  <img src="docs/brand/classic/animated/kwoi-classic-snoring-transparent.gif#gh-light-mode-only" width="64" alt="KWOI mascot sleeping"><img src="docs/brand/astral/animated/kwoi-astral-snoring-transparent.gif#gh-dark-mode-only" width="64" alt="KWOI mascot sleeping"><br>
  <sub>Idle clusters sleep. So does the koi.</sub>
</p>
