# Testing with KWOI

What KWOI is good for, how to read its results, and where it differs from real clusters.

## When to use KWOI

KWOI fits when one controller manages many clusters through the Kubernetes API.

| Fit | Use case |
|---|---|
| ✅ Great | Scaling GitOps hubs such as Argo CD, Flux, or Sveltos in centralized agent mode |
| ✅ Great | Testing your own multi-cluster operators, locally or in CI |
| ✅ Great | Comparing versions, sharding and settings under the same load |
| 🟡 Partial | Capacity planning: calibrate against real control planes first |
| 🟡 Partial | MultiKueue: worker admission must be simulated |
| 🟡 Partial | Crossplane: only providers that target Kubernetes clusters |
| ❌ Not a fit | Checking whether your application works |
| ❌ Not a fit | Tools that need agents running inside each cluster |
| ❌ Not a fit | Real network, storage or runtime performance |
| ❌ Not a fit | Single-cluster tests: use kind or KWOK |

## KWOK and KWOI at scale

Use KWOK when exact API server behavior matters or when 10 to 50 clusters are enough. Use KWOI
when the number of clusters is the problem.

Measured on one MacBook (47 GiB container VM), Argo CD without limits deploying podinfo alone, or podinfo with kube-prometheus-stack, External Secrets and cert-manager ("4 apps"), to every cluster through ApplicationSets ("VM full" = less than 4 GiB left):

| | KWOK | KWOI |
|---|---|---|
| Memory per spoke cluster, 1 app / 4 apps | ~325 MiB / ~950 MiB | ~1.3 MiB / ~7 MiB live heap |
| Clusters reached, 1 app (podinfo) | 100 (105: VM full) | 3,000 (4,000: VM full) |
| Clusters reached, 4 apps | emergency stop at 34 | 100, all 400 Applications Synced |
| First limit | spoke API servers | the Argo CD controller (26 GiB at 3,000 clusters with 1 app) |

![Most clusters on one MacBook by applications per cluster, KWOK vs KWOI](benchmarks/kwok-vs-kwoi.svg)

Details, Argo CD sizing (OOMKilled points, sharding) and deviations: [docs/benchmarks/kwok-comparison.md](benchmarks/kwok-comparison.md). The same clusters managed by Argo CD, Flux and Sveltos, with resources per 10 clusters: [docs/benchmarks/gitops-comparison.md](benchmarks/gitops-comparison.md).

## What the results mean

**KWOI helps you find what breaks first. It does not prove that production will hold.**

- **Pods never run.** `Running` and `Healthy` are simulated status. No image is pulled and no process starts.
- **The hub is real.** Memory, queues and errors of the controller under test are real measurements.
- **Object count matters as much as cluster count.** 50 full clusters can be harder on a hub than 1,000 empty ones.
- **Latency is optimistic.** An in-memory API can answer faster than a real cluster.

## Recommended test workflow

1. Run the controller under test in a real cluster, for example kind.
2. Run the same test against about 20 KWOK clusters and 20 KWOI clusters.
3. Compare memory, reconcile time and API calls on the hub.
4. If the numbers match closely, scale KWOI up until something breaks.
5. Confirm the bottleneck on a few real clusters.

Run KWOI on a separate machine or set resource limits, so it does not compete with the hub for CPU and memory.

## Limitations

KWOI is a test simulator, not a Kubernetes distribution:

- no RBAC (any valid cluster token is admin)
- no admission webhooks
- no schema validation for custom resources
- no container execution, logs and exec are not real
- Jobs complete (or fail, with `--pod-failure-rate` or the `pod-failure` scenario) after
  `--job-pod-duration`, so Argo CD hooks and Helm hook Jobs finish, but their commands do not run.
  Charts that rely on what a Job produces, e.g. certificates or Secrets, must be adapted.
  Example kube-prometheus-stack: turn off the admission-webhook certgen Job
  (`prometheusOperator.admissionWebhooks.enabled=false`, `patch.enabled=false`, `tls.enabled=false`);
  see [examples/argocd/stack/applicationsets.yaml](../examples/argocd/stack/applicationsets.yaml)
- Volumes are simulated: PersistentVolumeClaims are bound without PersistentVolume objects,
  and nothing is stored in them

See [docs/compatibility.md](compatibility.md) for details.
