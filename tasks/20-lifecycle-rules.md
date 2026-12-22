# Task 20: Declarative lifecycle rules (backlog)

## Objective
Make simulated resource behavior configurable without code changes, similar to KWOK Stages
(SPECIFICATION §13), starting with the built-in Pod/Deployment behavior expressed as rules.

## Scope
- Short design (ADR): rule schema (`LifecycleRule`: resource GVK, match on fields/labels,
  delay with jitter, status/metadata transition, optional deletion), evaluation order,
  interaction with built-in controllers, determinism via seed.
- Evaluate reusing KWOK's Stage API types/semantics (license, dependency weight).
- Implement for Pods and one custom resource kind (so CRD-based operators can be simulated).
- Rules loaded from the Simulation file and per cluster through the admin API.

## Dependencies
06, CRD support (ADR 0008).

## Relevant requirements
SPECIFICATION §13, §12; AGENTS.md §3 (avoid expensive abstractions).

## Acceptance criteria
Built-in pod lifecycle reproducible as rules with identical observable results; a custom
resource gets `status.phase: Ready` after a configured delay; no CPU cost for idle rules;
benchmark shows no regression at 15,000 clusters.

## Required tests
Unit tests for matching/transition, integration test with a CRD, benchmark comparison.

## Validation commands
`go test ./internal/simulation/ -run Rule && scripts/benchmark.sh initial`

## Expected deliverables
ADR, implementation, examples/lifecycle-rules.yaml, docs.

## Non-goals
General scripting (Lua/CEL) unless the ADR shows a strong need.
