# Contributing

- Read AGENTS.md (engineering rules) and SPECIFICATION.md (requirements).
- Pick the next eligible task from PROGRESS.md / ROADMAP.md.
- Keep changes small; add tests with the change; run `make fmt vet test test-race`.
- API behavior changes: update docs/compatibility.md and, when possible, add a scenario to
  `tests/compatibility` (compared against a real kind cluster).
- Performance claims must come from measurements committed under docs/benchmarks/.
- Significant design decisions get an ADR in docs/adr/.
