# Task 24: Additional hybrid profiles evaluation (done)

## Objective
Evaluate which real components can replace simulated ones (SPECIFICATION §24 "additional
hybrid profiles") and document feasibility before any implementation.

## Scope
Time-boxed research and experiments for: real kube-apiserver in front of KWOI storage, real
scheduler or controller-manager against a simulated cluster, KWOK integration (KWOK nodes in
KWOI clusters), mixed simulated and real clusters in one fleet. Existing hybrid precedent:
Sveltos agents/applier running in the management cluster against simulated clusters
(docs/sveltos.md).

## Dependencies
23 (storage interface experience), 20 (lifecycle rules) recommended.

## Relevant requirements
SPECIFICATION §24, AGENTS.md §4 (time-boxed research, ADRs).

## Acceptance criteria
ADR per evaluated profile with experiment results and a go/no-go recommendation.

## Required tests
Experiments only; tests come with a follow-up implementation task.

## Validation commands
Documented per experiment in the ADR.

## Expected deliverables
ADRs, follow-up tasks for accepted profiles.

## Non-goals
Implementing profiles in this task.

## Outcome (2026-12-23)
Experiments and decisions in ADRs 0018 (real kube-apiserver: no-go), 0019 (real scheduler:
go, task 28), 0020 (real controller-manager: no-go), 0021 (KWOK: go, task 29), 0022 (mixed
fleets: works today), 0023 (alternative storage via kine: go, task 30).
