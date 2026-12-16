# ADR 0006: Per-cluster bearer tokens over shared TLS

Status: Accepted (2026-12-17)

## Decision
- A self-signed CA (ECDSA P-256) issues one server certificate with configurable SANs.
- Each cluster gets a random 256-bit bearer token at creation; it is invalidated on deletion.
  Tokens are compared in constant time against the routed cluster only.
- An admin token protects the management API (`/kwoi/v1/...`); it grants no access to cluster
  APIs.
- Every authenticated identity is treated as cluster-admin inside its cluster (no RBAC);
  SelfSubjectAccessReview/Rules answer "allowed".

## Rejected
Client certificates per cluster: certificate generation cost at 15k clusters and a CA
per cluster add little for a simulator; may be added later.

## Security limitations
Simulator for test environments only; tokens are stored in memory and shown via admin API.
