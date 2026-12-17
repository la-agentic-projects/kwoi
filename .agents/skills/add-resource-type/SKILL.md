---
name: add-resource-type
description: Serve an additional built-in Kubernetes resource type (or subresource) in every simulated cluster - catalog entry, generation/defaulting/field selectors, Table output, tests and compatibility docs. Use when a client (kubectl, Argo CD, Sveltos, an operator) needs a built-in API KWOI does not serve yet, or when adding a subresource. For user-defined types use CRDs instead (already supported).
---

# Add a built-in resource type

Built-in types are served generically from `internal/resources/catalog.go`; discovery,
OpenAPI filtering, CRUD/LIST/WATCH/PATCH/SSA and Table output pick them up automatically.
Behavior (status changes) needs a simulation controller (`simulation-controller` skill).

## Checklist

1. **Confirm the gap** with a real client: the request returns 404 "the server could not find
   the requested resource" and the type exists in the reference cluster
   (`internal/resources/reference/api-v1.json` or `apis-<group>_<version>.json`). If the group
   version file is missing, the reference data must be recaptured (`k8s-version-bump`).
2. **Catalog entry** in `supported` (`internal/resources/catalog.go`):
   `{gv("<group>", "<version>", "<plural>"), <generation>}`. Determine `<generation>` against
   kind: create an object and check whether `metadata.generation` is set.
   Types missing from client-go's scheme must be listed in `unstructuredGroups`.
   Only one version per group is served; never add a second version of a served group
   without a conversion design.
3. **Subresources** are advertised only when listed in `implementedSubresources` and handled
   in `internal/apiserver/handlers.go`. Do not advertise anything that is not implemented.
4. **Semantics** (only what clients observe):
   - field selectors: `internal/resources/fields.go` (mirror kube-apiserver `GetAttrs`);
   - defaulting: `internal/resources/defaults.go`;
   - validation that matters for clients: `internal/registry/validation.go`;
   - Table columns like kubectl: `internal/apiserver/table.go` (`printerFor`).
5. **Tests**:
   - integration CRUD/watch via client-go in `tests/integration/` (real HTTPS server);
   - a reference scenario in `tests/compatibility/compat_test.go` comparing status codes and
     key fields with kind;
   - `TestDiscoveryAndVersion` expectations if relevant.
6. **Cost check**: each served type adds one watch per cluster for clients that watch
   everything (Argo CD). Mention it in the PR; at 15k clusters this matters.
7. **Docs**: resource list and behavior table in `docs/compatibility.md` (state "stored only"
   if there is no controller), `PROGRESS.md`.

## Validation

```bash
make fmt vet build && go test -count=1 -race ./...
make test-compatibility
```
