# Development

Contributions are written by AI coding agents only; see [CONTRIBUTING.md](../CONTRIBUTING.md).

```bash
make hooks                # once: git hooks via pre-commit (checks on commit, unit tests on push)
make test                 # unit + integration (real HTTPS server, client-go, kubectl)
make test-race
make test-compatibility   # compare against a kind cluster
make benchmark            # simulator-only scenarios -> docs/benchmarks/results
make docker-build
make release-snapshot     # local dry run of the release (GoReleaser) -> dist/
scripts/test-homebrew-cask.sh   # install the generated cask from dist/ (macOS, Homebrew)
make demos                # re-record docs/demo/*.gif (VHS; gitops.gif needs scripts/e2e-argocd.sh setup)
```

CI (`.github/workflows/`): `ci.yaml` runs the pre-commit hooks, tests, race tests and the kind
compatibility check once per push to `main` or pull request, and skips documentation-only
changes. `packaging.yaml` dry-runs the release (GoReleaser snapshot, `install.sh`, Homebrew
cask, Docker image) only when packaging files change, or by hand.

Dependency updates: Dependabot (`.github/dependabot.yml`) opens pull requests every night at
02:00 Europe/Berlin for Go modules, GitHub Actions and the Dockerfile base images; they run the
same CI. k8s.io/api, apimachinery and client-go come as one grouped PR with patch bumps only
(a minor bump changes the emulated Kubernetes version, see the `k8s-version-bump` skill); modules
that follow client-go (kube-openapi, structured-merge-diff, sigs.k8s.io/json, gnostic-models,
json-patch.v4) get no own updates, and the golang image keeps the Go minor of `go.mod`.

Releases: only pushing a tag `v*` publishes a version, via `.github/workflows/release.yaml`. GoReleaser builds
Linux/macOS binaries for amd64 and arm64, publishes a GitHub release with `checksums.txt` and
commits the Homebrew cask `Casks/kwoi.rb` to `main`.

Project process and status: [AGENTS.md](../AGENTS.md), [ROADMAP.md](../ROADMAP.md),
[PROGRESS.md](../PROGRESS.md).

Design: [ARCHITECTURE.md](../ARCHITECTURE.md), decisions in [adr/](adr/).
