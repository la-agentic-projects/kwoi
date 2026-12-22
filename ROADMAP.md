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
| Delivery (cross-cutting) | §23, §28 | 10 | - |
| M6 Extensibility | §26 M6 | 11–24 (see below) | - |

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

## M6 Extensibility

Done: CRDs (ADR 0008), Sveltos evaluation, 11 Sveltos scale, 12 Sveltos rollouts, 13 Sveltos
pull mode, 18 Sveltos policyRefs reference, 19 Flux CD, 14 API fault injection, 15 watch
disruption. Order of the remaining tasks (status in PROGRESS.md):

| Order | Task | Depends on | Notes |
|---|---|---|---|
| 1 | 18 Sveltos policyRefs conflict vs. real cluster | 11 | closes the Sveltos topic |
| 2 | 19 Flux CD integration | 07 | second GitOps reference integration |
| 3 | 14 API fault injection (errors, latency, timeouts) | 02, 04 | §25 part 1 |
| 4 | 15 Watch disruption | 05, 14 | §25 part 2 |
| 5 | 16 Scenario CLI `kwoi simulate` | 14, 15 | §25 part 3 |
| 6 | 17 Node and workload failures | 06, 16 | §25 part 4 |
| backlog | 20 Declarative lifecycle rules | 06 | §13 |
| backlog | 21 Hostname-based routing | 01, 02 | §8 |
| backlog | 22 Compressed object storage (optional) | 03, 09 | only if profiling justifies it |
| future | 23 Real etcd storage profile | 03, 05, 08 | §24 |
| future | 24 Additional hybrid profiles evaluation | 20, 23 | §24, research only |

```text
11 ─> 18
07 ─> 19
02,04 ─> 14 ─> 15 ─> 16 ─> 17 <─ 06
06 ─> 20 ─┐
03,05,08 ─> 23 ─┴─> 24
01,02 ─> 21        03,09 ─> 22
```
