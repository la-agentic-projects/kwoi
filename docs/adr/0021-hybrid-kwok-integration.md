# ADR 0021: Hybrid profile "KWOK integration" (evaluated: go, opt-in per node)

Status: Accepted (2026-12-23, task 24); implemented in task 29 (docs/hybrid.md)

## Context
SPECIFICATION §24 lists KWOK integration. KWOK's controller simulates kubelets for nodes
selected by annotation, driven by Stage resources; KWOI already offers a KWOK-compatible
subset of Stages as lifecycle rules without the dependency (ADR 0015). Integration means
running the real KWOK controller against a simulated cluster for nodes the user wants KWOK
to drive (exact KWOK stage behavior, node heartbeats with leases, KWOK's chaos stages).

## Experiment (2026-12-23)
`registry.k8s.io/kwok/kwok:v0.8.0` against a simulated cluster with
`--manage-nodes-with-annotation-selector=kwok.x-k8s.io/node=fake`:
- Without `--config` KWOK v0.8 exits (`no stages found`); with the upstream stages
  `node/fast/node-initialize`, `node/heartbeat-with-lease`, `pod/fast/{pod-ready,pod-complete,
  pod-delete}` it runs without errors against the KWOI API.
- A node `kwok-node-0` with the annotation got a Lease in `kube-node-lease` that KWOK renewed
  (`renewTime` advancing), and three pods of a Deployment pinned to it became Running with
  pod IPs `10.0.0.1–3` (KWOK's pod CIDR; KWOI uses `10.244.x`).
- **Conflict**: KWOI's own simulation also took the node over: its status shows KWOI's
  `osImage` ("KWOI simulated node") and InternalIP `172.18.0.2`, which also ended up as the pods'
  `hostIP`. KWOI simulates every node and every bound pod in a cluster, so both simulators
  write the same objects.

## Decision
Go, as an opt-in per node: KWOI leaves nodes that carry the KWOK annotation
(`kwok.x-k8s.io/node`) and pods bound to them entirely to KWOK (no node status, no pod
lifecycle, no node-failure rules), and keeps simulating all other nodes. One KWOK controller
per simulated cluster that uses it; KWOK is never required (AGENTS.md §2), and KWOI's built-in
lifecycle rules remain the scalable path.

## Consequences
- Task 29 implements the exclusion with tests and documents running KWOK against a simulated
  cluster, with the stage set above.
- KWOK needs `leases` and `events`, which KWOI serves.
