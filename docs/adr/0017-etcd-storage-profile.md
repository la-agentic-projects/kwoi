# ADR 0017: etcd storage profile (write-through, kube-apiserver layout)

Status: Accepted (2026-12-23)

## Context
SPECIFICATION §24 describes a future "real storage benchmark" profile: simulated API,
controllers, scheduler, nodes and workloads on top of a real etcd, to measure object capacity,
storage throughput, read/write latency, watch throughput, database growth, compaction and
quota behavior, with Kubernetes-compatible serialization, transactions, key distribution and
object sizes ("do not equate arbitrary key-value benchmarks with Kubernetes etcd
performance"). Task 23 asks for one shared etcd for all clusters (AGENTS.md §2: no etcd per
cluster). Memory stays the default.

Options:
1. **Full backend**: serve GET/LIST/WATCH from etcd (range reads, one etcd watch per
   resource or cluster, resourceVersion = etcd revision). That re-implements kube-apiserver's
   storage layer and watch cache; per-cluster watches against one etcd would add one etcd
   watcher per watched resource of 15,000 clusters, which a real apiserver never does.
2. **Write-through mirror**: the in-memory store stays the serving cache; every committed
   change goes synchronously to etcd as the transaction kube-apiserver would send, before it
   becomes visible. This is the structure of kube-apiserver itself (writes to etcd, reads and
   watches from the watch cache, consistent reads from cache since Kubernetes 1.31).

## Decision
Option 2, compiled only with the build tag `etcd` (`make build-etcd`), so the default binary
has no gRPC/etcd client dependencies (+4 MB):

- **Where**: `memory.Persister`, called by the cluster store under the cluster lock before a
  change is applied (external order = commit order). An etcd error aborts the change and the
  client gets 500 like from kube-apiserver (e.g. `mvcc: database space exceeded`). Reads and
  watches never touch etcd.
- **Transactions** as in `k8s.io/apiserver/pkg/storage/etcd3`: create `If(mod_revision(key)
  == 0) Then(Put)`, update/delete `If(mod_revision(key) == <revision of the stored object>)
  Then(Put|Delete) Else(Get)`. The store keeps each object's etcd mod_revision
  (`Object.StoreRev`); a failed precondition means etcd and memory diverged and is an error.
  Cluster deletion/reset and removal of a custom resource type delete key ranges in batches
  of 100 operations (`--max-txn-ops` defaults to 128).
- **Keys**: kube-apiserver's prefixes (`pods`, `deployments`, `services/specs`,
  `services/endpoints`, `minions`, `ingress`, `<group>/<resource>` for custom resources and
  CRDs) with the cluster name inserted: `<prefix>/<resource>/<cluster>/<namespace>/<name>`.
  The prefix defaults to `/kwoi`; `/` and `/registry` are refused, so KWOI cannot write into a
  real cluster's key space. Startup fails if the prefix holds keys unless `--etcd-reset`
  (KWOI does not restore state from etcd).
- **Values**: what kube-apiserver writes: protobuf with the `k8s\x00` envelope for built-in
  types (byte-for-byte the same header as a kind v1.37 etcd: `k8s\0`, `v1`, `Pod`), JSON for
  custom resources, with apiVersion/kind and without resourceVersion. Encoded in the request
  goroutine outside the store lock.
- **Compaction** like kube-apiserver (`--etcd-compaction-interval`, default 5m): each tick
  compacts to the revision seen at the previous tick. **Watch**: one etcd watch over the
  prefix (`--etcd-watch`, default on) consumes the event stream like a watch cache and counts
  events. Metrics: `kwoi_etcd_request_duration_seconds{operation}`,
  `kwoi_etcd_request_errors_total`, `kwoi_etcd_watch_events_total`,
  `kwoi_etcd_compacted_revision`.

## Consequences
- resourceVersions stay KWOI's per-cluster counters, not etcd revisions (one etcd serves all
  clusters, so its revision is global). Clients cannot tell: resourceVersions are opaque and
  per-cluster monotonic either way.
- Write latency and throughput of the whole simulator become etcd-bound; writes of one
  cluster are serialized by its store lock while the etcd round trip runs (kube-apiserver
  serializes per key, not per cluster). Many clusters write in parallel.
- Leases are not used: kube-apiserver attaches Events to an etcd lease with a one-hour TTL,
  here Events written by clients stay until deleted (the simulation itself writes none). etcd
  authentication and client TLS are not implemented (plain http endpoints).
- The etcd suite (`KWOI_STORAGE=etcd`, `-tags etcd`) runs the whole integration suite and the
  compatibility comparison on the profile, and checks that etcd holds exactly the stored
  objects at the recorded revisions (`TestEtcdProfile`). CI runs it against etcd 3.7.0.
- Results and how to run: docs/storage-etcd.md.
