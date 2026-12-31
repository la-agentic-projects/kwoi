---
name: k8s-version-bump
description: Change the Kubernetes version KWOI emulates (k8s.io library minor bump plus recapture of discovery/OpenAPI reference data from a real kind cluster, compatibility re-validation, CI pin update). Use when asked to support/emulate a newer Kubernetes version, bump k8s.io minor versions, or refresh the captured reference data.
---

# Emulated Kubernetes version bump

KWOI serves discovery and OpenAPI documents captured from a real cluster
(`internal/resources/reference/`, ADR 0005) and uses typed objects from `k8s.io/api`. Both must
describe the **same Kubernetes minor version**. The per-cluster `--kubernetes-version` flag
only changes `/version` and node `kubeletVersion`, not schemas.

## Steps

1. Pick the target: a released `kindest/node:vX.Y.Z` image and matching
   `k8s.io/{api,apimachinery,client-go} v0.Y.Z` (same minor; latest patch).
2. Reference cluster:

```bash
export KUBECONFIG=$PWD/.kwoi-ref.kubeconfig   # never change the user's ~/.kube/config
kind delete cluster --name kwoi-ref     # only the reference cluster; never kwoi-mgmt unless asked
# If kind has not published kindest/node:vX.Y.Z yet, build it from the release binaries:
#   kind build node-image --type release vX.Y.Z --image kindest/node:vX.Y.Z
kind create cluster --name kwoi-ref --image kindest/node:vX.Y.Z --wait 120s
KUBECONTEXT=kind-kwoi-ref scripts/capture-reference.sh
git diff --stat internal/resources/reference/
```

3. Libraries (lockstep):

```bash
go get k8s.io/api@v0.Y.Z k8s.io/apimachinery@v0.Y.Z k8s.io/client-go@v0.Y.Z
go mod tidy && go build ./...
```

4. Fix catalog drift. `resources.DefaultCatalog()` fails at startup if a served resource is
   missing from discovery or from client-go's scheme. Check:
   - removed/renamed resources or versions in `supported` (`internal/resources/catalog.go`);
   - new subresources you may want to implement (only listed ones are advertised);
   - generation semantics of new/changed types (compare `metadata.generation` on create
     against the reference cluster);
   - defaulting changes visible in `tests/compatibility` (`internal/resources/defaults.go`).
5. Update pins: `.github/workflows/ci.yaml` (node image, kind `version`, etcd image),
   `Makefile` (`REF_K8S`), `scripts/benchmark-etcd.sh`, the `Dockerfile` Go image, README/doc
   mentions of the reference version (`docs/compatibility.md` header, `PROGRESS.md`).
6. Validate:

```bash
make fmt vet build && go test -count=1 -race ./...
make test-compatibility     # all scenarios must match the new reference cluster
```

7. Record the change: `docs/compatibility.md` (reference version, last run result),
   `PROGRESS.md`. A new ADR is only needed if the approach changes.

## Pitfalls

- Do not hand-edit files in `internal/resources/reference/`; always recapture.
- DaemonSet/StatefulSet revision hashes depend on k8s.io/api's types: re-observe the fixtures in
  `internal/simulation/{daemonset,statefulset}_test.go` on the new kind version.
- The OpenAPI documents are filtered/pruned at startup; new groups only appear if their
  resources are added to `supported`.
- kubectl newer than the reference server is fine; much older kubectl may lack features
  the tests use (`--subresource`, `--server-side`).
