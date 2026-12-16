# ADR 0003: In-memory storage of immutable serialized objects

Status: Accepted (2026-12-17)

## Decision
- Storage is partitioned per cluster (`ClusterStore`), each with its own lock, monotonically
  increasing ResourceVersion counter, resource tables (`map[ns/name]*Object`), owner-UID index
  and bounded event history.
- Objects are stored as **immutable JSON bytes** plus a few parsed metadata fields. GET/LIST/
  WATCH write stored bytes directly (no per-read encode, no defensive copies); watch fan-out
  shares one encoding across all watchers.
- Writers compute the new object outside the lock (decode → mutate → encode with a sentinel
  resourceVersion), then under the cluster lock verify the expected RV (compare-and-swap) and
  splice the assigned RV into the bytes. Retry loops implement GuaranteedUpdate semantics.
- ResourceVersions are per cluster (each real cluster has its own etcd revision space).
- Event history: per-cluster ring with capacity and age limits; a resume RV older than the
  retained window returns 410 Gone ("too old resource version"), forcing a relist as in real
  Kubernetes.
- A narrow `storage` interface is the boundary for future backends (etcd).

## Rejected
- Typed Go objects in memory: larger footprint (pointers, maps), requires DeepCopy on every
  read and encode on every response.
- Protobuf storage: smaller, but most clients (kubectl, Argo CD dynamic client) consume JSON,
  so every read would transcode.
- Single global lock / global RV: contention across unrelated clusters.

## Consequences
LIST pagination continues from the current state after the last key, not from an immutable
snapshot (documented deviation). Label selectors decode labels on demand.
