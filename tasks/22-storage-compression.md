# Task 22: Compressed object storage (backlog, optional)

## Objective
Reduce memory at 15,000 clusters (7.6 GiB RSS at readiness) by storing objects compactly,
if profiling shows stored JSON dominates the heap.

## Scope
- Profile heap at the primary benchmark; quantify the share of stored object bytes.
- Evaluate: protobuf encoding instead of JSON, zstd with a shared dictionary, deduplication
  of identical objects across clusters (copy-on-write templates).
- Implement the best option behind the storage interface.

## Dependencies
03, 09.

## Relevant requirements
AGENTS.md §10 (profile before optimizing), SPECIFICATION §18.

## Acceptance criteria
Measured before/after at 15,000/75,000 with ≥ 25 % lower RSS and GET/watch p99 within
+20 %; otherwise record the negative result and stop.

## Required tests
Storage unit tests, full regression, benchmark matrix.

## Validation commands
`scripts/benchmark.sh primary` (see benchmark-and-profile skill)

## Expected deliverables
docs/benchmarks/profiling.md section, implementation or recorded negative result.

## Non-goals
On-disk persistence.
