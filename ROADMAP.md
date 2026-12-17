# Roadmap

Implementation order derived from SPECIFICATION.md §26. Each task is detailed in `tasks/`.
Status lives in PROGRESS.md (not here).

## Milestones

| Milestone | Spec | Tasks | Quality gates (AGENTS.md §11) |
|---|---|---|---|
| M0 Research & architectural validation | §26 M0 | 00 | 1 |
| M1 Core multi-cluster API | §26 M1 | 01, 02, 03, 04, 05 | 2, 3, 4 |
| M2 Workload simulation | §26 M2 | 06 | 5 |
| M3 GitOps compatibility | §26 M3 | 07 | 7 |
| M4 Initial scale benchmark | §26 M4 | 08, 09 | 6, 8 |
| M5 Extended scale benchmark | §26 M5 | 08 (extended), 09 | 9 |
| Delivery (cross-cutting) | §23, §28 | 10 | — |
| M6 Extensibility (future) | §26 M6 | not yet tasked | — |

## Task dependency graph

```text
00-research
   └─> 01-vertical-slice
         ├─> 02-cluster-registry ──┐
         ├─> 03-storage ───────────┼─> 05-watch-engine ─┐
         └─> 04-api-semantics ─────┘                    │
                                                         v
                                            06-workload-simulation
                                                         │
                                ┌────────────────────────┤
                                v                        v
                     07-argocd-integration       08-scale-testing ─> 09-optimization
                                │                        ^
                                └────────────────────────┘ (GitOps benchmark stages)
10-delivery: starts after 01, finalized after 08.
```

Eligibility rule: a task is eligible when all upstream tasks are complete (or explicitly
marked "sufficient for downstream" in PROGRESS.md).

## Future (M6, not to be started before M4 is complete)

Configurable lifecycle rules (KWOK-Stage-like), CRDs and generic custom resources (done, ADR 0008),
failure/latency scenarios (§25), Sveltos evaluation (done, docs/sveltos.md), real etcd backend, hybrid profiles (§24),
hostname-based routing.
