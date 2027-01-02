# ADR 0027: Persisted cluster identities

Status: Accepted (2027-01-02)

## Context
KWOI keeps everything in memory (ADR 0003). A restart, a crash or a Docker VM reset
therefore created new tokens for every cluster. Argo CD, Flux and Sveltos registrations, and
every kubeconfig handed out, stopped working. The test environment had to be rebuilt,
although the CA in the data directory survived.

Management planes do not need the objects back: they deploy them again. They need the same
clusters under the same URLs with the same credentials.

## Decision
- `kwoi serve` writes every cluster's name, UID, token, creation time and configuration to
  `<data-dir>/clusters.json` (mode 0600, it holds tokens). It restores them at startup. This
  is on by default; `--persist-clusters=false` turns it off.
- **Objects are not persisted.** A restored cluster is bootstrapped like a new one
  (namespaces, nodes). This is what a real cluster looks like after losing its state, and
  GitOps tools repair it.
- The registry calls a hook on create, reconfigure, token rotation and delete. A background
  writer replaces the file atomically (temporary file and rename). It waits at least 1 s, and
  at least twice the last write's duration, before writing again, so bulk creation is
  written in batches. Shutdown writes pending changes. A killed server loses at most the last
  second.
- Scenarios are temporary (ADR 0012). The file keeps each cluster's configuration from
  before an active scenario, and it keeps clusters that a recovering `cluster-removal` will
  bring back. Clusters deleted for good, including by `cluster-removal` without `--recover`,
  are dropped.
- Clusters declared by `--config` or `--clusters N` that already exist after a restore keep
  their restored identity and configuration.

## Consequences
- 100,000 clusters: 23 MB file, bulk creation equally fast (4 s), +2.5 % RSS and +2 % CPU
  compared with `--persist-clusters=false` (measured 2027-01-02, MacBook M5 Pro).
- The benchmark scripts pass `--persist-clusters=false`, because every stage needs a fresh
  server on the same data directory.
- In Kubernetes (`deploy/kwoi.yaml`), the data directory is an `emptyDir`. Identities survive
  container restarts of the same pod, but not a new pod; use a PersistentVolumeClaim for that.
- etcd storage profile: a restart needs `--etcd-reset` as before. Restored clusters are
  written again from scratch.
