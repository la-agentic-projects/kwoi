# ADR 0026: Custom resource schema validation with apiextensions-apiserver's schema packages

Status: Accepted (2026-12-31). Supersedes the "no schema validation, pruning or defaulting"
limitation of ADR 0008.

## Context
KWOI stored custom resources as sent. GitOps tools then reported `Synced` for objects that a
real cluster rejects with 422 (wrong types, enum values, missing required fields), unknown
fields stayed in the object, and schema defaults were missing. Integrations with many custom
resources (Crossplane, Kratix, kubara with Kyverno policies, cert-manager issuers) therefore
tested less than it seemed. ADR 0008 rejected importing apiextensions-apiserver as too large
for what was needed.

## Decision
- Custom resources are handled like kube-apiserver v1.37 does, using apiextensions-apiserver's
  own schema packages (structural schema, pruning, defaulting, objectmeta, listtype, the
  kube-openapi schema validator with validation ratcheting):
  - unknown fields are pruned (metadata, root, nested), nulls without defaults dropped,
    defaults applied; `fieldValidation` Warn (default) returns `Warning` headers, Strict 400,
    Ignore nothing; server-side apply with undeclared fields fails with 500 like
    kube-apiserver's typed patch conversion;
  - writes are validated against the version's `openAPIV3Schema` (422 with field causes),
    status writes only against the status schema; updates ratchet (unchanged invalid values
    pass, CRDValidationRatcheting is GA); `x-kubernetes-list-type` set/map uniqueness and
    embedded resources are checked.
- CRDs must have a structural `openAPIV3Schema` per version with valid defaults, and
  `preserveUnknownFields: true` is rejected (both as kube-apiserver, same messages and paths).
  apiextensions' full CRD validation is **not** used: it links webhook, gRPC and tracing
  packages (+15 MB binary); names, versions and group immutability keep KWOI's own checks.
- Compiled schemas are cached process-wide by the hash of the schema (`SchemaHash`, also used
  in resource views): clusters with the same CRDs share one compiled schema, compiled on the
  first write of a custom resource. CRD schema checks are cached by hash and error path.
  Both caches are bounded (reset when full).
- Not done: `x-kubernetes-validations` (CEL) rules are not evaluated, defaults are not applied
  on read (only on write), the typed SSA converter is not built from the schema (lists stay
  atomic in SSA merges), wrong types in an apply configuration give 422 instead of 500.

## Measurements (2026-12-31, Apple M5 Pro, 64 GiB, Go 1.27.5)
- Binary 62.7 → 73.0 MB (+10.3 MB, mostly cel-go, linked by the defaulting and ratcheting
  packages). Idle RSS with 0 and 1,000 clusters unchanged within run-to-run noise.
- `BenchmarkAdmitCustom` (60-field schema): 116 µs and 292 KB of short-lived allocations per
  write, the profile of the upstream libraries (kube-openapi validator 56 %).
- prometheus-operator `prometheuses` CRD (868 KB): first validation 13 ms, later ones 3.6 ms
  (hashing the schema), compiled schema 11 ms and 1.8 MiB once per process.

## Consequences
- Invalid custom resources fail in KWOI as on kube-apiserver (reference-tested: 25 scenarios
  against kind v1.37, tests/compatibility).
- Manifests that only worked because KWOI stored anything now fail; that is the intent.
