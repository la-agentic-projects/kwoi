#!/usr/bin/env bash
# Sveltos multi-tenancy lab (docs/sveltos-multitenancy.md): a kind management cluster with
# kube-apiserver audit logging, KWOI, Sveltos in agentless mode with agent grouping, two tenants
# with 10 simulated clusters each, one real kind cluster both tenants share and one real kind
# cluster owned by tenant-b. Sharding: clusters 5-9 of each tenant and both real clusters carry
# sharding.projectsveltos.io/key=shard-a; the others stay with the default controllers.
#
#   SVELTOS_LICENSE_FILE=/path/license.yaml scripts/sveltos-multitenancy.sh setup
#   scripts/sveltos-multitenancy.sh test     # checks of the three layers, PASS/FAIL per check
#   scripts/sveltos-multitenancy.sh audit    # Secret reads per component/tenant from the audit log
#   scripts/sveltos-multitenancy.sh down     # delete both kind clusters
#
# The license (a Secret sveltos-license in namespace projectsveltos granting AgentGrouping) is
# read from SVELTOS_LICENSE_FILE and never stored in the repository.
# Env: SVELTOS_CHART_VERSION (1.19.0), MT_CLUSTERS_PER_TENANT (10), MT_GROUP_SIZE (5)
set -euo pipefail
cd "$(dirname "$0")/.."
MGMT=kwoi-mt
SHARED=kwoi-mt-shared
OWNED=kwoi-mt-b
DIR=$PWD/.e2e-mt
PORT=16445
EX=examples/sveltos/multitenancy
N=${MT_CLUSTERS_PER_TENANT:-10}
K="kubectl --context kind-$MGMT"
KS="kubectl --context kind-$SHARED"
export KWOI_DATA_DIR=$DIR/data KWOI_NO_UPDATE_NOTIFIER=1

setup() {
  : "${SVELTOS_LICENSE_FILE:?set SVELTOS_LICENSE_FILE to the sveltos-license Secret manifest}"
  mkdir -p "$DIR/data"
  # Management cluster with audit logging (policy: $EX/audit-policy.yaml).
  cat >"$DIR/kind-mgmt.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraMounts:
      - {hostPath: $PWD/$EX/audit-policy.yaml, containerPath: /etc/kubernetes/audit/policy.yaml, readOnly: true}
    kubeadmConfigPatches:
      - |
        kind: ClusterConfiguration
        apiServer:
          extraArgs:
            - {name: audit-policy-file, value: /etc/kubernetes/audit/policy.yaml}
            - {name: audit-log-path, value: /var/log/kubernetes/audit/audit.log}
            - {name: audit-log-maxsize, value: "200"}
          extraVolumes:
            - {name: audit-policy, hostPath: /etc/kubernetes/audit/policy.yaml, mountPath: /etc/kubernetes/audit/policy.yaml, readOnly: true, pathType: File}
            - {name: audit-log, hostPath: /var/log/kubernetes/audit, mountPath: /var/log/kubernetes/audit, pathType: DirectoryOrCreate}
EOF
  KIND_CLUSTER=$MGMT KIND_CONFIG=$DIR/kind-mgmt.yaml KWOI_E2E_DIR=$DIR KWOI_E2E_PORT=$PORT KWOI_E2E_ARGOCD=0 \
    scripts/e2e-argocd.sh setup
  for c in "$SHARED" "$OWNED"; do kind get clusters | grep -cx "$c" >/dev/null || kind create cluster --name "$c" --wait 120s; done

  # Sveltos: agentless, agent grouping, license.
  $K create namespace projectsveltos --dry-run=client -o yaml | $K apply -f -
  $K apply -f "$SVELTOS_LICENSE_FILE"
  helm repo add projectsveltos https://projectsveltos.github.io/helm-charts >/dev/null 2>&1 || true
  helm repo update projectsveltos >/dev/null
  local g=${MT_GROUP_SIZE:-5}
  helm --kube-context "kind-$MGMT" upgrade --install projectsveltos projectsveltos/projectsveltos \
    --version "${SVELTOS_CHART_VERSION:-1.19.0}" -n projectsveltos \
    --set agent.managementCluster=true --set telemetry.disabled=true \
    --set "classifierManager.manager.extraArgsAgentMgmtCluster.agent-clusters-per-instance=$g" \
    --set "addonController.controller.extraArgsAgentMgmtCluster.agent-clusters-per-instance=$g" \
    --set "shardController.manager.extraArgsAgentMgmtCluster.sveltos-agent-clusters-per-instance=$g" \
    --set "shardController.manager.extraArgsAgentMgmtCluster.drift-detection-clusters-per-instance=$g" \
    --wait --timeout 8m

  # Platform and tenants.
  $K apply -f "$EX/platform.yaml"
  $K create namespace platform --dry-run=client -o yaml | $K apply -f -
  for t in tenant-a tenant-b; do sed "s/TENANT/$t/g" "$EX/tenant.yaml" | $K apply -f -; done

  # Simulated clusters, registered by the platform in the tenant namespaces.
  for t in a b; do
    bin/kwoi create clusters --replicas "$N" --prefix "t$t"
    for i in $(seq 0 $((N - 1))); do
      n=$(printf 't%s-%05d' "$t" "$i")
      shard=""; [ "$i" -ge $((N / 2)) ] && shard=shard-a
      register "tenant-$t" "$n" "tenant: $t" "$(bin/kwoi kubeconfig "$n" --routing host)" "$shard"
    done
  done
  # The shared real cluster, registered by the platform; reachable over the kind Docker network.
  register platform shared 'shared: "true"' "$(kind get kubeconfig --internal --name "$SHARED")" shard-a
  # A real cluster owned by tenant-b (full isolation on a cluster that enforces RBAC).
  register tenant-b real-b 'tenant: b, real: "true"' "$(kind get kubeconfig --internal --name "$OWNED")" shard-a
  $K apply -f "$EX/shared-cluster.yaml" -f "$EX/tenant-clusters.yaml"
  echo "multi-tenancy lab ready: kube context kind-$MGMT (management), kind-$SHARED (shared), KWOI_DATA_DIR=$DIR/data"
}

# register NAMESPACE NAME LABELS KUBECONFIG [SHARD]: kubeconfig Secret + SveltosCluster.
register() {
  $K -n "$1" create secret generic "$2-sveltos-kubeconfig" --from-literal=kubeconfig="$4" \
    --dry-run=client -o yaml | $K apply -f - >/dev/null
  local ann=""
  [ -n "${5:-}" ] && ann=", annotations: {sharding.projectsveltos.io/key: $5}"
  $K apply -f - >/dev/null <<EOF
apiVersion: lib.projectsveltos.io/v1beta1
kind: SveltosCluster
metadata: {name: $2, namespace: $1, labels: {$3}$ann}
EOF
}

audit() {
  local node=$MGMT-control-plane
  docker exec "$node" cat /var/log/kubernetes/audit/audit.log | python3 "$EX/audit-report.py" \
    <($K get pods -A -o json)
}

down() {
  [ -f "$DIR/port-forward.pid" ] && kill "$(cat "$DIR/port-forward.pid")" 2>/dev/null || true
  kind delete cluster --name "$MGMT" || true
  kind delete cluster --name "$SHARED" || true
  kind delete cluster --name "$OWNED" || true
}

case "${1:-}" in
  setup) setup ;;
  test) shift; exec "$EX/test.sh" "$@" ;;
  audit) audit ;;
  down) down ;;
  *) echo "usage: $0 setup|test|audit|down"; exit 2 ;;
esac
