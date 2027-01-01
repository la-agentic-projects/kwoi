# Security policy

KWOI is a **test simulator**, not a Kubernetes distribution. Run it in test and development
environments, never as a production control plane and never with production credentials.

## Supported versions

| Version | Supported |
|---|---|
| latest release (currently 0.6.x) | ✅ |
| `main` | ✅ |
| older releases | ❌ (upgrade first) |

## Reporting a vulnerability

**Do not open a public issue.** Report privately through GitHub:
[Security → Report a vulnerability](https://github.com/la-agentic-projects/kwoi/security/advisories/new).

Please include:

- the KWOI version or commit and how you run it (flags, config, platform);
- the steps to reproduce, ideally a script or `kubectl`/`curl` commands against a real
  `kwoi serve`;
- what an attacker gains (for example access to another cluster's data);
- whether you used AI tools to find or describe the issue (see below).

What happens next (best effort; KWOI is maintained by a small team):

- acknowledgement within **7 days**, a first assessment within **14 days**;
- the fix is developed in a private fork of a
  [GitHub security advisory](https://docs.github.com/en/code-security/security-advisories),
  released, and the advisory published with a CVE where appropriate;
- you are credited in the advisory unless you prefer not to be.

Please give us up to **90 days** before public disclosure, or less once a fix is released.

## Scope

KWOI's security boundary is the isolation between simulated clusters and between clusters and
the management API ([ADR 0006](docs/adr/0006-authentication.md)). In scope, for example:

- one cluster's token, ServiceAccount token or watch reaching another cluster's objects or
  events;
- access to the admin API (`/kwoi/v1`), `/debug/pprof` or a cluster API without a valid token;
- token or credential leaks (logs, error messages, kubeconfig output, the web UI);
- TLS or certificate handling flaws;
- a single client crashing the shared server or exhausting its memory through the
  Kubernetes API (e.g. unbounded requests or watches);
- vulnerabilities in KWOI's release artifacts, Homebrew cask, install script or CI;
- prompt injection in repository content that could make the project's coding agents leak
  secrets or alter releases.

**Not vulnerabilities** (documented behavior, see the README's
[Limitations](README.md#limitations) and [docs/compatibility.md](docs/compatibility.md)):

- no RBAC: every valid token of a cluster is cluster-admin inside that cluster;
- admission webhooks, admission policies and CEL rules are not enforced;
- `/metrics` and the health endpoints are unauthenticated; the web UI has no authentication
  and listens on loopback by default;
- the self-signed CA and tokens kept in memory and shown through the admin API;
- simulated workloads (nothing runs, so "container escapes" do not apply);
- issues in Argo CD, Flux, Sveltos or other tools tested against KWOI (report them upstream),
  and in the end-to-end test setups under `scripts/` and `tests/e2e/`;
- dependency advisories without a reachable code path in KWOI (`govulncheck ./...`);
  Dependabot updates those anyway.

## AI-assisted reports

AI tools are welcome for finding issues, but a human must stand behind every report:

- **Verify and reproduce** the issue against a real KWOI build before reporting. Reports that
  only describe what an AI believes the code does are closed.
- **Disclose** the AI tools you used, and write the report in your own words; keep it short and
  concrete instead of pasting long generated explanations.
- **Agents do not report on their own.** A person reviews and submits every report.
- Fabricated or hallucinated reports lead to a ban
  ([Code of Conduct](CODE_OF_CONDUCT.md)).

Because KWOI's code is written by coding agents, fixes for embargoed issues are developed only
in the advisory's private fork, and vulnerability details are not sent to third-party AI
services beyond what the fix requires.

## Verifying releases

Every release archive has signed SLSA build provenance and is listed in `checksums.txt`:

```bash
gh attestation verify kwoi_<version>_<os>_<arch>.tar.gz -R la-agentic-projects/kwoi
```
