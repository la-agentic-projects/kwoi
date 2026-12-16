# Task 05: Watch engine

## Objective
Correct, bounded LIST/WATCH for thousands of concurrently watched clusters.

## Scope
- ADDED/MODIFIED/DELETED/BOOKMARK, RV-based start, 410 Gone for compacted RVs,
  sendInitialEvents, selector-aware transitions, slow consumer termination, bounded per-cluster
  history (count + age), timeoutSeconds, cluster deletion terminates watches, metrics.

## Dependencies
03, 04.

## Relevant requirements
§14.

## Acceptance criteria
- client-go informer/reflector stays consistent across forced reconnects (test).
- No duplicate/lost events under concurrent writers (test).
- Slow watcher is terminated, memory bounded (test).

## Required tests
Unit tests (internal/storage), integration tests with client-go informers.

## Validation commands
`go test -race ./internal/storage/... ./tests/integration/ -run Watch`

## Expected deliverables
Watch implementation, metrics kwoi_watch_*.

## Non-goals
Watch cache sharing across clusters, protobuf streaming.
