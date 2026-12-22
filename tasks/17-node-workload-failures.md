# Task 17: Node and workload failure simulation

## Objective
Simulate failures that are visible in resource state, not in API errors: unhealthy nodes,
pods that never start and Deployments whose rollout fails.

## Scope
- Node NotReady: `Ready=False/Unknown` condition, taints `node.kubernetes.io/not-ready` /
  `unreachable`, pods on the node become NotReady; after a configurable eviction delay pods
  are deleted and rescheduled by the simulated scheduler. Node recovery reverses it.
- Pod startup failures: `ImagePullBackOff`/`ErrImagePull` (e.g. images matching a pattern or
  with a probability), `CreateContainerConfigError` for missing ConfigMap/Secret refs if
  cheap to detect.
- Deployment rollout failure: `progressDeadlineSeconds` respected, `Progressing=False` with
  reason `ProgressDeadlineExceeded` when new pods do not become ready.
- Configuration in the Simulation file and per cluster via the scenario CLI (task 16 types
  `node-not-ready`, `image-pull-failure`).
- Existing CrashLoopBackOff simulation (task 06) stays and is reused.

## Dependencies
06 (workload simulation), 16 (scenario CLI for runtime activation).

## Relevant requirements
SPECIFICATION §25 (Node NotReady, pod startup failures, CrashLoopBackOff, rollout failures),
§12 (simulation engine).

## Acceptance criteria
- Status fields, conditions and reasons match a real cluster (reference comparison with kind
  where reproducible: image pull failure, progress deadline).
- Argo CD reports the affected Applications as Degraded/Progressing as it would for a real
  cluster (e2e).
- Deterministic with a fixed seed.

## Required tests
Simulation unit tests, integration tests, compatibility scenarios against kind,
Argo CD e2e scenario.

## Validation commands
```bash
go test ./internal/simulation/ ./tests/integration/ -run 'NodeNotReady|ImagePull|ProgressDeadline'
make test-compatibility
```

## Expected deliverables
Simulation changes, tests, docs/compatibility.md workload table update.

## Non-goals
Real kubelet heartbeats/leases at scale unless needed by a supported client. Resource
pressure (memory/disk) eviction.
