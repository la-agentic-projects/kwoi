# Task 02: Cluster registry and CLI

## Objective
Complete cluster lifecycle management through an admin API and KWOK-like CLI.

## Scope
- Admin REST API (`/kwoi/v1/clusters`) protected by an admin token.
- Create, bulk create, list, describe, update (labels, version, nodes, availability),
  delete, bulk delete, reset, kubeconfig.
- CLI: `kwoi create cluster|clusters`, `get clusters`, `describe cluster`, `kubeconfig`,
  `delete cluster|clusters --all`, `reset cluster`, `apply -f simulation.yaml`.
- Declarative Simulation config with validation (§16).
- Deletion releases objects, watchers, queued work, credentials.

## Dependencies
01.

## Relevant requirements
§8, §16.

## Acceptance criteria
- 1,000 clusters created in one process via bulk API (quality gate 6).
- Repeated create/delete shows no goroutine growth (test).
- Deleted cluster's token returns 401/404; open watches terminated.

## Required tests
Unit tests for registry; integration test for CLI against a running server; leak test.

## Validation commands
`go test ./internal/cluster/... ./tests/integration/ -run 'Registry|CLI|Leak'`

## Expected deliverables
internal/cluster, internal/config, cmd/kwoi subcommands, examples/simulation.yaml.

## Non-goals
Persistence of registry across restarts; multi-process registry.
