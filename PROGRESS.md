# Progress

Current status. Update after every task. History lives in git; details in docs/.

## Current milestone

M0–M5 complete (quality gates 1–9 have evidence). M6 in progress. Done in M6: CRD support, Sveltos evaluation, Sveltos scale stages (task 11), rollouts under failures (task 12), pull mode (task 13, hybrid), the policyRefs reference check (task 18), Flux CD integration (task 19), API fault injection (task 14), watch disruption (task 15), the scenario CLI (task 16), node and workload failures (task 17), Job simulation (task 25), DaemonSet simulation (task 26), StatefulSet simulation (task 27), declarative lifecycle rules (task 20), hostname routing (task 21), compressed object storage (task 22), the etcd storage profile (task 23), the hybrid profiles evaluation (task 24), the Argo CD infrastructure-stack comparison with KWOK, TokenRequest, `kwoi stop` and the read-only web UI (ADR 0025). Remaining M6 work is optional or backlog.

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
| 08 scale testing | done | full §19 matrix incl. 15,000/75,000 measured; Argo CD stages 1–4 |
| 09 optimization | done (first round) | docs/benchmarks/profiling.md: HTTP/2 chunking, history, OpenAPI pruning |
| M6 CRDs | done | ADR 0008; `TestCustomResources`, compat CRD scenarios, e2e `custom-resources` |
| M6 Sveltos evaluation | done | docs/sveltos.md; `tests/e2e/sveltos_test.go` 6/6 (centralized agent mode); 50-cluster probe |
| 11 Sveltos scale stages | done | docs/sveltos.md scale section; `TestSveltosScale` stages 1–4 (up to 1,000 clusters) + 2 shards at stage 3 pass (addon-only, configmap update) |
| 12 Sveltos rollouts | done | docs/sveltos.md rollouts section; `TestSveltosRollouts` 3/3 (maxUpdate + unavailable clusters, ClusterPromotion tolerance/paused/never-ready, pipeline stop) |
| 13 Sveltos pull mode | done (hybrid) | docs/sveltos.md pull mode section; `TestSveltosPullMode` pass: real sveltos-applier in the management cluster with `--kubeconfig` to the simulated cluster |
| 18 Sveltos policyRefs vs. real cluster | done | `TestSveltosPolicySwitchReference`: identical conflict on kind `kwoi-ref` and simulated cluster (Sveltos behavior) |
| 19 Flux CD integration | done | docs/flux.md; `TestFlux` 8/8; `TestFluxScale` stages 1–4 pass (1,000 clusters Ready in 21.9 min, bounded by kustomize-controller CPU limit) |
| 14 API fault injection | done | docs/compatibility.md "Fault injection"; `internal/cluster/faults_test.go`, `tests/integration/faults_test.go` (latency, 429/500/503 + Retry-After, timeouts, verb filter, seed determinism, isolation) |
| 15 watch disruption | done | docs/compatibility.md "Fault injection"; `tests/integration/watch_disruption_test.go`: client-go informers stay consistent with LIST after clean disconnects, abrupt drops, watch resets and expired history; 10,000 forced disconnects without goroutine/heap growth (12.6 → 13.0 MiB) |
| 16 scenario CLI | done | ADR 0012; docs/compatibility.md "Scenarios", docs/cli.md "Failure scenarios", `examples/scenarios.sh` (executed); `internal/scenario` tests (selection, seed determinism, overlap 409, expiry, revert of manual profiles, removal + recovery with same UID/token, bound of 100); 1,000 clusters apply 4–19 ms / revert 2–6 ms; `TestScenarioOnHundredClusters` (HTTPS admin API, client-go); e2e `http-503-scenario-and-recovery`: Argo CD sync of the new revision fails with the injected 503 and applies it after the scenario. Not done (optional): `spec.scenarios` in the Simulation file |
| 17 node/workload failures | done | ADR 0013; docs/compatibility.md "Workload failures"; reference run on kind (kubelet stopped: conditions, taints, pod readiness, full disruption); `internal/simulation/nodes_test.go`, `TestNodeNotReady` (eviction after tolerationSeconds, Terminating until recovery, replacement, full disruption), `TestImagePullAndProgressDeadline`; compatibility 37/37 incl. default tolerations and image pull failure + ProgressDeadlineExceeded; e2e `workload-failures`: Argo CD Degraded (progress deadline) and Progressing (all nodes NotReady), Healthy after recovery. Not simulated: CreateContainerConfigError, pressure evictions |
| 25 Job simulation | done | docs/compatibility.md "Jobs"; reference run on kind (Job defaults, pods, success/backoff/deadline conditions); `internal/simulation/job_test.go`, `TestJobs` (completion, Indexed, backoff limit with 10 s back-off, activeDeadlineSeconds, suspend/resume, TTL, deletion releases finalizers); compatibility 41/41 incl. Job defaults, completion, Indexed completion, backoff limit; e2e `jobs`: PreSync hook + Job Healthy, failing hook (`pod-failure` scenario) fails the sync, DeadlineExceeded → Degraded. New: `--job-pod-duration`, `podFailureRate` workload fault, `pod-failure` scenario |
| 26 DaemonSet simulation | done | ADR 0014; docs/compatibility.md "DaemonSets"; reference run on kind (pods, tolerations, affinity, revisions, rollout); `internal/simulation/daemonset_test.go` (hash identical to kube-controller-manager, eligibility, tolerations, affinity), `TestDaemonSets` (rollout, surge, nodeSelector, NoSchedule/NoExecute taints, unreachable node, node count change with pod GC); compatibility 43/43 incl. DaemonSet rollout (identical revision hashes and data) and Deployment pod-template-hash (now identical); e2e `daemonsets` Healthy after rollout and update; stack rerun at 10 clusters: node-exporter Healthy, kps Progressing only because of the Alertmanager CR. Also: scheduler evaluates required node affinity, pod GC for pods of deleted nodes |
| 27 StatefulSet simulation | done | ADR 0014; docs/compatibility.md "StatefulSets"; reference run on kind (OrderedReady order, claims, revisions, rolling update order, scale-down); `internal/simulation/statefulset_test.go` (revision hash identical to kube-controller-manager `db-5595d6fd5`, ordinal parsing), `TestStatefulSets` (OrderedReady creation order checked by watch, labels/hostname/claims, scale-down from the highest ordinal with retained claims, rolling update in reverse order, partition, Parallel with whenScaled/whenDeleted Delete); compatibility 44/44 incl. StatefulSet create, update and scale (identical status, pods, claims, revisions); e2e `statefulsets` Healthy after rollout and update (15/15). Also: simulated binding of PersistentVolumeClaims (PV objects since 2026-12-31) |
| 20 lifecycle rules | done | ADR 0015; docs/compatibility.md "Lifecycle rules"; KWOK Stage subset without dependency (`internal/lifecycle`, unit tests incl. KWOK Stage document, matching, jitter determinism, merge, finalizers); `TestLifecycleRules`: `examples/lifecycle-rules.yaml` reproduces the built-in pod lifecycle (Deployment, Job, scale-down: identical pod status), pod rules really replace the simulated kubelet, a custom resource Ready after 600 ms via admin API incl. re-evaluation of existing objects, invalid rules rejected; Argo CD `TestArgoCDStack` with `examples/lifecycle-rules-prometheus-operator.yaml`: kube-prometheus-stack 3/3 Healthy; primary benchmark (15,000/75,000) without/with idle rules/with pod rules: no regression for idle rules, pod rules +55 % rollout time (docs/benchmarks/profiling.md §5) |
| 22 compressed storage | done | ADR 0016; docs/benchmarks/profiling.md §6: heap profile (stored JSON 81 % of the heap), options measured (flate/zstd with/without dictionary, protobuf, dedup), zstd with a built-in 28 KB dictionary as default (`--compress-objects`); primary 15,000/75,000 same binary off → on: RSS at readiness 8,188 → 4,037 MiB (−51 %), GET p99 +7 %, LIST pods p99 +9 %, watch-delivery p99 +5 %, rollout 22.1 → 27.0 s; `internal/storage/compress_test.go`, store tests in both modes, `TestStorageDictionary`; compat 44/44 vs kind |
| 23 etcd storage profile | done | ADR 0017; docs/storage-etcd.md: build tag `etcd` (`make build-etcd`), write-through of every change of every cluster to one shared etcd with kube-apiserver's transactions, key layout and protobuf encoding, reads/watches from memory, compaction like kube-apiserver; whole integration suite (44) and compat 44/44 vs kind on the profile, `TestEtcdProfile` (etcd content = stored objects at recorded revisions), `TestPersister`, backend tests; CI job `etcd` (etcd 3.7.0); benchmarks on etcd 3.7.0: 1,000/5,000 ready in 24.6 s, 15,000/75,000 ready in 375 s (2.0 million etcd writes, create p99 ≤ 10 ms, DB 2.4 GB without / 1.5 GB with 1-minute compaction), GET/LIST p99 unchanged; quota exhaustion → 500, object not stored |
| 24 hybrid profiles evaluation | done | ADRs 0018–0023 with experiments on 2026-12-23: real kube-apiserver no-go (177–205 MiB RSS and ~1 % idle CPU per instance), real kube-scheduler go as opt-in via `schedulerName` (works after adding 9 stored types; task 28), real kube-controller-manager no-go (duplicate controllers, nodes NotReady after ~30 s without leases), KWOK v0.8 go per annotated node (task 29), mixed real/simulated fleet works today (Argo CD synced the same app to kind and to a simulated cluster), kine go after a delete fallback (task 30) |
| 28 external scheduler | done | ADR 0019; docs/hybrid.md; simulated scheduler binds only pods for `default-scheduler`, others stay Pending; 9 stored types for kube-scheduler (replicationcontrollers incl. `/scale`, CSI and DRA types, field selectors as kube-apiserver); `TestExternalScheduler` (informer sync, external binding via pods/binding, CRUD/generation, selectors, RC scale); compat 48/48 vs kind (4 new scenarios); real kube-scheduler v1.37 container: informers sync without errors, binds `real-scheduler` pods; 1,000/5,000 benchmark vs HEAD: latencies and rollout unchanged, RSS of empty clusters +1.2 MiB |
| 29 KWOK-managed nodes | done | ADR 0021; docs/hybrid.md; nodes created with `kwok.x-k8s.io/node` get no KWOI status, rules or kubelet simulation for their pods (copy-on-write node set per cluster, one atomic load per pod step otherwise); `TestKWOKManagedNodes` (test plays KWOK), `TestExternalNodes` (-race); real KWOK v0.8.0 container: Lease renewed, pods on the KWOK node Running with KWOK's IPs, pods on simulated nodes unchanged |
| 30 kine-compatible deletes | done | ADR 0023; docs/storage-etcd.md "SQL databases through kine"; range deletes fall back to list + one precondition transaction per key once the endpoint rejects them; `TestRangeDeleteUnsupported`, `TestDeleteKeyByKey` (3 list pages, neighbors kept; etcd and kine); backend tests and integration suite on kine v0.14.14 (SQLite) 46/46 and on etcd 3.7.0 46/46; CI job `etcd` also runs on kine |
| follow-up: memory vs. heap | done | docs/benchmarks/profiling.md §7: at 15,000/75,000 live heap 1.9 GiB, process 4.3 GiB peak footprint = GOGC headroom; `--memory-limit=3Gi` (1.6× live) −30 % peak for +16 % CPU, 2500Mi (1.3×) −43 % for +55 % CPU; no default limit; `deploy/kwoi.yaml` sets `GOMEMLIMIT` from the container memory limit (verified: downward API yields bytes, Go accepts, `kwoi serve` logs the limit); bench samples now include heap idle/released, next GC, sys |
| follow-up: mixed-fleet regression test | done | ADR 0022; e2e subtest `mixed-fleet` (Argo CD syncs `apps/app-0` to the kind cluster and to a simulated cluster: same revision, available Deployments with equal replicas, equal pod-template-hash); `registerCluster` now removes Applications left by partial runs (stale Synced+Healthy status made `registration-and-initial-sync` pass before the re-created cluster had its Deployment); `TestArgoCDScenarios` 17/17 on an image rebuilt from this commit (`.e2e/scenarios-followups.log`) |
| follow-up: Sveltos multi-tenancy lab | done | docs/sveltos-multitenancy.md, `scripts/sveltos-multitenancy.sh` (kind management cluster with audit log, KWOI, 2 tenants × 10 simulated clusters, 2 real kind clusters): with shard-a (shard-controller) and drift detection: 34 PASS, 0 FAIL. Tenant isolation holds in the management cluster and in real managed clusters, also through shard controllers (they read policyRefs as the tenant); drift-detection groups split by namespace and shard, sveltos-agent groups by namespace only; Sveltos components are not tenant-isolated (shard copies share the default ServiceAccounts, cluster-wide Secret watch; agents read only their members' kubeconfigs). |
| follow-up: TokenRequest (`serviceaccounts/token`) | done | ADR 0024: stateless HMAC-signed JWTs bound to cluster, ServiceAccount UID and bound object; `internal/cluster/satoken_test.go`, `TestTokenRequest` (client-go, kubectl create token, other cluster 401, deleted SA/bound Secret 401); compatibility 57/57 vs kind v1.37 (9 TokenRequest scenarios; deviation: no 10 s authentication cache); Sveltos lab: RoleRequests on 20 simulated clusters provisioned (with `--routing host`) |
| follow-up: maximum scale on one machine | done | docs/benchmarks/max-scale.md, `scripts/benchmark-max.sh` (v0.4.0, 64 GiB MacBook with desktop apps running): largest passing 350,000 empty clusters (heap 7.3 GiB, RSS 12.4 GiB) and 125,000 clusters / 625,000 workloads (heap 13.4 GiB, RSS 19.6 GiB), GET p99 ≤ 6.3 ms; 500,000 empty and 150,000 loaded stopped by the system swap guard (machine memory, not a KWOI limit) |
| follow-up: KWOK vs. KWOI baseline without GitOps (series 2026-12-30) | done | docs/benchmarks/kwok-vs-kwoi-baseline.md, `scripts/sim-baseline.sh`, `TestBaseline` (`tests/baseline`), chart `scripts/baseline-chart.py`; both simulators as containers in the same 47 GiB VM, guard 4 GiB free: KWOK 125 clusters empty and with podinfo (~290 MiB each), KWOI 1,500,000 empty (25 KiB each) and 500,000 with podinfo (79 KiB each); all four series stopped by the VM guard |
| follow-up: platform tool integrations (2026-12-30) | done | docs/integrations.md (tool matrix, README "When to use" by purpose); `scripts/e2e.sh kratix` / `crossplane`; `TestKratix` 4/4 (Destinations via S3 state store + Flux, Promise dependencies, pipeline Job, scheduling, deletion), `TestCrossplane` 5/5 (provider-kubernetes Object create/drift/delete, provider-helm podinfo install/uninstall); scale: Kratix 1,000 Destinations 485 s (Flux kustomize-controller at its 1-core limit, Kratix 65 MiB), Crossplane 1,000 Objects Ready in 61 s (provider-kubernetes 645 MiB); MultiKueue, OCM, Karmada not tested |
| follow-up: more integrations (2026-12-30) | done | docs/integrations.md: Skyhook Radar (`scripts/radar-e2e.sh`, `TestRadar` 7/7: KWOI faults in dashboard/issues/MCP, context isolation; sweep of 1,000 contexts finds 20/20 faulty clusters, 148 MiB), Karmada Push mode (`scripts/e2e.sh karmada`, `TestKarmada` 6/6; 1,000 members Ready 202 s, Deployment everywhere 204 s), OCM hosted mode (`scripts/e2e.sh ocm`, `TestOCMHosted` 5/5, hybrid with one agent per cluster, 27 MiB each at 50), Headlamp backend (`TestHeadlamp` 4/4 with 1,000 contexts); fixed protobuf request bodies for CRDs (found by OCM); MultiKueue, Karmada Pull, OCM default mode, Fleet: not a fit |
| follow-up: Freelens (2026-12-30) | done | `scripts/freelens-e2e.sh`: Freelens v2.2.0 (source build) runs its own Playwright `cluster-pages` tests against KWOI, 4/4 in 22 s, 4/4 with 1,000 contexts in 23 s; found and fixed missing admission policy types and CertificateSigningRequests (`5d6ef70`) |
| follow-up: kubara (2026-12-30) | done | `scripts/kubara-e2e.sh` + `tests/kubara`: kubara v0.19.0 local hub (kind, real Argo CD) with simulated spokes, 7/7 subtests with 3 and with 25 spokes; KWOI 535 MiB at 25 spokes, the hub needs 16Gi for its Argo CD controller. Argo CD only rewrites changed resource trees, so the health check lists apps without a cached tree as unchecked |
| follow-up: CRD schema validation and PersistentVolumes (2026-12-31) | done | ADR 0026; docs/compatibility.md: custom resources pruned, defaulted and validated with apiextensions-apiserver's schema packages (fieldValidation Warn/Strict/Ignore, status schema, ratcheting, SSA undeclared fields → 500), CRDs need a structural schema with valid defaults; compiled schemas shared by schema hash; PersistentVolume per bound claim with reclaim (Delete/Retain) and pv-protection, `--persistent-volumes`; compatibility 96/96 vs kind v1.37 (26 new scenarios); `internal/registry/crschema_test.go`, `TestCustomResourceSchema` (2 clusters), `TestCRDSchemaRequired`, `TestPersistentVolumeProvisioningAndReclaim`; e2e `TestArgoCDScenarios` 17/17 (incl. statefulsets with PVs), `TestSveltos` 6/6; 116 µs per custom resource write (60-field schema), binary +10.3 MB, idle RSS unchanged. Not done: CEL rules, defaults on read, typed SSA converter |
| follow-up: Kubernetes 1.38 (2026-12-31) | done | emulated version v1.38.0: k8s.io modules v0.38.0 (api, apimachinery, client-go, apiextensions-apiserver, apiserver, component-base), Go 1.27; reference data recaptured from kind v1.38.0 (node image built with `kind build node-image --type release`, none published yet; discovery unchanged, OpenAPI schemas extended); DaemonSet/StatefulSet revision hash fixtures re-observed (5cd6b5c875, 788fd66cb7); etcd profile on etcd 3.7.3-0; compatibility 96/96 vs kind v1.38.0; `go test -race ./...` pass; e2e `TestArgoCDScenarios` 17/17 (Argo CD v3.6.4, management cluster kind v1.37). Replaces Dependabot PR #5 |
| follow-up: `kwoi stop` | done | docs/cli.md: shows the server of the data dir and asks, `--force` without question (SIGKILL after `--timeout`); PID verified through the admin API (`/stats` now reports `pid`, `startedAt`), `admin.json` carries the PID and is removed on clean shutdown; `TestStop` (real `kwoi serve` processes: no server, refusal without terminal, answer n/y, --force, stale admin.json). Not tested: SIGKILL escalation (needs a process that ignores SIGTERM) |
| follow-up: Sveltos agent-grouping study (2026-12-24) | done | docs/benchmarks/sveltos-agent-grouping.md, `scripts/sveltos-max.sh stage`, `TestSveltosMax` (podinfo 7.1.0 via Helm, ContinuousWithDriftDetection, 2 shards, checks podinfo in every simulated cluster and drift revert in 12 clusters); one kind node in a 47 GiB VM: 1:1 750 clusters, agent grouping 100 per instance 2,000, grouping 500 per instance 1,000, grouping without `sveltos-agent` 10,000 (12,500 stopped by the memory guard); limit is Sveltos agents and the management kube-apiserver (10 GiB at 12,500), KWOI 3.1 GiB / 0.10 cores at 10,000; drift right after Provisioned can become drift-detection's baseline (Sveltos) |
| follow-up: maximal Argo CD and Flux tests | done | docs/benchmarks/argocd-max.md, flux-max.md, comparison of all three tools in gitops-max.md; `scripts/gitops-max.sh`, `TestArgoCDMax`/`TestFluxMax` (`tests/e2e/gitops_max_test.go`; same method as the Sveltos test: podinfo 7.1.0 via Helm, podinfo checked in every simulated cluster, drift revert in 12 clusters, memory guard 40,000 MiB); one kind node in a 47 GiB VM: Argo CD 3.6.4 defaults 3,000 clusters (controller 27.3 GiB), 3 shards 3,000 (faster, same memory), 3 shards + scale tuning 4,000 (5,000 stopped by the guard), drift ~1 s; Flux 2.10.2 1 helm-controller and 3 shards both 15,000 (target, not at a limit; Flux 1.4/1.9 GiB, node 8.9/9.7 GiB), drift reverted at the next interval (5m: p50 147–263 s); KWOI 3.4 GiB / 0.21 cores at 15,000 |
| follow-up: maximal Sveltos test, series 2026-12-30 | done | docs/benchmarks/sveltos-max.md; `scripts/gitops-max.sh sveltos`, `TestSveltosGitOpsMax` (same test and criteria as Argo CD/Flux), variants via `GM_VARIANT`, `SVM_AGENT_MODE=local`, `SVM_PULL=1` (`scripts/sveltos-pull-register.sh`), `GM_DRIFT=0`; centralized grouping 100 without `sveltos-agent` 10,000 (3 shards 7,500), with `sveltos-agent` 1,000, 1:1 500; local mode 2,000 without drift check (3,000: classifier-manager OOMKilled at 512Mi); pull mode deploys but cannot revert drift in KWOI (drift-detection runs inside the managed cluster), without drift check 750 (stopped at 1,000 by the guard, one applier process per cluster); KWOI ≤ 3.5 GiB |
| follow-up: Argo CD cost per cluster under load, 2027-01-01 | done | docs/benchmarks/argocd-load.md; `GM_LOAD_*` knobs in the max tests (`tests/e2e/gitops_load_test.go`), `scripts/gitops-max.sh argocd reset`; 100 clusters, Argo CD 3.6.4 defaults: +2 KiB per unmanaged object (size irrelevant), +0.11 MiB per small CRD, +1.2 MiB per 200 KiB CRD, churn +0.25 cores per 1,000 updates/s to watched types, Leases excluded (no cost); managed objects under load not measured |
| follow-up: persisted cluster identities (ADR 0027) | done | `kwoi serve` keeps names, UIDs, tokens, configuration in `<data-dir>/clusters.json` (default on, `--persist-clusters=false`), restores at startup without objects; scenario state excluded; tests `internal/app/identities_test.go`, kill -9 restart checked with 1,001 clusters; 100,000 clusters: 23 MB, +2.5 % RSS |
| follow-up: seed profiles (ADR 0028) | done | `kwoi serve --seed-profile NAME=PATH`, `spec.seedProfiles`, `kwoi create cluster(s) --seed-profile`; applied on create, reset and restore; checked on a throwaway cluster at startup; tests `internal/app/seed_test.go`, `internal/config`; 1,000 clusters with 16 real operator CRDs + 200 ConfigMaps: 86 ms per cluster, ~2 MiB per cluster |
| follow-up: churn scenario (ADR 0029) | done | `kwoi simulate churn --updates-per-second N --object configmap\|lease\|node-status`; one goroutine per scenario, runs alongside failure scenarios; tests `internal/scenario/churn_test.go`, `internal/app/churn_test.go`; 1,000 clusters × 10/s: ~10,000 updates/s, 0.31–0.70 cores |
| follow-up: read-only web UI | done | ADR 0025, docs/cli.md: `kwoi serve --ui` (`--ui-listen`, default 127.0.0.1:6480) and `kwoi ui`; fleet overview (counts, fleet map, scenarios, searchable/filterable cluster list) and cluster detail, vanilla JS embedded (36 KB); read-only, no credentials, loopback Host check; `internal/ui` tests (fleet map, Host check), `TestUI` (status classification incl. failing image pulls, search, filter, detail, 403/405/404, no token in answers); 100,000 clusters: summary 0.48 s cold, 62–66 ms refresh, list/detail ≤ 7 ms, +160 MiB RSS for the cache; both views checked in headless Chrome (dark and light) |
| 21 hostname routing | done | ADR 0002 addendum; docs/compatibility.md "Endpoints"; `kwoi serve --cluster-domain D` serves `https://<cluster>.D:<port>` next to `/clusters/<cluster>` (wildcard SAN, Host header routing), `--routing host` for `kwoi kubeconfig`/`argocd clusters|apps`, `?routing=host` for the admin kubeconfig; `internal/apiserver/routing_test.go`; `TestHostRouting` (client-go discovery, OpenAPI v3, CRUD, watches across both endpoints, kubectl, isolation: foreign token 401, unknown host 404, `/clusters/<other>` on a cluster host 404, no admin API on cluster hosts); e2e `hostname-routing`: Argo CD syncs a cluster registered as `https://e2e-host.kwoi.test:6443` (CoreDNS rewrite in the e2e setup) |
| 10 delivery | done | Makefile, Dockerfile, deploy/, examples/, README quick start executed (rewritten 2026-12-23 for the installed `kwoi`; executed with v0.3.2 from Homebrew on an isolated data dir and port). Binary releases (ADR 0009): GoReleaser on tags, Homebrew cask in this repo, `install.sh`, SLSA provenance; latest release v0.5.0 (2026-12-24: read-only web UI); first verified with v0.2.0 verified from GitHub (install.sh, `brew install --cask kwoi` with `brew trust`, `gh attestation verify`). Hooks and CI layout (ADR 0010): pre-commit hooks, `ci.yaml` per push (docs-only skipped), `packaging.yaml` only on packaging changes (path filter confirmed on GitHub). Update notice (ADR 0011) |

## Verified functionality (automated tests)

- Shared HTTPS server, path routing `/clusters/<name>`, per-cluster bearer tokens, isolation.
- Discovery (legacy + aggregated), OpenAPI v2 (JSON/protobuf) and v3 through the path prefix.
- CRUD, LIST (selectors, pagination), WATCH, PATCH (json/merge/strategic), dry-run, status and
  scale subresources, finalizers, propagation policies, namespace finalization.
- Pod/ReplicaSet/Deployment simulation, scheduling, rolling updates, GC.
- CLI `kwoi kubeconfig`: one kubeconfig for many clusters (`--all`, `--prefix`) and `--merge` into
  `$KUBECONFIG`/`~/.kube/config` with one atomic write (5,000 clusters in 0.14 s).
- CLI update notice (`internal/update`): newer release → upgrade hint (brew or install.sh), at
  most one GitHub check per day, off for serve/dev builds/CI/non-TTY/`KWOI_NO_UPDATE_NOTIFIER`.
- Real Argo CD v3.6.4: registration, sync, health, self-heal, drift, scaling, rollout, pruning,
  app deletion, API failure + recovery, 503 scenario + recovery, Degraded/Progressing on workload
  failures, cluster deletion.
- Scenarios (`kwoi simulate failure|latency|list|describe|stop`): time-limited faults on many
  clusters, seeded selection, cluster removal with recovery.
- Jobs: completion after `jobPodDuration`, Indexed mode, backoff limit, active deadline,
  suspend, TTL, tracking finalizers; Argo CD hooks complete.
- DaemonSets: one pod per eligible node, ControllerRevisions, RollingUpdate (maxUnavailable,
  maxSurge), OnDelete; pod GC of pods on deleted nodes; required node affinity in the scheduler.
- Hostname routing (`--cluster-domain`): kubectl, client-go and Argo CD through
  `https://<cluster>.<domain>`, isolated like path routing.
- Lifecycle rules (KWOK Stage subset): per cluster or for all clusters, pod rules replacing the
  simulated kubelet, status for custom resources (kube-prometheus-stack Healthy in Argo CD).
- StatefulSets: ordered pods with stable names, claims from volumeClaimTemplates (bound,
  retained or deleted per retention policy), ControllerRevisions, RollingUpdate with partition
  and maxUnavailable, OnDelete, Parallel.
- Workload failures: unreachable nodes (Unknown, taints, NotReady pods, taint eviction with
  disruption modes), ErrImagePull/ImagePullBackOff, ProgressDeadlineExceeded; default
  not-ready/unreachable tolerations on new pods.

## Test status (2026-12-24, local macOS arm64 and GitHub Actions)

- (2026-12-24, web UI) `go vet ./...`, `go test ./...` and `go test -race ./internal/... ./cmd/... ./tests/integration/`
  pass locally; CI green (test, lint, compatibility, etcd) for dc1d529, tagged v0.5.0.
- (2026-12-23, TokenRequest) `make test-compatibility`: 57/57 match against kind v1.37.0.
- `go vet ./...`, `go test -race ./...` pass locally (2026-12-23, after task 22); CI green for
  7976ae6 (task 27).
- pre-commit hooks pass on all files; `packaging.yaml` (GoReleaser snapshot, install.sh, cask on
  macOS, Docker) pass for 25d95f4.
- `make test-compatibility`: 44/44 match against kind v1.37.0 (incl. CRDs, default tolerations, image
  pull failure + progress deadline, Jobs, DaemonSets, StatefulSets, Deployment hash) on 2026-12-23; CI ran the previous 32-scenario set green.
- Argo CD, Flux and Sveltos quick examples (now docs/gitops.md, with `kwoi` instead of `bin/kwoi`) executed on a fresh kind cluster (2026-12-22).
- README split (2026-12-23): README keeps overview, quick start, KWOK comparison, use cases, an Argo CD sneak peek, limitations and links; details in docs/install.md, docs/cli.md, docs/gitops.md, docs/testing-with-kwoi.md, docs/development.md.
- (2026-12-23) `scripts/e2e.sh test -run TestArgoCDScenarios`: 17/17 pass (incl. CRD app, outage,
  503 scenario, workload failures, Jobs/hooks, DaemonSets, StatefulSets, hostname routing, mixed fleet; failure checks require a failing sync operation of the
  new revision).
- (2026-12-17) Argo CD scale: stages 1 (1/1), 2 (10/50), 3 (100/500), 4 (1,000/5,000, with scale-tuning.yaml) all Synced+Healthy.

## Benchmark results (measured; details docs/benchmarks/summary.md)

Clean matrix run 2026-12-17 (kind clusters paused), all 12 scenarios succeeded:
- primary 15,000 clusters / 75,000 workloads / 225,000 pods: Ready in 20.2 s; RSS 7.6 GiB at
  readiness; steady-state heap 3.8 GiB; GET p99 3.65 ms; watch delivery p99 5.3 ms; idle CPU 0%.
- extended 10,000/50,000: Ready 13.2 s, RSS 5.0 GiB. large 5,000/25,000: 6.9 s, RSS 2.5 GiB.
- empty-15000: RSS 634 MiB; empty-1000: 87 MiB. initial 1,000/5,000: 2.0 s, RSS 553 MiB.
- With compressed storage (task 22, default since 2026-12-23), primary: Ready in 27.0 s, RSS
  4.0 GiB at readiness (8.2 GiB without, same binary), GET p99 4.35 ms, watch delivery p99
  6.8 ms (profiling.md §6). The rest of the 2026-12-17 matrix was not re-run.

- Simulator-only initial target 1,000 clusters / 5,000 workloads (15,000 pods): all Ready in
  2.0 s; RSS 575 MiB; 1,000 empty clusters RSS 91 MiB; idle CPU 0.00%.
- Argo CD stage 3 (100 clusters / 500 apps): all Synced+Healthy in 164 s; KWOI 282 MiB working
  set (after chunking fix); Argo CD application controller 1.56 GiB.
- Argo CD stage 4 (1,000 clusters / 5,000 real Applications): all Synced+Healthy after 1,478 s
  (bounded by Argo CD throughput); KWOI 840 MiB working set, 0.03 cores, 6,000 watches; Argo CD
  application controller 7.6 GiB. Stage 5 (15,000/75,000) not attempted: Argo CD controller
  memory extrapolates far beyond the 15.7 GiB Docker VM (blocker: infrastructure, not KWOI).

- Sveltos v1.19.1 addon-only, 1,000 clusters: all Provisioned in 249 s, maxUpdate=10% update
  done in 369 s (delivered to all clusters after 74 s); addon-controller 691 MiB; KWOI 181 MiB,
  0.023 cores. 2 shards at 100 clusters: pass, +436 MiB, no time benefit.

- Flux v2.10.2, 1,000 clusters × 1 Kustomization (wait: true): all Ready in 1,311 s; the
  kustomize-controller is CPU-bound at its 1-core limit (~47/min); KWOI 140 MiB, 0.057 cores.

- Argo CD + infrastructure stack (podinfo, kube-prometheus-stack, ESO, cert-manager via
  ApplicationSets, `TestArgoCDStack`), 47 GiB VM: 100 clusters / 400 apps all Synced; KWOI
  711 MiB heap (~7 MiB per cluster), 2.3 GiB working set; one unlimited controller 18.7 GiB.
  2 GiB controller limit OOMKilled at 8 clusters; 3 × 6 GiB round-robin shards: 45 ok, 60
  OOMKilled; legacy hash sharding OOMKilled at 45. KWOK on the same machine: ~950 MiB per
  cluster, emergency stop at 34. Details: docs/benchmarks/kwok-comparison.md.
- Argo CD vs Flux vs Sveltos on KWOI (`TestGitOpsStack`, same charts): podinfo only – Argo CD
  3,000 clusters (26 GiB controller; 4,000 VM full), Flux and Sveltos 6,000 without limit
  (1.3 / 1.2 GiB); four apps at 100 clusters – Argo CD 22 GiB, Flux 1.2 GiB, Sveltos 0.4 GiB;
  KWOI ~7 MiB heap per cluster in every run. Details: docs/benchmarks/gitops-comparison.md.
- KWOK vs KWOI, Argo CD + podinfo, no limits, same VM (`scripts/kwok-argocd-capacity.py`):
  KWOK 100 clusters (~325 MiB per cluster; 105 below the 4 GiB reserve), KWOI 3,000.

## Known defects / limitations

See docs/compatibility.md. Notably: managedFields only for SSA-managed objects, pagination not snapshot-consistent,
no Events emitted, no node heartbeats (no node Leases), no PersistentVolume objects (claims are bound directly), kube-prometheus-stack stays
Progressing in Argo CD unless the Prometheus Operator lifecycle rules are set (no operator runs), Job commands do not run
(nothing a Job would create exists), admission webhooks are stored but never called.

## Environmental constraints

- Docker VM (OrbStack): 18 CPUs / 47 GiB since 2026-12-22 (earlier measurements: 15.7 GiB) shared by kind clusters (`kwoi-mgmt` for Argo CD,
  `kwoi-ref` for compatibility tests).
- Argo CD at ≥1,000 clusters needs `examples/argocd/scale-tuning.yaml` (resource.inclusions).
- GitHub-hosted macOS arm64 runners were not acquired within 15 min (2026-12-22); the cask test
  runs on `macos-15-intel`, which GitHub drops in 2027 (ADR 0009).

## Next eligible tasks (M6, order and dependencies in ROADMAP.md)

1. Optional follow-ups: Flux stage 4 with FLUX_CONCURRENT / higher CPU limit / sharding.
2. All roadmap tasks are done; open items are the optional follow-ups above.

## Reproduction

```bash
make hooks                                    # once per clone: pre-commit hooks
make build test test-race
make release-snapshot && scripts/test-homebrew-cask.sh   # release dry run (macOS)
git tag -a vX.Y.Z -m "kwoi vX.Y.Z" && git push origin vX.Y.Z   # release (CI)
make test-compatibility                       # kind reference cluster
scripts/benchmark.sh initial                  # simulator-only benchmark
scripts/benchmark-etcd.sh initial             # same on the etcd profile (Docker etcd)
scripts/e2e.sh setup                   # kind + KWOI + Argo CD + git server
scripts/e2e.sh test -run TestArgoCDScenarios
KWOI_E2E_STAGE=3 scripts/e2e.sh test -run TestArgoCDScale
scripts/e2e.sh sveltos && scripts/e2e.sh test -run TestSveltos
SVELTOS_PROFILE=addon-only scripts/e2e.sh sveltos && KWOI_E2E_STAGE=4 scripts/e2e.sh test -run 'TestSveltosScale$'
scripts/e2e.sh test -run 'TestSveltosRollouts$'
scripts/e2e.sh sveltos-pull && scripts/e2e.sh test -run 'TestSveltosPullMode$'
make test-compatibility && scripts/e2e.sh test -run 'TestSveltosPolicySwitchReference$'
scripts/e2e.sh flux && scripts/e2e.sh test -run 'TestFlux$'
KWOI_E2E_STAGE=4 scripts/e2e.sh test -run 'TestFluxScale$'
scripts/e2e.sh tune && KWOI_E2E_STAGE=4 scripts/e2e.sh test -run TestArgoCDScale
```
