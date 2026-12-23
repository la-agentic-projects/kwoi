# Architecture

Validated technical architecture of KWOI. Requirements: SPECIFICATION.md. Decisions and
rejected alternatives: docs/adr/. API coverage: docs/compatibility.md.

## Process layout

One process (`kwoi serve`) hosts every simulated cluster:

```mermaid
%%{init: {"flowchart": {"wrappingWidth": 420}}}%%
flowchart TB
  clients["kubectl · client-go · Argo CD · Flux · Sveltos"]
  clients -- "HTTPS (HTTP/2), path /clusters/NAME/…<br>bearer token per cluster" --> srv

  subgraph proc["kwoi serve: one process for all clusters"]
    srv["internal/apiserver<br>Server.ServeHTTP"]
    srv --> cl["/clusters/NAME/…<br>serveCluster: lookup → availability → token auth → route"]
    srv --> admin["/kwoi/v1/… admin API (admin token)<br>cluster lifecycle, kubeconfig, credentials, stats"]
    srv --> metrics["/metrics<br>Prometheus, aggregate labels only"]
    srv --> pprof["/debug/pprof/<br>optional: --pprof, admin token"]

    cl --> health["/version /healthz /livez /readyz<br>unauthenticated"]
    cl --> disc["discovery /api /apis, legacy + aggregated v2<br>/openapi/v2 (JSON + protobuf), /openapi/v3<br>pre-encoded, shared by all clusters"]
    cl --> authz["authorization.k8s.io self reviews<br>always allowed"]
    cl --> res["resources: get · list · watch · create · update · patch · delete · deletecollection<br>subresources status, scale, log, binding, eviction, namespaces/finalize"]
    cl -. "lookup" .-> ids["internal/cluster.Registry<br>identities: name, UID, token, config, store"]
    admin --> ids

    res --> reg["internal/registry: object semantics shared by API handlers and controllers<br>metadata, defaulting, validation subset, generation, status subresource, no-op detection,<br>optimistic concurrency (GuaranteedUpdate), finalizers, graceful pod deletion,<br>propagation, server-side apply via the apimachinery field manager (ADR 0007)"]
    reg --> store["internal/storage/memory.ClusterStore, one per cluster<br>lock · RV counter · tables[resource][namespace][name] · owner-UID index<br>bounded event ring (count + age) · watchers per resource"]
    store -- "hook under lock: enqueue only" --> eng["internal/simulation.Engine<br>ONE shared delaying work queue + fixed worker pool<br>pod lifecycle + scheduler · ReplicaSet · Deployment · Job · DaemonSet · StatefulSet<br>node pool/status · namespace · GC · lifecycle rules"]
    eng -- "writes through the registry" --> reg
  end
```

`internal/cluster.Registry` owns cluster identities (name, UID, token, config, store).
`internal/app` wires everything; `cmd/kwoi` is the CLI. `internal/resources` holds the catalog
of served types, built from discovery/OpenAPI data captured from a real v1.37 cluster
(`scripts/capture-reference.sh`, ADR 0005).

## Key mechanisms

- **Routing and isolation** (ADR 0002, 0006): the cluster is resolved from the URL path before
  authentication; its token is compared in constant time. All state lives in that cluster's
  `ClusterStore`; there is no code path from one cluster's request to another cluster's store.
- **Stored objects** (ADR 0003, 0016): immutable JSON without TypeMeta, by default as a zstd
  frame against a built-in dictionary (~10x smaller). Reads decode straight into the response
  buffer (`kind`/`apiVersion` prefixed for single objects and watch events); lists
  concatenate items. Writers encode and compress outside the lock with an RV sentinel; the
  store assigns the RV under the lock after a compare-and-swap check, and readers splice it in
  (`--compress-objects=false`: the RV is spliced into plain JSON under the lock).
- **Watch** (ADR 0003): watchers register atomically with their initial events (synthetic
  ADDED, or history replay after an RV). Per-watcher buffers are bounded; overflowing
  watchers are terminated (clients re-watch/relist). Resume before the retained window → HTTP
  200 with an ERROR event (410 Expired), as kube-apiserver does. `sendInitialEvents` ends with a
  BOOKMARK carrying `k8s.io/initial-events-end`. A single global sweeper expires history.
- **Simulation** (ADR 0004): store hooks enqueue `(cluster, controller, ns/name)` keys. Delays
  are measured by a step tracker whose entries exist only while a transition is pending.
  Controllers read the store directly (consistent, no informer caches) and write through the
  registry, so their writes produce normal RVs and watch events. Declarative lifecycle rules
  (ADR 0015, `internal/lifecycle`) are one more controller: per-cluster compiled rule sets,
  evaluated on object events of the kinds they name; pod rules replace the simulated kubelet.
- **Request bodies**: JSON, YAML, and Kubernetes protobuf (converted to JSON once); responses
  are JSON (also for clients preferring protobuf), Table, or PartialObjectMetadata.

## Resource consumption model

| Cost driver | Where |
|---|---|
| Cluster identity | `Cluster` + `ClusterStore` structs, token, ~16 bootstrap objects (4 namespaces, service, per-namespace SA and CA ConfigMap) + nodes |
| Stored objects | compressed JSON (~150 bytes for a pod) + small header (+ owner refs) |
| Watches | one goroutine (HTTP handler) + bounded buffer per watch |
| Activity | queue items, transient step-tracker entries, event history (bounded) |
| Idle cluster | no goroutines, timers or polling |

Measured numbers: docs/benchmarks/.

## Extension points

- External storage: the memory `ClusterStore` stays the serving store; a `memory.Persister`
  receives every change under the cluster lock before it becomes visible. The etcd profile
  (build tag `etcd`, ADR 0017) is the one implementation; kine reaches SQL databases through
  it (ADR 0023).
- Hybrid profiles (ADRs 0018–0023): real clusters in the same fleet, a real kube-scheduler per
  pod via `schedulerName` (task 28) and KWOK per annotated node (task 29) are the supported
  ways to add real components; a real kube-apiserver or controller-manager per cluster is not.
- Resource types: add an entry to `internal/resources/catalog.go` (`supported`); generic
  handlers, discovery and OpenAPI filtering pick it up. Behavior requires a controller.
- Lifecycle rules: pod steps are data-driven in `simulation/pods.go`; declarative KWOK-Stage-like
  rules per cluster (ADR 0015).
