# Architecture

Validated technical architecture of KWOI. Requirements: SPECIFICATION.md. Decisions and
rejected alternatives: docs/adr/. API coverage: docs/compatibility.md.

## Process layout

One process (`kwoi serve`) hosts every simulated cluster:

```text
 kubectl / client-go / Argo CD
        │  HTTPS (HTTP/2), path /clusters/<name>/..., bearer token per cluster
        v
 internal/apiserver ── Server.ServeHTTP
   ├─ /clusters/<name>/…  serveCluster: lookup → availability → token auth → route
   │     ├─ /version /healthz /livez /readyz (unauthenticated)
   │     ├─ discovery: /api /apis /apis/<g>[/<v>] (legacy + aggregated v2)   ← pre-encoded, shared
   │     ├─ /openapi/v2 (JSON + protobuf), /openapi/v3[/…]                    ← pre-encoded, shared
   │     ├─ authorization.k8s.io self reviews (always allowed)
   │     └─ resources: get/list/watch/create/update/patch/delete/deletecollection
   │           + subresources status, scale, log, binding, eviction, namespaces/finalize
   ├─ /kwoi/v1/…          admin API (admin token): cluster lifecycle, kubeconfig, credentials, stats
   ├─ /metrics            Prometheus (aggregate labels only)
   └─ /debug/pprof/       optional (--pprof, admin token)
        │
        v
 internal/registry  — object semantics shared by API handlers and controllers
   (metadata, defaulting, validation subset, generation, status subresource, no-op detection,
    optimistic concurrency/GuaranteedUpdate, finalizers, graceful pod deletion, propagation,
    server-side apply via apimachinery field manager — ADR 0007)
        │
        v
 internal/storage/memory.ClusterStore  (one per cluster)
   lock · RV counter · tables[resource][namespace][name]*Object · owner-UID index
   · bounded event ring (count + age) · watchers per resource
        │ hook (under lock: enqueue only)
        v
 internal/simulation.Engine — ONE shared delaying work queue + fixed worker pool
   pod lifecycle + scheduler · ReplicaSet · Deployment · node pool/status · namespace · GC
```

`internal/cluster.Registry` owns cluster identities (name, UID, token, config, store).
`internal/app` wires everything; `cmd/kwoi` is the CLI. `internal/resources` holds the catalog
of served types, built from discovery/OpenAPI data captured from a real v1.37 cluster
(`scripts/capture-reference.sh`, ADR 0005).

## Key mechanisms

- **Routing and isolation** (ADR 0002, 0006): the cluster is resolved from the URL path before
  authentication; its token is compared in constant time. All state lives in that cluster's
  `ClusterStore`; there is no code path from one cluster's request to another cluster's store.
- **Stored objects** (ADR 0003): immutable JSON without TypeMeta. Reads write stored bytes
  directly (`kind`/`apiVersion` prefixed for single objects and watch events); lists
  concatenate item bytes. Writers encode outside the lock with an RV sentinel; the store
  splices the assigned RV under the lock after a compare-and-swap check.
- **Watch** (ADR 0003): watchers register atomically with their initial events (synthetic
  ADDED, or history replay after an RV). Per-watcher buffers are bounded; overflowing
  watchers are terminated (clients re-watch/relist). Resume before the retained window → HTTP
  200 with an ERROR event (410 Expired), as kube-apiserver does. `sendInitialEvents` ends with a
  BOOKMARK carrying `k8s.io/initial-events-end`. A single global sweeper expires history.
- **Simulation** (ADR 0004): store hooks enqueue `(cluster, controller, ns/name)` keys. Delays
  are measured by a step tracker whose entries exist only while a transition is pending.
  Controllers read the store directly (consistent, no informer caches) and write through the
  registry, so their writes produce normal RVs and watch events.
- **Request bodies**: JSON, YAML, and Kubernetes protobuf (converted to JSON once); responses
  are JSON (also for clients preferring protobuf), Table, or PartialObjectMetadata.

## Resource consumption model

| Cost driver | Where |
|---|---|
| Cluster identity | `Cluster` + `ClusterStore` structs, token, ~16 bootstrap objects (4 namespaces, service, per-namespace SA and CA ConfigMap) + nodes |
| Stored objects | JSON bytes + small header (+ owner refs) |
| Watches | one goroutine (HTTP handler) + bounded buffer per watch |
| Activity | queue items, transient step-tracker entries, event history (bounded) |
| Idle cluster | no goroutines, timers or polling |

Measured numbers: docs/benchmarks/.

## Extension points

- Storage backends: the registry depends on `ClusterStore` operations (Get/List/Create/
  Update(CAS)/Delete/Watch/Dependents); an etcd backend would implement the same contract.
- Resource types: add an entry to `internal/resources/catalog.go` (`supported`); generic
  handlers, discovery and OpenAPI filtering pick it up. Behavior requires a controller.
- Lifecycle rules: pod steps are data-driven in `simulation/pods.go`; a declarative
  KWOK-Stage-like format is planned (ROADMAP M6).
