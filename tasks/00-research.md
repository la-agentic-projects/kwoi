# Task 00: Research and architectural validation

## Objective
Select an implementation architecture that minimizes Kubernetes API reimplementation while
meeting the shared-infrastructure constraints (AGENTS.md §2).

## Scope
- Inspect CAPI In-Memory API server, KWOK lifecycle/Stages, k8s.io/apiserver, apimachinery.
- Decide API routing, storage model, simulation engine model, discovery/OpenAPI source, auth.
- Executable spike validating path-based routing with kubectl and client-go.

## Dependencies
None.

## Relevant requirements
SPECIFICATION.md §6, §7, §8 (routing), §11, §12, §26 M0.

## Acceptance criteria
- ADRs 0001–0006 written with rejected alternatives.
- Spike: kubectl and client-go reach two path-routed clusters over HTTPS (validated by the
  Task 01 integration tests, which supersede the throwaway spike).

## Required tests
Spike connectivity test (kubectl + client-go).

## Validation commands
`go test ./tests/integration/ -run TestVerticalSlice -v`

## Expected deliverables
docs/adr/0001..0006, ARCHITECTURE.md.

## Non-goals
Implementing competing architectures; Sveltos research.
