# ADR 0014: Job and DaemonSet controllers modelled on kube-controller-manager

Status: Accepted (2026-12-23)

## Context
Tasks 25 and 26 add the Job and DaemonSet controllers, so Helm and Argo CD hook Jobs finish and
charts with node agents become Healthy. Clients (Argo CD health checks, `kubectl rollout status`,
Helm `--wait`) read status fields, conditions, labels and ControllerRevisions, so these have to
look like a real cluster's. The engine (ADR 0004) is shared by all clusters and must stay idle
when nothing changes.

## Decision
- **Follow the upstream controllers' rules, not their structure.** Each controller is one sync
  function in the shared engine (`internal/simulation/job.go`, `daemonset.go`) that re-derives
  the state from the store, like the other controllers. The rules come from the
  kube-controller-manager v1.37 source (`pkg/controller/job`, `pkg/controller/daemon`,
  `pkg/controller/podgc`) and from reference runs on kind; field values are checked by the
  reference comparison in `tests/compatibility`.
- **Job pods finish after `jobPodDuration`** (`--job-pod-duration`, default 1 s) once Ready,
  because no command runs; container start failures (`--pod-failure-rate`, per cluster
  `workload.podFailureRate`, the `pod-failure` scenario) make them fail. The pod tracking
  protocol is kept (finalizer `batch.kubernetes.io/job-tracking`, `uncountedTerminatedPods`,
  then counts), since clients see its intermediate states.
- **Revision hashes are computed like kube-controller-manager**: FNV-32a over the spew dump of
  the pod template (`controller.ComputeHash`), using the same `go-spew` configuration. KWOI
  produces identical `controller-revision-hash` values (DaemonSet) and, reusing the function,
  identical `pod-template-hash` values and ReplicaSet names (Deployment; before, a JSON-based
  hash gave different values). `go-spew` was already an indirect dependency.
- **Node changes re-sync DaemonSets through a marker key.** Store events are delivered under
  the store lock, so the event handler cannot list DaemonSets; it queues one per-cluster key
  (deduplicated by the work queue) that a worker expands into the cluster's DaemonSets.
  Clusters without DaemonSets pay one empty list per node change; node changes are rare (no
  heartbeats).
- **Pod GC for orphaned pods**: pods bound to a deleted node are marked Failed with
  `DisruptionTarget`/`DeletionByPodGC` and force-deleted after a 40 s quarantine, as the
  pod GC does. Without it, pods of removed nodes (node count reduced) stayed forever. One
  delayed key per deleted node, no polling. The quarantine is an engine setting
  (`OrphanQuarantine`) so tests can shorten it.
- **The DaemonSet template generation annotation** (`deprecated.daemonset.template.generation`)
  is maintained by the registry, like the API server's DaemonSet strategy.

## Consequences
- Helm hooks and Argo CD PreSync/PostSync Jobs complete; failure behavior (backoff limit,
  deadlines) can be exercised with the failure profiles. Anything a Job would create (Secrets,
  certificates) still does not exist.
- DaemonSets report the same status and objects as on kind; node-level failures (task 17)
  affect them the same way (unreachable nodes leave `desiredNumberScheduled`).
- Not modelled: `podFailurePolicy`, `successPolicy`, per-index backoff, the failed daemon pod
  back-off, hash collisions, Events. Measured cost on `kwoi bench --scenario baseline` (100
  clusters, 1,500 pods, isolated servers, 2026-12-23): heap in use 54.4/54.6 MiB vs.
  55.6/54.8 MiB before task 26, RSS 113 vs. 114 MiB, idle CPU 0 %; no measurable difference.
