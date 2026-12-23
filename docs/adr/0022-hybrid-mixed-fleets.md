# ADR 0022: Hybrid profile "mixed simulated and real clusters" (evaluated: go, works today)

Status: Accepted (2026-12-23, task 24)

## Context
SPECIFICATION §24 lists mixed simulated and real cluster environments: one management plane
(Argo CD, Sveltos, Flux) managing real clusters and KWOI-simulated clusters side by side.
KWOI clusters are ordinary API endpoints with kubeconfigs, so no KWOI change should be needed.

## Experiment (2026-12-23)
On the e2e management cluster (`scripts/e2e-argocd.sh setup`: kind v1.37, Argo CD, in-cluster
KWOI, git server): one simulated cluster registered with `kwoi argocd clusters`, then two
Argo CD Applications from the same git path (`apps/app-0`) with automated sync, one to the real
kind cluster (`https://kubernetes.default.svc`), one to the simulated cluster. Both were
`Synced`/`Healthy` 12 s after creation; both Deployments `web` 3/3 with three Running pods,
and both ReplicaSets carry the same pod-template-hash (`5d997c65f4`). Cleaned up afterwards.
Earlier evidence: Sveltos agents and drift detection run in the real management cluster
against simulated clusters (docs/sveltos.md), Argo CD e2e scenarios (`tests/e2e`).

## Decision
Go; supported as is. Real clusters bring real API servers, schedulers, controllers and
container runtimes where a test needs them; simulated clusters bring the count. This is the
recommended way to get "real component" behavior for a few clusters (ADR 0018, 0020).

## Consequences
No implementation task. Regression test since 2026-12-23: subtest `mixed-fleet` of
`TestArgoCDScenarios` (same git path to the kind cluster and to a simulated cluster; both
Synced/Healthy at the same revision, Deployments available with equal replicas, equal
pod-template-hash; cleans up both).
