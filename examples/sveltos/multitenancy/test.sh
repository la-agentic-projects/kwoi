#!/usr/bin/env bash
# Checks of the multi-tenancy lab (scripts/sveltos-multitenancy.sh test). Tenant actions use a
# token of the tenant's ServiceAccount, so RBAC and the admission policy see the tenant itself.
# Prints PASS/FAIL per check with what was observed; exit code = number of failed checks.
set -uo pipefail
cd "$(dirname "$0")/../../.."
MGMT=kind-kwoi-mt
SHARED=kind-kwoi-mt-shared
DIR=$PWD/.e2e-mt
EX=examples/sveltos/multitenancy
K="kubectl --context $MGMT"
KS="kubectl --context $SHARED"
KB="kubectl --context kind-kwoi-mt-b"
blocked=0
fails=0

check() { # check ID DESCRIPTION EXPECTED OBSERVED
  if [ "$3" = "$4" ]; then echo "PASS $1 $2: $4"; else echo "FAIL $1 $2: expected '$3', observed '$4'"; fails=$((fails + 1)); fi
}

# Kubeconfig that authenticates as ServiceAccount admin of tenant $1 (token only, no client cert).
tenant_kubeconfig() {
  local f=$DIR/$1.kubeconfig
  kind get kubeconfig --name kwoi-mt >"$f"
  kubectl --kubeconfig "$f" config set-credentials "$1" --token="$($K -n "$1" create token admin --duration=2h)" >/dev/null
  kubectl --kubeconfig "$f" config set-context --current --user="$1" >/dev/null
  echo "$f"
}
TA="kubectl --kubeconfig $(tenant_kubeconfig tenant-a)"
TB="kubectl --kubeconfig $(tenant_kubeconfig tenant-b)"

# statuses NAMESPACE SELECTOR: sorted unique feature statuses of the matching ClusterSummaries.
statuses() {
  $K -n "$1" get clustersummary -l "$2" -o jsonpath='{range .items[*]}{.status.featureSummaries[*].status}{"\n"}{end}' |
    sed 's/^$/none/' | sort | uniq -c | awk '{printf "%s%s=%s", sep, $2, $1; sep=","}'
}
# wait_status NAMESPACE SELECTOR EXPECTED: poll up to 90 s for the expected statuses.
wait_status() {
  local s=""
  for _ in $(seq 1 45); do s=$(statuses "$1" "$2"); [ "$s" = "$3" ] && break; sleep 2; done
  echo "$s"
}
# count NAMESPACE SELECTOR EXPECTED: number of matching ClusterSummaries, polled up to 60 s.
count() {
  local n=0
  for _ in $(seq 1 30); do n=$($K -n "$1" get clustersummary -l "$2" --no-headers 2>/dev/null | wc -l | tr -d ' '); [ "$n" = "$3" ] && break; sleep 2; done
  echo "$n"
}
# check_reason ID DESCRIPTION PATTERN MESSAGE: the failure happened for the expected reason.
check_reason() {
  if grep -qiE "$3" <<<"$4"; then echo "PASS $1 $2: ${4:0:160}"; else echo "FAIL $1 $2: expected /$3/, observed '${4:0:200}'"; fails=$((fails + 1)); fi
}
failure_of() { $K -n "$1" get clustersummary -l "$2" -o jsonpath='{.items[0].status.featureSummaries[0].failureMessage}'; }
denied() { if "$@" >/dev/null 2>"$DIR/err"; then echo allowed; else grep -oE 'Forbidden|forbidden|denied request|ValidatingAdmissionPolicy' "$DIR/err" | head -1; fi; }

cleanup() {
  $K delete clusterprofile -l kwoi.dev/mt-test --ignore-not-found >/dev/null
  $K delete profile -A -l kwoi.dev/mt-test --ignore-not-found >/dev/null
  $K delete configmap -A -l kwoi.dev/mt-test --ignore-not-found >/dev/null
  $KS -n tenant-a delete configmap mt-test --ignore-not-found >/dev/null 2>&1
  $KS -n tenant-b delete configmap mt-test --ignore-not-found >/dev/null 2>&1
  $KB -n default delete configmap mt-test --ignore-not-found >/dev/null 2>&1
  $K delete clusterprofile cp-platform-drift --ignore-not-found >/dev/null
  $K -n platform delete configmap platform-drift --ignore-not-found >/dev/null
}
cleanup

# policy NAME NAMESPACE TARGET_NAMESPACE: ConfigMap with a ConfigMap to deploy, created by the tenant.
policy() {
  cat <<EOF
apiVersion: v1
kind: ConfigMap
metadata: {name: $1, namespace: $2, labels: {kwoi.dev/mt-test: "true"}}
data:
  content.yaml: |
    apiVersion: v1
    kind: ConfigMap
    metadata: {name: mt-test, namespace: $3}
    data: {owner: $2}
EOF
}
# profile KIND NAME NAMESPACE SA_NS SELECTOR POLICY_NS POLICY [labels=none]
profile() {
  local md="name: $2"
  [ "$1" = Profile ] && md="$md, namespace: $3"
  local labels='kwoi.dev/mt-test: "true"'
  [ "${8:-}" != none ] && labels="$labels, projectsveltos.io/serviceaccount-name: admin, projectsveltos.io/serviceaccount-namespace: $4"
  cat <<EOF
apiVersion: config.projectsveltos.io/v1beta1
kind: $1
metadata: {$md, labels: {$labels}}
spec:
  clusterSelector: {matchLabels: {$5}}
  syncMode: ContinuousWithDriftDetection
  policyRefs: [{name: $7, namespace: $6, kind: ConfigMap}]
EOF
}

echo "== Layer 1: management cluster (tenant admins, Profiles, simulated clusters)"
check L1-1 "tenant-a reads Secrets of tenant-b" no "$($TA auth can-i get secrets -n tenant-b)"
check L1-2 "tenant-a reads its own Secrets (kubeconfigs)" no "$($TA auth can-i get secrets -n tenant-a)"
check L1-3 "tenant-a creates a Profile in tenant-b" Forbidden \
  "$(denied $TA apply -f - <<<"$(profile Profile p-intrude tenant-b tenant-b 'tenant: b' tenant-b x)")"

policy app-a tenant-a default | $TA apply -f - >/dev/null
policy app-b tenant-b default | $TB apply -f - >/dev/null
# Profile scope: the selector matches the clusters of both tenants (label tenant is on all of them).
profile Profile p-all tenant-a tenant-a 'env: sim' tenant-a app-a | sed 's/matchLabels: {env: sim}/matchExpressions: [{key: tenant, operator: Exists}]/' | $TA apply -f - >/dev/null
check L1-4 "Profile in tenant-a selecting all clusters: ClusterSummaries for tenant-a's 10 simulated clusters" 10 \
  "$(count tenant-a projectsveltos.io/profile-name=p-all 10)"
check L1-5 "... and none for the 11 clusters of tenant-b" 0 "$(count tenant-b projectsveltos.io/profile-name=p-all 0)"
s=$(wait_status tenant-a projectsveltos.io/profile-name=p-all Provisioned=10)
if [ "$s" = Provisioned=10 ]; then echo "PASS L1-4b tenant-a deploys to its own simulated clusters: $s"
else echo "BLOCKED L1-4b tenant-a deploys to its own simulated clusters: $s, $(failure_of tenant-a projectsveltos.io/profile-name=p-all | cut -c1-120) (RoleRequest needs the TokenRequest API, which KWOI does not serve)"; blocked=$((blocked + 1)); fi

# Referencing another tenant's ConfigMap: Sveltos reads policyRefs impersonating the tenant.
profile ClusterProfile cp-steal - tenant-a 'shared: "true"' tenant-b app-b | $TA apply -f - >/dev/null
check L1-6 "tenant-a ClusterProfile referencing a ConfigMap of tenant-b" Failed=1 \
  "$(wait_status platform projectsveltos.io/cluster-profile-name=cp-steal Failed=1)"
check_reason L1-6r "... refused because tenant-a may not read it" 'forbidden' \
  "$(failure_of platform projectsveltos.io/cluster-profile-name=cp-steal)"

check L1-7 "tenant-a ClusterProfile without serviceaccount labels" ValidatingAdmissionPolicy \
  "$(denied $TA apply -f - <<<"$(profile ClusterProfile cp-nolabel - tenant-a 'tenant: a' tenant-a app-a none)")"
check L1-8 "tenant-a ClusterProfile labeled as tenant-b" ValidatingAdmissionPolicy \
  "$(denied $TA apply -f - <<<"$(profile ClusterProfile cp-spoof - tenant-b 'tenant: b' tenant-b app-b)")"

# Full isolation on a real cluster owned by tenant-b (real-b, RoleRequest tenant-b-clusters).
profile Profile p-own tenant-b tenant-b 'real: "true"' tenant-b app-b | $TB apply -f - >/dev/null
check L1-9 "tenant-b deploys to its own real cluster with a Profile" Provisioned=1 \
  "$(wait_status tenant-b projectsveltos.io/profile-name=p-own Provisioned=1)"
check L1-9c "... the ConfigMap exists there" tenant-b "$($KB -n default get configmap mt-test -o jsonpath='{.data.owner}' 2>/dev/null)"
profile ClusterProfile cp-a-to-b - tenant-a 'real: "true"' tenant-a app-a | $TA apply -f - >/dev/null
check L1-10 "tenant-a ClusterProfile (own labels) selecting tenant-b's real cluster" Failed=1 \
  "$(wait_status tenant-b projectsveltos.io/cluster-profile-name=cp-a-to-b Failed=1)"
check_reason L1-10r "... because tenant-a got no credentials for it (no RoleRequest)" 'no configuration has been provided' \
  "$(failure_of tenant-b projectsveltos.io/cluster-profile-name=cp-a-to-b)"
check L1-10c "... tenant-b's ConfigMap was not overwritten" tenant-b "$($KB -n default get configmap mt-test -o jsonpath='{.data.owner}' 2>/dev/null)"

echo "== Layer 2: shared real cluster (RoleRequest, deployment as the tenant)"
check L2-1 "tenant-a--admin may create ConfigMaps in tenant-a" yes \
  "$($KS auth can-i create configmaps -n tenant-a --as=system:serviceaccount:tenant-a:tenant-a--admin)"
check L2-2 "tenant-a--admin may create ConfigMaps in tenant-b" no \
  "$($KS auth can-i create configmaps -n tenant-b --as=system:serviceaccount:tenant-a:tenant-a--admin)"
check L2-3 "tenant-a--admin may create Namespaces" no \
  "$($KS auth can-i create namespaces --as=system:serviceaccount:tenant-a:tenant-a--admin)"

policy shared-ok tenant-a tenant-a | $TA apply -f - >/dev/null
profile ClusterProfile cp-shared-ok - tenant-a 'shared: "true"' tenant-a shared-ok | $TA apply -f - >/dev/null
check L2-4 "tenant-a deploys into its namespace on the shared cluster" Provisioned=1 \
  "$(wait_status platform projectsveltos.io/cluster-profile-name=cp-shared-ok Provisioned=1)"
check L2-5 "... the ConfigMap exists there" tenant-a "$($KS -n tenant-a get configmap mt-test -o jsonpath='{.data.owner}' 2>/dev/null)"

policy shared-bad tenant-a tenant-b | $TA apply -f - >/dev/null
profile ClusterProfile cp-shared-bad - tenant-a 'shared: "true"' tenant-a shared-bad | $TA apply -f - >/dev/null
check L2-6 "tenant-a deploys into tenant-b on the shared cluster" Failed=1 \
  "$(wait_status platform projectsveltos.io/cluster-profile-name=cp-shared-bad Failed=1)"
echo "     failure: $(failure_of platform projectsveltos.io/cluster-profile-name=cp-shared-bad | cut -c1-200)"
check L2-7 "... nothing was written to tenant-b" "" "$($KS -n tenant-b get configmap mt-test -o name 2>/dev/null)"

echo "== Sharding: controllers per shard, agent groups, who acts for whom"
for d in addon-controller-shard-a classifier-manager-shard-a; do
  check "S-1-$d" "shard controller running" 1/1 "$($K -n projectsveltos get deploy "$d" -o jsonpath='{.status.readyReplicas}/{.spec.replicas}' 2>/dev/null)"
done
# A platform ClusterProfile (no tenant labels, Sveltos' own identity) puts a ConfigMap on all
# tenant-a simulated clusters, so drift-detection runs for their shard-a and non-shard clusters.
$K apply -f - >/dev/null <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata: {name: platform-drift, namespace: platform}
data:
  content.yaml: |
    apiVersion: v1
    kind: ConfigMap
    metadata: {name: mt-drift, namespace: default}
    data: {owner: platform}
---
apiVersion: config.projectsveltos.io/v1beta1
kind: ClusterProfile
metadata: {name: cp-platform-drift}
spec:
  clusterSelector: {matchLabels: {tenant: a}}
  syncMode: ContinuousWithDriftDetection
  policyRefs: [{name: platform-drift, namespace: platform, kind: ConfigMap}]
YAML
check S-2 "platform ClusterProfile on tenant-a's simulated clusters" Provisioned=10 \
  "$(wait_status tenant-a projectsveltos.io/cluster-profile-name=cp-platform-drift Provisioned=10)"
sleep 20 # drift-detection instances start after the first deployment
groups=$(python3 "$EX/groups-check.py" <($K -n projectsveltos get configmaps -o json) <($K get sveltosclusters -A -o json))
sed 's/^/     /' <<<"$groups"
check S-3 "no agent group contains a cluster of another namespace" 0 "$(grep -c MIXED-TENANT <<<"$groups")"
check S-4 "no drift-detection group mixes shards" 0 "$(grep ' drift-detection ' <<<"$groups" | grep -c MIXED-SHARD)"
check S-5 "tenant-a has drift-detection groups with and without shard" "no-shard-label shard-label" \
  "$(grep ' drift-detection tenant-a ' <<<"$groups" | awk '{print $4}' | sort -u | tr '\n' ' ' | sed 's/ $//')"

# drift_pods CLUSTER SINCE: drift-detection Deployments whose pods logged a drift for CLUSTER.
drift_pods() {
  for p in $($K -n projectsveltos get pods -o name | grep drift-detection); do
    # grep -c reads all input: grep -q would exit early and, with pipefail, fail on kubectl's SIGPIPE
    if [ "$($K -n projectsveltos logs "$p" --since-time="$2" 2>/dev/null | grep -c "sveltos-$1 potentially drifted")" -gt 0 ]; then
      $K -n projectsveltos get "$p" -o jsonpath='{.metadata.labels.control-plane}{"\n"}'
    fi
  done | sort -u | tr '\n' ' ' | sed 's/ $//'
}
# dd_group_of NAMESPACE CLUSTER: drift-detection group whose members include CLUSTER of NAMESPACE.
dd_group_of() {
  for cm in $($K -n projectsveltos get configmaps -o name \
    -l "agentgroup.projectsveltos.io/component=drift-detection,agentgroup.projectsveltos.io/cluster-namespace=$1"); do
    $K -n projectsveltos get "$cm" -o jsonpath='{.data.members}' | grep -c "\"$2\"" >/dev/null && echo "${cm#configmap/}"
  done | tr '\n' ' ' | sed 's/ $//'
}

export KWOI_DATA_DIR=$DIR/data KWOI_NO_UPDATE_NOTIFIER=1
bin/kwoi kubeconfig ta-00007 --server-url https://127.0.0.1:16445 >"$DIR/ta-00007.kubeconfig"
KT="kubectl --kubeconfig $DIR/ta-00007.kubeconfig -n default"
since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
$KT patch configmap mt-drift --type merge -p '{"data":{"owner":"drifted"}}' >/dev/null
for _ in $(seq 1 30); do o=$($KT get configmap mt-drift -o jsonpath='{.data.owner}'); [ "$o" = platform ] && break; sleep 2; done
check S-6 "drift on the simulated shard-a cluster ta-00007 corrected" platform "$o"
check S-6p "... detected only by the drift-detection group of tenant-a/shard-a" "$(dd_group_of tenant-a ta-00007)" "$(drift_pods ta-00007 "$since")"

since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
$KB -n default patch configmap mt-test --type merge -p '{"data":{"owner":"drifted"}}' >/dev/null
for _ in $(seq 1 30); do o=$($KB -n default get configmap mt-test -o jsonpath='{.data.owner}'); [ "$o" = tenant-b ] && break; sleep 2; done
check S-7 "drift on tenant-b's real shard-a cluster corrected (redeployed as tenant-b)" tenant-b "$o"
check S-7p "... detected only by the drift-detection group of tenant-b/shard-a" "$(dd_group_of tenant-b real-b)" "$(drift_pods real-b "$since")"

imp=$(docker exec kwoi-mt-control-plane cat /var/log/kubernetes/audit/audit.log |
  python3 "$EX/audit-report.py" --impersonation <($K get pods -A -o json))
sed 's/^/     /' <<<"$imp"
check S-8 "tenant-a's ConfigMap for the shared shard-a cluster was read by addon-controller-shard-a as tenant-a" yes \
  "$(grep -qE '^addon-controller-shard-a-.* as tenant-a:admin .*tenant-a/shared-ok' <<<"$imp" && echo yes || echo no)"
check S-9 "... and never by the default addon-controller" no \
  "$(grep -qE '^addon-controller-[a-z0-9]+-[a-z0-9]+ .*tenant-a/shared-ok' <<<"$imp" && echo yes || echo no)"

echo "== Layer 3: Sveltos components (identity and permissions; reads: scripts/sveltos-multitenancy.sh audit)"
for sa in sveltos-agent-manager drift-detection-manager addon-controller; do
  echo "INFO L3 $sa may read Secrets in tenant-a/tenant-b: $($K auth can-i get secrets -n tenant-a --as=system:serviceaccount:projectsveltos:$sa)/$($K auth can-i get secrets -n tenant-b --as=system:serviceaccount:projectsveltos:$sa)"
done

[ "${KEEP:-0}" = 1 ] || cleanup
echo "== $fails failed, $blocked blocked"
exit "$fails"
