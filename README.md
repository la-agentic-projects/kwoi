# KWOI — Kubernetes Without Infrastructure

**Real APIs. Simulated clusters. Minimal overhead.**

KWOI simulates thousands of independent Kubernetes clusters, their nodes and workloads in a
single process. Every simulated cluster exposes its own stateful, Kubernetes-compatible HTTPS
API that standard clients — `kubectl`, client-go, Argo CD — use unmodified. No kube-apiserver,
etcd, kubelet or container runs per cluster: one shared API server, in-memory storage and one
event-driven simulation engine serve all clusters.

Use it to test software that talks to many Kubernetes clusters (GitOps, fleet management,
operators) at a scale that would otherwise need thousands of real control planes.

## Quick start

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

Pods move through Pending → scheduled → Running → Ready with configurable delays; Deployments
create ReplicaSets, roll out, scale and report status that clients evaluate themselves.

## How it works

```text
kubectl / client-go / Argo CD ──HTTPS──> https://<host>:6443/clusters/<name>/api/...
                                          │ one listener, per-cluster bearer token
                              shared API server (discovery, OpenAPI, CRUD, PATCH, WATCH)
                                          │
                   per-cluster in-memory stores (isolated RVs, objects, watches)
                                          │ change hooks
                   one simulation engine (scheduler, pods, ReplicaSets, Deployments, GC)
```

- [ARCHITECTURE.md](ARCHITECTURE.md) — design; [docs/adr/](docs/adr/) — decisions.
- [docs/compatibility.md](docs/compatibility.md) — supported API surface and deviations.
- [docs/benchmarks/](docs/benchmarks/) — measured results.

## CLI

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

## Argo CD

A real Argo CD installation can manage simulated clusters through standard declarative cluster
Secrets. See [examples/argocd/](examples/argocd/) and `scripts/e2e-argocd.sh`, which builds a
kind management cluster with KWOI ([deploy/kwoi.yaml](deploy/kwoi.yaml)), upstream Argo CD and
an in-cluster Git server, then runs end-to-end scenarios (sync, health, self-heal, drift,
scaling, rollout, pruning, deletion, outage recovery).

## Sveltos

Project Sveltos manages simulated clusters in its centralized agent mode
(`--set agent.managementCluster=true`): add-ons from ConfigMaps and Helm charts, drift
detection, classifiers. See [docs/sveltos.md](docs/sveltos.md) and [examples/sveltos/](examples/sveltos/).

## Development

```bash
make test            # unit + integration (real HTTPS server, client-go, kubectl)
make test-race
make test-compatibility   # compare against a kind cluster
make benchmark       # simulator-only scenarios -> docs/benchmarks/results
make docker-build
```

Project process and status: [AGENTS.md](AGENTS.md), [ROADMAP.md](ROADMAP.md),
[PROGRESS.md](PROGRESS.md).

## Limitations

KWOI is a test simulator, not a Kubernetes distribution: no RBAC (any valid cluster token is
admin), no admission webhooks, no schema validation for custom resources, no container execution,
logs/exec are not real. See [docs/compatibility.md](docs/compatibility.md).

## License

Apache License 2.0 (see [LICENSE](LICENSE)).
