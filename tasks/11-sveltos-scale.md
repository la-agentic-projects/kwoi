# Task 11: Sveltos Addon Controller scale stages

## Objective
Measure how the real Sveltos Addon Controller behaves when it manages 10 to 1,000+ simulated
clusters, including horizontal scaling through sharding. These are scenarios that are hard to
test without thousands of real clusters.

## Scope
- Upgrade the e2e Sveltos installation to chart 1.19.x (Sveltos v1.19), telemetry disabled.
- Install profiles in `scripts/e2e-argocd.sh sveltos`, selected by `SVELTOS_PROFILE`:
  - `centralized` (default): `agent.managementCluster=true`, all features.
  - `addon-only`: `agent.managementCluster=true`, `agent.enabled=false` (no sveltos-agent per
    cluster; Classifier/HealthCheck/EventTrigger disabled by Sveltos itself).
- `TestSveltosScale` (stage via `KWOI_E2E_STAGE`): N simulated clusters registered as
  SveltosClusters, one ClusterProfile with a ConfigMap add-on; wait until Sveltos reports every
  ClusterSummary `Provisioned`; then an update rolled out with `maxUpdate` and the observed
  concurrency recorded.
- Sharding (`SVELTOS_SHARDS=N`): clusters annotated `sharding.projectsveltos.io/key`, the
  shard-controller starts one controller set per shard; record per-shard distribution and timing.
- Results as JSON in `docs/benchmarks/results/*-sveltos-stage<N>.json`, summary in docs/sveltos.md.

## Dependencies
07 (e2e environment), M6 Sveltos evaluation.

## Relevant requirements
SPECIFICATION §17 (GitOps compatibility), §19 (scale), §26 M6.

## Acceptance criteria
- Stages 1–3 (1, 10, 100 clusters) pass in `addon-only`; stage 4 (1,000) executed and its
  result recorded (pass, or the limiting component identified with measurements).
- Sharded run with at least 2 shards passes at stage 3.
- Every number is read from Sveltos status objects, kubelet stats or KWOI metrics.

## Required tests
`tests/e2e/sveltos_scale_test.go` (gated by `KWOI_E2E=1`).

## Validation commands
```bash
SVELTOS_PROFILE=addon-only scripts/e2e-argocd.sh sveltos
for s in 1 2 3 4; do KWOI_E2E_STAGE=$s scripts/e2e-argocd.sh test -run TestSveltosScale; done
SVELTOS_SHARDS=2 KWOI_E2E_STAGE=3 scripts/e2e-argocd.sh test -run TestSveltosScale
```

## Expected deliverables
Script profiles, scale test, result JSON, docs/sveltos.md scale section.

## Non-goals
Agent grouping (`--agent-clusters-per-instance`): requires a Sveltos Enterprise license.
Changing KWOI to suit Sveltos.
