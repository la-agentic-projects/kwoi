---
name: dep-updates
description: Plan and apply Go dependency updates for KWOI, including advisory-driven bumps, Trivy/govulncheck validation, k8s.io lockstep rules and supply-chain review. Use when the user asks to update dependencies, fix vulnerability alerts, refresh modules, or run dependency vulnerability scans.
---

# Dependency updates

KWOI is a single Go module (`go.mod`, module `kwoi.dev/kwoi`). It embeds Kubernetes discovery
and OpenAPI data captured from a real cluster, so **Kubernetes library versions are coupled to
that reference data** (see `k8s-version-bump`).

## Quick start

1. Scan from the project root (containerized Trivy, pinned by digest; do not install Trivy locally):

```bash
docker run --rm -v "$PWD:/src" -w /src \
  aquasec/trivy@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36 \
  fs --scanners vuln --quiet .          # aquasec/trivy:0.77.0
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

`govulncheck` reports only vulnerabilities reachable from KWOI code, including Go standard
library issues that are fixed by a newer Go toolchain (raise `go`/`toolchain` in `go.mod` and
the `golang:` base image in `Dockerfile` together).

2. Triage each finding:
   - `Actionable`: fixed version exists and fits the constraints below.
   - `Blocked`: fix needs a k8s.io minor bump, a Go version KWOI cannot use yet, or a refactor
     the user did not ask for.
   - `No fix available`: upstream has no patched release.
3. Apply targeted upgrades, rerun the scans, report what remains in the PR/chat (do not create
   standing residual-risk documents unless asked).

## KWOI-specific rules

- **Dependabot** (`.github/dependabot.yml`) opens nightly PRs that follow these rules (k8s.io
  core grouped, patch only; modules that follow client-go ignored; no golang minor). Review them like a manual bump: supply-chain review
  and the validation below; a k8s.io minor stays a `k8s-version-bump` task.

- **k8s.io lockstep.** `k8s.io/api`, `k8s.io/apimachinery`, `k8s.io/client-go`,
  `k8s.io/apiextensions-apiserver`, `k8s.io/apiserver` and `k8s.io/component-base` must have the
  same version (`v0.<minor>.<patch>`). Patch bumps within the current minor are routine.
  A **minor** bump changes the emulated Kubernetes API surface: use the `k8s-version-bump`
  skill instead (reference data must be recaptured).
- `k8s.io/kube-openapi`, `sigs.k8s.io/structured-merge-diff/v6`, `sigs.k8s.io/json`,
  `github.com/google/gnostic-models` and `gopkg.in/evanphx/json-patch.v4` follow what
  client-go/apimachinery require; do not pin them independently unless a security fix needs
  it, and then verify server-side apply and OpenAPI tests (below).
- `golang.org/x/net` provides the HTTP/2 server (`internal/apiserver/server.go`); after bumping
  it, run the integration tests (watches stream over HTTP/2).
- Never edit `go.sum` manually; run `go mod tidy`.
- Prefer `go get module@version` for the specific module over blanket `go get -u ./...`.

## Supply-chain review

For each module whose version changes, have a sub-agent (read-only) review the release notes
and the module diff (`go mod download -json module@old module@new`, compare directories) for:
typosquats, maintainer churn, new `init()` side effects, unexpected build tags or generated
code, obfuscation, new network/process/filesystem/credential access, unexplained new
transitive dependencies. Keep all `go.mod`/`go.sum` edits in one coordinating agent.

## Validation (all must pass)

```bash
go mod tidy && make fmt vet build
go test -count=1 -race ./...
go test -count=1 -run 'OpenAPI|Negotiate' ./internal/apiserver/       # OpenAPI loading/protobuf
go test -count=1 -run 'ServerSideApply|CustomResources|Watch' ./tests/integration/
make test-compatibility        # kind reference comparison (creates kind cluster kwoi-ref)
make docker-build              # Dockerfile base image must satisfy go.mod's go version
```

Re-run Trivy and govulncheck and confirm the actionable findings are gone.
If `x/net`, apimachinery or client-go changed, also run the Argo CD scenarios when the e2e
environment exists (`gitops-e2e` skill).

## Execution notes

- Do not commit unless the user asks. Commit messages end with the repository's attribution
  convention if one is configured.
- Summarize in the PR/chat: findings, affected code paths (govulncheck call traces), versions
  changed, supply-chain review result, tests run.
