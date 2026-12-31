# ADR 0008: CustomResourceDefinitions via per-cluster immutable resource views

Status: Accepted (2026-12-17)

## Context
Real GitOps payloads (and Sveltos, Flux) ship CRDs and custom resources. Each simulated
cluster must have its own set of CRDs without per-cluster API server machinery, and idle
clusters without CRDs must not pay for the feature.

## Decision
- CRDs (`apiextensions.k8s.io/v1`) are stored like any object, handled as unstructured
  (the type is not in client-go's scheme; no dependency on apiextensions-apiserver).
- Each cluster references an immutable `resources.View` = shared base catalog + its custom
  resources. Clusters without CRDs share one base view. A per-cluster CRD controller in the
  shared engine rebuilds the view when CRDs change, then sets `NamesAccepted`/`Established`
  and `storedVersions` (asynchronous, as in kube-apiserver).
- Custom resources get per-cluster storage IDs that stay stable across view rebuilds; all
  served versions of a CRD share one storage table (conversion strategy None: only
  `apiVersion` differs).
- Deleting a CRD adds the `customresourcecleanup.apiextensions.k8s.io` finalizer (as
  apiextensions-apiserver does); the controller deletes all instances, then the finalizer.
- Discovery documents for clusters with CRDs are built lazily and shared between clusters
  with identical custom API surfaces (fingerprint).
- Server-side apply on custom resources uses a deduced (schema-less) type converter.

## Rejected
- Importing apiextensions-apiserver: large dependency for types and validation we only
  partially need.
- Per-cluster copies of the full catalog: memory per cluster even without CRDs.

## Consequences / limitations
No OpenAPI publication, schema validation, pruning or defaulting for custom resources (OpenAPI
publication added later; schema validation, pruning and defaulting: ADR 0026); no
conversion webhooks; no `scale` subresource for custom resources; SSA treats custom-resource
lists as atomic.

## Amendment (2026-12-30): protobuf request bodies for CRDs
Typed clients send CRDs as protobuf (the OCM klusterlet operator installs its CRDs this way),
which kube-apiserver accepts; KWOI's protobuf decoder only knew client-go's scheme and answered
400. The decoder now also registers `apiextensions.k8s.io/v1` from
`k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1`. Only the types package is linked
(validation and server code are not): `go mod tidy` adds one requirement, the `kwoi` binary grows
by 0.8 MB (62.3 → 63.2 MB, +1.3 %). Storage and handling stay unstructured as decided above.

