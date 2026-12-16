# Task 09: Profiling and optimization

## Objective
Reduce measured CPU/memory bottlenecks found in Task 08.

## Scope
pprof heap/CPU profiles at 1,000 and largest feasible scale; targeted optimizations; repeat
benchmarks; document before/after.

## Dependencies
08.

## Relevant requirements
§18, AGENTS.md §10.

## Acceptance criteria
Profiles and before/after measurements in docs/benchmarks/.

## Required tests
Existing regression suite stays green.

## Validation commands
`make test test-race benchmark`

## Expected deliverables
Optimizations, docs/benchmarks/profiling.md.

## Non-goals
Optimizing without profile evidence.
