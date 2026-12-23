# Sveltos multi-tenancy with KWOI (measured 2026-12-23)

Does Sveltos keep tenants apart, and at which layer, and how do namespaces, sharding and agent
grouping play together? A reproducible lab with two tenants, simulated clusters from KWOI for
the many clusters, real kind clusters where RBAC in the managed cluster has to be enforced (KWOI
has no RBAC), a second controller shard and drift detection.
[How it all fits together](#how-it-all-fits-together) is the summary.

```bash
SVELTOS_LICENSE_FILE=/path/sveltos-license.yaml scripts/sveltos-multitenancy.sh setup
scripts/sveltos-multitenancy.sh test     # PASS / FAIL per check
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
      ctrl["Sveltos controllers<br>default set + shard-a set"]
      agents["grouped sveltos-agents and<br>drift-detection, 5 clusters each"]
    end
    subgraph ta["namespace tenant-a"]
      saa["ServiceAccount admin<br>Role: profiles, configmaps"]
      ka["10 SveltosClusters ta-*<br>KWOI, 5-9 in shard-a"]
    end
    subgraph tb["namespace tenant-b"]
      sab["ServiceAccount admin"]
      kb["10 SveltosClusters tb-*<br>KWOI, 5-9 in shard-a"]
      rb["SveltosCluster real-b<br>shard-a"]
    end
    subgraph pf["namespace platform"]
      sh["SveltosCluster shared<br>shard-a"]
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
| Sveltos 1.19.0, agentless, `agent-clusters-per-instance=5` (also for the shard-controller's drift-detection and sveltos-agent groups) | as in the grouping experiment ([sveltos.md](sveltos.md)) |
| Annotation `sharding.projectsveltos.io/key: shard-a` on clusters 5-9 of each tenant and on both real clusters | the shard-controller starts a second controller set (`*-shard-a`) for them; the others stay with the default set |
| Profiles with `syncMode: ContinuousWithDriftDetection` | drift-detection instances run, grouped per namespace and shard |
| tenant-a, tenant-b: ServiceAccount `admin`, Role in its namespace (Profiles, ConfigMaps, read SveltosClusters/ClusterSummaries), ClusterRole for ClusterProfiles and `get namespaces` | tenant admins as Sveltos describes them |
| ValidatingAdmissionPolicy `tenant-profile-labels` | a tenant's (Cluster)Profile must carry `projectsveltos.io/serviceaccount-name/-namespace` of the tenant itself; without the labels Sveltos treats a profile as a platform-admin profile |
| 10 KWOI clusters per tenant, registered by the platform in the tenant namespace with hostname routing (`kwoi kubeconfig --routing host`: Sveltos rejects a RoleRequest for a kubeconfig whose server URL has a path) | full isolation, many clusters |
| `real-b` (kind, in tenant-b) and RoleRequests `tenant-{a,b}-clusters` (selector `tenant`) | full isolation on a cluster that enforces RBAC |
| `shared` (kind, in platform), RoleRequests `tenant-{a,b}` with a Role in the tenant's namespace there | tenants sharing a cluster |
| kube-apiserver audit log (Secrets, tenant actions) | what components and tenants actually read |

Tenant actions in the test use a token of the tenant's ServiceAccount (not admin
impersonation), so RBAC and the admission policy see the tenant.

## Results

`scripts/sveltos-multitenancy.sh test`: 34 PASS, 0 FAIL.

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
| tenant-a deploys to its own **simulated** clusters | Provisioned on all 10, with the credentials of RoleRequest `tenant-a-clusters` (ServiceAccount `projectsveltos/tenant-a--admin` and its ClusterRole created in each simulated cluster; needs TokenRequest, served since ADR 0024) |

**Layer 2, shared real cluster (what a tenant can do in a managed cluster)**

| Check | Result |
|---|---|
| `tenant-a--admin` (created by the RoleRequest) may create ConfigMaps in tenant-a / tenant-b / Namespaces | yes / no / no |
| tenant-a deploys into its namespace | Provisioned, ConfigMap present |
| tenant-a deploys into tenant-b | Failed: `namespaces "tenant-b" is forbidden: User "system:serviceaccount:tenant-a:tenant-a--admin" ...`; nothing written |

**Sharding (which controller acts, which groups exist)**

| Check | Result |
|---|---|
| shard controllers `addon-controller-shard-a`, `classifier-manager-shard-a` (and event-, hc-, sc-manager) | running |
| tenant-a's ClusterProfile on the shared shard-a cluster | its ConfigMap was read by `addon-controller-shard-a` **as `tenant-a:admin`**, never by the default addon-controller (audit log); the default controller reads as tenant-a only for tenant-a's clusters without shard |
| ClusterProfile of tenant-a referencing tenant-b's ConfigMap, through the shard controller | `403` for `addon-controller-shard-a as tenant-a:admin` (audit log): impersonation works the same in every shard |
| agent groups vs. namespaces | no group contains a cluster of another namespace |
| drift-detection groups | one per namespace **and** shard: tenant-a has `drift-detection-6843afa3-0` (clusters 0-4) and `drift-detection-a17e24a5-0` (5-9, shard-a); tenant-b's real-b has its own `drift-detection-7348db34-0`; no group mixes shards |
| sveltos-agent groups | per namespace only, no shard label; here they happened to split by shard because the clusters are filled in name order, the grouping experiment showed groups with mixed shards |
| drift on simulated shard-a cluster ta-00007 | corrected; logged only by tenant-a's shard-a drift-detection group |
| drift on tenant-b's real shard-a cluster | corrected back to tenant-b's content; logged only by tenant-b's shard-a group |

**Layer 3, Sveltos components (audit log, `scripts/sveltos-multitenancy.sh audit`)**

| Component | Permission | Secrets actually read |
|---|---|---|
| each grouped `sveltos-agent` instance | ServiceAccount `sveltos-agent-manager`, shared by all instances, ClusterRoleBinding: may read Secrets everywhere | exactly the kubeconfigs of its 5 members (e.g. `tenant-a/ta-00000..00004-sveltos-kubeconfig`) and `projectsveltos/sveltos-license` |
| each `drift-detection` instance | ServiceAccount `drift-detection-manager`, shared, may read Secrets everywhere | exactly the kubeconfigs of its members |
| addon-controller, classifier-manager, sc-manager, event-manager, hc-manager, **and each of their `-shard-a` copies** | the shard copy runs under the **same** ServiceAccount as the default controller, cluster-wide | `watch` on all Secrets of the cluster (informer cache): a shard limits what a controller works on, not what it can read |
| access-manager | own ServiceAccount, cluster-wide | creates the tenant credentials of a RoleRequest as Secret `sveltos-<hash>` in the cluster's namespace (`platform` for `shared`, `tenant-b` for `real-b`) |

sveltos-agent and drift-detection read the **platform** kubeconfig (`<cluster>-sveltos-kubeconfig`),
not the tenant credentials: they observe a cluster with the platform's rights.

## How it all fits together

```mermaid
flowchart TB
  T["tenant-a admin<br>own ServiceAccount token"]
  API["management kube-apiserver<br>RBAC + ValidatingAdmissionPolicy"]
  T -->|"1 create Profile in tenant-a<br>or labeled ClusterProfile"| API
  API --> SEL{"2 cluster selection<br>Profile: own namespace only"}
  SEL -->|"no shard annotation"| AC0["addon-controller<br>default set"]
  SEL -->|"annotation shard-a"| ACA["addon-controller-shard-a<br>created by shard-controller"]
  AC0 & ACA -->|"3 read policyRefs<br>as tenant-a:admin"| CM["ConfigMaps in tenant-a<br>403 for tenant-b"]
  AC0 & ACA -->|"4 tenant credentials<br>Secret sveltos-hash"| CRED["RoleRequest result<br>written by access-manager"]
  CRED -->|"5 deploy as tenant-a--admin<br>RBAC of the managed cluster"| MC["managed cluster"]
  DD["drift-detection group<br>per namespace + shard"] -->|"6 watch deployed resources<br>platform kubeconfig"| MC
  DD -->|"7 drift: ResourceSummary"| ACA
  AG["sveltos-agent group<br>per namespace"] -->|"classify, health, events<br>platform kubeconfig"| MC
```

1. The tenant admin can only create what RBAC and the admission policy allow: Profiles in its
   namespace, ClusterProfiles only with its own ServiceAccount labels.
2. A Profile can only select clusters of its own namespace. A ClusterProfile can select any
   cluster, so the next steps must hold.
3. The controller responsible for the cluster's shard reads the referenced ConfigMaps **as the
   tenant**. A reference to another tenant's data fails with 403, in every shard.
4. It deploys with the tenant's credentials for that cluster. Without a RoleRequest for the
   tenant there are none, and the deployment fails.
5. RBAC in the managed cluster limits what those credentials can do (namespace `tenant-a` on the
   shared cluster). On KWOI this layer does not exist: every token is admin.
6. Drift detection and the sveltos-agent watch the cluster with the platform's kubeconfig.
7. A drift goes back to the responsible controller, which redeploys through steps 3-5.

| Concept | Decides | Is a security boundary? |
|---|---|---|
| **Namespace** of the SveltosCluster | which tenant a cluster belongs to: Profiles, kubeconfig Secret, RoleRequest credentials; agent groups never cross it | yes, enforced by RBAC and by Sveltos reading as the tenant |
| **Shard** (`sharding.projectsveltos.io/key`) | which controller set reconciles the cluster, across all namespaces; drift-detection groups are split by it | no: load distribution, same ServiceAccounts, same rights |
| **Agent group size** (`agent-clusters-per-instance`) | how many clusters of one namespace (and shard for drift-detection) share one agent pod | no: resource consumption; all instances share one identity |
| **RoleRequest** | which credentials a tenant gets for which clusters, and their RBAC there | yes, in the managed cluster (needs RBAC there: real clusters only) |
| **ValidatingAdmissionPolicy** (platform's own) | that a tenant's ClusterProfile is processed as that tenant | yes, without it a tenant ClusterProfile without labels runs with Sveltos' rights |

## What this means

- **Between tenant admins the isolation holds**, enforced by Kubernetes: RBAC in the management
  cluster, Sveltos reading referenced objects as the tenant, credentials only where a
  RoleRequest grants them, and RBAC in the managed cluster.
- **It depends on the platform setting it up correctly.** Without an admission policy like
  `tenant-profile-labels`, a tenant allowed to create ClusterProfiles can create one without
  the labels, and Sveltos deploys it with its own permissions (documented by Sveltos; the lab
  checks that the policy blocks it, not the unprotected case).
- **Sharding and grouping change who does the work, not who may do what.** Shard controllers
  and agent groups follow the namespace boundary in what they do, but they share their
  ServiceAccounts with the default controllers.
- **The Sveltos components are not tenant-isolated.** The controllers watch every Secret, and
  all agent instances share one identity that may read every Secret. The agents read only
  their own members' kubeconfigs, but that is behavior, not an enforced boundary. Whoever
  controls namespace `projectsveltos` controls all tenants.
- **KWOI**: simulated clusters cover the management-side checks and the whole deployment path
  of tenants (RoleRequest, tenant credentials, Profiles) at scale. They cannot check isolation
  *inside* a managed cluster: KWOI has no RBAC, the tenant ServiceAccount created by a
  RoleRequest can do everything in a simulated cluster. Use real clusters for that layer, as the
  lab does with `shared` and `real-b`.
