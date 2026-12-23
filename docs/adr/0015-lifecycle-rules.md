# ADR 0015: Declarative lifecycle rules as a KWOK Stage subset

Status: Accepted (2026-12-23)

## Context
SPECIFICATION §13 asks for resource behavior that is not entirely hardcoded, similar to KWOK
Stages, deterministic with a seed. Task 20 needs rules for Pods (reproducing the built-in pod
lifecycle) and for custom resources: no operator runs in a simulated cluster, so objects such as
the Prometheus Operator's `Prometheus` and `Alertmanager` never get a status, and Argo CD keeps
kube-prometheus-stack Progressing. Rules must cost nothing when unused and must not poll
(AGENTS.md §2, §10).

## Decision
- **Schema: a strict subset of KWOK's Stage spec**, not a new one. Field names and shapes follow
  `kwok.x-k8s.io/v1alpha1` Stage (`resourceRef`, `selector.matchLabels/matchAnnotations/
  matchExpressions`, `delay.durationMilliseconds/jitterDurationMilliseconds`,
  `next.statusTemplate/finalizers/delete`); documents of kind `LifecycleRule`
  (`simulation.kwoi.dev/v1alpha1`) and KWOK `Stage` documents are both accepted. Unsupported
  KWOK features are rejected, not ignored: jq expressions (`matchExpressions` keys are field
  paths, with `["key"]` segments for keys containing dots), `durationFrom`, `weight`, `event`,
  `patches`, `immediateNextStage`.
- **No KWOK dependency.** `sigs.k8s.io/kwok` (Apache-2.0) would bring gojq and its controller
  packages for a few struct definitions; the evaluator is ~500 lines in `internal/lifecycle`.
- **Templates are Go `text/template`** rendering YAML that is merged into `.status` as a JSON
  merge patch. Functions: `Now`, `Quote`/`JSON`, `YAML`, `NodeIPWith`, `PodIPWith` (KWOK
  names and signatures) and `ImageID`, `ContainerID` (the built-in simulation's identifiers), so
  rules can reproduce the built-in pod status exactly. No CEL/Lua: templates cover the
  examples, and the task's non-goal excludes general scripting.
- **Evaluation:** rules of a kind are evaluated in order, the first matching rule applies (KWOK
  picks by weight; order is simpler and deterministic). Delay is measured from the moment the
  object started matching that rule (step tracker shared with the pod simulation); the jitter
  is `hash(seed, cluster, namespace, name, uid, rule) mod jitter`, so the same seed gives the
  same delays. Before writing, the rule is re-checked on the current object. Writes that change
  nothing produce no event, so a rule whose transition no longer matches cannot loop.
- **Rules are cluster configuration** (`cluster.Config.LifecycleRules`): the Simulation file sets
  them for every cluster (`spec.clusters.lifecycleRules`), `kwoi create|update cluster
  --lifecycle-rules FILE` and the admin API per cluster. Changing a cluster's rules re-evaluates
  its existing objects of the affected kinds once. Compiled rule sets are cached by content, so
  thousands of clusters with the same rules share one parsed set.
- **Pod rules replace the simulated kubelet** of that cluster (KWOK semantics: stages define the
  lifecycle); scheduling stays built in. Rules for other kinds run next to the built-in
  controllers. `examples/lifecycle-rules.yaml` reproduces the built-in pod lifecycle (start,
  ready, Job completion, deletion); `examples/lifecycle-rules-prometheus-operator.yaml` sets the
  Prometheus Operator status.
- **Event-driven only.** Store events of a kind with rules enqueue one key per object; delays
  use the work queue's delayed adds. A cluster without rules pays one atomic load per event.

## Consequences
- Behavior that would need an operator (status of custom resources) or a different pod
  lifecycle (slow starts, pods that never become ready, stuck terminations) is configurable
  without code changes.
- Measured at 15,000 clusters / 75,000 workloads (docs/benchmarks/profiling.md §5): rules for
  absent kinds cost nothing measurable; pod rules instead of the built-in kubelet make the mass
  rollout 55 % slower (69 µs per transition, mostly YAML parsing of the template output), so
  the built-in simulation stays the default.
- Argo CD reports kube-prometheus-stack Healthy with
  `examples/lifecycle-rules-prometheus-operator.yaml` (3/3 at 3 clusters, 2026-12-23).
- Templates are trusted configuration from the operator of the simulator; they cannot reach the
  file system or network (only the listed functions).
- Not modelled: KWOK features listed above, rules triggered by time alone (a rule only fires
  after an object event), per-rule metrics. The built-in pod simulation's image pull and
  crash-loop failures (task 17) are not active for clusters with pod rules.
