# ADR 0019: Hybrid profile "real scheduler" (evaluated: go, opt-in per pod)

Status: Accepted (2026-12-23, task 24); implemented in task 28 (docs/hybrid.md)

## Context
SPECIFICATION §24 lists a real scheduler as a hybrid profile. KWOI's simulated scheduler
binds every pod without a node to a Ready node that passes node selector/affinity, taints
and unschedulable checks, chosen by a seeded hash (no resource fit, no spreading;
`internal/simulation/pods.go`). Users
testing scheduling behavior (affinity, topology spread, resources, preemption) on a few
simulated clusters could run the real kube-scheduler against them.

## Experiment (2026-12-23)
`registry.k8s.io/kube-scheduler:v1.37.0` with its own profile `schedulerName: real-scheduler`,
`leaderElect: false`, kubeconfig of a simulated cluster (`kwoi kubeconfig`):

1. **Current KWOI**: the scheduler starts, but its informers never sync: KWOI does not serve 9
   types it lists and watches (`replicationcontrollers`; `storage.k8s.io` `csinodes`,
   `csidrivers`, `csistoragecapacities`, `volumeattachments`; `resource.k8s.io` `deviceclasses`,
   `resourceclaims`, `resourceslices`, `devicetaintrules`), so it schedules nothing. A pod with
   `schedulerName: real-scheduler` was bound and started by KWOI's own scheduler anyway; a real
   cluster leaves pods for an unknown scheduler Pending (compatibility defect).
2. **Experimental build** (throw-away worktree): the 9 types added to the resource catalog as
   stored types, and KWOI's scheduler skipping pods whose `schedulerName` is neither empty nor
   `default-scheduler`. Result: the real scheduler synced and bound `real-scheduler` pods
   (event `Scheduled ... Successfully assigned default/p-real to kwoi-node-1`, reported by
   `real-scheduler`); a Deployment of 60 replicas was Ready after 1 s, spread 20/20/20 over
   the three simulated nodes; a pod requesting 500 CPUs got `FailedScheduling: 0/3 nodes are
   available: 3 Insufficient cpu`; a pod for a non-existing scheduler stayed Pending; pods for
   the default scheduler were still bound by KWOI. Scheduler memory: 27 MiB RSS, 0.05 % CPU.

## Decision
Go, as an opt-in per pod through the standard `schedulerName` field, with no KWOI flag: KWOI
serves the 9 types (stored only, like admission webhook configurations) and its own scheduler
only takes pods for `default-scheduler`. One real scheduler per simulated cluster that uses it;
nothing changes for the others. Not a fleet-wide default (one scheduler process per cluster,
AGENTS.md §2).

## Consequences
- Task 28 implements both changes with tests (the pending behavior is also a compatibility fix
  on its own) and documents how to run kube-scheduler against a simulated cluster.
- The real scheduler needs no node leases (unlike the controller-manager, ADR 0020).
