# ADR 0028: Seed profiles (realistic clusters)

Status: Accepted (2027-01-02)

## Context
New simulated clusters are small: 4 namespaces, the `kubernetes` Service and the nodes. The
[Argo CD load test](../benchmarks/argocd-load.md) showed that this makes management planes
look much cheaper than they are. 20 operator CRDs with large schemas doubled Argo CD's
memory per cluster. Until now only the repository's test harness could fill clusters, by
creating objects over the API from a test process. A KWOI user had no way to make clusters
resemble their own.

## Decision
- A **seed profile** is a named set of YAML or JSON manifests: files or directories, read
  recursively and sorted by path, with multi-document files and `v1 List` supported. A
  profile is loaded at server start with `kwoi serve --seed-profile NAME=PATH[,PATH]` or
  `spec.seedProfiles` in the Simulation file, where paths are relative to the file.
- A cluster references a profile by name (`cluster.Config.SeedProfile`; `kwoi create
  cluster(s) --seed-profile NAME`, `spec.clusters.seedProfile`). The server applies the
  profile in the cluster's bootstrap: on create, on `kwoi reset cluster` and on restore (ADR
  0027). Only the name is persisted, not the manifests.
- Order: namespaces, then CRDs, then everything else. The CRD controller's sync runs inline
  after the CRDs, so custom resources in the same profile are served right away. Namespaces
  that objects need are created; namespaced objects without a namespace go to `default`, like
  `kubectl apply`. Server-set metadata of exported objects (uid, resourceVersion,
  creationTimestamp, managedFields, generation) is dropped. Objects go through the normal
  registry path: defaulting, validation, CRD schema validation, and status reset for types
  with a status subresource.
- **Fail fast.** At startup each profile is applied once to a throwaway cluster; any error,
  such as an unserved kind or an invalid object, stops the server. Creating a cluster with an
  unknown profile is rejected. A restored cluster whose profile is no longer loaded stops the
  server with the same message.
- No templating and no per-cluster variation: a profile is a snapshot of the objects a
  cluster has before the management plane touches it.

## Consequences
- Measured 2027-01-02 (MacBook M5 Pro, 1,000 clusters): a profile with the 16 CRDs of
  kube-prometheus-stack 96.9.1 and cert-manager v1.22.0 (5.7 MB YAML) plus 200 ConfigMaps of
  ~0.7 KiB gives 235 objects per cluster. Bulk creation takes 86 ms per cluster instead of
  0.07 ms, and RSS is 2.2 GiB instead of 160 MiB (about 2 MiB per cluster).
- Most of that time is the CRD controller: decoding the large CRDs and writing their status.
  A client creating the same CRDs over the API pays the same.
- Memory and CPU grow with what the profiles contain. An idle seeded cluster still costs no
  CPU.
