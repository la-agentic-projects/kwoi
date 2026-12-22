# Task 13: Sveltos pull mode evaluation

## Objective
Determine whether Sveltos pull mode (managed cluster initiates the connection, sveltos-applier
pulls configuration) works with simulated clusters, and document the result.

## Scope
- Register up to 2 simulated clusters in pull mode (free tier) following the Sveltos docs.
- In pull mode the applier runs inside the managed cluster. Simulated clusters run no
  containers, so evaluate a hybrid setup: the real applier runs as a pod in the kind
  management cluster with the simulated cluster as its target cluster, if the applier
  supports an explicit target kubeconfig. If not, record the limitation.
- If feasible: ConfigMap add-on delivered through pull mode, verified in the simulated cluster.

## Dependencies
11.

## Relevant requirements
SPECIFICATION §17, §24 (hybrid profiles), §26 M6.

## Acceptance criteria
Documented outcome in docs/sveltos.md with reproduction steps; automated test if feasible.

## Required tests
`tests/e2e/sveltos_pullmode_test.go` if the setup is feasible.

## Validation commands
`scripts/e2e-argocd.sh test -run TestSveltosPullMode`

## Expected deliverables
docs/sveltos.md pull mode section; test or recorded limitation.

## Non-goals
More than 2 pull-mode clusters (licensed). Running containers inside KWOI.
