# Task 01: Vertical slice

## Objective
One shared HTTPS API server serving two isolated, stateful simulated clusters usable from
kubectl and client-go.

## Scope
- PKI (self-signed CA + server cert), bearer-token auth per cluster.
- Path routing `/clusters/{name}/...`.
- Discovery (/api, /api/v1, /apis, /apis/{g}/{v}, aggregated discovery), /version, health.
- Resource catalog for the minimum resource set (§10).
- In-memory store with CRUD + LIST; JSON responses; Kubernetes Status errors.
- Kubeconfig generation.
- `kwoi serve` command.

## Dependencies
00.

## Relevant requirements
§8 routing, §9, §10 minimum set, §11, §15, §26 M1.

## Acceptance criteria
- `kubectl get ns`, `create/get/delete configmap` work against two clusters independently.
- client-go typed clientset CRUD works.
- Token of cluster A is rejected (401) on cluster B.

## Required tests
`tests/integration` with real HTTPS server, kubectl binary (skipped with explicit message if
absent) and client-go.

## Validation commands
`go test ./... && go test -race ./internal/... ./tests/integration/...`

## Expected deliverables
cmd/kwoi, internal/{pki,cluster,resources,storage,apiserver}, integration tests.

## Non-goals
Watch resume, patch types, simulation controllers, benchmarks.
