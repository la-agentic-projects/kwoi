# Task 19: Flux CD integration

## Objective
Validate KWOI with a real Flux CD installation that manages simulated clusters remotely, as
second GitOps reference integration next to Argo CD (SPECIFICATION §4 lists Flux).

## Scope
- `scripts/e2e-argocd.sh flux`: install upstream Flux (pinned version, unmodified
  `flux install` manifests or Helm chart) in the kind management cluster.
- Remote clusters: one kubeconfig Secret per simulated cluster; Flux `Kustomization` and
  `HelmRelease` with `spec.kubeConfig.secretRef` target the simulated cluster (no Flux
  controllers inside simulated clusters).
- Source: the existing in-cluster git server (`examples/argocd/repo`) as `GitRepository`.
- Scenarios (`TestFlux`): initial reconciliation, health checks (`wait: true` / kstatus on
  Deployments), manifest update, drift correction (Flux re-applies on interval), pruning,
  HelmRelease install/upgrade/uninstall (Helm storage Secrets in the simulated cluster),
  dependsOn ordering, cluster unavailable (503) and recovery, cluster deletion.
- Scale stages (`TestFluxScale`, stage via `KWOI_E2E_STAGE`): N clusters × 1 Kustomization,
  record time until all Ready, Flux controller memory/CPU, KWOI cost; results JSON in
  docs/benchmarks/results/*-flux-stage<N>.json.
- Document limits (e.g. kustomize-controller concurrency `--concurrent`, sharding with
  `sharding.fluxcd.io/key`).

## Dependencies
07 (e2e environment), CRD support (ADR 0008).

## Relevant requirements
SPECIFICATION §4, §17 (GitOps compatibility, measure simulator separately), §19.

## Acceptance criteria
- `TestFlux` scenarios pass with readiness and health taken from Flux status conditions
  (`Ready`, `Healthy`), never mocked.
- Scale stages 1–3 (1, 10, 100 clusters) pass; stage 4 (1,000) executed and the limiting
  component identified with measurements.
- No client-specific hacks in KWOI; any compatibility fix goes through the api-compatibility
  workflow with a reference comparison.

## Required tests
`tests/e2e/flux_test.go`, `tests/e2e/flux_scale_test.go` (gated by `KWOI_E2E=1`).

## Validation commands
```bash
scripts/e2e-argocd.sh flux
scripts/e2e-argocd.sh test -run 'TestFlux$'
for s in 1 2 3 4; do KWOI_E2E_STAGE=$s scripts/e2e-argocd.sh test -run 'TestFluxScale$'; done
```

## Expected deliverables
Install step, tests, examples/flux/, docs/flux.md, README and gitops-e2e skill update.

## Non-goals
Flux controllers inside simulated clusters (bootstrap per cluster). Flux notification and
image automation controllers beyond a smoke test.
