# Progress

Current status. Update after every task. History lives in git; details in docs/.

## Current milestone

M4/M5 (scale benchmarks + optimization). M0–M3 complete. Task 10 (delivery) mostly done.

## Tasks

| Task | Status | Evidence |
|---|---|---|
| 00 research | done | ADRs 0001–0006; client-go path-prefix check (ADR 0002) |
| 01 vertical slice | done | `tests/integration` (kubectl + client-go, 2+ clusters) |
| 02 cluster registry + CLI | done | admin API, CLI, `TestThousandClusterIdentities`, `TestClusterChurnNoLeak` |
| 03 storage | done | `internal/storage/memory` tests + Go benchmarks |
| 04 API semantics | done (incl. server-side apply, ADR 0007) | integration + `tests/compatibility` 25/25 vs kind v1.37 |
| 05 watch engine | done | watch tests (resume, 410, sendInitialEvents, selectors, informer consistency, slow consumer) |
| 06 workload simulation | done | workload integration tests, kubectl workflow |
| 07 Argo CD integration | done: stages 1–4 pass; stage 5 not feasible on this hardware | `tests/e2e` 9/9 scenarios; stage results in docs/benchmarks/results |
| 08 scale testing | in progress | `kwoi bench`, `scripts/benchmark.sh`; initial (1,000/5,000) measured |
| 09 optimization | in progress | HTTP/2 frame chunking (heap 346→162 MiB at Argo CD stage 3) |
| 10 delivery | mostly done | Makefile, Dockerfile, CI, deploy/, examples/ (README pending review) |

## Verified functionality (automated tests)

- Shared HTTPS server, path routing `/clusters/<name>`, per-cluster bearer tokens, isolation.
- Discovery (legacy + aggregated), OpenAPI v2 (JSON/protobuf) and v3 through the path prefix.
- CRUD, LIST (selectors, pagination), WATCH, PATCH (json/merge/strategic), dry-run, status and
  scale subresources, finalizers, propagation policies, namespace finalization.
- Pod/ReplicaSet/Deployment simulation, scheduling, rolling updates, GC.
- Real Argo CD v3.6.4: registration, sync, health, self-heal, drift, scaling, rollout, pruning,
  app deletion, API failure + recovery, cluster deletion.

## Test status (2026-12-17, local macOS arm64)

- `go test ./...` pass; `go test -race ./...` pass (integration + unit).
- `make test-compatibility`: 25/25 match against kind v1.37.0.
- `scripts/e2e-argocd.sh test -run TestArgoCDScenarios`: 9/9 pass.
- Argo CD scale: stages 1 (1/1), 2 (10/50), 3 (100/500), 4 (1,000/5,000, with scale-tuning.yaml) all Synced+Healthy.

## Benchmark results (measured; details docs/benchmarks/)

- Simulator-only initial target 1,000 clusters / 5,000 workloads (15,000 pods): all Ready in
  2.0 s; RSS 575 MiB; 1,000 empty clusters RSS 91 MiB; idle CPU 0.00%.
- Argo CD stage 3 (100 clusters / 500 apps): all Synced+Healthy in 164 s; KWOI 282 MiB working
  set (after chunking fix); Argo CD application controller 1.56 GiB.
- Argo CD stage 4 (1,000 clusters / 5,000 real Applications): all Synced+Healthy after 1,478 s
  (bounded by Argo CD throughput); KWOI 840 MiB working set, 0.03 cores, 6,000 watches; Argo CD
  application controller 7.6 GiB. Stage 5 (15,000/75,000) not attempted: Argo CD controller
  memory extrapolates far beyond the 15.7 GiB Docker VM (blocker: infrastructure, not KWOI).

## Known defects / limitations

See docs/compatibility.md. Notably: managedFields only for SSA-managed objects, pagination not snapshot-consistent,
no Events emitted, no node heartbeats, StatefulSet/DaemonSet/Job have no controllers.

## Environmental constraints

- Docker Desktop VM: 18 CPUs / 15.7 GiB shared by kind clusters (`kwoi-mgmt` for Argo CD,
  `kwoi-ref` for compatibility tests).
- Argo CD at ≥1,000 clusters needs `examples/argocd/scale-tuning.yaml` (resource.inclusions).

## Next eligible tasks

2. Simulator-only scale scenarios: large (5,000/25,000), extended, primary (15,000/75,000),
   empty-15000, dense-1000, wide-5000; profile; optimize watch-history memory.
3. README review; docs/benchmarks/README.md summary tables.

## Reproduction

```bash
make build test test-race
make test-compatibility                       # kind reference cluster
scripts/benchmark.sh initial                  # simulator-only benchmark
scripts/e2e-argocd.sh setup                   # kind + KWOI + Argo CD + git server
scripts/e2e-argocd.sh test -run TestArgoCDScenarios
KWOI_E2E_STAGE=3 scripts/e2e-argocd.sh test -run TestArgoCDScale
scripts/e2e-argocd.sh tune && KWOI_E2E_STAGE=4 scripts/e2e-argocd.sh test -run TestArgoCDScale
```
