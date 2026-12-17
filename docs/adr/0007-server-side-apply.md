# ADR 0007: Server-side apply via apimachinery field manager, managedFields on demand

Status: Accepted (2026-12-17)

## Context
Flux and Sveltos (spec §4 targets), `kubectl apply --server-side` and Argo CD's
`ServerSideApply=true` require server-side apply (SSA). Argo CD's default client-side apply does
not. Maintaining `managedFields` for every object costs memory (≈0.5–1 KB per object) and CPU on
every write, including the simulation engine's frequent status writes.

## Decision
- Use `k8s.io/apimachinery/pkg/util/managedfields` (structured-merge-diff, the same code as
  kube-apiserver) with a `TypeConverter` built from the embedded OpenAPI v2 definitions.
- Build the type converter lazily on the first apply request (zero cost if SSA is unused).
- Maintain `managedFields` only for objects that already carry them (applied via SSA, or
  written by clients that send managedFields). Other objects keep none. Non-apply updates to
  SSA-managed objects record an `Update` entry for the request's field manager (`fieldManager`
  parameter or user-agent), so ownership and conflicts remain correct.

## Rejected
- Always maintaining managedFields (exact parity) — memory/CPU cost on every simulated write.
- Implementing apply semantics by hand — high risk of subtle divergence.

## Consequences
Objects created without SSA have no managedFields (documented deviation). Apply on
subresources is not supported (405).
