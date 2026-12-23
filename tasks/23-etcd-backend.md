# Task 23: Real etcd storage profile (done)

## Objective
"Real storage benchmark" profile (SPECIFICATION §24): simulated API and controllers on top of
one shared real etcd, to evaluate storage capacity, latency, watch throughput and compaction.

## Scope
- Storage backend implementing the existing interface on etcd v3 with Kubernetes-compatible
  key layout (`/registry/<resource>/<cluster>/...`), serialization and revision mapping to
  resourceVersion.
- One etcd for all clusters (no per-cluster etcd, AGENTS.md §2).
- Benchmark scenarios measuring etcd metrics, not generic KV benchmarks.

## Dependencies
03, 05, 08.

## Relevant requirements
SPECIFICATION §24 (real storage benchmark), §11.

## Acceptance criteria
Compatibility and watch tests pass on the etcd backend; benchmark report with etcd DB size,
latencies and compaction behavior at 1,000 and 15,000 clusters.

## Required tests
Storage conformance tests run against both backends.

## Validation commands
`KWOI_STORAGE=etcd go test ./internal/storage/... ./tests/integration/`

## Expected deliverables
Backend, ADR, benchmark report.

## Non-goals
Default mode change (memory stays default). etcd clustering/HA.

## Outcome (2026-12-23)
Done as a write-through profile (ADR 0017, docs/storage-etcd.md), with two deliberate
deviations from the scope above: the key prefix defaults to `/kwoi` and `/registry` is refused
(KWOI must never write into a real cluster's key space; below the prefix the layout is
kube-apiserver's, with the cluster inserted), and resourceVersions stay per-cluster counters
instead of the global etcd revision (one etcd serves all clusters; each object keeps its etcd
mod_revision for the update preconditions). The storage tests run with a persister
(`TestPersister`), the integration suite and the compatibility comparison run on both profiles
(`KWOI_STORAGE=etcd`, build tag `etcd`).
