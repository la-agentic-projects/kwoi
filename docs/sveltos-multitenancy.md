# Sveltos multi-tenancy with KWOI (measured 2026-12-23)

Does Sveltos keep tenants apart, and at which layer? A reproducible lab with two tenants,
simulated clusters from KWOI for the many clusters, and real kind clusters where RBAC in the
managed cluster has to be enforced (KWOI has no RBAC).

```bash
SVELTOS_LICENSE_FILE=/path/sveltos-license.yaml scripts/sveltos-multitenancy.sh setup
scripts/sveltos-multitenancy.sh test     # PASS / FAIL / BLOCKED per check
scripts/sveltos-multitenancy.sh audit    # Secrets read per pod, from the kube-apiserver audit log
scripts/sveltos-multitenancy.sh down
```

The license (Secret `sveltos-license` in `projectsveltos`, feature `AgentGrouping`) is only
needed because the lab uses agent grouping; it is read from a file outside the repository.
Manifests: [examples/sveltos/multitenancy/](../examples/sveltos/multitenancy/).

## Setup

```mermaid
flowchart LR
  subgraph mgmt["kind kwoi-mt: management cluster, audit log on"]
    direction TB
    subgraph sv["namespace projectsveltos"]
      ctrl["Sveltos controllers<br>addon-controller, classifier, ..."]
      agents["grouped sveltos-agents<br>5 clusters each, per namespace"]
    end
    subgraph ta["namespace tenant-a"]
      saa["ServiceAccount admin<br>Role: profiles, configmaps"]
      ka["10 SveltosClusters ta-*<br>KWOI"]
    end
    subgraph tb["namespace tenant-b"]
      sab["ServiceAccount admin"]
      kb["10 SveltosClusters tb-*<br>KWOI"]
      rb["SveltosCluster real-b"]
    end
    subgraph pf["namespace platform"]
      sh["SveltosCluster shared"]
      rr["RoleRequests<br>ClusterProfile for namespaces"]
    end
    vap["ValidatingAdmissionPolicy<br>tenant profiles need own SA labels"]
    kwoi["KWOI pod"]
  end
  realb["kind kwoi-mt-b<br>owned by tenant-b"]
  shared["kind kwoi-mt-shared<br>namespaces tenant-a, tenant-b"]

  ka --> kwoi
  kb --> kwoi
  rb --> realb
  sh --> shared
```

| Part | Purpose |
|---|---|
| Sveltos 1.19.0, agentless, `agent-clusters-per-instance=5` | as in the grouping experiment ([sveltos.md](sveltos.md)) |
| tenant-a, tenant-b: ServiceAccount `admin`, Role in its namespace (Profiles, ConfigMaps, read SveltosClusters/ClusterSummaries), ClusterRole for ClusterProfiles and `get namespaces` | tenant admins as Sveltos describes them |
| ValidatingAdmissionPolicy `tenant-profile-labels` | a tenant's (Cluster)Profile must carry `projectsveltos.io/serviceaccount-name/-namespace` of the tenant itself; without the labels Sveltos treats a profile as a platform-admin profile |
| 10 KWOI clusters per tenant, registered by the platform in the tenant namespace | full isolation, many clusters |
| `real-b` (kind, in tenant-b) and RoleRequests `tenant-{a,b}-clusters` (selector `tenant`) | full isolation on a cluster that enforces RBAC |
| `shared` (kind, in platform), RoleRequests `tenant-{a,b}` with a Role in the tenant's namespace there | tenants sharing a cluster |
| kube-apiserver audit log (Secrets, tenant actions) | what components and tenants actually read |

Tenant actions in the test use a token of the tenant's ServiceAccount (not admin
impersonation), so RBAC and the admission policy see the tenant.

## Results

`scripts/sveltos-multitenancy.sh test`: 21 PASS, 0 FAIL, 1 BLOCKED.

**Layer 1, management cluster (what a tenant admin can do)**

| Check | Result |
|---|---|
| tenant-a reads Secrets of tenant-b / its own kubeconfig Secrets | no / no |
| tenant-a creates a Profile in tenant-b | Forbidden (RBAC) |
| Profile in tenant-a with a selector that matches all 21 tenant clusters | ClusterSummaries for the 10 tenant-a clusters only, none in tenant-b |
| ClusterProfile of tenant-a referencing a ConfigMap of tenant-b | Failed: `configmaps "app-b" is forbidden: User "system:serviceaccount:tenant-a:admin" cannot get ...` (Sveltos reads as the tenant) |
| ClusterProfile of tenant-a without the labels / with tenant-b's labels | denied by the ValidatingAdmissionPolicy |
| tenant-b deploys to its real cluster with a Profile | Provisioned, ConfigMap present |
| tenant-a ClusterProfile (own labels) selecting tenant-b's real cluster | Failed: no credentials for that cluster (`no configuration has been provided`, tenant-a has no RoleRequest there); tenant-b's ConfigMap untouched |
| tenant-a deploys to its own **simulated** clusters | **BLOCKED**: the RoleRequest fails with `the server could not find the requested resource`; it needs the TokenRequest API (`serviceaccounts/token`), which KWOI does not serve |

**Layer 2, shared real cluster (what a tenant can do in a managed cluster)**

| Check | Result |
|---|---|
| `tenant-a--admin` (created by the RoleRequest) may create ConfigMaps in tenant-a / tenant-b / Namespaces | yes / no / no |
| tenant-a deploys into its namespace | Provisioned, ConfigMap present |
| tenant-a deploys into tenant-b | Failed: `namespaces "tenant-b" is forbidden: User "system:serviceaccount:tenant-a:tenant-a--admin" ...`; nothing written |

**Layer 3, Sveltos components (audit log, `scripts/sveltos-multitenancy.sh audit`)**

| Component | Permission | Secrets actually read |
|---|---|---|
| each grouped `sveltos-agent` instance | ServiceAccount `sveltos-agent-manager`, shared by all instances, ClusterRoleBinding: may read Secrets everywhere | exactly the kubeconfigs of its 5 members (e.g. `tenant-a/ta-00000..00004-sveltos-kubeconfig`) and `projectsveltos/sveltos-license` |
| addon-controller, classifier-manager, sc-manager, event-manager, hc-manager, access-manager | own ServiceAccounts, cluster-wide | one `watch` on all Secrets of the cluster (informer cache) |

drift-detection-manager did not run: the lab's profiles use `syncMode: Continuous`.

## What this means

- **Between tenant admins the isolation holds**, enforced by Kubernetes: RBAC in the management
  cluster, Sveltos reading referenced objects as the tenant, credentials only where a
  RoleRequest grants them, and RBAC in the managed cluster.
- **It depends on the platform setting it up correctly.** Without an admission policy like
  `tenant-profile-labels`, a tenant allowed to create ClusterProfiles can create one without
  the labels, and Sveltos deploys it with its own permissions (documented by Sveltos; the lab
  checks that the policy blocks it, not the unprotected case).
- **The Sveltos components are not tenant-isolated.** The controllers watch every Secret, and
  all agent instances share one identity that may read every Secret. The agents read only
  their own members' kubeconfigs, but that is behavior, not an enforced boundary. Whoever
  controls namespace `projectsveltos` controls all tenants.
- **KWOI**: simulated clusters cover the management-side checks at scale. Checks that need RBAC
  in the managed cluster need real clusters (KWOI accepts every valid token as admin), and
  tenant credentials through RoleRequest need the TokenRequest API, which KWOI does not serve
  yet.
