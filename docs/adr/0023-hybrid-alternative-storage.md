# ADR 0023: Hybrid profile "alternative storage systems" (evaluated: go via kine, small fix)

Status: Accepted (2026-12-23, task 24); implementation: task 30

## Context
SPECIFICATION §24 lists alternative storage systems. The etcd profile (ADR 0017) writes
through the etcd v3 API. kine (k3s) offers that API on SQLite, PostgreSQL, MySQL and NATS, for
the transactions kube-apiserver sends, so any of these could sit behind KWOI without a new
backend in KWOI.

## Experiment (2026-12-23)
`rancher/kine:v0.14.14` (newest published image; GitHub has v0.18.0 without an image) with its
default SQLite backend, `bin/kwoi-etcd serve --etcd-endpoints <kine>`:
- Per-object writes work: 20 clusters created in 0.39 s, a Deployment with 20 replicas Ready in
  under 6 s; 342 create and 133 update transactions without error, mean 0.50 ms and 0.85 ms.
- Range deletes fail: kine answers `delete is not implemented by kine` to a prefix delete
  (`--etcd-reset`) and `unsupported operations in txn request` to a transaction with several
  operations (deleting a cluster's key ranges). The cluster disappears from KWOI anyway and
  its keys stay in the database; until now that was only visible in
  `kwoi_etcd_request_errors_total{operation="delete_range"}` (now also logged as a warning).
- `go test -tags etcd ./internal/etcdstore/` against kine: TestOpen and
  TestPersisterTransactions fail on exactly these two operations.

## Decision
Go via kine, no own SQL backend: the etcd profile gets a delete path kine accepts (list the
keys under each prefix and delete them one per transaction, as kube-apiserver deletes a
namespace's objects), used when a range delete is rejected as unimplemented. Benchmarks of
SQL databases behind kine are then possible with the existing benchmark script. Other systems
(e.g. FoundationDB, Redis) are not evaluated: nothing in the specification asks for them and kine
covers the common ones.

## Consequences
Task 30: fallback delete path, backend tests against kine in CI or locally, a kine section in
docs/storage-etcd.md. Until then, using kine needs an empty prefix and leaves keys of deleted
clusters behind.
