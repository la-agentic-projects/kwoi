# Task 24: Additional hybrid profiles evaluation (backlog, future)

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
