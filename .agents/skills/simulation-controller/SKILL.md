---
name: simulation-controller
description: Add or change simulated Kubernetes behavior in KWOI's shared simulation engine (pod lifecycle, scheduler, ReplicaSet/Deployment, namespace, GC, CRD controllers, or new ones such as StatefulSet/Job). Use when objects need realistic status transitions, a new controller is requested, or simulated behavior differs from a real cluster.
---

# Simulation controllers

All clusters share one engine (`internal/simulation/engine.go`, ADR 0004): one delaying work
queue, a fixed worker pool, no per-cluster goroutines/timers/polling. Idle clusters must stay
at ~0 CPU.

## Rules

1. **Hook only enqueues.** `Engine.onEvent` runs under the cluster store lock: map the event to
   `key{c, kind, ns, name}` and `e.add(...)`. Never read or write the store there.
2. **Controllers read the store directly** (`k.c.Store.Get/List`, `Dependents(uid)` owner index)
   and **write through the registry** (`e.reg.Create/GuaranteedUpdate/Delete`) so writes get
   normal resourceVersions, watch events, generation and status semantics.
3. **Delays** use `e.steps.due(key, uid, step, delay, now)` + `e.addAfter`; entries exist only
   while a transition is pending. Clear with `e.steps.forget(k)`.
4. **Status writes** use `registry.WriteOptions{Subresource: "status"}`; spec+status together
   only via `AllFields` (scheduler binding). Always set `FieldManager` (`kubelet`,
   `kube-scheduler`, `kube-controller-manager`).
5. **Idempotent and conflict-safe**: compute desired state from the current object inside the
   `GuaranteedUpdate` mutate function; check UID to avoid acting on a recreated object; return
   `apierrors.NewConflict` to retry. No-op writes are skipped by the registry (no RV bump).
6. **Resource lookups** go through `k.c.Resources()` (per-cluster view incl. CRDs), never a
   global catalog, for anything that may be a custom resource.
7. **Determinism**: randomness via `registry.Hash64(e.cfg.Seed, ...)`, never `math/rand`.
8. **Bounded memory**: nothing per stored object in engine memory; per-cluster state must be
   released in `ClusterHooks().Deleted`.

## Adding a controller

1. Add a `ctrl` constant **inside the const block** and its name to `ctrlNames` (same order).
2. Enqueue it in `onEvent` (by resource ID / controller ref).
3. Dispatch in `process`; implement `syncX(k key) error` in its own file.
4. Make status realistic enough for external health checks (Argo CD health checks read
   `observedGeneration`, replicas fields and conditions; check the client's code).
5. Configurable timing goes into `simulation.Config`, `serve` flags and `config.Simulation`.

## Tests

- Unit tests for pure logic in `internal/simulation/sim_test.go`.
- Integration tests with client-go in `tests/integration/` (`eventually(...)` polling; fast
  delays are configured in `TestMain`).
- Leak check: `TestClusterChurnNoLeak` must still pass (`Engine.InFlight()` returns to 0).

```bash
go test -count=1 -race ./internal/simulation/ ./tests/integration/
scripts/benchmark.sh initial      # confirm no regression in readiness time / idle CPU
```

Document behavior in the controller table of `docs/compatibility.md`.
