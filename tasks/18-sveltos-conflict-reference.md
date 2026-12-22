# Task 18: Verify the Sveltos policyRefs conflict against a real cluster

## Objective
Determine whether the conflict seen in task 11 is Sveltos behavior or a KWOI defect. The
conflict appears when a ClusterProfile's `policyRefs` switch from one ConfigMap to another
deploying the same resources (`SVELTOS_UPDATE=spec`).

## Scope
- Register the kind reference cluster `kwoi-ref` (real kube-apiserver) as a SveltosCluster in
  the management cluster, next to one simulated cluster.
- Run the same sequence on both: ClusterProfile with ConfigMap A (Namespace + Deployment),
  wait Provisioned, switch `policyRefs` to ConfigMap B with the same resources.
- Compare ClusterSummary status and the deployed resources' annotations.
- If behavior differs: reproduce at API level, fix KWOI (api-compatibility skill), add a
  compatibility scenario.

## Dependencies
11.

## Relevant requirements
AGENTS.md §9 (compare against a real reference cluster), SPECIFICATION §17.

## Acceptance criteria
Same observable outcome on real and simulated cluster, or a KWOI fix with a regression test.
Result recorded in docs/sveltos.md (replacing "not yet verified").

## Required tests
`TestSveltosPolicySwitchReference` in tests/e2e (skips when `kwoi-ref` is absent), or a
documented manual reproduction if the reference cluster cannot be reached from the
management cluster.

## Validation commands
```bash
make test-compatibility   # creates kwoi-ref if missing
scripts/e2e-argocd.sh test -run 'TestSveltosPolicySwitchReference$'
```

## Expected deliverables
Test, docs/sveltos.md update, PROGRESS.md open point closed.

## Non-goals
Changing Sveltos conflict detection.
