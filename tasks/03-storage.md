# Task 03: Storage hardening

## Objective
Make the in-memory store correct and efficient for Kubernetes semantics at scale.

## Scope
- Per-cluster ResourceVersion, compare-and-swap updates, owner (UID) index, namespace
  filtering, deterministic ordering, pagination with continue tokens, label/field selector
  evaluation, cluster cleanup.
- Storage interface boundary documented for future backends.

## Dependencies
01.

## Relevant requirements
§11, §9 (pagination, selectors, optimistic concurrency).

## Acceptance criteria
- Concurrent update test: no lost updates, conflicts returned correctly.
- Pagination returns every object exactly once for a static set.
- Go benchmarks for create/get/list recorded in docs/benchmarks/.

## Required tests
Unit + race tests in internal/storage.

## Validation commands
`go test -race ./internal/storage/... && go test -bench . -run ^$ ./internal/storage/...`

## Expected deliverables
internal/storage/memory, benchmarks.

## Non-goals
etcd backend; persistent storage.
