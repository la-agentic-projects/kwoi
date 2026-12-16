# Implementation Specification: Lightweight Kubernetes Multi-Cluster Simulator

## 1. Role and objective

Act as a senior Go software engineer, Kubernetes API Machinery expert, software architect, and performance engineer.

Design, implement, test, benchmark, and document an open-source Kubernetes multi-cluster simulation framework.

Working project name: **KWOC – Kubernetes Without Control Plane**.

The project name is provisional and may be changed later.

The primary objective is to simulate thousands of independent Kubernetes clusters, including their nodes, workloads, resources, and API behavior, without running dedicated Kubernetes control planes or actual containers.

The implementation must be resource-efficient, Kubernetes API-compatible within a clearly documented scope, extensible, and suitable for large-scale automated testing.

Do not stop after creating an architectural design or a proof-of-concept skeleton. Deliver a working implementation with automated tests, reproducible benchmarks, documentation, and executable examples.

---

## 2. Problem statement

Existing Kubernetes testing and simulation tools solve different parts of the problem:

- KWOK simulates Kubernetes nodes, pods, and resource lifecycle behavior but normally relies on an existing Kubernetes control plane.
- vCluster provides virtual Kubernetes clusters but requires running control-plane components.
- kcp provides logical Kubernetes-compatible workspaces but is not a complete Kubernetes workload simulator.
- Kubernetes fake clients generally operate inside application processes and do not provide independently accessible Kubernetes API endpoints.
- Cluster API's In-Memory Provider provides simulated infrastructure and API behavior but is primarily designed for Cluster API testing.

Running thousands of real or virtual Kubernetes clusters requires significant CPU, memory, storage, and infrastructure.

The goal of this project is to remove this infrastructure overhead when testing software that communicates with Kubernetes clusters through their APIs.

The simulator must provide independently addressable, stateful Kubernetes cluster simulations through a shared execution engine.

---

## 3. Project vision

Build the equivalent of KWOK for complete Kubernetes cluster simulation.

Instead of simulating only nodes and pods, simulate:

- Kubernetes cluster identities
- Kubernetes API server behavior
- Kubernetes resource storage
- Kubernetes nodes
- Kubernetes workloads
- Kubernetes scheduling behavior
- Kubernetes controller behavior
- Kubernetes resource lifecycle
- Kubernetes resource status
- Kubernetes API events
- Cluster availability and failures

The simulated clusters must be accessible using standard Kubernetes clients.

External clients should not require simulator-specific modifications for supported Kubernetes operations.

The simulator must not execute actual application containers.

### Core principles

1. Simulate everything by default.
2. Expose a Kubernetes-compatible network API.
3. Share infrastructure across simulated clusters.
4. Isolate cluster identities and resource states.
5. Avoid dedicated control planes per cluster.
6. Minimize CPU and memory overhead.
7. Make simulation behavior configurable and reproducible.
8. Keep the architecture extensible.
9. Prefer existing Kubernetes libraries over unnecessary reimplementation.
10. Clearly document differences from real Kubernetes behavior.

---

## 4. Primary use case

The initial use case is large-scale GitOps and multi-cluster management testing.

The simulator must allow real management components, such as:

- Argo CD
- Sveltos
- Flux
- Kubernetes operators
- Multi-cluster management platforms

to communicate with simulated Kubernetes clusters through standard Kubernetes APIs.

The first integration target is Argo CD.

Sveltos should be evaluated as the second integration target.

The project must remain independent of any specific GitOps implementation.

### Initial benchmark target

- 1,000 simulated Kubernetes clusters
- 5,000 actual Argo CD Application resources
- 5 Applications per cluster
- Configurable number of simulated nodes
- Configurable number of simulated workloads and replicas

### Extended benchmark target

- 15,000 simulated Kubernetes clusters
- 75,000 Applications
- 45,000 simulated nodes, assuming 3 nodes per cluster
- 75,000 simulated Deployments
- 75,000 simulated ReplicaSets
- 225,000 simulated Pods, assuming 3 replicas per Application

These numbers represent benchmark targets, not guaranteed capacity.

Applications are management-plane resources. Their deployed Kubernetes resources are stored and simulated by the target clusters.

---

## 5. Non-goals

The initial implementation must not attempt to provide:

- Actual container execution
- Container image pulling
- Real container runtimes
- Real kubelets
- Real container networking
- CNI implementations
- CSI implementations
- Actual persistent volume provisioning
- Application business logic execution
- Production-grade Kubernetes hosting
- Complete Kubernetes conformance
- A dedicated kube-apiserver per simulated cluster
- A dedicated etcd instance per simulated cluster
- A dedicated controller manager per simulated cluster
- A dedicated scheduler per simulated cluster

The project is a testing and simulation framework, not a production Kubernetes distribution.

Avoid unnecessary complexity that does not contribute to the initial simulation goals.

---

## 6. High-level architecture

Implement the following logical architecture:

```text
External Kubernetes Clients
  |
  |-- kubectl
  |-- client-go
  |-- Argo CD
  |-- Sveltos
  |-- Other Kubernetes Clients
  |
  v
Shared Kubernetes-compatible API Server
  |
  v
Cluster Identity and Request Router
  |
  +-- Cluster Registry
  +-- Authentication
  +-- API Discovery
  +-- REST Resource Handlers
  +-- Watch Manager
  |
  v
Simulation Engine
  |
  +-- Cluster Lifecycle
  +-- Node Simulation
  +-- Pod Simulation
  +-- Deployment Controller
  +-- ReplicaSet Controller
  +-- Scheduler Simulation
  +-- Resource Lifecycle Rules
  +-- Event Queue
  |
  v
Storage Abstraction
  |
  +-- In-Memory Storage (default)
  +-- Real etcd (future)
  +-- Other Storage Backends (future)
```

All simulated clusters should share the same simulator process by default.

The architecture must not require one process, container, operating system thread, or full controller stack per simulated cluster.

Support horizontal scaling as a future architectural extension, but do not make distributed operation a requirement for the initial implementation.

---

## 7. Technology requirements

Use Go as the primary implementation language.

Evaluate and reuse appropriate existing libraries, including:

- k8s.io/api
- k8s.io/apimachinery
- k8s.io/client-go
- k8s.io/apiserver, where appropriate
- Kubernetes OpenAPI libraries
- Prometheus Go client
- Cobra or an equivalent CLI library

Investigate the following projects before implementing custom components:

- KWOK: https://github.com/kubernetes-sigs/kwok
- Cluster API: https://github.com/kubernetes-sigs/cluster-api
- Kubernetes API Machinery: https://github.com/kubernetes/apimachinery
- Kubernetes API Server: https://github.com/kubernetes/apiserver

Specifically investigate:

- KWOK lifecycle and Stage implementations
- Cluster API In-Memory Provider
- Cluster API In-Memory API Server
- Kubernetes resource serialization
- Kubernetes REST and watch semantics
- Generic Kubernetes API storage interfaces

Reuse existing implementations where this improves correctness and maintainability.

Do not blindly fork a large existing project.

Evaluate dependency stability, licensing, architectural limitations, and resource overhead.

Document important architectural decisions in Architecture Decision Records (ADRs).

---

## 8. Cluster management

Implement a cluster registry responsible for managing simulated clusters.

Each simulated cluster must have:

- Unique name
- Unique internal identifier
- Independent Kubernetes resource state
- Independent API endpoint identity
- Independent configuration
- Independent authentication credentials
- Configurable Kubernetes version representation
- Configurable labels and metadata
- Configurable node count
- Configurable availability state

Support the following operations:

- Create a cluster
- Create clusters in bulk
- List clusters
- Inspect cluster configuration
- Update cluster configuration
- Delete a cluster
- Delete clusters in bulk
- Generate kubeconfig files
- Reset cluster state

Cluster creation must be lightweight.

Creating a cluster must not launch a new Kubernetes control-plane process.

Cluster deletion must release associated objects, watchers, queued events, credentials, and other resources.

### API endpoint routing

Use a shared HTTPS API server with cluster-aware request routing.

Possible endpoint formats:

```text
https://simulator.example.com/clusters/cluster-00001
https://simulator.example.com/clusters/cluster-00002
```

Alternatively, evaluate hostname-based routing:

```text
https://cluster-00001.simulator.example.com
https://cluster-00002.simulator.example.com
```

Choose the approach that provides the best compatibility with standard Kubernetes clients and GitOps tools.

Validate the chosen approach through integration tests.

Do not require a separate TCP port for every simulated cluster.

Cluster routing must ensure that resources from one cluster cannot accidentally be accessed through another cluster.

---

## 9. Kubernetes API compatibility

Implement a real network-accessible Kubernetes-compatible HTTPS API.

The API must be stateful.

Do not implement only static HTTP responses.

Resources created by clients must be persisted in the selected storage backend and returned consistently by subsequent requests.

### Required API operations

Implement:

- GET
- LIST
- POST / CREATE
- PUT / UPDATE
- PATCH
- DELETE
- DELETE COLLECTION, where required
- WATCH

### Required API endpoints

Support relevant endpoints, including:

```text
/api
/api/v1
/apis
/version
/healthz
/livez
/readyz
```

Provide resource discovery for every supported API group and version.

Implement the OpenAPI endpoints required by the supported Kubernetes clients and GitOps workflows.

### Kubernetes API semantics

Implement and test the following where applicable:

- Object metadata
- UID generation
- Creation timestamps
- ResourceVersion
- Generation
- Namespace scoping
- Cluster-scoped resources
- Label selectors
- Field selectors
- Owner references
- Status subresources
- Optimistic concurrency
- Kubernetes Status error responses
- Resource already exists errors
- Resource not found errors
- Conflict responses
- Dry-run behavior
- List metadata
- Watch event ordering
- Watch reconnect behavior
- Pagination and continue tokens

Support relevant patch types:

- JSON Patch
- JSON Merge Patch
- Strategic Merge Patch for supported built-in resources

Evaluate server-side apply and managedFields compatibility.

Implement server-side apply if required by the initial GitOps integration.

Unsupported operations must return explicit, appropriate errors rather than silently pretending to succeed.

Do not claim complete Kubernetes API compatibility.

Maintain a documented compatibility matrix.

---

## 10. Resource support

### Minimum viable resource set

Core API group:

- Namespace
- Node
- Pod
- Service
- ConfigMap
- Secret
- ServiceAccount
- Event

Apps API group:

- Deployment
- ReplicaSet

Additional resources should be implemented when required by integration tests.

### Extended resource support

After the initial integration works, evaluate:

- StatefulSet
- DaemonSet
- Job
- CronJob
- PersistentVolume
- PersistentVolumeClaim
- Ingress
- EndpointSlice
- Role
- RoleBinding
- ClusterRole
- ClusterRoleBinding
- CustomResourceDefinition
- Generic custom resources

The architecture must allow additional resource types to be registered without extensive modifications to the core API server.

Use Kubernetes runtime objects and unstructured objects where appropriate.

---

## 11. Storage architecture

Implement a pluggable storage abstraction.

The default implementation must be entirely in-memory.

The storage layer must support:

- Cluster isolation
- Resource creation
- Resource retrieval
- Resource updates
- Resource deletion
- Resource listing
- Resource version tracking
- Watch event generation
- Concurrent access
- Atomic update or compare-and-swap behavior
- Resource indexing
- Cluster cleanup

An example logical storage key could be:

```text
/{clusterID}/{group}/{resource}/{namespace}/{name}
```

The exact representation is an implementation decision.

The in-memory implementation must be optimized for:

- Low memory overhead
- Efficient reads
- Efficient writes
- Efficient resource listing
- Efficient namespace filtering
- Efficient cluster isolation
- Concurrent access
- Predictable cleanup

Avoid unnecessary object copies while preserving safe ownership and concurrency semantics.

Avoid unbounded queues, caches, histories, and goroutine growth.

Provide clear resource ownership and lifecycle management.

### Future storage backends

Prepare the architecture for additional storage implementations:

- Real etcd
- Embedded persistent storage
- Other key-value stores

Do not implement these additional backends in the initial MVP unless the core requirements are already fulfilled.

The storage abstraction must preserve required API semantics rather than becoming a generic key-value interface that cannot support Kubernetes behavior correctly.

---

## 12. Simulation engine

Implement a shared event-driven simulation engine.

The simulation engine is responsible for making stored Kubernetes resources behave like resources in a real Kubernetes cluster.

It must not execute actual containers.

Use a shared event queue, configurable workers, and bounded concurrency.

Avoid creating a complete independent controller framework for every simulated cluster.

### Node simulation

Support configurable node creation.

Simulated nodes should contain realistic Kubernetes metadata and status fields, including:

- Node name
- Labels
- Annotations
- Capacity
- Allocatable resources
- Ready condition
- Architecture
- Operating system
- Kubernetes version representation
- Taints, where supported

Nodes must be independently configurable.

### Pod simulation

Implement configurable pod lifecycle transitions:

```text
Pending
  -> Scheduled
  -> Running
  -> Ready
```

Support configurable:

- Scheduling delay
- Startup delay
- Readiness delay
- Pod failure probability
- Container restart behavior

Populate relevant Pod status fields, including:

- Phase
- Conditions
- ContainerStatuses
- PodIP
- HostIP
- NodeName
- StartTime

Generate synthetic addresses where needed.

Do not allocate real network interfaces.

### Scheduler simulation

Implement a lightweight scheduler.

The initial scheduler may select eligible nodes using round-robin or another deterministic strategy.

Support additional scheduling constraints incrementally, such as:

- nodeSelector
- Node readiness
- Taints and tolerations
- Resource requests
- Node capacity

Clearly document differences from the real Kubernetes scheduler.

### Deployment simulation

When a Deployment is created:

1. Generate a corresponding ReplicaSet.
2. Generate the expected number of Pods.
3. Schedule the Pods.
4. Simulate Pod lifecycle transitions.
5. Update ReplicaSet status.
6. Update Deployment status.
7. Publish the appropriate watch events.

Support:

- Replica scaling
- Deployment updates
- Basic rollout behavior
- Deployment deletion
- Owned resource cleanup
- Ready replicas
- Available replicas
- ObservedGeneration

The status must be sufficiently realistic for supported external clients to evaluate workload health themselves.

The simulator must not directly mark an Argo CD Application as Healthy or Synced.

Argo CD must calculate those states based on its observations of the simulated Kubernetes resources.

---

## 13. Configurable lifecycle behavior

Design the simulation engine so that resource behavior is not entirely hardcoded.

Evaluate a declarative lifecycle configuration similar to KWOK Stages.

Example future configuration:

```yaml
apiVersion: simulation.kwoc.io/v1alpha1
kind: LifecycleRule
metadata:
  name: pod-startup
spec:
  resource:
    group: ""
    version: v1
    kind: Pod
  match:
    phase: Pending
  delay: 500ms
  transition:
    status:
      phase: Running
```

The exact API schema is not prescribed.

For the MVP, built-in simulation rules are acceptable.

However, the architecture must support future configurable resource behavior.

Simulation rules should be deterministic when configured with the same random seed.

---

## 14. WATCH and event handling

WATCH support is a critical requirement.

GitOps platforms and Kubernetes controllers rely heavily on LIST/WATCH operations.

Implement:

- ADDED events
- MODIFIED events
- DELETED events
- BOOKMARK events, where required
- ResourceVersion-based watch initialization
- Watch cancellation
- Watch reconnect behavior
- Bounded event history
- Slow consumer handling
- Context cancellation
- Cluster deletion cleanup

Avoid unbounded memory consumption caused by slow or disconnected clients.

Ensure correct LIST/WATCH consistency within the supported semantics.

Test for lost updates, duplicate events, ordering issues, concurrent updates, and resource version conflicts.

Measure:

- Active watchers
- Watch events per second
- Watch queue size
- Dropped or terminated watches
- Watch delivery latency
- Memory consumption associated with watchers

The implementation must support thousands of concurrently watched clusters as a benchmark objective.

---

## 15. Authentication and cluster isolation

Implement HTTPS support and a practical authentication mechanism.

The initial implementation may use bearer tokens or generated client certificates.

Each generated kubeconfig must contain:

- Cluster-specific API endpoint
- Certificate authority information
- Authentication credentials
- Context configuration

Authentication credentials must be associated with the intended cluster.

Test that credentials belonging to one cluster cannot access another cluster unless explicitly authorized.

Full Kubernetes RBAC is not required for the initial MVP.

Document the security limitations of the simulator.

Use synthetic credentials in testing and never require production Kubernetes credentials.

---

## 16. Command-line interface

Provide a CLI with a developer experience inspired by KWOK.

The following commands describe the desired functionality. Exact command names may be adjusted if justified.

### Start the simulator

```bash
kwoc serve \
  --listen :6443 \
  --storage memory
```

### Create a simulated cluster

```bash
kwoc create cluster demo \
  --nodes 3
```

### Create multiple clusters

```bash
kwoc create clusters \
  --replicas 1000 \
  --nodes-per-cluster 3
```

### List clusters

```bash
kwoc get clusters
```

### Inspect a cluster

```bash
kwoc describe cluster demo
```

### Generate kubeconfig

```bash
kwoc kubeconfig demo > kubeconfig.yaml
```

### Use standard Kubernetes tools

```bash
kubectl --kubeconfig kubeconfig.yaml get nodes

kubectl --kubeconfig kubeconfig.yaml \
  create deployment nginx \
  --image=nginx \
  --replicas=3

kubectl --kubeconfig kubeconfig.yaml get pods
```

The resulting Pods should reach Running and Ready states without running actual containers.

### Delete clusters

```bash
kwoc delete cluster demo

kwoc delete clusters --all
```

### Configuration-driven simulation

Support a declarative configuration file.

Example:

```yaml
apiVersion: simulation.kwoc.io/v1alpha1
kind: Simulation
metadata:
  name: gitops-scale-test

spec:
  seed: 42

  clusters:
    replicas: 1000
    namePrefix: cluster
    kubernetesVersion: v1.34.0

  topology:
    nodesPerCluster: 3

  storage:
    backend: memory

  simulation:
    schedulingDelay: 100ms
    podStartupDelay: 500ms
    readinessDelay: 200ms

  metrics:
    enabled: true
```

Version values are examples and must be configurable.

Provide an executable command for applying the configuration.

Validate configuration before starting a simulation.

---

## 17. GitOps integration

The first practical integration must use a real Argo CD installation running on a real management cluster.

The simulated member clusters must be registered with Argo CD using standard cluster registration mechanisms.

Generate:

- Cluster credentials
- Cluster registration resources
- Application resources
- Application manifests
- Example workload manifests

The integration must not require modifications to Argo CD source code.

### Integration stages

Stage 1:

- 1 simulated cluster
- 1 Application
- Successful synchronization
- Application reaches Synced and Healthy

Stage 2:

- 10 simulated clusters
- 50 Applications

Stage 3:

- 100 simulated clusters
- 500 Applications

Stage 4:

- 1,000 simulated clusters
- 5,000 Applications

Stage 5:

- 15,000 simulated clusters
- 75,000 Applications

The extended scale stages may require additional benchmark infrastructure.

### Required GitOps scenarios

Validate:

- Cluster registration
- API discovery
- Initial synchronization
- Application health evaluation
- Deployment scaling
- Manifest updates
- Drift detection
- Self-healing
- Resource pruning
- Application deletion
- Cluster deletion
- Cluster reconnection
- API failures and recovery, once supported

Do not bypass Argo CD's reconciliation or health evaluation.

Measure simulator performance separately from Argo CD performance.

After the Argo CD integration is working, evaluate Sveltos compatibility and document any missing APIs or behaviors.

---

## 18. Performance requirements

Resource efficiency is a primary architectural requirement, not a later optimization task.

The simulator must avoid per-cluster:

- API server processes
- etcd processes
- Container runtimes
- Scheduler processes
- Controller manager processes
- Dedicated worker pools
- Unnecessary periodic reconciliation loops

Use shared infrastructure and event-driven processing.

Resource consumption should primarily depend on:

- Number of cluster identities
- Number of stored Kubernetes objects
- Number of active watch streams
- API request volume
- Number of queued lifecycle events

### Initial performance hypotheses

Aim for:

- 1,000 empty simulated clusters using less than 1 GiB of simulator RSS.
- 1,000 clusters with 5,000 simulated application workloads using less than 4 GiB of simulator RSS under a documented workload profile.
- 15,000 simulated clusters running in one simulator process where the available hardware permits.
- No persistent memory or goroutine leaks after repeated cluster creation and deletion.

These values are initial engineering targets, not established guarantees.

Measure and report actual results.

Do not manipulate or fabricate benchmark results to satisfy these targets.

If a target cannot be achieved, identify the bottleneck, provide profiling evidence, optimize where practical, and document the limitation.

---

## 19. Benchmark framework

Implement an automated, reproducible benchmark suite.

Benchmark the following cluster counts:

| Scenario | Clusters | Applications / workloads |
|---|---:|---:|
| Smoke test | 1 | 5 |
| Small | 10 | 50 |
| Baseline | 100 | 500 |
| Medium | 500 | 2,500 |
| Initial target | 1,000 | 5,000 |
| Large | 5,000 | 25,000 |
| Extended | 10,000 | 50,000 |
| Primary scale objective | 15,000 | 75,000 |

For simulator-only benchmarks, use a Kubernetes API load generator that creates representative application workloads.

For end-to-end GitOps benchmarks, use real Argo CD Application resources.

Do not present simulator-only workload tests as completed GitOps integration tests.

### Benchmark categories

1. Empty cluster overhead
2. Cluster creation throughput
3. Resource creation throughput
4. GET and LIST performance
5. Concurrent API requests
6. WATCH scalability
7. Workload lifecycle simulation
8. Bulk deployment
9. Steady-state operation
10. Cluster deletion and cleanup
11. Resource churn
12. Sustained load
13. GitOps initial synchronization
14. GitOps steady-state reconciliation
15. GitOps update and recovery behavior

Vary cluster count and resource count independently.

For example, compare:

- 1,000 clusters with no workloads
- 1,000 clusters with 5,000 workloads
- 1,000 clusters with 25,000 workloads
- 5,000 clusters with 5,000 workloads

This is required to distinguish cluster-management overhead from workload-management overhead.

### Required benchmark metrics

Collect:

- CPU usage
- Process RSS
- Go heap usage
- Allocated memory
- Garbage collection duration
- Goroutine count
- Open file descriptors
- Active TCP connections
- Active watch streams
- Stored object count
- Cluster creation duration
- API requests per second
- API error rate
- API latency P50/P95/P99
- Watch delivery latency
- Event queue size
- Simulation processing duration
- Workload readiness duration

For GitOps integration, additionally collect:

- Application synchronization duration
- Application reconciliation duration
- Healthy Application count
- Synced Application count
- Failed Application count
- Argo CD CPU and memory usage

Record hardware specifications, operating system, Go version, simulator version, client configuration, object sizes, replica counts, and benchmark duration.

Repeat benchmark scenarios where practical and report measurement variability.

Export results as machine-readable JSON or CSV and human-readable Markdown.

---

## 20. Observability

Expose Prometheus-compatible metrics.

Provide structured logging.

Support Go pprof for performance analysis, with profiling access restricted to the test environment.

Example metrics:

```text
kwoc_clusters_total
kwoc_resources_total
kwoc_api_requests_total
kwoc_api_request_duration_seconds
kwoc_watch_connections
kwoc_watch_events_total
kwoc_simulation_queue_depth
kwoc_simulation_events_total
kwoc_simulation_event_duration_seconds
kwoc_storage_operations_total
```

Avoid high-cardinality metric labels.

Do not expose a default Prometheus label for every individual cluster, resource, pod, or Application.

Provide aggregate metrics and optional targeted debugging facilities.

---

## 21. Testing requirements

Implement automated tests throughout development.

### Unit tests

Cover:

- Cluster registry
- Cluster routing
- Resource key generation
- Authentication
- Storage operations
- Resource versions
- Label selectors
- Resource lifecycle transitions
- Scheduler behavior
- Controller behavior
- Event queue
- Watch management

### Integration tests

Start the simulator as a real network server.

Use standard Kubernetes clients to test:

- Cluster access
- API discovery
- Resource creation
- Resource updates
- Resource deletion
- Resource listing
- Watch streams
- Resource status updates
- Deployment creation
- Pod lifecycle
- Multiple cluster isolation
- Authentication failures
- Concurrent resource access

### Compatibility tests

Where practical, execute equivalent operations against a real Kubernetes reference cluster and the simulator.

Compare:

- HTTP status codes
- Response structures
- Resource metadata
- Resource status
- Watch event behavior
- Patch behavior
- Error responses
- Dry-run behavior

Document intentional differences.

Use a supported Kubernetes test environment such as kind for reference tests.

Do not require real Kubernetes clusters for ordinary simulator operation.

### Performance and reliability tests

Test:

- Concurrent cluster creation
- Concurrent object updates
- High watch connection counts
- Slow watch consumers
- Resource deletion during active watches
- Cluster deletion during active requests
- Repeated cluster creation and deletion
- Watch reconnects
- Graceful shutdown
- Memory cleanup
- Race conditions

Run applicable tests using:

```bash
go test ./...
go test -race ./...
go vet ./...
```

Include Go benchmarks and profiling instructions.

### End-to-end tests

Provide reproducible Argo CD integration tests.

End-to-end tests must verify real Application synchronization and health evaluation.

Do not mock the Argo CD result.

---

## 22. Repository structure

Use a maintainable repository layout.

Suggested structure:

```text
kwoc/
├── cmd/
│   ├── kwoc/
│   └── kwoc-server/
├── internal/
│   ├── apiserver/
│   │   ├── discovery/
│   │   ├── handlers/
│   │   ├── routing/
│   │   └── auth/
│   ├── cluster/
│   ├── storage/
│   │   └── memory/
│   ├── watch/
│   ├── simulation/
│   │   ├── engine/
│   │   ├── scheduler/
│   │   ├── lifecycle/
│   │   └── controllers/
│   ├── config/
│   └── metrics/
├── pkg/
├── api/
├── examples/
│   ├── basic/
│   ├── multicluster/
│   ├── argocd/
│   └── sveltos/
├── benchmarks/
├── tests/
│   ├── integration/
│   ├── compatibility/
│   ├── performance/
│   └── e2e/
├── docs/
│   ├── architecture/
│   ├── adr/
│   ├── compatibility/
│   └── benchmarks/
├── scripts/
├── .github/workflows/
├── Dockerfile
├── Makefile
├── README.md
├── CONTRIBUTING.md
└── LICENSE
```

Adjust this structure if there are clear architectural reasons.

Avoid premature abstractions and unnecessarily large public interfaces.

---

## 23. Build and delivery

Provide:

- Executable Go binaries
- Container image build
- Multi-stage Dockerfile
- Makefile
- Automated CI workflow
- Formatting and linting
- Unit and integration test execution
- Benchmark execution commands
- Reproducible dependency management

Suggested commands:

```bash
make build
make test
make test-race
make test-integration
make test-compatibility
make test-e2e
make benchmark
make benchmark-scale
make docker-build
```

Provide an example deployment into a real Kubernetes management cluster.

The simulator must also be runnable locally without Kubernetes.

Use an open-source license compatible with reused dependencies.

Apache License 2.0 is a suggested default, subject to dependency licensing review.

---

## 24. Future extension: hybrid simulation

This section is intentionally outside the initial MVP.

The long-term architecture should allow selected simulated components to be replaced with real components.

Potential profiles:

### Full simulation

- Simulated API
- In-memory storage
- Simulated controllers
- Simulated scheduler
- Simulated nodes
- Simulated workloads

### Real storage benchmark

- Simulated API
- Real etcd
- Simulated controllers
- Simulated scheduler
- Simulated nodes
- Simulated workloads

This profile could be used to evaluate:

- Object capacity
- Storage throughput
- Read latency
- Write latency
- Watch throughput
- Database growth
- Compaction
- Storage quota behavior
- Performance degradation under load

For realistic etcd testing, evaluate Kubernetes-compatible serialization, transaction behavior, key distribution, object sizes, and realistic access patterns.

Do not equate arbitrary key-value storage benchmarks with actual Kubernetes etcd performance.

### Additional hybrid profiles

Evaluate later:

- Real Kubernetes API server
- Real scheduler
- Real controller manager
- Alternative storage systems
- KWOK integration
- Mixed simulated and real cluster environments

Do not assume these components can be replaced without compatibility work.

Preserve suitable extension points, but prioritize the full simulation mode.

---

## 25. Future extension: scenario and failure simulation

After the core simulator works, implement configurable testing scenarios.

Examples:

- API endpoint unavailable
- HTTP 429 responses
- HTTP 500 responses
- HTTP 503 responses
- Request timeouts
- Network latency
- Network jitter
- Slow API responses
- Watch disconnects
- Node NotReady
- Pod startup failures
- CrashLoopBackOff
- Deployment rollout failures
- Cluster removal
- Cluster recovery
- Resource drift

Example CLI:

```bash
kwoc simulate failure \
  --clusters 100 \
  --type api-unreachable \
  --duration 5m
```

Example latency scenario:

```bash
kwoc simulate latency \
  --clusters all \
  --latency 200ms \
  --jitter 50ms
```

Scenarios should support deterministic execution through configurable random seeds.

Failure simulation must affect API behavior and resource states observable by external clients.

---

## 26. Implementation roadmap

### Milestone 0 – Research and architectural validation

- Inspect KWOK and Cluster API In-Memory implementations.
- Evaluate Kubernetes API Machinery reuse.
- Compare custom HTTP handlers with generic API server components.
- Identify required Argo CD API interactions.
- Select an API routing strategy.
- Select an in-memory storage architecture.
- Document architectural decisions.
- Build a minimal executable technical spike.

Exit criterion:

A documented, validated implementation approach that minimizes unnecessary Kubernetes API reimplementation.

### Milestone 1 – Core multi-cluster API

Implement:

- Shared HTTPS API server
- Cluster registry
- Cluster creation and deletion
- Cluster isolation
- Kubeconfig generation
- Authentication
- API discovery
- Basic resource CRUD
- In-memory storage
- Basic LIST/WATCH support

Exit criterion:

Standard kubectl and client-go clients can independently communicate with multiple simulated clusters.

### Milestone 2 – Workload simulation

Implement:

- Nodes
- Pods
- Namespaces
- Deployments
- ReplicaSets
- Basic scheduling
- Workload lifecycle transitions
- Resource status updates
- Owner reference cleanup

Exit criterion:

Creating a Deployment through kubectl produces simulated Pods that reach Ready state without running actual containers.

### Milestone 3 – GitOps compatibility

Implement missing Kubernetes API behavior required by Argo CD.

Validate:

- Cluster registration
- Application synchronization
- Application health
- Resource updates
- Scaling
- Pruning
- Drift detection

Exit criterion:

A real Argo CD installation successfully manages simulated Kubernetes clusters without modifications to Argo CD.

### Milestone 4 – Initial scale benchmark

Test:

- 100 clusters
- 500 clusters
- 1,000 clusters
- 5,000 application workloads
- 5,000 real Argo CD Applications, where suitable management infrastructure is available

Collect benchmarks and optimize bottlenecks.

Exit criterion:

Reproducible benchmark results for the 1,000-cluster scenario, with achieved GitOps scale explicitly documented.

### Milestone 5 – Extended scale benchmark

Test:

- 5,000 clusters
- 10,000 clusters
- 15,000 clusters
- Up to 75,000 application workloads
- Up to 75,000 real Argo CD Applications, if infrastructure permits

Investigate memory, CPU, connection, watch, storage, and event-processing limits.

Exit criterion:

A reproducible performance report showing actual achieved scale, bottlenecks, limitations, and optimization opportunities.

### Milestone 6 – Extensibility

Only after the primary simulation requirements are satisfied:

- Configurable lifecycle rules
- Additional Kubernetes resource types
- Advanced failure scenarios
- Sveltos compatibility
- Optional real etcd backend
- Additional hybrid simulation profiles

---

## 27. MVP acceptance criteria

The MVP is considered successful when:

- A single simulator process can create and manage at least 1,000 independent simulated cluster identities.
- Every simulated cluster has an independently addressable Kubernetes API.
- Standard kubeconfig files can be generated.
- Standard kubectl commands work for supported resources.
- Standard client-go operations work.
- Resources are correctly isolated between clusters.
- Cluster authentication is enforced.
- CRUD, LIST, and WATCH operations are functional.
- Nodes and Pods can be simulated.
- Deployments generate simulated ReplicaSets and Pods.
- Pods can reach Running and Ready states.
- Deployment status reflects simulated workload behavior.
- Resource updates generate observable watch events.
- Cluster deletion releases associated resources.
- No actual application containers are started.
- No dedicated Kubernetes control planes are started per cluster.
- A real Argo CD installation successfully synchronizes Applications against simulated clusters.
- The 1,000-cluster / 5,000-workload benchmark is executed and documented.
- The 1,000-cluster / 5,000-Application GitOps benchmark is executed when the required infrastructure is available.
- CPU and memory consumption are measured.
- Automated tests are implemented.
- Race detection is performed.
- Documentation and reproducible examples are provided.
- Unsupported Kubernetes API operations are documented.

The 15,000-cluster benchmark is an extended acceptance objective.

Do not claim that it has been achieved unless it has actually been executed successfully.

---

## 28. Required deliverables

Deliver the following artifacts:

1. Working source code.
2. Executable simulator and CLI.
3. Architecture documentation.
4. Architecture Decision Records.
5. Automated unit tests.
6. Automated integration tests.
7. Kubernetes API compatibility tests.
8. Argo CD end-to-end tests.
9. Benchmark framework.
10. Actual benchmark results.
11. CPU and memory profiling results.
12. Example simulation configurations.
13. Example GitOps integration.
14. Kubernetes API compatibility matrix.
15. Known limitations.
16. Installation documentation.
17. Container build configuration.
18. CI pipeline.
19. Future development roadmap.

The README must contain a working quick-start example.

A new user should be able to start the simulator, create clusters, generate kubeconfigs, deploy an example workload, and observe simulated Pods using standard Kubernetes tools.

---

## 29. Agent execution instructions

Work autonomously within the available repository and execution environment.

Follow this implementation process:

1. Inspect the existing repository and available tooling.
2. Research reusable open-source components.
3. Document key architectural decisions.
4. Implement a minimal vertical slice.
5. Run and validate the first working Kubernetes API.
6. Implement additional features incrementally.
7. Add automated tests alongside implementation.
8. Run tests after significant changes.
9. Fix discovered defects.
10. Run compatibility tests.
11. Run performance benchmarks.
12. Profile bottlenecks.
13. Optimize based on measured results.
14. Repeat relevant benchmarks.
15. Implement and validate GitOps integration.
16. Document achieved functionality and limitations.
17. Provide a final technical implementation report.

Do not spend excessive time designing features that are outside the MVP.

Do not replace working implementation with pseudocode.

Do not leave essential components as TODOs or placeholders.

Do not fabricate test results, benchmark numbers, or compatibility claims.

If a benchmark cannot be executed due to available hardware, missing infrastructure, network restrictions, or execution environment limitations:

- Execute the largest feasible scenario.
- Report the actual achieved scale.
- Document the blocker.
- Provide reproducible scripts for the remaining scenarios.
- Clearly separate measured results from estimates and predictions.

Make reasonable architectural decisions independently and document them.

Request clarification only when a genuinely blocking decision cannot be resolved from this specification.

Prioritize correctness, resource efficiency, maintainability, and reproducibility.

---

## 30. Final implementation report

At the end of the implementation, provide a report containing:

- Executive summary
- Implemented architecture
- Reused open-source components
- Implemented features
- Supported Kubernetes APIs
- Unsupported Kubernetes APIs
- Test execution results
- Kubernetes compatibility results
- Argo CD integration results
- Achieved cluster count
- Achieved workload count
- Achieved GitOps Application count
- Resource consumption
- Performance bottlenecks
- Optimization results
- Known limitations
- Outstanding implementation tasks
- Recommended next steps

Include the exact commands required to reproduce the reported results.

Clearly distinguish:

- Implemented and tested
- Implemented but not tested
- Partially implemented
- Planned
- Measured
- Estimated
- Predicted

## Final objective

Build a lightweight Kubernetes fleet simulator that enables real Kubernetes clients, controllers, GitOps platforms, and multi-cluster management systems to interact with thousands of simulated Kubernetes clusters through standard Kubernetes APIs, without running thousands of actual Kubernetes control planes or containers.

The project must make large-scale Kubernetes management testing affordable, reproducible, configurable, and accessible.