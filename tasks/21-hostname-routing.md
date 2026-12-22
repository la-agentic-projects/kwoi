# Task 21: Hostname-based cluster routing (backlog)

## Objective
Serve clusters at `https://<cluster>.<domain>` in addition to `/clusters/<name>`, for clients
that cannot handle a path prefix in the server URL (SPECIFICATION §8).

## Scope
- Route by SNI/Host header to the cluster; wildcard serving certificate for `*.<domain>`.
- Kubeconfig generation option `--routing=host`.
- Isolation: a token for cluster A must not work via cluster B's hostname.

## Dependencies
01, 02.

## Relevant requirements
SPECIFICATION §8 (routing alternatives, no port per cluster), §15 (isolation).

## Acceptance criteria
kubectl, client-go, Argo CD work with host routing; isolation tests pass; path routing
unchanged.

## Required tests
Integration tests for both routing modes and cross-cluster token rejection.

## Validation commands
`go test ./tests/integration/ -run HostRouting`

## Expected deliverables
Router, cert generation, CLI flag, docs, ADR update (ADR 0002).

## Non-goals
DNS server; users provide wildcard DNS or /etc/hosts entries.
