# Task 14: Per-cluster API fault injection (errors, latency, timeouts)

## Objective
Let a simulated cluster's API misbehave in controlled, reproducible ways, so management
components (Argo CD, Sveltos, Flux, operators) can be tested against slow and failing clusters.

## Scope
- Extend the cluster config (admin API `ClusterSpec`, `kwoi update cluster`) with a fault
  profile, applied per request in the cluster handler, after authentication:
  - `latency` and `jitter` (added delay per request; watch: only on establishment);
  - `errorRate` (0–1) with `errorCode` 429, 500 or 503; 429/503 carry `Retry-After`;
  - `timeoutRate` (0–1): request hangs until the client disconnects or a cap (`timeoutAfter`,
    default 60 s) passes, then the connection is closed;
  - optional `verbs` filter (e.g. only `list,watch` or only writes).
- Deterministic decisions: per-cluster PRNG seeded from the simulation seed plus cluster name.
  The same seed and request sequence give the same faults.
- The existing `available=false` (503 for everything) stays and is documented as the "outage"
  special case.
- Metrics: `kwoi_injected_faults_total{type}` (no cluster label: cardinality).
- Idle cost stays zero: no per-cluster goroutines or timers; delays use the request goroutine.

## Dependencies
02 (cluster registry), 04 (API semantics).

## Relevant requirements
SPECIFICATION §25 (HTTP 429/500/503, timeouts, latency, jitter, slow API), §20 (metrics),
AGENTS.md §10 (bounded resources).

## Acceptance criteria
- client-go against a faulty cluster observes the configured status codes, `Retry-After`,
  added latency (p50 within ±20 % of configured latency at 0 jitter) and timeouts.
- Other clusters in the same process are unaffected (isolation test).
- Two runs with the same seed produce the same fault sequence.
- Removing the profile restores normal behavior immediately.

## Required tests
Unit tests for the fault decision function; integration tests with real client-go/kubectl
(`tests/integration/faults_test.go`); a Go benchmark showing no overhead when no profile is set.

## Validation commands
```bash
go test ./internal/... ./tests/integration/ -run 'Fault' -race
bin/kwoi update cluster c1 --latency 200ms --jitter 50ms --error-rate 0.1 --error-code 429
```

## Expected deliverables
Fault profile in admin API and CLI, handler middleware, tests, docs/compatibility.md section
"Fault injection", README CLI example.

## Non-goals
Scenario orchestration with durations and cluster selection (task 16). Watch-specific faults
(task 15). Network-level faults below HTTP (TCP resets, TLS failures).
