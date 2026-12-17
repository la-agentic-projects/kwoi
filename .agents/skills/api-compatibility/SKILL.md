---
name: api-compatibility
description: Investigate and fix a Kubernetes API behavior difference in KWOI by reproducing the request against a real kind reference cluster, adding a reference-comparison scenario, fixing the handler/registry, and updating the compatibility matrix. Use when a client misbehaves against KWOI, a status code/error/field differs from real Kubernetes, or the user asks about API compatibility.
---

# API compatibility fix

Principle (AGENTS.md): simulate externally observable behavior, never add client-specific
hacks, never fake success for unsupported operations (return explicit errors).

## 1. Reproduce on both servers with raw HTTP

```bash
make test-compatibility                         # ensures kind cluster kwoi-ref exists
kubectl --context kind-kwoi-ref proxy --port=18001 &
curl -s -X <VERB> -H 'Content-Type: ...' localhost:18001/<path> -d '<body>'
# KWOI:
export KWOI_DATA_DIR=$(mktemp -d); bin/kwoi serve --listen 127.0.0.1:17443 &
bin/kwoi create cluster c && bin/kwoi kubeconfig c > c.kubeconfig
TOKEN=$(kubectl --kubeconfig c.kubeconfig config view --raw -o jsonpath='{.users[0].user.token}')
curl -sk -H "Authorization: Bearer $TOKEN" https://127.0.0.1:17443/clusters/c/<path>
```

Compare: HTTP code, Status `reason`, `message`, `details`, and the response body fields the
client uses. For clients, `-v=8` on kubectl shows the exact requests; Argo CD/Sveltos request
shapes are visible via `kwoi_api_requests_total` (verb/code) and debug logs (`--log-level debug`).

## 2. Encode the difference as a reference scenario

Add a scenario to `tests/compatibility/compat_test.go` (`scenarios` slice): a `run` function
using `tg.do(method, path, contentType, body)` and a list of dotted fields to compare.
Paths must use `tg.ns` (per-target namespace). Run it first to see the `DIFF`:

```bash
KWOI_REFERENCE_KUBECONFIG=<(kind get kubeconfig --name kwoi-ref) go test -count=1 -v ./tests/compatibility/ | grep -E 'DIFF|scenarios'
```

## 3. Fix in the right layer

| Symptom | Layer |
|---|---|
| routing, content negotiation, query params, Status encoding | `internal/apiserver` (`handlers.go`, `responses.go`, `watch.go`) |
| metadata, generation, status/spec split, finalizers, deletion, preconditions | `internal/registry/registry.go` |
| validation / defaulting | `internal/registry/validation.go`, `internal/resources/defaults.go` |
| watch ordering, resume, 410, history | `internal/storage/memory` |
| discovery / OpenAPI | `internal/apiserver/discovery.go`, `openapi.go`, reference data |
| object status produced by controllers | `internal/simulation` |

Use apimachinery error constructors (`apierrors.New*`) so `reason`/`details` match.

## 4. Validate and document

```bash
go test -count=1 -race ./...
make test-compatibility        # report N/N matching
```

Update `docs/compatibility.md` (behavior row and the "Last run" count). If KWOI deliberately
deviates (e.g. for memory), document the deviation instead of hiding it.
