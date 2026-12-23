# ADR 0020: Hybrid profile "real kube-controller-manager" (evaluated: no-go)

Status: Accepted (2026-12-23, task 24)

## Context
SPECIFICATION §24 lists a real controller manager as a hybrid profile. KWOI's shared engine
already implements the controllers whose effects clients observe (Deployment, ReplicaSet,
StatefulSet, DaemonSet, Job, garbage collection, namespace deletion, service accounts, ...),
ADR 0004 and 0014.

## Experiment (2026-12-23)
`registry.k8s.io/kube-controller-manager:v1.37.0` with all default controllers,
`--leader-elect=false`, a service account signing key and the kubeconfig of a simulated
cluster, on the experimental build of ADR 0019 (scheduler types added):
- It starts; informers for 8 further types fail to list (`ipaddresses`, `servicecidrs`,
  `certificatesigningrequests`, `volumeattributesclasses`, `validatingadmissionpolicies`,
  `storageversionmigrations`, `resourceclaimtemplates`, `podcertificaterequests`), so the
  controllers waiting on them do not start.
- **Duplicate controllers**: for a new Deployment with 10 replicas both ReplicaSet controllers
  created pods (7 `SuccessfulCreate` events from the real one; KWOI created the rest); the
  total stayed 10 only because both see each other's pods through the watch.
- **Node lifecycle**: KWOI's nodes have no `kube-node-lease` Leases and no status heartbeats.
  About 30 s after start the real node-lifecycle controller set all three nodes NotReady,
  tainted them `node.kubernetes.io/unreachable` and marked their pods (events `NodeNotReady`);
  with the default 300 s toleration it would then evict all pods.

## Decision
No-go. A real controller manager duplicates KWOI's controllers (racing writes, and
disabling KWOI's controllers per cluster would add a per-cluster mode to the shared engine)
and needs kubelet heartbeats: Lease renewals every 10 s per node, i.e. 30,000+ writes per
minute for 15,000 clusters with three nodes, against the idle-CPU requirement (AGENTS.md §2).
Single controllers KWOI does not simulate (e.g. HPA, CronJob scheduling, certificate signing)
are a better fit as additions to the shared engine when a client needs them.

## Consequences
No follow-up task. If one ever runs `kube-controller-manager` against a simulated cluster
anyway, pass `--controllers=*,-node-lifecycle-controller` and disable the controllers KWOI
implements (not tested here).
