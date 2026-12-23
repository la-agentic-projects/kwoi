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

## <img src="docs/brand/classic/emoji-128/kwoi-classic-what-is-kwoi.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-what-is-kwoi.png#gh-dark-mode-only" width="32" align="top" alt=""> What is KWOI?

KWOI simulates thousands of independent Kubernetes clusters, their nodes and workloads in a
single process. Every simulated cluster exposes its own stateful, Kubernetes-compatible HTTPS
API that standard clients like `kubectl`, client-go, [Argo CD](https://argo-cd.readthedocs.io/), [Flux](https://fluxcd.io/) and the [Sveltos Addon Controller](https://github.com/projectsveltos/addon-controller) use unmodified.

No kube-apiserver, etcd, kubelet or container runs per cluster.

Use it to test software that talks to many Kubernetes clusters (GitOps, fleet management,
operators) at a scale that would otherwise need thousands of real control planes.

**Highlights**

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

The GitOps engine runs unmodified in a kind cluster next to a single KWOI pod and registers
each simulated cluster like a real one, with its own kubeconfig. See
[GitOps integrations](#gitops-integrations) for the commands.

- **One process, many clusters.** Each cluster has its own endpoint, credentials, resource versions and watches.
- **Standard clients.** `kubectl`, client-go, Argo CD, Flux and the Sveltos Addon Controller connect through regular kubeconfigs.
- **Simulated lifecycle.** Pods, Deployments, Jobs, DaemonSets and StatefulSets move through realistic status transitions without running containers; [lifecycle rules](#lifecycle-rules) change that behavior or give custom resources a status.
- **Idle is cheap.** Resource usage scales with objects, watches and activity, not with the number of clusters sitting around.
- **Measured, not guessed.** Every performance claim is backed by results in [docs/benchmarks/](docs/benchmarks/).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-why-kwoi.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-why-kwoi.png#gh-dark-mode-only" width="32" align="top" alt=""> Why KWOI

Testing a GitOps hub or fleet controller against 1,000 clusters normally means running 1,000 control planes. KWOI replaces them with one process: one shared API server, in-memory storage and one simulation engine.

> **KWOK removes the kubelets. KWOI removes the control planes too.**

## <img src="docs/brand/classic/emoji-128/kwoi-classic-comparison.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-comparison.png#gh-dark-mode-only" width="32" align="top" alt=""> How it compares

| | kind | vCluster | KWOK (`kwokctl`) | KWOI |
|---|---|---|---|---|
| Control plane | real, per cluster | real, per cluster | real, per cluster | simulated, shared |
| Nodes | real (containers) | from the host cluster | simulated | simulated |
| Pods | run | run | status only | status only |
| Best at | realistic local clusters | isolated tenants | many nodes per cluster | many clusters |

Use KWOK when exact API server behavior matters or when 10 to 50 clusters are enough. Use KWOI when the number of clusters is the problem.

Measured on one MacBook (47 GiB container VM), Argo CD without limits deploying podinfo alone, or podinfo with kube-prometheus-stack, External Secrets and cert-manager ("4 apps"), to every cluster through ApplicationSets ("VM full" = less than 4 GiB left):

| | KWOK | KWOI |
|---|---|---|
| Memory per spoke cluster, 1 app / 4 apps | ~325 MiB / ~950 MiB | ~1.3 MiB / ~7 MiB live heap |
| Clusters reached, 1 app (podinfo) | 100 (105: VM full) | 3,000 (4,000: VM full) |
| Clusters reached, 4 apps | emergency stop at 34 | 100, all 400 Applications Synced |
| First limit | spoke API servers | the Argo CD controller (26 GiB at 3,000 clusters with 1 app) |

![Most clusters on one MacBook by applications per cluster, KWOK vs KWOI](docs/benchmarks/kwok-vs-kwoi.svg)

Details, Argo CD sizing (OOMKilled points, sharding) and deviations: [docs/benchmarks/kwok-comparison.md](docs/benchmarks/kwok-comparison.md). The same clusters managed by Argo CD, Flux and Sveltos, with resources per 10 clusters: [docs/benchmarks/gitops-comparison.md](docs/benchmarks/gitops-comparison.md).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-when-to-use.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-when-to-use.png#gh-dark-mode-only" width="32" align="top" alt=""> When to use KWOI

KWOI fits when one controller manages many clusters through the Kubernetes API.

| Fit | Use case |
|---|---|
| ✅ Great | Scaling GitOps hubs such as Argo CD, Flux, or Sveltos in centralized agent mode |
| ✅ Great | Testing your own multi-cluster operators, locally or in CI |
| ✅ Great | Comparing versions, sharding and settings under the same load |
| 🟡 Partial | Capacity planning: calibrate against real control planes first |
| 🟡 Partial | MultiKueue: worker admission must be simulated |
| 🟡 Partial | Crossplane: only providers that target Kubernetes clusters |
| ❌ Not a fit | Checking whether your application works |
| ❌ Not a fit | Tools that need agents running inside each cluster |
| ❌ Not a fit | Real network, storage or runtime performance |
| ❌ Not a fit | Single-cluster tests: use kind or KWOK |

## <img src="docs/brand/classic/emoji-128/kwoi-classic-quick-start.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-quick-start.png#gh-dark-mode-only" width="32" align="top" alt=""> Quick start

Install a release binary (Linux and macOS, amd64/arm64) with one of:

```bash
# Homebrew (tap = this repository)
brew tap la-agentic-projects/kwoi https://github.com/la-agentic-projects/kwoi
brew trust la-agentic-projects/kwoi            # Homebrew ≥ 7 only loads casks from trusted taps
brew install --cask kwoi

# install script: verifies the SHA-256 checksum; KWOI_VERSION=v0.1.0 pins a release,
# KWOI_INSTALL_DIR overrides the target (default /usr/local/bin, else ~/.local/bin)
curl -fsSL https://raw.githubusercontent.com/la-agentic-projects/kwoi/main/scripts/install.sh | sh
```

When a newer release exists, `kwoi` prints a short notice after a command (also after errors,
help and `--version`) with the matching
upgrade command (`brew update && brew upgrade --cask kwoi` or the install script). It checks GitHub at most once
a day, never for `kwoi serve`, development builds, CI or non-interactive output; turn it off with
`KWOI_NO_UPDATE_NOTIFIER=1`.

Release archives from v0.1.1 on carry signed build provenance (GitHub artifact attestations).
For a downloaded archive: `gh attestation verify kwoi_<version>_<os>_<arch>.tar.gz -R la-agentic-projects/kwoi`.

Or build from source (Go ≥ 1.26). The examples below use `bin/kwoi`; with an installed binary
use `kwoi`. `kubectl` is needed for step 3.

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

Each cluster gets its own endpoint, credentials, resource versions and watch streams. All
clusters share one API server and one simulation engine, so cost follows objects, watches and
activity rather than the number of clusters.

| Read more | |
|---|---|
| [ARCHITECTURE.md](ARCHITECTURE.md) | Design overview |
| [docs/adr/](docs/adr/) | Architecture decisions |
| [docs/compatibility.md](docs/compatibility.md) | Supported API surface and known deviations |
| [docs/benchmarks/](docs/benchmarks/) | Measured results |

## <img src="docs/brand/classic/emoji-128/kwoi-classic-cli.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-cli.png#gh-dark-mode-only" width="32" align="top" alt=""> CLI

| Command | Purpose |
|---|---|
| `kwoi serve [--config sim.yaml]` | Run the simulator (flags: delays, failure rate, workers, seed, watch limits, `--pprof`) |
| `kwoi serve --memory-limit 3Gi` | Go soft memory limit (or `GOMEMLIMIT`): at ~1.5× the live heap (`heapAllocBytes` of `kwoi get stats`) about a third less peak memory for ~15 % more CPU ([measured](docs/benchmarks/profiling.md#7-process-memory-vs-live-heap-soft-memory-limit-measured-2026-12-23)) |
| `kwoi create cluster NAME` / `create clusters --replicas N` | Create one / many clusters |
| `kwoi get clusters`, `describe cluster NAME`, `get stats` | Inspect |
| `kwoi update cluster NAME --nodes 5 --available=false` | Reconfigure (availability simulates an outage) |
| `kwoi update cluster NAME --not-ready-nodes 1 --failing-images 'nginx:1.99'` | Unreachable nodes and failing image pulls ([workload failures](docs/compatibility.md#workload-failures-task-17)); `--clear-workload-faults` removes them |
| `kwoi update cluster NAME --lifecycle-rules rules.yaml` | Declarative [lifecycle rules](#lifecycle-rules) (KWOK Stage format); `--clear-lifecycle-rules` removes them |
| `kwoi update cluster NAME --latency 200ms --jitter 50ms --error-rate 0.1 --error-code 429` | Inject API latency, errors and timeouts ([fault injection](docs/compatibility.md#fault-injection-tasks-14-15)); `--clear-faults` removes them |
| `kwoi simulate failure --type http-503 --clusters 100 --duration 5m --seed 1` | Time-limited failure scenario on many clusters: `api-unreachable`, `http-429\|500\|503`, `timeout`, `watch-disconnect`, `cluster-removal [--recover]`, `node-not-ready [--nodes N]`, `image-pull-failure [--images P]`, `pod-failure [--rate R]` ([scenarios](docs/compatibility.md#scenarios-task-16)) |
| `kwoi simulate latency --clusters all --latency 200ms --jitter 50ms --duration 10m` | Time-limited latency scenario; `simulate list`, `describe ID`, `stop ID\|--all` |
| `kwoi simulate watch-reset --prefix p`, `simulate expire-history --clusters a,b` | Close open watches / force clients to relist (410 Gone); profile flags `--watch-disconnect-after`, `--watch-drop-rate` |
| `kwoi reset cluster NAME`, `delete cluster NAME`, `delete clusters --all` | Reset / delete |
| `kwoi kubeconfig NAME...` | Kubeconfig for one or more clusters (`--all`, `--prefix` select many) |
| `kwoi serve --cluster-domain kwoi.localhost` + `kwoi kubeconfig NAME --routing host` | Hostname routing: `https://NAME.kwoi.localhost:6443` instead of `/clusters/NAME`, for clients that cannot use a path in the server URL ([endpoints](docs/compatibility.md#endpoints)) |
| `make build-etcd` + `bin/kwoi-etcd serve --etcd-endpoints URL` | etcd storage profile: every change also goes to a real etcd as kube-apiserver writes it, for etcd capacity and latency tests ([docs/storage-etcd.md](docs/storage-etcd.md)) |
| `kwoi kubeconfig --all --merge` | Merge all clusters into `~/.kube/config` (or `$KUBECONFIG`, `--file`); `--context-prefix kwoi-` avoids name clashes |
| `kwoi apply -f examples/simulation.yaml` | Create clusters declared in a Simulation file |
| `kwoi bench --scenario initial` | Simulator-only load generator / benchmark |
| `kwoi argocd clusters` / `argocd apps --repo URL` | Generate Argo CD cluster Secrets / Applications |

Declarative configuration: [examples/simulation.yaml](examples/simulation.yaml).

### <img src="docs/brand/classic/emoji-128/kwoi-classic-shock.png#gh-light-mode-only" width="24" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-shock.png#gh-dark-mode-only" width="24" align="top" alt=""> Failure scenarios

A scenario breaks many clusters at once for a limited time and then reverts them, for example
to see how a GitOps engine reports and recovers from failing clusters:

```bash
# 100 clusters, chosen by seed 1, answer 503 for 5 minutes
kwoi simulate failure --type http-503 --clusters 100 --duration 5m --seed 1
# clusters labeled env=prod are unreachable for 2 minutes
kwoi simulate failure --type api-unreachable --selector env=prod --duration 2m
# two clusters disappear and come back empty, with their old credentials, after 1 minute
kwoi simulate failure --type cluster-removal --clusters sim-00001,sim-00002 --duration 1m --recover
# slow API everywhere until stopped
kwoi simulate latency --clusters all --latency 200ms --jitter 50ms
# one node per cluster loses its kubelet: NotReady, pods evicted after 300 s and replaced
kwoi simulate failure --type node-not-ready --nodes 1 --clusters 50 --duration 15m
# rollouts to nginx:1.99 stall in ImagePullBackOff (Argo CD: Degraded after the progress deadline)
kwoi simulate failure --type image-pull-failure --images 'nginx:1.99' --duration 30m
# a third of container starts fail: CrashLoopBackOff, Jobs and Argo CD hooks fail
kwoi simulate failure --type pod-failure --rate 0.3 --clusters 10 --duration 10m

kwoi simulate list            # active scenarios, remaining time
kwoi simulate stop --all      # revert now
```

Types, selection and semantics: [docs/compatibility.md](docs/compatibility.md#scenarios-task-16).

### Lifecycle rules

Lifecycle rules change how objects behave without code changes, in the format of
[KWOK Stages](https://kwok.sigs.k8s.io/docs/user/stages-configuration/) (a subset). Simple
KWOK stage files work unchanged. A rule matches objects of one kind and, after a delay, sets
their status, changes finalizers or deletes them:

```bash
# custom resources that would need an operator: Prometheus and Alertmanager report Available,
# so Argo CD shows kube-prometheus-stack Healthy
kwoi update cluster sim-00001 --lifecycle-rules examples/lifecycle-rules-prometheus-operator.yaml
# your own pod lifecycle: start from the rules that reproduce the built-in one
kwoi create cluster slow-pods --lifecycle-rules examples/lifecycle-rules.yaml
kwoi update cluster slow-pods --clear-lifecycle-rules
```

For every cluster, set them in the Simulation file under `spec.clusters.lifecycleRules`. Pod
rules replace the built-in pod simulation of that cluster (scheduling stays). Schema, template
functions and semantics: [docs/compatibility.md](docs/compatibility.md#lifecycle-rules-task-20).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-gitops.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-gitops.png#gh-dark-mode-only" width="32" align="top" alt=""> GitOps integrations

All three engines run in the same kind setup. From a repository checkout (Docker, kind,
kubectl and Go; Helm for Sveltos):

```bash
scripts/e2e-argocd.sh setup              # kind cluster kwoi-mgmt with KWOI, Argo CD and a Git server
kubectl config use-context kind-kwoi-mgmt
export KWOI_DATA_DIR=$PWD/.e2e/data      # bin/kwoi reaches the in-cluster KWOI via port-forward
bin/kwoi create clusters --replicas 3    # cluster-00000 … cluster-00002
```

### [Argo CD](https://github.com/argoproj/argo-cd)

A real [Argo CD](https://argo-cd.readthedocs.io/) installation manages simulated clusters through standard declarative cluster
Secrets. Validated end to end: sync, health, self-heal, drift, scaling, rollout, pruning,
deletion and outage recovery. See [examples/argocd/](examples/argocd/).

Argo CD is installed by `setup`. Add the clusters and deploy an app to each:

```bash
bin/kwoi argocd clusters | kubectl apply -f -          # one cluster Secret per simulated cluster
bin/kwoi argocd apps --apps-per-cluster 1 \
  --repo http://git-server.kwoi-e2e.svc:8080/cgi-bin/git/repo | kubectl apply -f -
kubectl -n argocd get applications                     # Synced, Healthy
```

### [Flux CD](https://github.com/fluxcd/flux2)

A real [Flux](https://fluxcd.io/) installation manages simulated clusters remotely: `Kustomization`
and `HelmRelease` objects target each cluster through `spec.kubeConfig.secretRef`. Validated:
sync with health checks, updates, drift correction, pruning, `dependsOn`, Helm install, upgrade
and uninstall, outage recovery and cluster deletion. See [docs/flux.md](docs/flux.md) and
[examples/flux/](examples/flux/).

Start Flux, add a cluster as kubeconfig Secret and sync an app to it:

```bash
scripts/e2e-argocd.sh flux
bin/kwoi kubeconfig cluster-00001 > cluster-00001.kubeconfig
kubectl -n flux-system create secret generic cluster-00001-kubeconfig \
  --from-file=value=cluster-00001.kubeconfig
kubectl apply -f examples/flux/gitrepository.yaml -f examples/flux/kustomization.yaml
kubectl -n flux-system get kustomization cluster-00001-app-0   # Ready
```

### [Sveltos Addon Controller](https://github.com/projectsveltos/addon-controller)

The [Sveltos Addon Controller](https://projectsveltos.github.io/sveltos/) manages simulated clusters in its centralized agent mode
(`--set agent.managementCluster=true`): add-ons from ConfigMaps and Helm charts, drift
detection and classifiers. Measured up to 1,000 clusters, including sharding, `maxUpdate`
rollouts and ClusterPromotion pipelines with failing clusters. Pull mode works with the real
sveltos-applier running next to the hub. See [docs/sveltos.md](docs/sveltos.md) and
[examples/sveltos/](examples/sveltos/).

Start Sveltos, register a cluster (kubeconfig Secret + `SveltosCluster`) and deploy an add-on:

```bash
scripts/e2e-argocd.sh sveltos
bin/kwoi kubeconfig cluster-00002 > cluster-00002.kubeconfig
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

## <img src="docs/brand/classic/emoji-128/kwoi-classic-results.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-results.png#gh-dark-mode-only" width="32" align="top" alt=""> What the results mean

**KWOI helps you find what breaks first. It does not prove that production will hold.**

- **Pods never run.** `Running` and `Healthy` are simulated status. No image is pulled and no process starts.
- **The hub is real.** Memory, queues and errors of the controller under test are real measurements.
- **Object count matters as much as cluster count.** 50 full clusters can be harder on a hub than 1,000 empty ones.
- **Latency is optimistic.** An in-memory API can answer faster than a real cluster.

### <img src="docs/brand/classic/emoji-128/kwoi-classic-test-workflow.png#gh-light-mode-only" width="24" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-test-workflow.png#gh-dark-mode-only" width="24" align="top" alt=""> Recommended test workflow

1. Run the controller under test in a real cluster, for example kind.
2. Run the same test against about 20 KWOK clusters and 20 KWOI clusters.
3. Compare memory, reconcile time and API calls on the hub.
4. If the numbers match closely, scale KWOI up until something breaks.
5. Confirm the bottleneck on a few real clusters.

Run KWOI on a separate machine or set resource limits, so it does not compete with the hub for CPU and memory.

## <img src="docs/brand/classic/emoji-128/kwoi-classic-development.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-development.png#gh-dark-mode-only" width="32" align="top" alt=""> Development

```bash
make hooks                # once: git hooks via pre-commit (checks on commit, unit tests on push)
make test                 # unit + integration (real HTTPS server, client-go, kubectl)
make test-race
make test-compatibility   # compare against a kind cluster
make benchmark            # simulator-only scenarios -> docs/benchmarks/results
make docker-build
make release-snapshot     # local dry run of the release (GoReleaser) -> dist/
scripts/test-homebrew-cask.sh   # install the generated cask from dist/ (macOS, Homebrew)
```

CI (`.github/workflows/`): `ci.yaml` runs the pre-commit hooks, tests, race tests and the kind
compatibility check once per push to `main` or pull request, and skips documentation-only
changes. `packaging.yaml` dry-runs the release (GoReleaser snapshot, `install.sh`, Homebrew
cask, Docker image) only when packaging files change, or by hand.

Releases: only pushing a tag `v*` publishes a version, via `.github/workflows/release.yaml`. GoReleaser builds
Linux/macOS binaries for amd64 and arm64, publishes a GitHub release with `checksums.txt` and
commits the Homebrew cask `Casks/kwoi.rb` to `main`.

Project process and status: [AGENTS.md](AGENTS.md), [ROADMAP.md](ROADMAP.md),
[PROGRESS.md](PROGRESS.md).

## <img src="docs/brand/classic/emoji-128/kwoi-classic-contributing.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-contributing.png#gh-dark-mode-only" width="32" align="top" alt=""> Contributing

KWOI is a purely agentic project. Code, tests and docs are written by AI coding agents, and
**only agent-authored contributions are accepted.** Humans steer through issues and reviews.
Read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## <img src="docs/brand/classic/emoji-128/kwoi-classic-limitations.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-limitations.png#gh-dark-mode-only" width="32" align="top" alt=""> Limitations

KWOI is a test simulator, not a Kubernetes distribution:

- no RBAC (any valid cluster token is admin)
- no admission webhooks
- no schema validation for custom resources
- no container execution, logs and exec are not real
- Jobs complete (or fail, with `--pod-failure-rate` or the `pod-failure` scenario) after
  `--job-pod-duration`, so Argo CD hooks and Helm hook Jobs finish, but their commands do not run.
  Charts that rely on what a Job produces, e.g. certificates or Secrets, must be adapted.
  Example kube-prometheus-stack: turn off the admission-webhook certgen Job
  (`prometheusOperator.admissionWebhooks.enabled=false`, `patch.enabled=false`, `tls.enabled=false`);
  see [examples/argocd/stack/applicationsets.yaml](examples/argocd/stack/applicationsets.yaml)
- Volumes are simulated: PersistentVolumeClaims are bound without PersistentVolume objects,
  and nothing is stored in them

See [docs/compatibility.md](docs/compatibility.md) for details.

## <img src="docs/brand/classic/emoji-128/kwoi-classic-license.png#gh-light-mode-only" width="32" align="top" alt=""><img src="docs/brand/astral/emoji-128/kwoi-astral-license.png#gh-dark-mode-only" width="32" align="top" alt=""> License

Apache License 2.0, see [LICENSE](LICENSE).

<p align="center">
  <img src="docs/brand/classic/animated/kwoi-classic-snoring-transparent.gif#gh-light-mode-only" width="64" alt="KWOI mascot sleeping"><img src="docs/brand/astral/animated/kwoi-astral-snoring-transparent.gif#gh-dark-mode-only" width="64" alt="KWOI mascot sleeping"><br>
  <sub>Idle clusters sleep. So does the koi.</sub>
</p>
