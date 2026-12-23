# ADR 0018: Hybrid profile "real kube-apiserver" (evaluated: no-go)

Status: Accepted (2026-12-23, task 24)

## Context
SPECIFICATION §24 lists a real Kubernetes API server as a hybrid profile to evaluate. Two
shapes are possible: a real kube-apiserver per simulated cluster in front of shared storage,
or a real kube-apiserver in front of KWOI's in-memory store.

## Experiment (2026-12-23)
Two `registry.k8s.io/kube-apiserver:v1.37.0` containers against one etcd 3.7.0, each with its
own `--etcd-prefix` (`/exp-cluster-1`, `/exp-cluster-2`), token auth, AlwaysAllow (OrbStack VM,
M5 Pro):
- Both ready within a few seconds; a namespace created in one is NotFound in the other
  (isolation by prefix works); each empty cluster wrote 57 keys.
- RSS 177–205 MiB per kube-apiserver after startup, idle CPU 0.8–1.5 % of a core each
  (`docker stats`, three samples over 15 s), without any client or object load.

Arithmetic, not measured: 15,000 such clusters would need about 2.8 TiB of RAM and about 150
idle cores for the API servers alone; KWOI serves 15,000 clusters with 75,000 workloads in
4.0 GiB (ADR 0016) and 0 % idle CPU.

Real kube-apiserver in front of KWOI storage: kube-apiserver only talks to etcd v3 (gRPC
KV/Watch/Lease with etcd revisions as resourceVersions). KWOI would have to implement the
etcd API (as kine does) with one revision sequence per cluster endpoint, and still run one
kube-apiserver per cluster: the per-cluster cost above remains.

## Decision
No-go. It violates AGENTS.md §2 (one kube-apiserver per simulated cluster) at any useful scale
and adds nothing a real cluster in the fleet does not already give: where real API server
behavior matters for a few clusters, add real clusters to the fleet (ADR 0022). KWOI keeps
comparing its API against a real kube-apiserver in `tests/compatibility` instead.

## Consequences
No follow-up task. Re-evaluate only if a test scenario needs kube-apiserver internals
(admission plugins, aggregation, API priority and fairness) on many clusters at once.
Reproduce: `docker run registry.k8s.io/kube-apiserver:v1.37.0 kube-apiserver
--etcd-servers=... --etcd-prefix=/exp-cluster-N --token-auth-file=...
--service-account-{key,signing-key}-file=... --service-account-issuer=...
--authorization-mode=AlwaysAllow`, then `docker stats`.
