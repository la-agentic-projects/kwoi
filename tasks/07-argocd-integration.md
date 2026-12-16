# Task 07: Argo CD integration

## Objective
A real Argo CD on a kind management cluster syncs Applications to simulated clusters and
evaluates health itself.

## Scope
- Deploy simulator into kind (Dockerfile + manifests) and/or reach it from kind.
- In-cluster git server with example manifests.
- Cluster registration Secrets generation (`kwoi argocd clusters`), Application generation.
- Scenarios: registration, sync, health, scaling, manifest update, drift + self-heal, prune,
  app deletion, cluster deletion, reconnection.
- Stages 1–3 (1/1, 10/50, 100/500).

## Dependencies
06.

## Relevant requirements
§17, §26 M3.

## Acceptance criteria
Stage 1 app Synced+Healthy measured from Argo CD's own status; scenario script exits 0.

## Required tests
tests/e2e/argocd (script + Go test gated by env KWOI_E2E=1).

## Validation commands
`make test-e2e`

## Expected deliverables
examples/argocd, scripts/e2e-argocd.sh, docs/benchmarks/argocd-*.md.

## Non-goals
Modifying Argo CD; Sveltos.
