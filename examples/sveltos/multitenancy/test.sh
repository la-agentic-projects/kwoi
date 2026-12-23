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
  syncMode: Continuous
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

echo "== Layer 3: Sveltos components (identity and permissions; reads: scripts/sveltos-multitenancy.sh audit)"
for sa in sveltos-agent-manager drift-detection-manager addon-controller; do
  echo "INFO L3 $sa may read Secrets in tenant-a/tenant-b: $($K auth can-i get secrets -n tenant-a --as=system:serviceaccount:projectsveltos:$sa)/$($K auth can-i get secrets -n tenant-b --as=system:serviceaccount:projectsveltos:$sa)"
done

[ "${KEEP:-0}" = 1 ] || cleanup
echo "== $fails failed, $blocked blocked"
exit "$fails"
