# Task 15: Watch disruption scenarios

## Objective
Simulate watch connection problems that real control planes produce, so informer and
reconnect logic of clients can be tested at scale.

## Scope
Per-cluster fault profile fields (same mechanism as task 14):
- `watchDisconnectAfter` (duration, with jitter): open watches are closed cleanly after this
  time, as kube-apiserver does with `--min-request-timeout`.
- `watchDropRate`: probability that a watch is cut without the final chunk (abrupt close).
- `expireResourceVersions`: the next watch or list with a resourceVersion older than now gets
  410 Gone, which forces clients to relist.
- One-shot admin action `kwoi simulate watch-reset --clusters ...`: closes all open watches of
  the selected clusters immediately.

## Dependencies
05 (watch engine), 14 (fault profile in cluster config).

## Relevant requirements
SPECIFICATION §25 (watch disconnects), §14 (watch semantics), AGENTS.md §9 (watch
reconnection, ResourceVersion semantics).

## Acceptance criteria
- client-go informers recover from each disruption type without missing or duplicating
  events (consistency check against a final LIST).
- `kwoi_watch_terminated_total` reflects the disruptions by reason.
- No goroutine or memory leak after 10,000 forced disconnects (leak test).

## Required tests
Integration tests with real informers in `tests/integration/watch_disruption_test.go`;
goroutine leak test.

## Validation commands
```bash
go test ./tests/integration/ -run 'WatchDisruption' -race -count=3
```

## Expected deliverables
Profile fields, admin action, tests, docs/compatibility.md update.

## Implementation notes (done)
- `expireResourceVersions` is a one-shot action (`kwoi simulate expire-history`), not a
  profile field: "older than now" only makes sense at a point in time.
- Acceptance thresholds in the test reflect client-go's reflector backoff after drops and
  410s (fewer reconnects per second than after clean closes).

## Non-goals
Scenario durations and selection (task 16). Changing normal watch semantics.
