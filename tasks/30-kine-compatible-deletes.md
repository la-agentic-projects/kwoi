# Task 30: kine-compatible deletes in the etcd profile (done)

## Objective
Make the etcd profile work with kine (SQLite/PostgreSQL/MySQL behind the etcd API) by not
depending on range deletes (ADR 0023).

## Scope
- When etcd rejects a prefix delete or a multi-operation transaction as unimplemented or
  unsupported, list the keys under the prefix and delete them one per transaction (with the
  mod_revision precondition), for `--etcd-reset`, cluster deletion/reset and custom resource
  type removal.
- docs/storage-etcd.md: running against kine.

## Dependencies
23, 24 (ADR 0023).

## Relevant requirements
SPECIFICATION §24 (alternative storage systems).

## Acceptance criteria
`go test -tags etcd ./internal/etcdstore/` and the etcd integration suite pass against
`rancher/kine` (SQLite) and still against etcd 3.7; deleting a cluster leaves no keys in kine.

## Required tests
Existing backend tests against both; a unit test of the fallback path.

## Validation commands
`KWOI_STORAGE=etcd KWOI_ETCD_ENDPOINTS=<kine> go test -tags etcd ./internal/etcdstore/ ./tests/integration/`

## Expected deliverables
Code, tests, documentation, optionally a kine run of `scripts/benchmark-etcd.sh`.

## Non-goals
Own SQL backends; other storage systems.

## Outcome (2026-12-23)
Done as scoped. The endpoint is marked as not supporting range deletes after the first
rejection (gRPC Unimplemented, or InvalidArgument "unsupported operations"); other errors are
logged and returned as before. Validation: backend tests and the integration suite on kine
v0.14.14 (SQLite) and etcd 3.7.0, 46/46 each; the CI job `etcd` runs both. Two tests waited
too briefly for an external store (`TestKubectlWorkflow` node readiness, `TestThousandClusterIdentities`
bootstrap on kine) and now wait longer; their assertions are unchanged.
