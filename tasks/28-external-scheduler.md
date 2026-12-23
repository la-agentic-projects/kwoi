# Task 28: External scheduler support (opt-in per pod)

## Objective
Let a real kube-scheduler schedule selected pods of a simulated cluster (ADR 0019), and leave
pods for an unknown scheduler Pending as a real cluster does.

## Scope
- KWOI's simulated scheduler binds only pods whose `spec.schedulerName` is empty or
  `default-scheduler`; others stay Pending (no `PodScheduled=False` written by KWOI).
- Serve, stored only, the types kube-scheduler v1.37 lists and watches: `replicationcontrollers`;
  `storage.k8s.io/v1` `csinodes`, `csidrivers`, `csistoragecapacities`, `volumeattachments`;
  `resource.k8s.io/v1` `deviceclasses`, `resourceclaims`, `resourceslices`, `devicetaintrules`
  (discovery and OpenAPI from the captured reference data, skill `add-resource-type`).
- Documentation: running kube-scheduler against a simulated cluster.

## Dependencies
24 (ADR 0019).

## Relevant requirements
SPECIFICATION §24 (real scheduler), AGENTS.md §2 (opt-in only, nothing per cluster by default).

## Acceptance criteria
A pod for another scheduler stays Pending (also in the reference comparison against kind); a
real kube-scheduler v1.37 syncs its caches against a simulated cluster and binds its pods;
other pods are unaffected.

## Required tests
Simulation unit test for the schedulerName filter; compatibility scenario (pending pod);
integration test with the new types (CRUD, discovery); a manual or scripted run of
kube-scheduler (container) documented with its result.

## Validation commands
`go test ./internal/simulation/ ./tests/integration/`, `make test-compatibility`.

## Expected deliverables
Code, tests, docs/compatibility.md rows, a short guide.

## Non-goals
Simulating CSI or DRA behavior for the new types; resource-aware simulated scheduling.
