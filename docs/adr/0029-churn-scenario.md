# ADR 0029: Churn scenario

Status: Accepted (2027-01-02)

## Context
Simulated clusters are quiet: after bootstrap nothing changes unless a client writes.
KWOI simulates no node heartbeats, because idle clusters must not cost CPU (AGENTS.md).
Real clusters change all the time: node leases and status, operator writes. The
[Argo CD load test](../benchmarks/argocd-load.md) showed that changes to types a management
plane watches cost it CPU (0.25 cores per 1,000 updates/s), while Leases cost Argo CD
nothing, because it excludes them. Until now that load could only come from a generator
outside KWOI.

## Decision
- New scenario type `churn` (`kwoi simulate churn`). It gives each selected cluster
  `--updates-per-second` updates of one `--object`:
  - `configmap`: `kube-system/kwoi-churn`.
  - `lease`: the node Leases in `kube-node-lease`, created on first use, like kubelet
    heartbeats.
  - `node-status`: the Ready condition's `lastHeartbeatTime`, like kubelet status reports.
- Opt-in and time-limited like every scenario. Clusters outside a churn scenario stay idle.
- One goroutine per scenario, with ticks every 10 ms, round-robin over clusters and nodes.
  Updates go through the registry, so watch events, resourceVersions and managedFields are
  real.
- If the server falls behind, the updates it misses in a tick are counted as
  `updatesBehind` and dropped. The load never piles up.
- Limits: at most 100 updates/s per cluster and 50,000 per scenario.
- Churn changes no cluster configuration. It therefore neither blocks nor is blocked by
  failure scenarios on the same clusters, and it is not part of persisted identities. The
  objects it created stay after it ends.

## Consequences
- 1,000 clusters at 10 updates/s reached about 10,000 updates/s, with 0.1–0.3 % behind. CPU:
  0.31 cores for `configmap`, 0.39 for `lease` and 0.70 for `node-status` (measured
  2027-01-02, MacBook M5 Pro).
- `node-status` has second resolution, so at most one effective change per node and second.
