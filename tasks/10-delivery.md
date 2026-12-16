# Task 10: Delivery

## Objective
Buildable, documented, CI-validated project.

## Scope
Makefile, multi-stage Dockerfile, GitHub Actions CI, README quick start, CONTRIBUTING,
LICENSE (Apache-2.0), kind deployment manifests, examples.

## Dependencies
01 (start), 08 (finalize).

## Relevant requirements
§22, §23, §28.

## Acceptance criteria
`make build test` passes locally; `make docker-build` builds; README quick start executed.

## Required tests
CI runs fmt/vet/test/race.

## Validation commands
`make build test test-race docker-build`

## Expected deliverables
Makefile, Dockerfile, .github/workflows/ci.yaml, README.md, deploy/.

## Non-goals
Publishing images or releases.
