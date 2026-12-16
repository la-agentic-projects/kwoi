# Task 06: Workload simulation

## Objective
Shared event-driven engine making Nodes, Pods, ReplicaSets, Deployments and Namespaces behave
like a real cluster without containers.

## Scope
- Shared delaying work queue with fixed workers; deterministic seed.
- Node simulation (status, capacity, conditions), scheduler (round-robin over Ready,
  schedulable nodes honoring nodeSelector/taints), pod lifecycle with configurable delays and
  failure probability, ReplicaSet and Deployment controllers (rolling replacement, status,
  conditions), namespace finalization, owner-reference GC (background/foreground/orphan),
  pod graceful deletion.

## Dependencies
05.

## Relevant requirements
§12, §13, §26 M2.

## Acceptance criteria
- `kubectl create deployment nginx --image=nginx --replicas=3` → 3 Ready pods,
  Deployment Available (integration test, quality gate 5).
- Scaling, image update rollout, deletion cascade tested.

## Required tests
Unit tests per controller; integration tests via kubectl/client-go.

## Validation commands
`go test -race ./internal/simulation/... ./tests/integration/ -run Workload`

## Expected deliverables
internal/simulation/...

## Non-goals
StatefulSet/DaemonSet/Job controllers (future), declarative LifecycleRule API (M6).
