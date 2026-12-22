# Task 26: DaemonSet simulation

## Objective
DaemonSets run one simulated pod per eligible node and report status, so charts with node
agents (node-exporter, log shippers, CNI-like agents) become Healthy.

## Scope
- DaemonSet controller: one pod per node that matches nodeSelector/required node affinity and
  whose NoSchedule/NoExecute taints are tolerated; pods pinned with the node-affinity term
  `metadata.name` (as the real controller does, honored by the simulated scheduler);
  automatic DaemonSet tolerations (not-ready, unreachable, disk/memory/pid-pressure,
  unschedulable; network-unavailable for hostNetwork).
- Status: `desiredNumberScheduled`, `currentNumberScheduled`, `numberMisscheduled`,
  `numberReady`, `numberAvailable`, `numberUnavailable`, `updatedNumberScheduled`,
  `observedGeneration`; ControllerRevisions and `controller-revision-hash`/`pod-template-
  generation` labels; RollingUpdate (maxUnavailable, maxSurge) and OnDelete.
- Reacts to node count changes and unreachable nodes (task 17).

## Dependencies
06, 17.

## Relevant requirements
SPECIFICATION §12, README limitation "no Jobs" (DaemonSet part).

## Acceptance criteria
- Status and pod shape (tolerations, affinity, labels) match kind for a DaemonSet on all
  nodes and after a template update (reference comparison).
- Argo CD reports a DaemonSet Healthy after rollout (e2e).

## Required tests
Unit tests (node eligibility, tolerations), integration tests, compatibility scenario, e2e.

## Validation commands
```bash
go test ./internal/simulation/ ./tests/integration/ -run 'DaemonSet'
make test-compatibility
```

## Expected deliverables
Controller, docs/compatibility.md controller table.

## Non-goals
Preemption, resource-based scheduling, surge across node pools.
