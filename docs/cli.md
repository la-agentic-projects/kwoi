# CLI reference

Every command talks to the simulator started with `kwoi serve` (credentials in `~/.kwoi`, or
`$KWOI_DATA_DIR`). `kwoi <command> --help` lists all flags.

## Commands

| Command | Purpose |
|---|---|
| `kwoi serve [--config sim.yaml]` | Run the simulator (flags: delays, failure rate, workers, seed, watch limits, `--pprof`) |
| `kwoi serve --memory-limit 3Gi` | Go soft memory limit (or `GOMEMLIMIT`): at ~1.5× the live heap (`heapAllocBytes` of `kwoi get stats`) about a third less peak memory for ~15 % more CPU ([measured](benchmarks/profiling.md#7-process-memory-vs-live-heap-soft-memory-limit-measured-2026-12-23)) |
| `kwoi serve --ui [--ui-listen 127.0.0.1:6480]` + `kwoi ui` | Read-only web UI: fleet overview (counts, fleet map, scenarios, searchable cluster list) and a view per cluster (deployments, nodes, pods, fault profile). Plain HTTP on loopback, no credentials in the UI, no authentication; `kwoi ui` opens it (`--no-open`: print the address). Off by default ([ADR 0025](adr/0025-read-only-web-ui.md)) |
| `kwoi stop [--force] [--timeout 15s]` | Stop the server of the data dir: shows PID, address, uptime and clusters and asks; `--force` stops without asking and kills the process if it has not exited after `--timeout`. The process is identified by the server itself (admin API with the token from `admin.json`), so another process with a reused PID is never signalled. Without a terminal it stops only with `--force` |
| `kwoi serve --persist-clusters=false` | Start empty after every restart. By default the clusters' names, tokens and configuration (not their objects) are kept in `<data-dir>/clusters.json` and restored, so kubeconfigs and GitOps registrations survive a restart or crash ([ADR 0027](adr/0027-persisted-cluster-identities.md)) |
| `kwoi create cluster NAME` / `create clusters --replicas N` | Create one / many clusters |
| `kwoi serve --seed-profile ops=./profiles/ops` + `kwoi create clusters --replicas 100 --seed-profile ops` | Realistic clusters: every new cluster contains the manifests of the profile (CRDs, ConfigMaps, anything), also after `reset` and restore ([seed profiles](testing-with-kwoi.md#realistic-clusters-seed-profiles), [ADR 0028](adr/0028-seed-profiles.md)) |
| `kwoi get clusters`, `describe cluster NAME`, `get stats` | Inspect |
| `kwoi update cluster NAME --nodes 5 --available=false` | Reconfigure (availability simulates an outage) |
| `kwoi update cluster NAME --not-ready-nodes 1 --failing-images 'nginx:1.99'` | Unreachable nodes and failing image pulls ([workload failures](compatibility.md#workload-failures-task-17)); `--clear-workload-faults` removes them |
| `kwoi update cluster NAME --lifecycle-rules rules.yaml` | Declarative [lifecycle rules](#lifecycle-rules) (KWOK Stage format); `--clear-lifecycle-rules` removes them |
| `kwoi update cluster NAME --latency 200ms --jitter 50ms --error-rate 0.1 --error-code 429` | Inject API latency, errors and timeouts ([fault injection](compatibility.md#fault-injection-tasks-14-15)); `--clear-faults` removes them |
| `kwoi simulate failure --type http-503 --clusters 100 --duration 5m --seed 1` | Time-limited failure scenario on many clusters: `api-unreachable`, `http-429\|500\|503`, `timeout`, `watch-disconnect`, `cluster-removal [--recover]`, `node-not-ready [--nodes N]`, `image-pull-failure [--images P]`, `pod-failure [--rate R]` ([scenarios](compatibility.md#scenarios-task-16)) |
| `kwoi simulate churn --updates-per-second 1 --object configmap\|lease\|node-status --duration 30m` | Continuous changes like heartbeats and status updates of real clusters (clusters are quiet otherwise); runs alongside failure scenarios; counters in `simulate describe` ([churn](compatibility.md#scenarios-task-16)) |
| `kwoi simulate latency --clusters all --latency 200ms --jitter 50ms --duration 10m` | Time-limited latency scenario; `simulate list`, `describe ID`, `stop ID\|--all` |
| `kwoi simulate watch-reset --prefix p`, `simulate expire-history --clusters a,b` | Close open watches / force clients to relist (410 Gone); profile flags `--watch-disconnect-after`, `--watch-drop-rate` |
| `kwoi reset cluster NAME`, `delete cluster NAME`, `delete clusters --all` | Reset / delete |
| `kwoi kubeconfig NAME...` | Kubeconfig for one or more clusters (`--all`, `--prefix` select many) |
| `kwoi serve --cluster-domain kwoi.localhost` + `kwoi kubeconfig NAME --routing host` | Hostname routing: `https://NAME.kwoi.localhost:6443` instead of `/clusters/NAME`, for clients that cannot use a path in the server URL ([endpoints](compatibility.md#endpoints)) |
| `make build-etcd` + `kwoi-etcd serve --etcd-endpoints URL` | etcd storage profile: every change also goes to a real etcd as kube-apiserver writes it, for etcd capacity and latency tests ([docs/storage-etcd.md](storage-etcd.md)) |
| `kwoi kubeconfig --all --merge` | Merge all clusters into `~/.kube/config` (or `$KUBECONFIG`, `--file`); `--context-prefix kwoi-` avoids name clashes |
| `kwoi apply -f examples/simulation.yaml` | Create clusters declared in a Simulation file |
| `kwoi bench --scenario initial` | Simulator-only load generator / benchmark |
| `kwoi argocd clusters` / `argocd apps --repo URL` | Generate Argo CD cluster Secrets / Applications |

Declarative configuration: [examples/simulation.yaml](../examples/simulation.yaml).

## Web UI

`kwoi serve --ui` serves a read-only fleet view on `http://127.0.0.1:6480` (`--ui-listen` for
another address); `kwoi ui` opens it. Design, security and measurements: [ADR 0025](adr/0025-read-only-web-ui.md).

```bash
kwoi serve --ui > kwoi.log 2>&1 &
kwoi ui
kwoi create clusters --replicas 10000
kwoi update cluster cluster-00042 --available=false                   # outage (red)
kwoi update cluster cluster-00100 --latency 200ms                     # fault profile (violet)
kwoi simulate failure --type http-503 --clusters 500 --duration 10m   # scenario (pink)
```

- **Fleet overview:** clusters, nodes, deployments and pods; the fleet map (at most 400 squares;
  colour: worst state of the clusters in a square, strength: share affected); active scenarios;
  the cluster list, sorted by status, with search (name or `label=value`) and status filters.
- **Cluster detail** (click a name): deployments, nodes with their pods, pods by phase (failing
  includes image pull errors), fault profile, Events written by clients (KWOI emits none).
- Values are at most 2 s old. The UI shows no credentials; use `kwoi kubeconfig NAME` to switch
  to kubectl or another UI. It has no authentication: keep it on loopback.

## Failure scenarios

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

Types, selection and semantics: [docs/compatibility.md](compatibility.md#scenarios-task-16).

## Lifecycle rules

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
functions and semantics: [docs/compatibility.md](compatibility.md#lifecycle-rules-task-20).
