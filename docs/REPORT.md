# KWOI implementation report

Status as of 2026-12-17. Every number here was measured; see docs/benchmarks/ for the raw data.
Legend: **tested** = covered by automated tests that passed; **measured** = benchmark output;
**not tested** / **planned** are labelled explicitly.

## Executive summary

KWOI is a single Go process that serves thousands of independent Kubernetes API endpoints
(`https://host/clusters/<name>`). They share one HTTPS listener, per-cluster in-memory stores,
and one event-driven simulation engine. Standard kubectl, client-go and an unmodified Argo CD
v3.6.4 operate against the simulated clusters. Pods become Running/Ready without containers,
and Deployments roll out and report realistic status. Argo CD itself evaluates sync and health
from what it observes.

Highlights:

- **Primary scale objective (simulator only), measured:** 15,000 clusters, 75,000 workloads,
  225,000 pods (765,000 objects), all Ready 20.2 s after creation, in one process: RSS 7.6 GiB
  at readiness, steady-state heap 3.8 GiB, GET p99 3.65 ms at 25k req/s, watch delivery p99
  5.3 ms, idle CPU 0%. Since compressed object storage (task 22, 2026-12-23): RSS 4.0 GiB
  at readiness, Ready in 27.0 s, GET p99 4.35 ms (docs/benchmarks/profiling.md §6).
- **Initial target, measured:** 1,000 clusters / 5,000 workloads, all Ready in about 2 s.
  Server RSS < 1 GiB (target < 4 GiB); 1,000 empty clusters < 100 MiB RSS (target < 1 GiB).
- **Real Argo CD, tested:** all 9 GitOps scenarios pass (registration, sync, health,
  self-heal, drift detection, scaling, rollout, pruning, app deletion, API failure/recovery,
  cluster deletion). Stages 1–3 (up to 100 clusters / 500 Applications) are fully Synced and
  Healthy. **Stage 4: 1,000 simulated clusters / 5,000 real Applications all Synced+Healthy**
  (24.6 min, bounded by Argo CD; KWOI 840 MiB, 0.03 cores; Argo CD controller 7.6 GiB, with
  standard resource.inclusions tuning). Stage 5 (15,000 / 75,000 Applications) **not
  attempted**: Argo CD's controller memory extrapolates far beyond the 15.7 GiB Docker VM;
  the blocker is management-plane infrastructure, not the simulator.
- **Sveltos v1.18.0, tested (centralized agent mode):** registration, ConfigMap and Helm
  add-ons, drift detection, classifier, update propagation, stop-matching cleanup (6/6). The
  default agent-in-managed-cluster mode works only for add-on deployment (no containers run).
  See docs/sveltos.md.
- **Compatibility, tested:** 25/25 scenarios match a real kind v1.37.0 API server.

## Implemented architecture

See ARCHITECTURE.md and ADRs 0001–0007. In short: custom REST handlers built on apimachinery
(no k8s.io/apiserver instance per cluster); path-prefix routing; immutable JSON object
storage with per-cluster resourceVersions and bounded history; a shared delaying work queue
with fixed workers; discovery and OpenAPI captured from a real cluster; server-side apply via
apimachinery's field manager.

## Reused open-source components

k8s.io/api, apimachinery (types, errors, selectors, strategic merge patch, managedfields/SSA,
structured-merge-diff), client-go (scheme, workqueue, clientcmd), kube-openapi (spec types),
gnostic-models (OpenAPI v2 protobuf), evanphx/json-patch v4, prometheus/client_golang,
spf13/cobra, sigs.k8s.io/yaml and sigs.k8s.io/json.
Evaluated but not reused: k8s.io/apiserver GenericAPIServer, the CAPI in-memory API server, and
the KWOK Stage engine (reasons are in ADR 0001 and ADR 0004).

## Features, APIs and limitations

The supported and unsupported API surface is in docs/compatibility.md; it is not repeated here.

## Test execution results (tested)

| Suite | Result |
|---|---|
| `go test -race ./...` (unit + integration with real HTTPS, client-go, kubectl) | pass |
| `tests/compatibility` vs kind v1.37.0 | 25/25 match |
| `tests/e2e` TestArgoCDScenarios (real Argo CD v3.6.4) | 9/9 pass |
| `tests/e2e` TestArgoCDScale stages 1–3 | pass |

## Argo CD integration results, resource consumption, bottlenecks, optimizations

See docs/benchmarks/summary.md (all runs) and docs/benchmarks/profiling.md (profiles and
before/after results).

## Outstanding tasks and next steps

See PROGRESS.md ("Next eligible tasks") and ROADMAP.md (M6).

## Reproduction

See the "Reproduction" section of PROGRESS.md and docs/benchmarks/README.md.
