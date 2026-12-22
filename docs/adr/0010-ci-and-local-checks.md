# ADR 0010: Local checks with pre-commit, CI per push, packaging only when it changes

Status: Accepted (2026-12-22)

## Context
Every push ran all jobs, including a GoReleaser dry run, a Docker build and a ~10-minute macOS
job, also for documentation-only changes. Formatting and vet failures were only found in CI.

## Decision
- **Local hooks** with the pre-commit framework (`.pre-commit-config.yaml`, `make hooks`):
  merge-conflict markers, YAML, large files, private keys, shebang/executable consistency,
  actionlint, gofmt, `go mod tidy -diff` and `go vet` before each commit (~5 s); unit tests
  (`go test ./internal/...`, ~2 s) before each push. External hook repositories are pinned by
  commit SHA (`# frozen: <tag>`).
- **`ci.yaml`** runs once per push to `main` or pull request: the same pre-commit hooks, build,
  tests, race tests, benchmark smoke and the kind compatibility comparison. Changes that touch
  only documentation (`**.md`, `docs/`, `tasks/`, `.agents/`, `LICENSE`, `Casks/`) skip it. A
  newer push cancels the running workflow of the same branch.
- **`packaging.yaml`** (ADR 0009) runs only when packaging inputs change (`.goreleaser.yaml`,
  `Dockerfile`, `go.mod`, `scripts/install.sh`, `scripts/test-homebrew-cask.sh`, the packaging
  and release workflows) or by hand.
- **`release.yaml`** publishes only for tags `v*`.

## Rejected
- Plain `.git/hooks` scripts or `core.hooksPath`: no pinned third-party checks, no shared
  install/update command, and CI could not run the identical set as easily.
- Running the full test and race suites in a pre-commit hook: too slow for every commit; CI
  covers them.
- Packaging checks on every push: they validate files that rarely change.

## Consequences
Hooks are opt-in per clone (`make hooks`); CI runs them anyway, so skipping them only delays
the failure. A docs-only push leaves no CI run for that commit.
