# Task 12: Sveltos rollout strategies under cluster failures

## Objective
Validate Sveltos' fleet rollout features against many simulated clusters, including clusters
that fail mid-rollout, which is hard to reproduce with real clusters.

## Scope
- Rolling update: ClusterProfile `maxUpdate` limits concurrent updates; an unavailable cluster
  (`kwoi update cluster --available=false`, API answers 503) must not let the rollout exceed
  the limit, and the rollout completes after recovery.
- Progressive rollout: one `ClusterPromotion` (free tier allows up to 2 instances) with
  staged clusterSelectors and auto triggers; observe per-stage status (v1.19:
  `status.stages[].clusterCounts`), `maxFailedClusters` tolerance with unavailable clusters,
  and that a stage exceeding the tolerance stops promotion.
- Paused clusters (`SveltosCluster spec.paused`) and `waitForPausedClusters`.

## Dependencies
11.

## Relevant requirements
SPECIFICATION §17, §25 (failure scenarios), §26 M6.

## Acceptance criteria
`TestSveltosRollouts` passes; every assertion is based on Sveltos status objects and the
simulated clusters' API state.

## Required tests
`tests/e2e/sveltos_rollout_test.go` (gated by `KWOI_E2E=1`).

## Validation commands
`scripts/e2e-argocd.sh test -run TestSveltosRollouts`

## Expected deliverables
Rollout test, examples under examples/sveltos/, docs/sveltos.md section.

## Non-goals
More than 2 ClusterPromotion instances (licensed). New KWOI failure modes beyond availability
(see future failure/latency scenarios task).
