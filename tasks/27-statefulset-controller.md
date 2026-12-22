# Task 27: StatefulSet simulation

## Objective
StatefulSets create ordered pods and report status, so stateful charts (databases, queues,
caches) become Healthy.

## Scope
- StatefulSet controller: pods `<name>-<ordinal>` with `statefulset.kubernetes.io/pod-name`,
  `apps.kubernetes.io/pod-index`, `controller-revision-hash` labels and hostname/subdomain;
  `OrderedReady` (one pod at a time, next after the previous is Ready) and `Parallel`;
  scale down from the highest ordinal; `RollingUpdate` (reverse ordinal, `partition`,
  `maxUnavailable` ignored unless enabled) and `OnDelete`; `ordinals.start`.
- PersistentVolumeClaims from `volumeClaimTemplates` (`<template>-<sts>-<ordinal>`), status
  Bound (simulated provisioning, no PV objects), retained by default
  (`persistentVolumeClaimRetentionPolicy`).
- Status: `replicas`, `readyReplicas`, `currentReplicas`, `updatedReplicas`,
  `availableReplicas`, `currentRevision`, `updateRevision`, `observedGeneration`,
  `collisionCount`; ControllerRevisions.

## Dependencies
06.

## Relevant requirements
SPECIFICATION §12.

## Acceptance criteria
- Pod names, labels and StatefulSet status match kind for create, scale and template update
  (reference comparison).
- Argo CD reports a StatefulSet Healthy after rollout (e2e).

## Required tests
Unit tests, integration tests, compatibility scenario, e2e.

## Validation commands
```bash
go test ./internal/simulation/ ./tests/integration/ -run 'StatefulSet'
make test-compatibility
```

## Expected deliverables
Controller, docs/compatibility.md controller table.

## Non-goals
PersistentVolume objects and storage classes, volume expansion, StatefulSet
`minReadySeconds` edge cases beyond availableReplicas.
