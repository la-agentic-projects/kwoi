#!/usr/bin/env bash
# Sveltos setup for the maximal tests: `setup` is used by `scripts/gitops-max.sh sveltos`
# (docs/benchmarks/sveltos-max.md, series 2026-12-30); `stage` runs the older agent-grouping
# study (docs/benchmarks/sveltos-agent-grouping.md). kind management cluster "kwoi-max" with KWOI
# and Sveltos (centralized or local agent mode, agent grouping; needs a license), stages grow the
# fleet cumulatively.
#
#   SVELTOS_LICENSE_FILE=/path/license.yaml scripts/sveltos-max.sh setup
#   scripts/sveltos-max.sh stage 100 500 1000 ...   # one go test per total cluster count, stops at the first failure
#   scripts/sveltos-max.sh down
#
# The license (Secret sveltos-license in projectsveltos granting AgentGrouping) is read from
# SVELTOS_LICENSE_FILE and never stored in the repository.
# Env: SVELTOS_CHART_VERSION (1.19.0), SVM_GROUP_SIZE (100: clusters per sveltos-agent and per
#      drift-detection-manager; 0: no grouping), SVM_SHARDS (2: clusters round-robin over default + N shards),
#      SVM_AGENT_MEMORY (4Gi), SVM_DRIFT_MEMORY (2Gi): limits of grouped agents,
#      SVM_REQUESTS ("cpu: 100m, memory: 128Mi", the chart's): agent requests, SVM_MAX_PODS (2000),
#      SVM_AGENT (1; 0: no sveltos-agent), SVM_AGENT_MODE (central; local: agents deployed into the
#      managed clusters, Sveltos' default; their pods run no process in KWOI),
#      SVM_MAX_NODE_MIB (40000), SVM_MAX_SWAP_GROWTH_MIB (2048):
#      a stage stops when the kind node or the host's swap grows beyond these
set -euo pipefail
cd "$(dirname "$0")/.."
MGMT=kwoi-max
DIR=$PWD/.e2e-max
PORT=16448
K="kubectl --context kind-$MGMT"
export KWOI_NO_UPDATE_NOTIFIER=1

setup() {
  : "${SVELTOS_LICENSE_FILE:?set SVELTOS_LICENSE_FILE to the sveltos-license Secret manifest}"
  mkdir -p "$DIR/data"
  # One kind node; kubelet's default of 110 pods stopped grouped drift detection at 10,000 clusters
  # (102 instances) and 1:1 needs two pods per cluster: allow 2,000 pods with a /20 pod range.
  cat >"$DIR/kind.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking: {podSubnet: 10.240.0.0/12}
nodes:
  - role: control-plane
    kubeadmConfigPatches:
      - |
        kind: KubeletConfiguration
        maxPods: ${SVM_MAX_PODS:-2000}
      - |
        kind: ClusterConfiguration
        controllerManager:
          extraArgs:
            - {name: node-cidr-mask-size, value: "20"}
EOF
  KIND_CLUSTER=$MGMT KIND_CONFIG=$DIR/kind.yaml KWOI_E2E_DIR=$DIR KWOI_E2E_PORT=$PORT KWOI_E2E_ARGOCD=0 scripts/e2e.sh setup
  $K create namespace projectsveltos --dry-run=client -o yaml | $K apply -f -
  $K apply -f "$SVELTOS_LICENSE_FILE" >/dev/null
  helm repo add projectsveltos https://projectsveltos.github.io/helm-charts >/dev/null 2>&1 || true
  helm repo update projectsveltos >/dev/null
  local g=${SVM_GROUP_SIZE:-100} agent_off=""
  [ "${SVM_AGENT:-1}" = 0 ] && agent_off=1   # no sveltos-agent (Classifier, HealthCheck, EventTrigger off)
  # The chart's 512Mi limit is too small for grouped agents (a sveltos-agent serving 100
  # clusters was OOMKilled): raise limits through Sveltos' agent patch ConfigMaps.
  cat >"$DIR/agent-resources.yaml" <<EOF
classifierManager:
  agentPatchConfigMap:
    data:
      resources: |-
        patch: |
          - {op: replace, path: /spec/template/spec/containers/0/resources, value: {limits: {cpu: "2", memory: ${SVM_AGENT_MEMORY:-4Gi}}, requests: {${SVM_REQUESTS:-cpu: 100m, memory: 128Mi}}}}
        target: {group: apps, version: v1, kind: Deployment}
addonController:
  driftDetectionManagerPatchConfigMap:
    data:
      resources: |-
        patch: |
          - {op: replace, path: /spec/template/spec/containers/0/resources, value: {limits: {cpu: "1", memory: ${SVM_DRIFT_MEMORY:-2Gi}}, requests: {${SVM_REQUESTS:-cpu: 100m, memory: 128Mi}}}}
        target: {group: apps, version: v1, kind: Deployment}
EOF
  local grouping=()   # SVM_GROUP_SIZE=0: no agent grouping (one agent per cluster, 1:1)
  if [ "$g" -gt 0 ]; then
    grouping=(--set "classifierManager.manager.extraArgsAgentMgmtCluster.agent-clusters-per-instance=$g"
      --set "addonController.controller.extraArgsAgentMgmtCluster.agent-clusters-per-instance=$g"
      --set "shardController.manager.extraArgsAgentMgmtCluster.sveltos-agent-clusters-per-instance=$g"
      --set "shardController.manager.extraArgsAgentMgmtCluster.drift-detection-clusters-per-instance=$g")
  fi
  local mode=(--set agent.managementCluster=true)   # centralized agent mode
  [ "${SVM_AGENT_MODE:-central}" = local ] && mode=()
  helm --kube-context "kind-$MGMT" upgrade --install projectsveltos projectsveltos/projectsveltos \
    --version "${SVELTOS_CHART_VERSION:-1.19.0}" -n projectsveltos \
    ${mode[@]+"${mode[@]}"} --set telemetry.disabled=true ${grouping[@]+"${grouping[@]}"} \
    ${agent_off:+--set agent.enabled=false} -f "$DIR/agent-resources.yaml" --wait --timeout 8m
  echo "ready: kube context kind-$MGMT, KWOI_DATA_DIR=$DIR/data"
}

stage() {
  mkdir -p "$DIR/logs"
  for n in "$@"; do
    echo "=== stage: $n clusters"
    if ! KWOI_E2E=1 KWOI_DATA_DIR="$DIR/data" KWOI_E2E_CONTEXT="kind-$MGMT" SVM_TOTAL="$n" \
      SVM_SHARDS="${SVM_SHARDS:-2}" SVM_GROUP_SIZE="${SVM_GROUP_SIZE:-100}" SVM_AGENT="${SVM_AGENT:-1}" \
      go test -count=1 -timeout 300m -v -run 'TestSveltosMax$' ./tests/e2e/ >"$DIR/logs/stage-$n.log" 2>&1; then
      tail -20 "$DIR/logs/stage-$n.log"
      echo "stage $n failed; larger stages skipped"
      return 1
    fi
    grep -E "^\s+sveltos_max_test.go:[0-9]+: (stage|result)" "$DIR/logs/stage-$n.log" | tail -5
  done
}

down() {
  [ -f "$DIR/port-forward.pid" ] && kill "$(cat "$DIR/port-forward.pid")" 2>/dev/null || true
  kind delete cluster --name "$MGMT" || true
}

case "${1:-}" in
  setup) setup ;;
  stage) shift; stage "$@" ;;
  down) down ;;
  *) echo "usage: $0 setup|stage N...|down"; exit 2 ;;
esac
