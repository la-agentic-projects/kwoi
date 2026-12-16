# ADR 0005: Discovery and OpenAPI served from captured reference data

Status: Accepted (2026-12-17)

## Decision
Discovery metadata (verbs, shortNames, categories, subresources, storageVersionHash) and
OpenAPI v2/v3 documents are captured from a real kind cluster of the emulated Kubernetes
version (`scripts/capture-reference.sh`), filtered to the supported resource set, compressed and
embedded. Documents are shared read-only across all clusters (one copy in memory).

## Rationale
kubectl (field validation detection, client-side apply), Argo CD/gitops-engine (GVK parser,
server-side diff) need realistic OpenAPI. Generating it requires `k8s.io/kubernetes` generated
definitions, which are not consumable as a library. Captured data is exact for the version.

## Consequences
Changing the emulated version requires re-running the capture script; the reported
`gitVersion` per cluster is configurable independently (documented limitation: schemas stay
those of the captured version).
