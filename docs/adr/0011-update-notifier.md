# ADR 0011: CLI update notice from the GitHub releases redirect, once a day

Status: Accepted (2026-12-22)

## Context
Users of released binaries should learn about new versions and how to upgrade, as the gh and
claude CLIs do, without slowing commands down, without contacting anything on every run and
without disturbing scripts, CI or the long-running server.

## Decision
- `internal/update` reads the latest tag from the redirect of
  `https://github.com/la-agentic-projects/kwoi/releases/latest` (HEAD request, redirect not
  followed): no API token, no API rate limit, the same mechanism as `scripts/install.sh`.
- At most one check per 24 h, cached in the user cache directory
  (`<UserCacheDir>/kwoi/update-check.json`, atomic write). A failed check is cached as well, so
  offline machines do not retry on every run.
- The check starts in the background before the command; afterwards the CLI waits at most 1 s
  for it and otherwise uses the cached result. The notice goes to stderr, also after a failed
  command, help (`kwoi`) and `--version`. It is wired in `main()` around `Execute()`, not in
  cobra's persistent pre/post-run hooks: cobra skips those for help, `--version` and failed
  commands, so v0.2.0 and v0.3.0 showed the notice only after successful commands and, when a
  command failed fast, exited before the check had written its cache (fixed 2026-12-23).
- Upgrade hint by install method: binary resolved into a Homebrew `Caskroom/kwoi/` →
  `brew update && brew upgrade --cask kwoi` (Homebrew refreshes taps before `upgrade` only once
  a day, so right after a release a plain upgrade reports "already installed"); otherwise the install script, with `KWOI_INSTALL_DIR` set to the
  binary's directory unless it is `/usr/local/bin`.
- Off for `kwoi serve` and shell completion, development and snapshot builds (versions with
  pre-release or build metadata, `dev`), when `CI` is set, when stderr is not a terminal, and
  with `KWOI_NO_UPDATE_NOTIFIER` set.

## Rejected
- GitHub REST API (`/repos/…/releases/latest`): 60 unauthenticated requests per hour and IP,
  which shared CI runners and offices exhaust.
- Checking on every invocation or blocking until the check completes: network latency on
  every command.
- Self-update of the binary: conflicts with Homebrew's ownership of cask installs and needs
  write access to the install directory.

## Consequences
Released binaries contact github.com once a day unless disabled; this is documented in
docs/install.md. The first version with the notice is v0.2.0, so v0.1.x installs are not notified.
