# ADR 0001: One shared, custom Kubernetes-compatible API server built on apimachinery

Status: Accepted (2026-12-17)

## Context
Thousands of simulated clusters must each expose a stateful Kubernetes API without per-cluster
control planes (AGENTS.md §2). Candidates were evaluated by source inspection (Task 00).

## Decision
Implement one HTTPS server with hand-written REST handlers that reuse library code from:
- `k8s.io/api` + client-go scheme: typed decoding/encoding, strict field validation.
- `k8s.io/apimachinery`: metav1 types, Status errors, label/field selectors,
  strategic merge patch, managedfields/SSA (structured-merge-diff), watch event types.
- `evanphx/json-patch` (already an apimachinery dependency): JSON patch and merge patch.
- `k8s.io/client-go/util/workqueue`: shared delaying/rate-limited queue for the simulation engine.

## Rejected alternatives
| Alternative | Reason rejected |
|---|---|
| `k8s.io/apiserver` GenericAPIServer per cluster | Each instance owns handler chains, registries, per-resource cacher goroutines and post-start hooks → violates "no dedicated control plane per cluster"; cost grows per cluster, not per object. |
| Single GenericAPIServer with cluster-aware storage (kcp approach) | Requires forking apiserver request-info/storage key plumbing (kcp maintains a fork). Large, version-coupled dependency; disproportionate for a simulator. |
| Reuse CAPI In-Memory API server (`test/infrastructure/inmemory/pkg/server`) | Inspected v1.15: one TCP listener **per workload cluster** (port range 20000–30000, max ~10k), go-restful routes, PATCH limited to merge/SMP, no JSON patch, watch cannot resume from a resourceVersion (filters a per-watch 1000-event channel), lives in CAPI's test module (pulls controller-runtime + CAPI). Patterns reused conceptually: "resource group" isolation, owner index for GC. |
| KWOK on top of a real kube-apiserver | KWOK simulates nodes/pods but needs one real control plane per cluster. Its Stage model (selector → delay/jitter → next status) is adopted conceptually for lifecycle rules (ADR 0004). |

## Consequences
- We own request semantics; every supported behavior must be tested and listed in
  docs/compatibility.md. Unsupported verbs/subresources return explicit errors.
- Memory/CPU scale with objects and connections, not with cluster count.
