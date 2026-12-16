# Task 08: Scale testing and benchmark framework

## Objective
Reproducible benchmark suite (§19) and executed 1,000/5,000 benchmark; attempted
15,000/75,000.

## Scope
- `kwoi bench` load generator: cluster creation, workload creation, readiness wait, GET/LIST
  latency, watch scalability, churn, deletion; collects RSS/heap/GC/goroutines/fds from the
  server metrics endpoint; JSON + Markdown output.
- Scenario matrix from §19; independent cluster vs workload scaling.

## Dependencies
06 (07 for GitOps stages).

## Relevant requirements
§18, §19, quality gates 6, 8, 9.

## Acceptance criteria
Measured results committed in docs/benchmarks/ with environment and commands.

## Required tests
Benchmark smoke scenario runs in CI-sized configuration.

## Validation commands
`make benchmark` / `make benchmark-scale`

## Expected deliverables
cmd/kwoi bench, scripts/benchmark*.sh, docs/benchmarks/*.md|json.

## Non-goals
Distributed load generation.
