# Installation

Release binaries exist for Linux and macOS, amd64 and arm64.

## Homebrew

```bash
brew tap la-agentic-projects/kwoi https://github.com/la-agentic-projects/kwoi
brew trust la-agentic-projects/kwoi            # Homebrew ≥ 7 only loads casks from trusted taps
brew install --cask kwoi
```

Upgrade: `brew update && brew upgrade --cask kwoi`.

## Install script

```bash
curl -fsSL https://raw.githubusercontent.com/la-agentic-projects/kwoi/main/scripts/install.sh | sh
```

The script verifies the SHA-256 checksum. `KWOI_VERSION=v0.3.2` pins a release,
`KWOI_INSTALL_DIR` overrides the target (default `/usr/local/bin`, else `~/.local/bin`).

## From source

Go ≥ 1.26:

```bash
make build        # -> bin/kwoi
make build-etcd   # -> bin/kwoi-etcd, with the etcd storage profile (storage-etcd.md)
```

## Container image

`deploy/kwoi.yaml` runs KWOI in a Kubernetes cluster (built with `make docker-build`; the
[GitOps setup](gitops.md) uses it). It sets `GOMEMLIMIT` from the container's memory limit;
see [benchmarks/profiling.md §7](benchmarks/profiling.md#7-process-memory-vs-live-heap-soft-memory-limit-measured-2026-12-23)
for how to size it.

## Update notice

When a newer release exists, `kwoi` prints a short notice after a command (also after errors,
help and `--version`) with the matching upgrade command (`brew update && brew upgrade --cask kwoi`
or the install script). It checks GitHub at most once a day, never for `kwoi serve`,
development builds, CI or non-interactive output; turn it off with `KWOI_NO_UPDATE_NOTIFIER=1`.

## Verifying a release

Release archives from v0.1.1 on carry signed build provenance (GitHub artifact attestations).
For a downloaded archive:

```bash
gh attestation verify kwoi_<version>_<os>_<arch>.tar.gz -R la-agentic-projects/kwoi
```
