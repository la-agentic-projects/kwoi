# Testing with KWOI

How to read KWOI results and how to fit KWOI into a test plan. Use cases, the KWOK comparison
and limitations are in the [README](../README.md#when-to-use-kwoi).

## What the results mean

**KWOI helps you find what breaks first. It does not prove that production will hold.**

- **Pods never run.** `Running` and `Healthy` are simulated status. No image is pulled and no process starts.
- **The hub is real.** Memory, queues and errors of the controller under test are real measurements.
- **Object count matters as much as cluster count.** 50 full clusters can be harder on a hub than 1,000 empty ones.
- **Latency is optimistic.** An in-memory API can answer faster than a real cluster.

## Realistic clusters (seed profiles)

New simulated clusters are small. Real clusters carry operator CRDs and hundreds of
objects, and for a management plane such as Argo CD, large CRD schemas cost more than
anything else ([measured](benchmarks/argocd-load.md)). A seed profile gives every new cluster
the objects of your real clusters:

```bash
# CRDs of the charts your clusters run, e.g. kube-prometheus-stack and cert-manager
mkdir -p profiles/ops
helm template kps prometheus-community/kube-prometheus-stack --include-crds \
  | yq 'select(.kind == "CustomResourceDefinition")' > profiles/ops/kps-crds.yaml
helm template cm jetstack/cert-manager --set crds.enabled=true \
  | yq 'select(.kind == "CustomResourceDefinition")' > profiles/ops/cert-manager-crds.yaml
# objects exported from a real cluster work too (server-set metadata is dropped)
kubectl get configmaps,secrets -n my-app -o yaml > profiles/ops/my-app.yaml

kwoi serve --seed-profile ops=profiles/ops &
kwoi create clusters --replicas 500 --seed-profile ops
```

- Files and directories are read recursively (`*.yaml`, `*.yml`, `*.json`). Namespaces and CRDs
  are created first, missing namespaces are added, and objects without a namespace go to
  `default`.
- The server applies the profile once at startup to check it; a broken profile stops it.
- The profile is applied again after `kwoi reset cluster` and when a cluster is restored after a
  restart. In a Simulation file: `spec.seedProfiles: {ops: [profiles/ops]}` and
  `spec.clusters.seedProfile: ops`.
- Real clusters also change all the time. `kwoi simulate churn --updates-per-second 1` adds
  that: ConfigMap updates, node Lease renewals or node status heartbeats, for as long as the test
  needs them.
- Cost: every cluster stores its own copy. 16 operator CRDs plus 200 ConfigMaps added about
  2 MiB per cluster and 86 ms to its creation ([ADR 0028](adr/0028-seed-profiles.md)).

## Recommended test workflow

1. Run the controller under test in a real cluster, for example kind.
2. Run the same test against about 20 KWOK clusters and 20 KWOI clusters.
3. Compare memory, reconcile time and API calls on the hub.
4. If the numbers match closely, scale KWOI up until something breaks.
5. Confirm the bottleneck on a few real clusters.

Run KWOI on a separate machine or set resource limits, so it does not compete with the hub for CPU and memory.
