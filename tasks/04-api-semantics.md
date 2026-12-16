# Task 04: API semantics

## Objective
Implement Kubernetes request semantics required by kubectl, client-go and Argo CD.

## Scope
- PUT/PATCH (JSON, merge, strategic merge, apply/SSA evaluation), dry-run, status and scale
  subresources, generation, finalizers + deletionTimestamp, propagationPolicy,
  deletecollection, fieldValidation, Table and PartialObjectMetadata output, OpenAPI v2/v3.
- Compatibility matrix in docs/compatibility.md.

## Dependencies
01 (03 for selectors/pagination).

## Relevant requirements
§9, §10.

## Acceptance criteria
- `kubectl apply`, `kubectl edit`-style PUT, `kubectl patch --type json|merge|strategic`,
  `kubectl scale`, `kubectl delete`, `kubectl apply --server-side` work (integration tests).
- Error codes match a real cluster for AlreadyExists, NotFound, Conflict, Invalid (compat test
  against kind when available).

## Required tests
Integration tests via kubectl/client-go; tests/compatibility vs kind.

## Validation commands
`go test ./tests/integration/... ; make test-compatibility`

## Expected deliverables
internal/apiserver handlers, docs/compatibility.md.

## Non-goals
Admission webhooks, full validation parity, RBAC.
