# ADR 0012: Scenarios as a bounded in-memory registry over fault profiles

Status: Accepted (2026-12-22)

## Context
Task 16 (SPECIFICATION §25) needs failure and latency scenarios on many clusters with a
duration, deterministic selection and seeds. Tasks 14/15 already provide per-cluster fault
profiles, availability and one-shot watch disruptions. Idle CPU must stay near zero.

## Decision
- `internal/scenario.Manager` (server side, admin API `/kwoi/v1/scenarios`) applies one of the
  existing mechanisms to the selected clusters: fault profile (http-*, timeout,
  watch-disconnect, latency), `available=false` (api-unreachable) or deletion
  (cluster-removal). It stores each cluster's previous state and restores it on stop or
  expiry. No new request-path code: clusters outside scenarios keep the one-atomic-load cost.
- One `time.AfterFunc` per scenario, nothing per cluster; at most 100 active scenarios.
- **No stacking:** a cluster is in at most one scenario; overlapping selections are rejected
  with 409 before anything changes. Stacking profiles (e.g. latency plus 503) would need
  merge rules for every field pair and make revert order-dependent. Combined faults stay
  possible through one manual profile (`kwoi update cluster`).
- **Determinism:** `--clusters N` takes the first N of a seeded permutation of the sorted
  candidates; each cluster's fault PRNG is seeded from hash(scenario seed, cluster name).
  A missing seed is drawn randomly and reported, so every run can be repeated.
- **Recovery:** `cluster-removal --recover` recreates the cluster with its old name, UID,
  token and configuration (`cluster.Registry.Recreate`) but empty state, like a cluster
  restored without a backup; existing kubeconfigs and Argo CD secrets keep working. A
  cluster recreated by someone else meanwhile is not replaced.
- State is in memory (ADR 0003); a restart ends all scenarios.

## Rejected
- Client-side scenarios (CLI loops and sleeps): the CLI would have to stay running and an
  interrupted CLI would leave faults behind.
- Scenarios in the Simulation file (`spec.scenarios`): optional in task 16, not needed by the
  current tests; can call the same manager later.
- Wall-clock scheduling of scenarios: non-goal of task 16.
