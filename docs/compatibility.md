# Kubernetes API Compatibility

Supported Kubernetes API operations and known deviations. Reference version: v1.38.0 (kind node image built with `kind build node-image --type release v1.38.0`; no kindest/node v1.38 image is published yet).
"Tested" means covered by an automated test in `tests/` or `internal/`.

## Reference comparison (tests/compatibility)

`KWOI_REFERENCE_KUBECONFIG=<kind kubeconfig> go test ./tests/compatibility/` runs identical
raw HTTP operations against kind v1.38.0 and KWOI, comparing status code, Status reason and
selected fields. Last run (2026-12-31, kind v1.38.0): **96/96 scenarios match** (get/create/duplicate,
stale update, name/namespace mismatch, missing namespace, invalid name, strict unknown field,
dry-run, merge/JSON patch, failing JSON patch test, patch missing object, unsupported patch type,
list shape, Deployment defaulting/generation, scale subresource, delete/delete missing,
invalid propagationPolicy, unknown resource, server-side apply create/conflict/force/missing fieldManager, CRD create/finalizer/status, custom resource create, other version, SMP 415, merge patch generation, status patch, CRD deletion, CRD schema validation, custom resource pruning/defaulting/validation with `fieldValidation`, status, server-side apply and ratcheting, PersistentVolume provisioning and reclaim; plus the workload, scheduler, TokenRequest, CSR and admission policy scenarios listed in their sections).

## Endpoints

Every cluster is served at `https://<server>/clusters/<name>` (path routing, ADR 0002) and,
with `kwoi serve --cluster-domain DOMAIN`, also at `https://<name>.<DOMAIN>:<port>` (hostname
routing, task 21) for clients that cannot use a path prefix in the server URL. Both serve the
same cluster; the paths below are relative to either base. On a cluster hostname only that
cluster's API is served (no admin API, metrics or pprof), and its token is required, as
on the path endpoint. The serving certificate covers `*.<DOMAIN>`; DNS is up to the user
(`*.localhost` resolves to 127.0.0.1 on most systems, so `--cluster-domain kwoi.localhost`
works locally without setup). Tested with client-go, kubectl and Argo CD.

| Endpoint | Status |
|---|---|
| `/version`, `/healthz`, `/livez`, `/readyz` | Supported, tested. Version is configurable per cluster. |
| `/api`, `/apis`, `/api/v1`, `/apis/<g>`, `/apis/<g>/<v>` | Supported, tested (client-go discovery). |
| Aggregated discovery (`apidiscovery.k8s.io/v2`) | Supported (client-go default path). |
| `/openapi/v2` JSON + protobuf | Supported, tested (`OpenAPISchema()`). Captured v1.38 spec filtered to served resources, plus CRD schemas per cluster. |
| `/openapi/v3`, `/openapi/v3/<gv>` | Supported, tested through the path prefix and hostname routing. |
| SelfSubjectAccessReview / SelfSubjectRulesReview | Always allowed (no RBAC). Not in discovery. |
| `/metrics` (server-wide) | Prometheus, aggregate only. |

## Verbs

| Verb | Status |
|---|---|
| GET, LIST, WATCH, CREATE, UPDATE (PUT), PATCH, DELETE, DELETECOLLECTION | Supported, tested |
| Label selectors (`=`, `!=`, `in`, `notin`, exists) | Supported, tested |
| Field selectors | `metadata.name`, `metadata.namespace` and the kube-apiserver per-type fields (pods: `spec.nodeName`, `status.phase`, …; events; secrets `type`; namespaces `status.phase`; nodes `spec.unschedulable`; replicasets `status.replicas`; jobs; services). Unknown fields → 400. Tested. |
| Pagination (`limit`, `continue`, `remainingItemCount`) | Supported, tested. **Deviation:** later pages read the current state after the last key, not a snapshot at the first page's RV. Continue tokens never expire. |
| `resourceVersion` / `resourceVersionMatch` on LIST | Accepted; lists always return the latest state (valid for `NotOlderThan`/unset; `Exact` on an older RV is not honored). |
| Dry run (`dryRun=All`) | Create, update, patch, delete. Tested for create. |
| `fieldValidation` Strict/Warn/Ignore | Supported for typed decoding (unknown/duplicate fields). Tested (Strict). |
| Optimistic concurrency, UID preconditions | Supported, tested |
| Patch: JSON, merge, strategic merge | Supported, tested (SMP with merge keys via apimachinery). |
| Server-side apply (`application/apply-patch+yaml`) | Supported for main resources (create-on-apply, conflicts → 409, `force`, field removal, `fieldManager` required), tested incl. `kubectl apply --server-side`. Uses apimachinery's structured-merge-diff field manager with the captured OpenAPI v3 schemas (built lazily on first use; v3 carries the field defaults needed for list-map keys, so re-applying container ports without `protocol` does not duplicate them, also in dry runs as used by Argo CD's server-side diff). **Deviation:** `managedFields` are maintained only for objects that already carry them (i.e. were applied with SSA); plain create/update of other objects does not record `Update` entries (memory). Apply on subresources returns 405. CBOR apply → 415. |
| Protobuf request bodies | Accepted (converted to JSON) for built-in types and CRDs (`apiextensions.k8s.io/v1`, e.g. operators that install their own CRDs with the typed clientset; `TestCRDProtobufClient`). Responses are always JSON. CBOR not supported (415). |
| Table output (`as=Table`) | Pods, Deployments, ReplicaSets, Nodes, Services, Namespaces, ConfigMaps, Secrets with kubectl-like columns; other types Name/Age. Watch with Table supported. |
| PartialObjectMetadata(List) | Supported for get/list/watch. |
| Watch: ADDED/MODIFIED/DELETED/BOOKMARK/ERROR, RV resume, 410 on compacted RV, `sendInitialEvents`, `allowWatchBookmarks`, `timeoutSeconds`, selector transitions | Supported, tested. **Deviation:** an object leaving a selector produces DELETED carrying the new object state. |

## Subresources

| Subresource | Status |
|---|---|
| `status` (all types that have it) | Supported; main-resource writes preserve status, status writes change only status. Tested. |
| `scale` (deployments, replicasets, statefulsets) | GET/PUT/PATCH, tested. |
| `pods/log` | Returns one synthetic line (no containers run). |
| `pods/binding`, `pods/eviction` | Supported (eviction ignores PodDisruptionBudgets). |
| `namespaces/finalize` | Supported. |
| `serviceaccounts/token` (TokenRequest) | Supported (ADR 0024), compared with kind: defaults, expiration limits, bound Pod/Secret/Node, errors. Tokens authenticate on the issuing cluster while the ServiceAccount and bound object exist. **Deviation:** invalid immediately after deletion (kube-apiserver: up to 10 s, authentication cache). No RS256/JWKS, no TokenReview, no legacy token Secrets. |
| `pods/exec`, `attach`, `portforward`, `proxy`, `services/proxy`, `nodes/proxy`, `ephemeralcontainers`, `resize` | **Not supported** (404/405). |

## Resources

Served (one version each): core/v1 namespaces, nodes, pods, services, endpoints, configmaps,
secrets, serviceaccounts, events, persistentvolumes, persistentvolumeclaims, limitranges,
resourcequotas, replicationcontrollers; apps/v1 deployments, replicasets, statefulsets, daemonsets,
controllerrevisions; batch/v1 jobs, cronjobs; networking.k8s.io/v1 ingresses, ingressclasses,
networkpolicies; discovery.k8s.io/v1 endpointslices; rbac.authorization.k8s.io/v1 (4 types);
coordination.k8s.io/v1 leases; policy/v1 poddisruptionbudgets; autoscaling/v2
horizontalpodautoscalers; storage.k8s.io/v1 storageclasses, csinodes, csidrivers,
csistoragecapacities, volumeattachments; resource.k8s.io/v1 deviceclasses, resourceclaims,
resourceslices, devicetaintrules; scheduling.k8s.io/v1
priorityclasses; admissionregistration.k8s.io/v1 mutatingwebhookconfigurations,
validatingwebhookconfigurations (with kube-apiserver's webhook defaults; reference-tested),
validatingadmissionpolicies (+ `/status`), validatingadmissionpolicybindings,
mutatingadmissionpolicies, mutatingadmissionpolicybindings; certificates.k8s.io/v1
certificatesigningrequests (+ `/status`, `/approval`).

Also served: `apiextensions.k8s.io/v1` CustomResourceDefinitions and the custom resources they
define (per cluster; see below).

Not served:
podtemplates, other API groups, additional versions of served groups (e.g. autoscaling/v1
HPA).

### CustomResourceDefinitions (ADR 0008)

| Feature | Status |
|---|---|
| CRD create/update/delete, per-cluster isolation | Supported, tested (integration + reference scenarios vs kind) |
| CRD validation | Names, versions (exactly one storage version), group immutability; every version needs a structural `openAPIV3Schema` with valid defaults, `preserveUnknownFields: true` is rejected (messages and paths as kube-apiserver, incl. `spec.validation.openAPIV3Schema` when all versions share a schema); unchanged schemas are not revalidated on update. Not checked: CEL rule compilation, printer column and selectable field details, conversion settings (ADR 0026) |
| Status: `acceptedNames`, `NamesAccepted`, `Established`, `storedVersions` | Set asynchronously (ms) like kube-apiserver; `kubectl wait --for condition=established` works |
| Namespaced and cluster-scoped custom resources, all verbs incl. watch, selectors, pagination | Supported, tested |
| Multiple served versions | Supported with conversion strategy None (same stored object, `apiVersion` rewritten). Conversion webhooks not supported. |
| `status` subresource, generation semantics | Supported, tested |
| `scale` subresource for custom resources | **Not supported** (not advertised) |
| additionalPrinterColumns (Table) | Supported (JSONPath; `date` shown as age) |
| Patch: JSON / merge / apply | Supported; strategic merge → 415 (as kube-apiserver) |
| Server-side apply | Supported with a deduced type converter (lists atomic in merges). Undeclared fields in the apply configuration fail with 500 `failed to create typed patch object ... field not declared in schema`, as kube-apiserver; wrong types give 422 (kube-apiserver: 500) |
| Publishing `openAPIV3Schema` in /openapi | Supported: definitions in `/openapi/v2` (v2 form: nullable, oneOf/anyOf/not and CEL rules dropped) and one `/openapi/v3/apis/<group>/<version>` document per custom group version (schemas, ObjectMeta, item GET path). Argo CD's server-side diff and `kubectl explain` resolve custom types. Documents are built per CRD set and shared by clusters with identical CRDs. Tested (`TestCustomResourceOpenAPI`, kube-prometheus-stack/ESO/cert-manager CRDs). |
| Pruning and defaulting from `openAPIV3Schema` | Supported (ADR 0026): unknown fields are dropped (also unknown `metadata` fields; `x-kubernetes-preserve-unknown-fields` respected), nulls without default dropped, defaults applied on write. `fieldValidation`: Warn (default) → `Warning: unknown field "spec.x"`, Strict → 400 `<Kind> in version "v1" cannot be handled as a <Kind>: strict decoding error: ...`, Ignore. Defaults are not applied on read |
| Validation from `openAPIV3Schema` | Supported (ADR 0026) with apiextensions-apiserver's validator: types, enums, ranges, patterns, lengths, required, `x-kubernetes-list-type` set/map, embedded resources → 422 with causes; status writes validate only the status; updates ratchet (unchanged invalid values pass). Compiled schemas are shared by all clusters with the same schema. **Not supported:** `x-kubernetes-validations` (CEL rules are not evaluated) |
| CRD deletion | Adds `customresourcecleanup` finalizer, deletes all instances, then the CRD; tested |
| Garbage collection and namespace deletion with custom resources | Supported, tested |
| Real Argo CD syncing an app with a CRD + custom resource, incl. self-heal | Tested (tests/e2e `custom-resources`) |

### Behavior (simulated controllers)

| Resource | Behavior |
|---|---|
| Node | Created per cluster config; status (capacity, allocatable, conditions Ready, addresses, nodeInfo) set once. **No heartbeats/Leases.** Unreachable nodes (workload faults, below): conditions Unknown, `unreachable` taints, pods NotReady and evicted. Nodes created with the annotation `kwok.x-k8s.io/node` are left to the KWOK controller: no status, no lifecycle rules, and no kubelet simulation for pods bound to them (task 29, docs/hybrid.md); the annotation counts when the node is created. |
| Pod | Pending → scheduled (PodScheduled) → Running (containers running, IPs, startTime) → Ready, with configurable delays; deterministic failure probability → CrashLoopBackOff with exponential back-off (restartPolicy Always/OnFailure) or Failed (Never); failing image pulls → ErrImagePull/ImagePullBackOff (below). Graceful deletion honoured with configurable termination delay. New pods get the default not-ready/unreachable NoExecute tolerations (300 s, `--default-toleration-seconds`), like kube-apiserver's DefaultTolerationSeconds admission. Init containers, probes, resource accounting not simulated. |
| Scheduler | Ready nodes, `spec.unschedulable` unless the `unschedulable` taint is tolerated, nodeSelector, required node affinity (matchExpressions on labels, matchFields `metadata.name`), NoSchedule/NoExecute taints vs tolerations; deterministic hash choice. Preferred affinity, pod (anti-)affinity, topology spread, resource requests/capacity are **not** evaluated. Only pods for `default-scheduler` (or without `schedulerName`) are bound; pods for another scheduler stay Pending until that scheduler binds them, as in a real cluster (reference-tested). Running the real kube-scheduler for such pods: docs/hybrid.md. |
| ReplicaSet | Creates/deletes pods to match replicas; status replicas/ready/available (minReadySeconds)/observedGeneration. |
| Deployment | New ReplicaSet per template (pod-template-hash computed like kube-controller-manager, identical value in the reference comparison), RollingUpdate (maxSurge/maxUnavailable) and Recreate, rollback detection, revision annotations, revisionHistoryLimit cleanup, conditions Available/Progressing incl. ProgressDeadlineExceeded, paused. Proportional scaling during rollouts is simplified. |
| Namespace | Default ServiceAccount + `kube-root-ca.crt`; deletion → Terminating, content deleted, finalizer removed. |
| Garbage collection | ownerReferences with background, foreground and orphan propagation. Pod GC: pods bound to a deleted node are marked Failed (`DisruptionTarget` `DeletionByPodGC`, `PodGC: node no longer exists`) and force-deleted after 40 s. Terminated-pod threshold GC is not simulated. |
| Service | ClusterIP/NodePort allocated synthetically (collisions not checked). No Endpoints/EndpointSlices generated. |
| Job | Simulated (task 25, below): pods from the template, completion after `jobPodDuration`, status and conditions as kube-controller-manager v1.37. |
| DaemonSet | Simulated (task 26, below): one pod per eligible node, ControllerRevisions, RollingUpdate/OnDelete, status as kube-controller-manager v1.37. |
| StatefulSet | Simulated (task 27, below): ordered pods `<set>-<ordinal>`, claims from volumeClaimTemplates, ControllerRevisions, RollingUpdate/OnDelete, status as kube-controller-manager v1.37. |
| PersistentVolumeClaim | Pending claims are bound at once as if provisioned (`volumeName` `pvc-<uid>`, capacity, bind annotations, provisioner annotations when the named StorageClass exists). Simulated clusters have no default StorageClass, so `storageClassName` stays as given (kind sets `standard`). Claims that name a `volumeName` themselves (static binding) stay Pending. |
| PersistentVolume | For every claim it binds, the simulation first creates the PersistentVolume `pvc-<uid>` like a dynamic provisioner (compared with kind's local-path provisioner): `claimRef` (with the claim's UID and resourceVersion), capacity, access modes, volume mode, `storageClassName`, reclaim policy of the StorageClass (default Delete), finalizer `kubernetes.io/pv-protection`, annotation `pv.kubernetes.io/provisioned-by`, phase Bound. Source: CSI with the provisioner as driver (`kwoi.dev/simulated` without a known StorageClass), nothing is stored. When the claim is deleted (also with its namespace), the volume is deleted (Delete) or becomes Released (Retain); a bound volume that is deleted waits for its claim (pv-protection). `--persistent-volumes=false` (config `simulation.persistentVolumes`) restores binding without PV objects. Not simulated: node affinity, capacity, Recycle |
| CronJob, HPA, PDB, Ingress | Stored only (no controller): CronJobs create no Jobs, and the status is not populated. |
| ReplicationController, CSI and DRA types | Stored only, so a real kube-scheduler can run against a simulated cluster (task 28): no pods are created for ReplicationControllers (`/scale` works), nothing attaches volumes or allocates claims. Field selectors as kube-apiserver: replicationcontrollers `status.replicas`, resourceslices `spec.nodeName`, `spec.driver`, `spec.pool.name`. Reference-tested (scale, field selectors). |
| Mutating/ValidatingWebhookConfiguration | Stored only: webhooks are never called (charts such as cert-manager, external-secrets and kube-prometheus-stack install them). |
| Validating/MutatingAdmissionPolicy and bindings | Stored only: CEL policies are never evaluated and the type-checking status (`status.observedGeneration`, `typeChecking`) stays empty. Defaults (`failurePolicy`, `matchPolicy`, selectors, rule `scope`), generation, required `reinvocationPolicy`/`policyName` and kubectl columns as kube-apiserver; reference-tested. Found missing by Freelens, which hides these pages otherwise. |
| CertificateSigningRequest | Stored, no signer: `spec.username`, `uid` and `groups` record the requesting user (cluster token: `kwoi-admin`, groups `system:masters`, `system:authenticated`; ServiceAccount token: `system:serviceaccount:<ns>:<name>`), updates keep the spec, `/approval` changes only the conditions (`kubectl certificate approve`), the request must be a PEM `CERTIFICATE REQUEST`, signer and usages are required. No certificate is ever issued. Reference-tested except the user name (kind's admin is `kubernetes-admin`). |
| Events (core/v1 Event) | Stored; the simulator does not emit Events. |

Pod lifecycle (delays from the simulation config, e.g. [examples/simulation.yaml](../examples/simulation.yaml)):

![Simulated pod lifecycle](diagrams/pod-lifecycle.png)

Deleting a pod in any state sets it to terminating; it is removed after `terminationDelay`.
Only pods owned by a Job reach `Succeeded`: no container runs, so other pods run until deleted.

### Jobs (task 25)

The Job controller follows kube-controller-manager v1.37 (compared with kind in
`tests/compatibility`: defaults, completion, Indexed completion, backoff limit):

| Behavior | Details |
|---|---|
| Defaults | `backoffLimit` 6, `completions`/`parallelism` 1, `completionMode` NonIndexed, `suspend` false, `manualSelector` false, `podReplacementPolicy` TerminatingOrFailed (Failed with a podFailurePolicy); generated selector `batch.kubernetes.io/controller-uid` and labels `batch.kubernetes.io/job-name`, `job-name`, `controller-uid` on Job and template |
| Pods | `generateName` `<job>-`, finalizer `batch.kubernetes.io/job-tracking` until counted; Indexed: `<job>-<i>-`, completion index label and annotation, hostname `<job>-<i>`, `JOB_COMPLETION_INDEX` env. A pod succeeds `jobPodDuration` (`--job-pod-duration`, default 1 s) after it is Ready: container terminated `Completed` exit 0, conditions `PodCompleted`, PodReadyToStartContainers `False` `PodSandboxNotReady` |
| Failures | `--pod-failure-rate`, per cluster `workload.podFailureRate` or the `pod-failure` scenario: container terminated `Error` exit 1, conditions `PodFailed`. New pods after a failure wait 10 s × 2^(failures−1), max 10 min |
| Status | `active`, `ready`, `terminating`, `succeeded`, `failed`, `uncountedTerminatedPods` (finished pods recorded, finalizer removed, then counted), `startTime`, `completionTime`, `completedIndexes` (`0,1`, `0-2` like the controller) |
| Conditions | Success: `SuccessCriteriaMet`, then `Complete` (`CompletionsReached`, `Reached expected number of succeeded pods`). Failure: `FailureTarget`, then `Failed` with `BackoffLimitExceeded` (`Job has reached the specified backoff limit`) or `DeadlineExceeded` (`Job was active longer than specified deadline`, `activeDeadlineSeconds`); remaining pods are deleted first |
| Suspend | `Suspended` True (`JobSuspended`, `Job suspended`), pods deleted, `startTime` cleared; resume → False (`JobResumed`), `startTime` reset |
| TTL, deletion | `ttlSecondsAfterFinished` deletes the Job (background propagation); deleting a Job releases the pods' tracking finalizers so garbage collection removes them |

Not simulated: `podFailurePolicy` rules, `successPolicy`, `backoffLimitPerIndex`/`failedIndexes`,
`maxFailedIndexes`, Pod `restartPolicy: OnFailure` restarts counting towards the backoff limit
(the pod is restarted in place as CrashLoopBackOff), and Events. CronJob has no controller.

### DaemonSets (task 26)

The DaemonSet controller follows kube-controller-manager v1.37's daemon controller (compared
with single-node kind in `tests/compatibility`: defaults, pod labels, tolerations and pinning,
status, ControllerRevision names and data before and after a template update, all identical):

| Behavior | Details |
|---|---|
| Defaults | `updateStrategy` RollingUpdate with `maxUnavailable` 1, `maxSurge` 0; `revisionHistoryLimit` 10; annotation `deprecated.daemonset.template.generation` (1, incremented on template changes) |
| Eligible nodes | `spec.template.spec.nodeName`, nodeSelector, required node affinity, NoSchedule/NoExecute taints against the template tolerations plus the daemon tolerations. A pod on a node that is no longer eligible keeps running while it tolerates the NoExecute taints (counted in `numberMisscheduled`), otherwise it is deleted. Unreachable nodes (task 17) carry `unreachable:NoSchedule`, which daemon pods do not tolerate: such nodes leave `desiredNumberScheduled`, their pods stay |
| Pods | `generateName` `<ds>-`, labels `controller-revision-hash` (same hash as kube-controller-manager) and `pod-template-generation`, required node affinity `matchFields metadata.name In [node]` (merged into existing terms), tolerations not-ready/unreachable NoExecute, disk/memory/pid-pressure and unschedulable NoSchedule, network-unavailable NoSchedule with hostNetwork. Failed or succeeded pods are replaced, surplus pods deleted |
| Revisions | ControllerRevision `<ds>-<hash>` with the template as a `$patch: replace` patch, increasing `revision` (a rollback re-numbers the old revision), cleanup beyond `revisionHistoryLimit` of revisions no pod uses |
| Updates | RollingUpdate with `maxUnavailable` (old unavailable pods first, then up to the budget, nodes in name order) or `maxSurge` (new pod next to the old one, old pod deleted when the new one is available); OnDelete replaces pods only when they are deleted |
| Status | `desiredNumberScheduled`, `currentNumberScheduled`, `numberMisscheduled`, `numberReady`, `numberAvailable` (minReadySeconds), `numberUnavailable`, `updatedNumberScheduled`, `observedGeneration`, from the oldest pod per node |
| Nodes | Node additions, removals, label and taint changes re-sync every DaemonSet of the cluster |

Not simulated: the failed-pod back-off before deleting a failed daemon pod, Events, hash
collisions (`collisionCount` is kept but never increased).

### StatefulSets (task 27)

The StatefulSet controller follows kube-controller-manager v1.37's StatefulSet controller with
the MaxUnavailableStatefulSet behavior kind runs (compared in `tests/compatibility`: defaults,
pod names, labels, hostname/subdomain, claims, status and ControllerRevisions after create,
template update and scale-down, all identical):

| Behavior | Details |
|---|---|
| Defaults | `podManagementPolicy` OrderedReady, `updateStrategy` RollingUpdate with `partition` 0 and `maxUnavailable` 1, `persistentVolumeClaimRetentionPolicy` Retain/Retain, `revisionHistoryLimit` 10, claim templates get `volumeMode` Filesystem and `status.phase` Pending |
| Pods | `<set>-<ordinal>` from `ordinals.start`, labels `controller-revision-hash`, `statefulset.kubernetes.io/pod-name`, `apps.kubernetes.io/pod-index`, `hostname` = pod name, `subdomain` = `serviceName`, one volume per claim template (`<template>-<set>-<ordinal>`) |
| Ordering | OrderedReady creates one pod at a time and waits until it is Running, Ready and available (minReadySeconds), and deletes from the highest ordinal one at a time; Parallel creates and deletes all at once. Failed or succeeded pods are deleted and recreated |
| Claims | Created before the pod with the selector labels, bound by the simulated provisioner, retained on scale-down and deletion; `whenScaled: Delete` hands the claim to the condemned pod and `whenDeleted: Delete` to the StatefulSet, so garbage collection removes them |
| Revisions | ControllerRevision `<set>-<hash>` (hash as `history.HashControllerRevision`, identical to kind) with the template as a `$patch: replace` patch, label `controller.kubernetes.io/hash`, increasing `revision`, cleanup beyond `revisionHistoryLimit` of revisions no pod uses |
| Updates | RollingUpdate replaces pods from the highest ordinal down to `partition`, at most `maxUnavailable` unavailable (Parallel: unavailable old pods first); OnDelete replaces pods only when they are deleted. `currentRevision` becomes the update revision when all replicas are updated and ready |
| Status | `replicas` (created pods, including terminating), `readyReplicas`, `availableReplicas`, `currentReplicas`, `updatedReplicas` (not terminating), `currentRevision`, `updateRevision`, `observedGeneration`, `collisionCount` |

Not simulated: storage capacity, the Recreate strategy (feature
gate), retention-policy updates of existing claims, Events, hash collisions.

### Lifecycle rules (task 20)

Declarative rules (ADR 0015) in the format of KWOK's Stage API, a strict subset: documents of
kind `LifecycleRule` (`simulation.kwoi.dev/v1alpha1`) or KWOK `Stage` (`kwok.x-k8s.io/v1alpha1`).
Examples: [examples/lifecycle-rules.yaml](../examples/lifecycle-rules.yaml) (the built-in pod
lifecycle as rules), [examples/lifecycle-rules-prometheus-operator.yaml](../examples/lifecycle-rules-prometheus-operator.yaml).

| Field | Meaning |
|---|---|
| `resourceRef` | `apiGroup` (group or group/version, `v1` for core) and `kind` |
| `selector` | `matchLabels`, `matchAnnotations`, `matchExpressions` with a field path key (`.status.phase`, `.spec.containers.0.name`, `.metadata.labels["app.kubernetes.io/name"]`) and `In`, `NotIn`, `Exists`, `DoesNotExist` (values compared as strings; numbers and booleans in JSON form) |
| `delay` | `durationMilliseconds` plus `jitterDurationMilliseconds`: per object `hash(seed, cluster, namespace, name, uid, rule) mod jitter`, so a seed reproduces the delays |
| `next.statusTemplate` | Go template over the object rendering YAML, merged into `.status` (JSON merge patch: maps merge, lists replace, `null` removes). Functions: `Now` (RFC 3339), `Quote`/`JSON`, `YAML`, `NodeIPWith NODE`, `PodIPWith NODE HOSTNETWORK UID NAME NAMESPACE`, `ImageID IMAGE`, `ContainerID UID NAME RESTARTS` |
| `next.finalizers` | `add`/`remove` (`[{value: x}]`), `empty` |
| `next.delete` | force-delete the object (after the finalizer changes) |

Semantics: rules of a kind are evaluated in order and the first matching one applies, after its
delay counted from when the object started matching it; the rule is checked again on the
current object before the write. A transition that changes nothing writes nothing. Rules for
`Pod` replace the built-in pod simulation (start, readiness, Job completion, termination, the
failure simulation of task 17) of that cluster; scheduling stays built in. Rules for other kinds
run next to the built-in controllers. Rejected KWOK features: jq expressions, `durationFrom`,
`weight`, `event`, `patches`, `immediateNextStage`, `statusSubresource`.

Set per cluster with `kwoi create|update cluster NAME --lifecycle-rules FILE`
(`--clear-lifecycle-rules`), `lifecycleRules` in the admin `ClusterSpec` (`[]` removes them),
or for every cluster in the Simulation file (`spec.clusters.lifecycleRules`, a list of
`{name, resourceRef, selector, delay, next}`). Changing a cluster's rules re-evaluates its
existing objects.

### Workload failures (task 17)

Failures that show in resource state, not as API errors. Set per cluster with
`kwoi update cluster NAME --not-ready-nodes 1 --failing-images 'nginx:1.99' --image-pull-failure-rate 0.1 --pod-failure-rate 0.2`
(`--clear-workload-faults` removes them), `workload` in the admin `ClusterSpec` or
`spec.clusters.workload` in the Simulation file, or for a limited time with the scenario types
`node-not-ready`, `image-pull-failure` and `pod-failure`.

| Failure | Behavior (compared with kind v1.37) |
|---|---|
| Unreachable node (`notReadyNodes: N`, highest node indexes first) | The node's kubelet stops. Node conditions Ready, MemoryPressure, DiskPressure, PIDPressure → `Unknown`, reason `NodeStatusUnknown`, message `Kubelet stopped posting node status.`, heartbeat unchanged; taint `node.kubernetes.io/unreachable:NoSchedule`. Pods on the node: `Ready=False` (no reason), ContainersReady and container statuses unchanged. Nothing on the node progresses (no starts, readiness or finished terminations). Recovery restores the kubelet conditions, removes the taints, pods become Ready and pending terminations finish. Observed identically on kind by stopping the kubelet, except that kind needs node-monitor-grace-period (~40 s) first; KWOI applies it at once |
| Eviction | While the cluster is not disrupted, the node also gets `unreachable:NoExecute`; pods are evicted after the shortest matching `tolerationSeconds` (no toleration: at once, none with seconds: never): condition `DisruptionTarget` (`DeletionByTaintManager`), graceful deletion. Without a kubelet they stay Terminating until the node is back; ReplicaSets replace them on healthy nodes. With all nodes unreachable (full disruption, also seen on single-node kind) or ≥ 55 % of more than 2 nodes in a cluster of at most 50 nodes (partial disruption) no NoExecute taint is set and nothing is evicted. Simplifications: the whole cluster is one zone, no eviction rate limits (kube-controller-manager taints 0.1 nodes/s, 0.01/s in partially disrupted large clusters) |
| Image pull failure (`failingImages` patterns, `imagePullFailureRate`, registry hosts ending in `.invalid`) | Container waits with `ErrImagePull`, after 1 s `ImagePullBackOff` (`Back-off pulling image ...`); retried with a growing back-off (10 s to 5 min); pod `Pending` (Running if other containers run), Ready/ContainersReady `False` `ContainersNotReady` `containers with unready status: [c]`, no imageID/containerID. Matches kind in the reference comparison, including the Deployment's `ProgressDeadlineExceeded` |
| Rollout failure | Deployments respect `progressDeadlineSeconds`: Progressing `False`/`ProgressDeadlineExceeded` when new pods do not become available (image pull failures, CrashLoopBackOff, unreachable nodes) |

Not simulated: `CreateContainerConfigError` for missing ConfigMap/Secret references (would break
charts that expect Secrets created by Jobs, whose commands do not run), memory/disk pressure evictions, kubelet
heartbeats and Leases.

## Defaulting and validation

A subset of defaulting is applied (pod spec/container defaults, Deployment/ReplicaSet/
StatefulSet/DaemonSet/Job/CronJob, Service, Secret type, Namespace label, PVC/PV).
Validation covers object names, label syntax, pod containers, workload selectors vs template
labels, immutable Deployment selector, immutable ConfigMaps and Service ClusterIP. Full
kube-apiserver validation is not reproduced. Custom resources are pruned, defaulted and
validated against their CRD schema like kube-apiserver does (ADR 0026).

## Fault injection (tasks 14, 15)

Per-cluster fault profiles make a simulated cluster's API and watches slow or unreliable. Set them with
`kwoi update cluster NAME ...` (or `faults` in the admin API `ClusterSpec`). Fault flags
replace the whole profile, and `--clear-faults` removes it.

| Setting | CLI flag | Behavior |
|---|---|---|
| Latency, jitter | `--latency 200ms --jitter 50ms` | Added before each request is served (uniform within ±jitter, never negative); watches are delayed before the stream starts |
| Errors | `--error-rate 0.1 --error-code 429\|500\|503` | Request answered with a `Status` (reason TooManyRequests / InternalError / ServiceUnavailable); 429 and 503 carry `Retry-After: 1` |
| Timeouts | `--timeout-rate 0.05 --timeout-after 30s` | Request hangs until the client gives up or `timeout-after` (default 60 s) passes, then the stream is reset without a response (client-go: `stream error ... INTERNAL_ERROR`) |
| Verb filter | `--fault-verbs list,watch` | Only these verbs are affected; discovery, OpenAPI and `/version` count as `get` |
| Watch disconnects | `--watch-disconnect-after 5m --watch-disconnect-jitter 1m` | Open watches end cleanly after this time (as with kube-apiserver's `--min-request-timeout`); clients rewatch from their last resourceVersion |
| Watch drops | `--watch-drop-rate 0.2` | Share of watches cut abruptly (HTTP/2 stream reset, no final chunk) at their disconnect time, or at a random time within 60 s if no disconnect time is set. client-go treats this as an error and backs off (800 ms, doubling) before relisting |
| Seed | `--fault-seed 42` | Per-cluster PRNG; 0 derives the seed from the cluster name. A sequential request sequence gets the same faults on every run |

- Order: availability (`--available=false`: 503 for everything) → authentication → fault
  profile.
- Clusters without a profile pay one atomic load per request (0.4 ns, no allocation); delays
  run on the request goroutine, there are no per-cluster timers.
- Metrics: `kwoi_injected_faults_total{type=latency|error_<code>|timeout}`. Aborted requests
  are counted as `504` in `kwoi_api_requests_total`, but nothing is sent to the client.
- Watch faults are decided when a watch starts. Setting or changing a profile with watch
  faults closes the cluster's open watches (reason `fault_profile`), so the new profile
  applies at once.
- One-shot actions (task 15), also as admin API `POST /clusters/{name}/watch-reset|expire-history`:
  - `kwoi simulate watch-reset --clusters a,b | --prefix p` closes all open watches now
    (reason `admin_reset`).
  - `kwoi simulate expire-history ...` simulates etcd compaction: the resourceVersion
    advances and the history is dropped, so a watch from an older resourceVersion gets
    410 Gone (ERROR event) and a list `continue` token from before gets 410
    (ResourceExpired). Open watches keep running. Normal history eviction does not
    invalidate continue tokens.
- `kwoi_watch_terminated_total{reason}`: `fault_disconnect`, `fault_drop`, `fault_profile`,
  `admin_reset`, in addition to `slow_consumer`, `cluster_reset` and `cluster_unavailable`.
- Concurrent requests draw from the same PRNG in arrival order, so only sequential request
  sequences are exactly reproducible.

### Scenarios (task 16)

`kwoi simulate failure|latency` applies one of the faults above to many clusters for a limited
time and reverts it afterwards (admin API `/kwoi/v1/scenarios`, ADR 0012). `kwoi simulate churn`
changes objects continuously instead (ADR 0029).

| `--type` | Effect on each selected cluster |
|---|---|
| `api-unreachable` | `available=false`: every request gets 503, open watches end (`cluster_unavailable`) |
| `http-429`, `http-500`, `http-503` | Error profile with `--rate` (default 1) and that code |
| `timeout` | Timeout profile with `--rate` (default 1), default `timeout-after` 60 s |
| `watch-disconnect` | Drop profile with `--rate` (default 1): open watches restart at once (`fault_profile`), new watches are cut within 60 s |
| `cluster-removal` | Cluster deleted (404 for every path); `--recover` recreates it at the end with the same name, UID, token and configuration, but empty (bootstrapped again) |
| `latency` (`simulate latency`) | Latency profile `--latency ± --jitter` |
| `node-not-ready` | `--nodes N` (default 1) unreachable nodes per cluster ([workload failures](#workload-failures-task-17)) |
| `image-pull-failure` | Pulls of `--images` patterns fail, or `--rate` (default 1) of all pulls |
| `pod-failure` | `--rate` (default 1) of container starts fail: CrashLoopBackOff, or Failed for `restartPolicy: Never` (Job pods count against `backoffLimit`) |
| `churn` (`simulate churn`) | `--updates-per-second` (per cluster, ≤ 100, ≤ 50,000 per scenario) updates of `--object`: `configmap` (ConfigMap `kube-system/kwoi-churn`), `lease` (node Leases in `kube-node-lease`, holder = node, like kubelet heartbeats) or `node-status` (the nodes' Ready `lastHeartbeatTime`, second resolution). Round-robin over clusters and nodes; updates the server cannot keep up with are counted as `updatesBehind` and dropped. Changes no configuration |

- Selection: `--prefix`, `--selector` (labels) and cluster names (`--clusters a,b`) filter;
  `--clusters N` then takes N of the matching clusters, chosen by `--seed`. The same seed and
  cluster set give the same clusters, and each cluster's fault sequence is seeded from the
  scenario seed and its name. Without `--seed` a random seed is chosen and printed.
- A cluster belongs to at most one scenario at a time: a scenario that selects a cluster of
  another active scenario is rejected (409 Conflict) without changing anything. Churn is the
  exception: it changes no configuration and runs alongside other scenarios.
- Reverting restores what the cluster had before (its manual fault profile or availability).
  A removed cluster that someone recreated meanwhile is left as it is.
- At most 100 scenarios are active at once. One timer per scenario; no per-cluster work while
  a scenario runs (churn: one goroutine per scenario; 1,000 clusters × 10 updates/s reached
  ~10,000 updates/s with 0.31 cores for `configmap`, 0.39 for `lease`, 0.70 for `node-status`,
  0.1–0.3 % behind; MacBook M5 Pro, 2027-01-02). 1,000 clusters: apply 4–19 ms, revert 2–6 ms (unit test, macOS arm64).
- Scenarios are in memory: a KWOI restart ends them. The clusters come back with their
  pre-scenario configuration and without objects ([ADR 0027](adr/0027-persisted-cluster-identities.md)).

## Security

Bearer token per cluster, plus ServiceAccount tokens from TokenRequest (ADR 0024); no RBAC
(every accepted token has full access to its cluster), no admission webhooks, no audit. Test
environments only. Consequence: a simulated cluster cannot check isolation *inside* a managed
cluster (e.g. a tenant limited to its namespace); use a real cluster for that.
