# ADR 0013: Workload failures as cluster configuration, node lifecycle from a reference run

Status: Accepted (2026-12-23)

## Context
Task 17 (SPECIFICATION §25) needs unhealthy nodes, pod startup failures and failed rollouts that
clients observe in resource state. They must be deterministic, cost nothing when unused and be
switchable per cluster at runtime (scenarios, ADR 0012) and declaratively.

## Decision
- **State lives in `cluster.Config.Workload`** (`notReadyNodes`, `failingImages`,
  `imagePullFailureRate`, `seed`), not in node or pod objects. It is the simulated "physical"
  truth (which kubelets are down, which registries fail); the engine derives the Kubernetes
  objects from it. Scenarios, `kwoi update cluster`, the admin API and the Simulation file all
  set the same field, and reverting means restoring it. The engine reads it with one atomic
  load; `nil` keeps the previous cost.
- **Node failure semantics come from a reference run** on kind v1.37 (kubelet stopped on the
  node; 2026-12-23): conditions Unknown/`NodeStatusUnknown`, `unreachable:NoSchedule`, pods only
  `Ready=False`, and no NoExecute taint or eviction when every node is down (full disruption).
  KWOI implements the node lifecycle and taint eviction controller rules for one zone: NoExecute
  and eviction after `tolerationSeconds` in normal state, none in full or small-cluster partial
  disruption, evicted pods Terminating until the kubelet is back. Not modelled:
  node-monitor-grace-period (applied at once) and eviction rate limits.
- **Default tolerations at pod creation** (DefaultTolerationSeconds admission, 300 s,
  `--default-toleration-seconds`), so eviction timing follows the same pod fields as in a real
  cluster. Adds two tolerations (~210 bytes of JSON) per stored pod version. Measured with
  `kwoi bench --scenario baseline` (100 clusters, 1,500 pods), heap after GC right after
  creation, watch history included: 34.7 → 36.4 MiB (+1.7 MiB, +4.9 %), macOS arm64,
  2026-12-23. Accepted for API fidelity; history entries expire with the watch history TTL.
- **Image pulls fail** for configured patterns, a seeded rate, and registry hosts under the
  reserved `.invalid` TLD. The last needs no configuration and fails on any real cluster too,
  which makes the kind reference comparison possible.
- The existing deployment controller already implements `progressDeadlineSeconds`; it is now
  covered by the reference comparison.

## Rejected
- Writing failure state directly into Node/Pod objects from the scenario: the simulated kubelet
  and scheduler would overwrite it, and revert would have to reconstruct objects.
- `CreateContainerConfigError` for missing ConfigMap/Secret references: charts that expect Secrets
  created by Jobs (which do not run, see docs/testing-with-kwoi.md, Limitations) would stop becoming Ready.
- Per-node heartbeats/Leases to detect failures: per-node periodic work contradicts the idle-CPU
  requirement (ADR 0004).
