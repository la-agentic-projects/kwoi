# AGENTS.md — KWOI Engineering Guidelines

## Project

**KWOI — Kubernetes Without Infrastructure**

Real APIs. Simulated clusters. Minimal overhead.

KWOI is a lightweight Kubernetes multi-cluster simulator designed to simulate thousands of independent Kubernetes clusters, nodes, and workloads without running dedicated Kubernetes control planes or actual workload containers.

The primary benchmark objective is 15,000 simulated clusters and 75,000 application workloads.

## Agent skills

Repeatable project workflows are packaged as skills in `.agents/skills/<name>/SKILL.md`
(symlinked into `.claude/skills/` and `.cursor/skills/`): `dep-updates`, `k8s-version-bump`,
`add-resource-type`, `api-compatibility`, `simulation-controller`, `benchmark-and-profile`,
`gitops-e2e`. Use them when a task matches their description.

## 1. Source of truth

Use the following repository documents:

| File | Responsibility |
|---|---|
| SPECIFICATION.md | Authoritative product requirements |
| AGENTS.md | Mandatory engineering guidelines |
| ARCHITECTURE.md | Validated technical architecture |
| ROADMAP.md | Milestones and task dependencies |
| PROGRESS.md | Current implementation status and next actions |
| docs/adr/ | Architecture Decision Records |
| docs/compatibility.md | Kubernetes API compatibility |
| docs/benchmarks/ | Measured performance results |
| tasks/ | Individual implementation tasks |

Read SPECIFICATION.md completely during initial onboarding.

For subsequent tasks, read only the relevant sections unless broader analysis is necessary.

Initialize missing or empty engineering documents when needed.

Do not duplicate information across documents.

Do not silently change or weaken product requirements.

## 2. Non-negotiable architecture constraints

KWOI simulates Kubernetes clusters rather than provisioning them.

The default simulation mode must not require:

- One kube-apiserver per simulated cluster.
- One etcd instance per simulated cluster.
- One process or container per simulated cluster.
- One dedicated controller stack per simulated cluster.
- One dedicated scheduler per simulated cluster.
- One dedicated worker pool per simulated cluster.
- Actual workload container execution.
- A real Kubernetes host cluster.

Use a shared, event-driven simulation engine.

Every simulated cluster must expose an independently addressable, stateful Kubernetes-compatible API.

Cluster identities, credentials, resource states, and watch events must remain isolated.

Idle clusters must consume minimal CPU resources.

Resource consumption should primarily scale with stored objects, cluster identities, active connections, watches, and actual simulation activity.

Never introduce expensive per-cluster infrastructure as a shortcut for Kubernetes API compatibility.

## 3. Engineering priorities

Apply the following priorities when making implementation decisions:

1. Correctness within the supported API scope.
2. Minimal resource consumption.
3. Multi-cluster scalability.
4. Standard Kubernetes client compatibility.
5. Predictable and reproducible behavior.
6. Maintainability.
7. Extensibility.
8. Additional feature coverage.

Simulate externally observable Kubernetes behavior.

Do not unnecessarily reproduce Kubernetes internals.

Argo CD is a reference integration, not the underlying simulation model.

Do not introduce client-specific hacks to satisfy integration tests.

## 4. Research and reuse

Before implementing major components, investigate existing implementations:

- Kubernetes API Machinery.
- Kubernetes generic API server libraries.
- Cluster API In-Memory Provider.
- KWOK lifecycle simulation.

Prefer reuse when it improves correctness, resource efficiency, or maintainability.

Evaluate source code, licensing, dependency overhead, and architectural limitations.

Use small technical experiments to validate uncertain assumptions.

Time-box research.

Do not implement several complete competing architectures.

Document significant decisions in ADRs.

## 5. Implementation workflow

Work incrementally.

For each task:

1. Inspect PROGRESS.md and the current Git state.
2. Select the next eligible task from ROADMAP.md.
3. Read the relevant task definition.
4. Inspect relevant requirements and source code.
5. Implement the smallest correct solution.
6. Add or update automated tests.
7. Execute targeted tests.
8. Investigate and fix failures.
9. Execute appropriate regression tests.
10. Update relevant documentation.
11. Record actual validation results.
12. Update PROGRESS.md.
13. Mark the task complete only when acceptance criteria are satisfied.

Create coherent local Git commits when permitted.

Preserve existing user changes.

Avoid unrelated refactoring.

Do not repeatedly redesign validated components without evidence.

## 6. Implementation order

Follow the implementation milestones defined in SPECIFICATION.md and ROADMAP.md.

The initial priority is a working vertical slice:

- One shared HTTPS API server.
- Two isolated simulated clusters.
- Generated kubeconfigs.
- Successful kubectl and client-go connectivity.
- Stateful resource operations.
- Automated integration tests.

After validating the vertical slice, implement:

- Resource semantics.
- LIST/WATCH.
- Workload lifecycle simulation.
- Basic scalability.
- Argo CD compatibility.
- Large-scale benchmarks.
- Performance optimization.

Do not implement future hybrid components before the core simulator works.

Real etcd, additional storage backends, distributed execution, advanced failure scenarios, and general-purpose plugin frameworks are future extensions.

## 7. Context and token efficiency

Treat context and tokens as constrained engineering resources.

- Read only files relevant to the current task.
- Use targeted searches and source inspection.
- Prefer concise diffs over complete file dumps.
- Do not repeatedly read the entire repository.
- Do not repeatedly explain established architecture decisions.
- Avoid duplicating documentation.
- Capture large logs and benchmark outputs in files.
- Inspect relevant error messages and summaries.
- Use targeted tests during development.
- Execute comprehensive regression tests at quality gates.
- Avoid uncontrolled retry loops.
- Do not repeatedly perform completed research.
- Avoid speculative implementation and premature abstractions.

Use repository documentation as persistent project memory.

The implementation must be resumable without previous conversation history.

If token usage information is available, record approximate usage per milestone.

Never invent token consumption statistics.

## 8. Task management

Each task must contain:

- Objective.
- Scope.
- Dependencies.
- Relevant requirements.
- Acceptance criteria.
- Required tests.
- Validation commands.
- Expected deliverables.
- Explicit non-goals.

Keep tasks small and independently verifiable.

Do not create overlapping tasks.

Use delegated agents only for clearly independent work when supported by the environment.

Avoid duplicated research, overlapping file ownership, and unnecessary parallel context consumption.

## 9. Testing

Write tests alongside implementation.

Use real network interactions for Kubernetes API integration tests.

Validate compatibility using standard Kubernetes clients.

Compare behavior against a real Kubernetes reference cluster where practical.

Pay particular attention to:

- Cluster isolation.
- Authentication.
- Concurrency.
- ResourceVersion semantics.
- LIST/WATCH consistency.
- Watch reconnection.
- Patch behavior.
- Resource lifecycle transitions.
- Cluster deletion and cleanup.
- Memory leaks.
- Goroutine leaks.
- Bounded queues and caches.

Run applicable checks:

```bash
go fmt ./...
go vet ./...
go test ./...
go test -race ./...
```

Use targeted tests during development and comprehensive checks at milestone boundaries.

Do not disable failing tests.

Do not weaken assertions to conceal defects.

Do not report skipped tests as passed.

Do not mock external GitOps synchronization results.

## 10. Performance and scalability

Resource efficiency is a fundamental requirement.

Avoid:

- Unnecessary object copying.
- Per-cluster background polling.
- Unbounded event histories.
- Unbounded watch queues.
- Unbounded goroutine growth.
- High-cardinality metrics.
- Unnecessary dependencies.
- Expensive abstractions without measurable benefits.

Profile before optimizing.

Benchmark cluster count and workload count independently.

Separate simulator performance from external management-platform performance.

Record benchmark environments, configurations, commands, and actual measurements.

Never report estimates or predictions as measured results.

Do not claim that a scale target has been achieved unless it has been tested successfully.

## 11. Quality gates

A milestone is complete only when its required validation evidence exists.

Mandatory gates:

1. Architecture validated through research and a technical experiment.
2. Standard kubectl connectivity through HTTPS.
3. Stateful Kubernetes resource operations.
4. Verified cluster isolation.
5. Functional workload simulation.
6. At least 1,000 simulated cluster identities in one process.
7. Real Argo CD synchronization and health evaluation.
8. Executed 1,000-cluster and 5,000-workload benchmark.
9. Attempted 15,000-cluster and 75,000-workload benchmark.

Follow the detailed acceptance criteria in SPECIFICATION.md.

Do not mark blocked or skipped validation as successful.

## 12. Persistent progress tracking

Keep PROGRESS.md concise and current.

After each task, record:

- Current milestone.
- Completed tasks.
- Current task.
- Verified functionality.
- Test status.
- Relevant benchmark results.
- Known defects.
- Environmental blockers.
- Next eligible task.
- Relevant reproduction commands.

Do not use PROGRESS.md as an append-only conversation transcript.

Store detailed architecture decisions in ADRs.

Store detailed benchmark results in docs/benchmarks/.

Store API compatibility information in docs/compatibility.md.

A new agent must be able to resume development using repository artifacts alone.

## 13. Blocker handling

Distinguish between implementation defects and environmental limitations.

When blocked:

1. Identify the root cause.
2. Attempt a reasonable resolution.
3. Record attempted solutions.
4. Document the remaining limitation.
5. Continue independent work where possible.

Avoid endless retry loops.

If infrastructure prevents a benchmark from reaching the target scale, execute the largest feasible scenario and provide reproducible scripts for the remaining scenarios.

Never fabricate results.

## 14. Autonomy and repository safety

Work autonomously within the available repository and execution environment.

Make reasonable engineering decisions without repeatedly requesting approval.

Request clarification only when a genuinely blocking decision cannot be resolved from existing requirements and evidence.

Do not:

- Overwrite unrelated user changes.
- Perform destructive repository operations.
- Force-push commits.
- Publish packages or container images.
- Provision paid infrastructure.
- Use production credentials.

These actions require explicit authorization.

## 15. Definition of done

Do not consider a task complete merely because the implementation compiles.

Completion requires:

- Working implementation.
- Relevant automated tests.
- Successful validation.
- Documented limitations.
- Updated project state.
- Reproducible evidence.

Do not substitute pseudocode for essential functionality.

Do not leave essential components as placeholders.

Prioritize a small, working, tested simulator over a large, incomplete implementation.

## Final engineering principle

Simulate everything by default.

Expose standard Kubernetes-compatible APIs.

Share infrastructure across simulated clusters.

Introduce real components only when explicitly required by a supported testing scenario.