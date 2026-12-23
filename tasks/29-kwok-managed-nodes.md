# Task 29: Leave KWOK-managed nodes to KWOK (done)

## Objective
Run the real KWOK controller against a simulated cluster for selected nodes without KWOI
simulating the same nodes and pods (ADR 0021).

## Scope
- KWOI skips nodes with the annotation `kwok.x-k8s.io/node` (any value): no node status, no
  node-failure rules or scenarios, and no pod lifecycle for pods bound to such nodes (the
  simulated scheduler may still bind pods to them, as a real scheduler would).
- Documentation: KWOK v0.8 with the stage set of ADR 0021 against a simulated cluster.

## Dependencies
24 (ADR 0021); 20 (lifecycle rules) for the interaction with rules.

## Relevant requirements
SPECIFICATION §24 (KWOK integration), AGENTS.md §2.

## Acceptance criteria
With KWOK running, nodes and pods carrying KWOK's data show only KWOK-written status
(`osImage`, pod IPs from KWOK's CIDR); nodes without the annotation behave as before.

## Required tests
Simulation unit tests (annotated node untouched, its pods untouched); a scripted KWOK
container run with its result documented.

## Validation commands
`go test ./internal/simulation/`, documented `docker run registry.k8s.io/kwok/kwok:v0.8.0 ...`.

## Expected deliverables
Code, tests, docs (compatibility.md "Nodes", guide section).

## Non-goals
Bundling or managing KWOK; making KWOK a requirement.

## Outcome (2026-12-23)
Done as scoped, plus: terminating pods on KWOK nodes are left to KWOK's pod-delete stage, and
lifecycle rules skip KWOK nodes and their pods. The annotation is read when the node is
created (KWOK users create nodes with it); adding it later has no effect until the node is
re-created. Validation: `TestKWOKManagedNodes`, `TestExternalNodes`, a real KWOK v0.8.0 run
(docs/hybrid.md).
