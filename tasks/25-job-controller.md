# Task 25: Job simulation

## Objective
Jobs complete in simulated clusters, so Helm hooks, migration Jobs and charts that wait for Jobs
(e.g. kube-prometheus-stack admission certgen) work without changes.

## Scope
- Job controller in the shared engine: selector and labels defaulting (`batch.kubernetes.io/
  controller-uid`, `job-name`), pods from the template (`<job>-<random>`, ownerReference,
  tracking finalizer `batch.kubernetes.io/job-tracking`), `parallelism`, `completions`
  (NonIndexed and Indexed with `completion-index`), `backoffLimit`, `activeDeadlineSeconds`,
  `suspend`, `ttlSecondsAfterFinished`.
- Pod completion: pods owned by a Job finish after a configurable run duration
  (`--job-pod-duration`, default 1s): phase Succeeded, container terminated `Completed` exit 0,
  Ready=False `PodCompleted`. `--pod-failure-rate` makes Job pods fail (exit 1, `Error`), which
  counts against `backoffLimit`.
- Job status: `active`, `ready`, `terminating`, `succeeded`, `failed`, `startTime`,
  `completionTime`, `uncountedTerminatedPods`, conditions `SuccessCriteriaMet`/`Complete`,
  `FailureTarget`/`Failed` (reasons `BackoffLimitExceeded`, `DeadlineExceeded`), `Suspended`,
  as kube-controller-manager v1.37 sets them.

## Dependencies
06 (workload simulation).

## Relevant requirements
SPECIFICATION §12 (simulation engine), §13 (lifecycle), README limitation "no Jobs".

## Acceptance criteria
- Status fields, conditions and reasons of a completing and of a failing Job match kind
  (reference comparison).
- Argo CD reports a Job Healthy after completion and Degraded after backoffLimitExceeded; a
  Helm-style PreSync hook Job lets the sync continue (e2e).
- No per-Job timers besides queued delays; idle CPU unchanged.

## Required tests
Unit tests (pod naming, status counting), integration tests with client-go, compatibility
scenarios, Argo CD e2e scenario.

## Validation commands
```bash
go test ./internal/simulation/ ./tests/integration/ -run 'Job'
make test-compatibility
```

## Expected deliverables
Controller, config flag, docs/compatibility.md controller table, README limitation update.

## Non-goals
CronJob scheduling, pod failure policies (`podFailurePolicy`), `successPolicy`, elastic
Indexed Jobs, `managedBy`.
