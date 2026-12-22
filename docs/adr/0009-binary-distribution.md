# ADR 0009: Binary releases with GoReleaser, Homebrew cask in this repository, install script

Status: Accepted (2026-12-22)

## Context
Users need the `kwoi` binary without a Go toolchain, on Linux and macOS (amd64, arm64), via
Homebrew or a one-line install, and should be able to verify what they download. Releases must
not need extra infrastructure, paid accounts or secrets beyond the repository's `GITHUB_TOKEN`.

## Decision
- **Build and publish:** GoReleaser (`.goreleaser.yaml`), run by `.github/workflows/release.yaml`
  only for tags `v*`. Archives `kwoi_<version>_<os>_<arch>.tar.gz` plus `checksums.txt`;
  `main.version` is set from the tag.
- **Provenance:** `actions/attest-build-provenance` signs SLSA build provenance for every archive
  in `checksums.txt` (Sigstore, keyless); verify with `gh attestation verify`.
- **Homebrew:** GoReleaser generates a cask (`homebrew_casks`; its `brews` formula support is
  deprecated) and commits it to `Casks/kwoi.rb` on `main` of this repository, which is the tap:
  `brew tap la-agentic-projects/kwoi <repo URL>`, `brew trust …` (Homebrew ≥ 7 loads casks only
  from trusted taps), `brew install --cask kwoi`.
- **macOS signing:** binaries are not notarized (needs a paid Apple Developer ID). Go ad-hoc
  signs darwin/arm64 binaries, so they run; the cask removes the quarantine flag in a
  `postflight_steps` block of Homebrew's declarative InstallSteps DSL (`run "/usr/bin/xattr" …
  "{{staged_path}}/kwoi"`; Ruby `system_command`/`#{staged_path}` is rejected by Homebrew 7).
  `install.sh` downloads with curl, which sets no quarantine flag.
- **Install script:** `scripts/install.sh` (POSIX sh) resolves the latest tag from the
  `releases/latest` redirect (no API token or rate limit), verifies the SHA-256 against
  `checksums.txt` and installs to `/usr/local/bin`, else `~/.local/bin` (`KWOI_VERSION`,
  `KWOI_INSTALL_DIR`).
- **Packaging checks:** `.github/workflows/packaging.yaml` dry-runs GoReleaser, installs the
  snapshot with `install.sh` and installs the generated cask with `scripts/test-homebrew-cask.sh`
  on macOS (catches casks Homebrew refuses, e.g. the v0.1.0 install-steps defect).

## Rejected
- Separate tap repository `homebrew-kwoi`: needs a token with write access to a second
  repository; would avoid cloning this repository (~74 MB) on `brew tap` and the explicit tap
  URL. Revisit if the clone size becomes a problem.
- Homebrew formula: deprecated in GoReleaser in favour of casks.
- Apple notarization now: paid account and secrets; only browser downloads of the archives
  would benefit. Revisit when that use case matters.
- `go install` as the main path: the module path `kwoi.dev/kwoi` must resolve, and users would
  need Go.

## Consequences
- The release bot commits `Casks/kwoi.rb` to `main` after every release: pull before working.
- The macOS cask test runs on `macos-15-intel` because hosted arm64 runners were not acquired
  within 15 minutes (2026-12-22); Homebrew no longer supports Intel macOS and GitHub drops the
  Intel runners in 2027, so the job must move back to arm64.
