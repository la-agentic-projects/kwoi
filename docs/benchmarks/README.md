# Benchmarks

Measured results only. Raw machine-readable results (JSON) and per-run Markdown live in
[results/](results/); server logs of benchmark runs are not committed.

## Environment

| Item | Value |
|---|---|
| Machine | Apple M-series (arm64), 18 CPU cores, 64 GiB RAM, macOS (Darwin 27.0) |
| Go | go1.27.4 (simulator built with `make build`, CGO disabled) |
| Simulator | single `kwoi serve` process, 8 simulation workers, default delays (schedule 100 ms, start 500 ms, ready 200 ms) unless noted |
| Load generator | `kwoi bench`, separate process on the same host, client-go, concurrency 64 |
| Argo CD runs | kind v0.33 (Kubernetes v1.37.0) in Docker Desktop VM: 18 CPUs, 15.7 GiB; Argo CD v3.6.4 upstream manifests; KWOI in the same kind cluster |

Load generator and server share the host, so CPU-bound phases (GET/LIST throughput) measure
both; memory and idle-CPU numbers are server-only (sampled with `ps` on the server PID and the
server's `/kwoi/v1/stats` after a forced GC).

## Simulator-only scenarios (`scripts/benchmark.sh <scenario>`)

Workload = Deployment (3 replicas) + Service + ConfigMap in namespace `default`.
"Ready" = every Deployment reports all replicas available, verified by LIST from the client.
See the summary table in [summary.md](summary.md) (generated from the JSON results).

## GitOps (real Argo CD) stages (`tests/e2e`)

Applications are real Argo CD Applications (automated sync, prune, self-heal) whose
`Synced`/`Healthy` status is computed by Argo CD from observing the simulated clusters.
Results: `results/*-argocd-stage<N>.json`, summary in [summary.md](summary.md).

## Profiling

Profiles and before/after optimization results: [profiling.md](profiling.md).

Largest scale on one machine (350,000 empty clusters; 125,000 clusters with 625,000
workloads): [max-scale.md](max-scale.md). KWOK vs. KWOI without GitOps in the same container VM
(empty clusters and clusters with podinfo, series 2026-12-30): [kwok-vs-kwoi-baseline.md](kwok-vs-kwoi-baseline.md).

Maximal GitOps tests, series 2026-12-30 (podinfo via Helm in every managed cluster, drift
correction, sharding; same test for all tools): [argocd-max.md](argocd-max.md) (up to 4,000
managed clusters), [flux-max.md](flux-max.md) (15,000), [sveltos-max.md](sveltos-max.md) (10,000;
centralized, local and pull mode). Comparison of the three tools: [gitops-max.md](gitops-max.md).
The max tests use minimal clusters; Argo CD's cost per cluster under load (objects, CRDs, change
rate; cost model for other environments, 2027-01-01): [argocd-load.md](argocd-load.md).
Earlier Sveltos agent-grouping study (2026-12-24): [sveltos-agent-grouping.md](sveltos-agent-grouping.md).

## Reproduction

```bash
make build
scripts/benchmark.sh smoke small baseline medium initial      # make benchmark
scripts/benchmark.sh large extended primary                   # make benchmark-scale
scripts/benchmark.sh empty-1000 dense-1000 wide-5000 empty-15000
KWOI_BENCH_ARGS="--steady-wait 90s" scripts/benchmark.sh initial   # adds a steady-state sample
scripts/e2e.sh setup
for s in 1 2 3; do KWOI_E2E_STAGE=$s scripts/e2e.sh test -run TestArgoCDScale; done
scripts/e2e.sh tune && KWOI_E2E_STAGE=4 scripts/e2e.sh test -run TestArgoCDScale
```

## Infrastructure stack with Argo CD, compared with KWOK (`TestArgoCDStack`)

podinfo, kube-prometheus-stack, external-secrets and cert-manager per cluster through
ApplicationSets; controller memory limits, sharding and OOMKilled points; side by side
with a KWOK run on the same machine: [kwok-comparison.md](kwok-comparison.md). Results:
`results/*-argocd-stack-*.json`.

## Argo CD, Flux and Sveltos on the same clusters (`TestGitOpsStack`)

One app up to the limit and four apps from 10 to 100 clusters, resources per component:
[gitops-comparison.md](gitops-comparison.md). Results: `results/*-gitops-*.json`.
