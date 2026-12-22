# Task 16: Scenario CLI (`kwoi simulate`) with duration, selection and seed

## Objective
Run failure and latency scenarios against many clusters with one command, time-limited and
reproducible, as described in SPECIFICATION §25.

## Scope
- `kwoi simulate failure --clusters <N|all|names> [--prefix P] [--selector L] --type <api-unreachable|
  http-429|http-500|http-503|timeout|watch-disconnect|cluster-removal> [--rate R]
  --duration 5m [--seed S]`
- `kwoi simulate latency --clusters ... --latency 200ms --jitter 50ms --duration ...`
- `kwoi simulate list|stop <id>`: active scenarios.
- Server-side scenario registry: a scenario applies fault profiles (tasks 14/15) to the selected
  clusters and reverts them when its duration ends. One timer per scenario, not per cluster.
  The registry is bounded.
- `--clusters N` selects N clusters deterministically from the seed.
- `cluster-removal` deletes clusters and, with `--recover`, recreates them with the same
  name and credentials after the duration (cluster recovery).
- Optional: scenarios declared in the Simulation file (`spec.scenarios`).

## Dependencies
14, 15.

## Relevant requirements
SPECIFICATION §25 (CLI examples, deterministic seeds, cluster removal/recovery), §16 (CLI).

## Acceptance criteria
- A scenario on 1,000 clusters is applied and reverted within 2 s each, at idle CPU ≈ 0
  between transitions.
- Same seed gives the same cluster selection and fault sequence.
- Overlapping scenarios on the same cluster are rejected with a clear error, or stacked with
  documented semantics.
- A KWOI restart is documented as resetting scenarios (state is in memory).

## Required tests
Unit tests (selection, registry, expiry), integration test with 100 clusters, e2e smoke test
with Argo CD: a 503 scenario turns Applications into an error state and they recover
(`tests/e2e`).

## Validation commands
```bash
go test ./... -run 'Scenario'
bin/kwoi simulate failure --clusters 100 --type http-503 --duration 2m --seed 1
```

## Expected deliverables
CLI, admin API endpoints, registry, docs (README section "Failure scenarios"), example.

## Non-goals
Node and workload failures (task 17). Scheduling scenarios by wall-clock time.
