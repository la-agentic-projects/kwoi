<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/svg/kwoi-astral-hello.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/svg/kwoi-classic-hello.svg">
    <img src="docs/brand/classic/svg/kwoi-classic-hello.svg" alt="KWOI mascot" width="260">
  </picture>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/wordmark/kwoi-wordmark-dark-background.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/brand/wordmark/kwoi-wordmark-light-background.svg">
    <img src="docs/brand/wordmark/kwoi-wordmark-light-background.svg" alt="KWOI" width="320">
  </picture>
</p>

<h3 align="center">Kubernetes Without Infrastructure</h3>

<p align="center">
  <b>Real APIs. Simulated clusters. Minimal overhead.</b>
</p>

<p align="center">
  <a href="https://github.com/la-cc/kwoi/actions/workflows/ci.yaml"><img src="https://github.com/la-cc/kwoi/actions/workflows/ci.yaml/badge.svg" alt="CI"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/la-cc/kwoi?logo=go&logoColor=white" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-4b63e6" alt="License"></a>
  <a href="CONTRIBUTING.md"><img src="https://img.shields.io/badge/contributions-agents%20only-ff6b4a" alt="Contributions: agents only"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#cli">CLI</a> ·
  <a href="#gitops-integrations">GitOps</a> ·
  <a href="docs/compatibility.md">Compatibility</a> ·
  <a href="docs/benchmarks/">Benchmarks</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-wow.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-wow.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-wow.png" width="32" align="top" alt=""></picture> What is KWOI?

KWOI simulates thousands of independent Kubernetes clusters, their nodes and workloads in a
single process. Every simulated cluster exposes its own stateful, Kubernetes-compatible HTTPS
API that standard clients like `kubectl`, client-go, [Argo CD](https://argo-cd.readthedocs.io/) and the [Sveltos Addon Controller](https://github.com/projectsveltos/addon-controller) use unmodified.

No kube-apiserver, etcd, kubelet or container runs per cluster. One shared API server,
in-memory storage and one event-driven simulation engine serve all clusters.

Use it to test software that talks to many Kubernetes clusters (GitOps, fleet management,
operators) at a scale that would otherwise need thousands of real control planes.

**Highlights**

- 🐟 **One process, many clusters.** Each cluster has its own endpoint, credentials, resource versions and watches.
- 🔌 **Standard clients.** `kubectl`, client-go, Argo CD and the Sveltos Addon Controller connect through regular kubeconfigs.
- ⚙️ **Simulated lifecycle.** Pods, ReplicaSets and Deployments move through realistic status transitions without running containers.
- 💤 **Idle is cheap.** Resource usage scales with objects, watches and activity, not with the number of clusters sitting around.
- 📏 **Measured, not guessed.** Every performance claim is backed by results in [docs/benchmarks/](docs/benchmarks/).

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-cool.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-cool.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-cool.png" width="32" align="top" alt=""></picture> Quick start

Requirements: Go ≥ 1.26 and `kubectl`.

```bash
make build                                    # -> bin/kwoi

# 1. Start the simulator (writes CA + admin credentials to ~/.kwoi)
bin/kwoi serve --listen 127.0.0.1:6443 &

# 2. Create clusters
bin/kwoi create cluster demo --nodes 3
bin/kwoi create clusters --replicas 100 --nodes-per-cluster 3
bin/kwoi get clusters | head

# 3. Use standard Kubernetes tools
bin/kwoi kubeconfig demo > demo.kubeconfig
kubectl --kubeconfig demo.kubeconfig get nodes
kubectl --kubeconfig demo.kubeconfig create deployment nginx --image=nginx --replicas=3
kubectl --kubeconfig demo.kubeconfig rollout status deployment/nginx
kubectl --kubeconfig demo.kubeconfig get pods -o wide   # Running and Ready, no containers

# 4. Clean up
bin/kwoi delete clusters --all
```

Pods move through Pending → scheduled → Running → Ready with configurable delays. Deployments
create ReplicaSets, roll out, scale and report status that clients evaluate themselves.

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-wink.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-wink.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-wink.png" width="32" align="top" alt=""></picture> How it works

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

Each cluster gets its own endpoint, credentials, resource versions and watch streams. All
clusters share one API server and one simulation engine, so cost follows objects, watches and
activity rather than the number of clusters.

| Read more | |
|---|---|
| [ARCHITECTURE.md](ARCHITECTURE.md) | Design overview |
| [docs/adr/](docs/adr/) | Architecture decisions |
| [docs/compatibility.md](docs/compatibility.md) | Supported API surface and known deviations |
| [docs/benchmarks/](docs/benchmarks/) | Measured results |

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-hello.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-hello.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-hello.png" width="32" align="top" alt=""></picture> CLI

| Command | Purpose |
|---|---|
| `kwoi serve [--config sim.yaml]` | Run the simulator (flags: delays, failure rate, workers, seed, watch limits, `--pprof`) |
| `kwoi create cluster NAME` / `create clusters --replicas N` | Create one / many clusters |
| `kwoi get clusters`, `describe cluster NAME`, `get stats` | Inspect |
| `kwoi update cluster NAME --nodes 5 --available=false` | Reconfigure (availability simulates an outage) |
| `kwoi reset cluster NAME`, `delete cluster NAME`, `delete clusters --all` | Reset / delete |
| `kwoi kubeconfig NAME` | Kubeconfig for a cluster |
| `kwoi apply -f examples/simulation.yaml` | Create clusters declared in a Simulation file |
| `kwoi bench --scenario initial` | Simulator-only load generator / benchmark |
| `kwoi argocd clusters` / `argocd apps --repo URL` | Generate Argo CD cluster Secrets / Applications |

Declarative configuration: [examples/simulation.yaml](examples/simulation.yaml).

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-love.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-love.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-love.png" width="32" align="top" alt=""></picture> GitOps integrations

### [Argo CD](https://github.com/argoproj/argo-cd)

A real [Argo CD](https://argo-cd.readthedocs.io/) installation manages simulated clusters through standard declarative cluster
Secrets. See [examples/argocd/](examples/argocd/) and `scripts/e2e-argocd.sh`, which builds a
kind management cluster with KWOI ([deploy/kwoi.yaml](deploy/kwoi.yaml)), upstream Argo CD and
an in-cluster Git server, then runs end-to-end scenarios: sync, health, self-heal, drift,
scaling, rollout, pruning, deletion and outage recovery.

### [Sveltos Addon Controller](https://github.com/projectsveltos/addon-controller)

The [Sveltos Addon Controller](https://projectsveltos.github.io/sveltos/) manages simulated clusters in its centralized agent mode
(`--set agent.managementCluster=true`): add-ons from ConfigMaps and Helm charts, drift
detection and classifiers. See [docs/sveltos.md](docs/sveltos.md) and
[examples/sveltos/](examples/sveltos/).

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-cheeky.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-cheeky.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-cheeky.png" width="32" align="top" alt=""></picture> Development

```bash
make test                 # unit + integration (real HTTPS server, client-go, kubectl)
make test-race
make test-compatibility   # compare against a kind cluster
make benchmark            # simulator-only scenarios -> docs/benchmarks/results
make docker-build
```

Project process and status: [AGENTS.md](AGENTS.md), [ROADMAP.md](ROADMAP.md),
[PROGRESS.md](PROGRESS.md).

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-angry.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-angry.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-angry.png" width="32" align="top" alt=""></picture> Contributing

KWOI is a purely agentic project. Code, tests and docs are written by AI coding agents, and
**only agent-authored contributions are accepted.** Humans steer through issues and reviews.
Read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## <picture><source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-sad.png"><source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-sad.png"><img src="docs/brand/classic/emoji-128/kwoi-classic-sad.png" width="32" align="top" alt=""></picture> Limitations

KWOI is a test simulator, not a Kubernetes distribution:

- no RBAC (any valid cluster token is admin)
- no admission webhooks
- no schema validation for custom resources
- no container execution, logs and exec are not real

See [docs/compatibility.md](docs/compatibility.md) for details.

## License

Apache License 2.0, see [LICENSE](LICENSE).

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/astral/emoji-128/kwoi-astral-sleep.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/brand/classic/emoji-128/kwoi-classic-sleep.png">
    <img src="docs/brand/classic/emoji-128/kwoi-classic-sleep.png" width="64" alt="KWOI mascot sleeping">
  </picture><br>
  <sub>Idle clusters sleep. So does the koi.</sub>
</p>
