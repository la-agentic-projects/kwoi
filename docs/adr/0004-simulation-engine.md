# ADR 0004: Shared event-driven simulation engine with built-in rules

Status: Accepted (2026-12-17)

## Decision
- Storage write hooks enqueue `(cluster, controller, namespace/name)` keys into one shared,
  de-duplicating delaying work queue (`client-go/util/workqueue`), processed by a fixed,
  configurable worker pool. No per-cluster goroutines, timers or polling.
- Delays (scheduling, startup, readiness, termination) are `AddAfter` on the shared queue.
- Controllers: scheduler, pod lifecycle, ReplicaSet, Deployment, namespace finalizer, owner
  GC, node status. They read/write through the same registry layer as API requests so watch
  events, RV and generation semantics are identical.
- Randomness (failure probability, jitter) is derived from `hash(seed, cluster, uid, step)` so
  results are deterministic for a given seed regardless of worker scheduling.
- Lifecycle steps are expressed as data (KWOK-Stage-like: match → delay → transition) in Go
  for the MVP; a declarative LifecycleRule file format is a Milestone 6 extension.

## Rejected
- KWOK Stage engine reuse: depends on gojq + Go templates + cel-go evaluated per transition and
  on informers against a real API server; CPU cost per transition is high at 10^6 transitions.
- controller-runtime managers per cluster: violates shared-infrastructure constraint.
