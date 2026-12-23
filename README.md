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
  <a href="#how-it-works">How it works</a> ·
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

## <img src="docs/brand/classic/emoji-128/kwoi-classic-quick-start.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-quick-start.png#gh-dark-mode-only" width="32" align="top" alt=""> Quick start

You need `kubectl` and a few seconds.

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
kwoi serve &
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

On one MacBook, Argo CD deploying podinfo to every cluster managed 100 KWOK clusters and
3,000 KWOI clusters before the 47 GiB container VM was full
([measurements](docs/testing-with-kwoi.md#kwok-and-kwoi-at-scale)).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-when-to-use.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-when-to-use.png#gh-dark-mode-only" width="32" align="top" alt=""> When to use KWOI

| Fit | Use case |
|---|---|
| ✅ Great | Scaling GitOps hubs such as Argo CD, Flux or Sveltos |
| ✅ Great | Testing your own multi-cluster operators, locally or in CI |
| ❌ Not a fit | Checking whether your application works: pods never really run |
| ❌ Not a fit | Single-cluster tests: use kind or KWOK |

All use cases, how to read the results and the limitations:
[docs/testing-with-kwoi.md](docs/testing-with-kwoi.md).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-how-it-works.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-how-it-works.png#gh-dark-mode-only" width="32" align="top" alt=""> How it works

```mermaid
flowchart TB
    clients["kubectl · client-go · Argo CD · Sveltos Addon Controller"]

    subgraph kwoi["KWOI process"]
        direction TB
        api["<b>Shared API server</b><br/>one HTTPS listener<br/>discovery · OpenAPI · CRUD · PATCH · WATCH"]

        subgraph stores["Per-cluster in-memory stores"]
            direction LR
            a["cluster-a<br/>objects · RVs · watches"]
            b["cluster-b<br/>objects · RVs · watches"]
            n["cluster-n<br/>objects · RVs · watches"]
        end

        engine["<b>One shared simulation engine</b><br/>scheduler · pods · ReplicaSets · Deployments · GC"]
    end

    clients -- "HTTPS /clusters/&lt;name&gt;/api/...<br/>per-cluster bearer token" --> api
    api -- "routes by cluster" --> stores
    stores -- "change hooks" --> engine
    engine -- "status updates" --> stores
    stores -. "watch events" .-> api
    api -. "watch streams" .-> clients
```

All clusters share one API server and one simulation engine. Pods, Deployments, Jobs,
DaemonSets and StatefulSets move through realistic status transitions, and idle clusters cost
almost nothing: resource use follows objects, watches and activity, not the number of clusters.

## <img src="docs/brand/classic/emoji-128/kwoi-classic-cli.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-cli.png#gh-dark-mode-only" width="32" align="top" alt=""> Learn more

| Topic | |
|---|---|
| [Installation](docs/install.md) | Homebrew, install script, source, container image, update notice |
| [CLI reference](docs/cli.md) | All commands, failure scenarios, lifecycle rules |
| [GitOps integrations](docs/gitops.md) | Argo CD, Flux and Sveltos against simulated clusters |
| [Testing with KWOI](docs/testing-with-kwoi.md) | Use cases, interpreting results, limitations |
| [Compatibility](docs/compatibility.md) | Supported Kubernetes API surface and deviations |
| [Benchmarks](docs/benchmarks/) | Measured results up to 15,000 clusters |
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
