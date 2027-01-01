#!/usr/bin/env bash
# Maximal GitOps tests with one method for Argo CD, Flux and Sveltos (docs/benchmarks/gitops-max.md,
# argocd-max.md, flux-max.md, sveltos-max.md): how many simulated clusters one machine can manage
# when the tool installs podinfo via Helm into every cluster and corrects drift. One kind node
# ("kwoi-max", maxPods 2000), same stages, pass criteria and machine guard for every tool
# (tests/e2e/gitops_max_test.go).
#
#   scripts/gitops-max.sh argocd setup | flux setup | sveltos setup
#   scripts/gitops-max.sh argocd stage 100 500 1000 ...   # one go test per total cluster count, stops at the first failure
#   scripts/gitops-max.sh argocd reset     # remove all acm-* clusters, Applications and cluster Secrets, restart the controller
#   scripts/gitops-max.sh down
#
# sveltos setup uses scripts/sveltos-max.sh setup (needs SVELTOS_LICENSE_FILE for agent grouping;
# defaults here: SVM_GROUP_SIZE 100, SVM_AGENT 0, i.e. grouped drift detection without sveltos-agent).
# Further Sveltos variants: SVM_AGENT_MODE=local (agents in the managed clusters; run the stages
# with GM_DRIFT=0, drift correction cannot work there in KWOI), SVM_PULL=1 (pull mode, a real
# sveltos-applier per cluster, scripts/sveltos-pull-register.sh). GM_VARIANT labels the results.
#
# Env: GM_SHARDS (1): Argo CD application controller replicas (clusters pinned round-robin through
#      the cluster Secret's shard field) or Flux helm-controller instances (default instance plus
#      GM_SHARDS-1 shards selected by the sharding.fluxcd.io/key label) or Sveltos controller
#      instances (default plus GM_SHARDS-1 shards through the sharding.projectsveltos.io/key annotation);
#      GM_ARGO_TUNE (0; 1: examples/argocd/scale-tuning.yaml: resource.inclusions and more processors);
#      FLM_INTERVAL (5m): HelmRelease interval, Flux corrects drift at the next reconcile;
#      FLUX_CONCURRENT (upstream 4): --concurrent of helm-controller;
#      ARGOCD_VERSION (v3.6.4), FLUX_VERSION (v2.10.2);
#      SVM_MAX_NODE_MIB (40000), SVM_MAX_SWAP_GROWTH_MIB (2048): machine guard, as in the Sveltos test;
#      GM_LOAD_* : load per simulated cluster (objects, CRDs, churn; tests/e2e/gitops_load_test.go,
#      docs/benchmarks/argocd-load.md). Load is seeded only into the clusters a stage adds, so a new
#      load profile needs "argocd reset" first.
set -euo pipefail
cd "$(dirname "$0")/.."
MGMT=kwoi-max
DIR=$PWD/.e2e-max
PORT=16448
K="kubectl --context kind-$MGMT"
export KWOI_NO_UPDATE_NOTIFIER=1

kind_config() {
  mkdir -p "$DIR/data"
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
}

setup_argocd() {
  kind_config
  KIND_CLUSTER=$MGMT KIND_CONFIG=$DIR/kind.yaml KWOI_E2E_DIR=$DIR KWOI_E2E_PORT=$PORT KWOI_E2E_ARGOCD=1 scripts/e2e.sh setup
  # e2e setup shortens timeout.reconciliation to 30s for functional tests; the max test uses
  # Argo CD's defaults (or the scale tuning).
  $K -n argocd patch configmap argocd-cm --type merge -p '{"data":{"timeout.reconciliation":null,"timeout.reconciliation.jitter":null}}'
  if [ "${GM_ARGO_TUNE:-0}" = 1 ]; then
    $K apply --server-side --force-conflicts --field-manager=kwoi-gitops-max -f examples/argocd/scale-tuning.yaml
  fi
  local n=${GM_SHARDS:-1}
  $K -n argocd patch configmap argocd-cmd-params-cm --type merge -p '{"data":{"controller.sharding.algorithm":"round-robin"}}'
  $K -n argocd patch statefulset argocd-application-controller --type strategic -p \
    "{\"spec\":{\"replicas\":$n,\"template\":{\"spec\":{\"containers\":[{\"name\":\"argocd-application-controller\",\"env\":[{\"name\":\"ARGOCD_CONTROLLER_REPLICAS\",\"value\":\"$n\"}]}]}}}}"
  $K -n argocd rollout restart statefulset/argocd-application-controller deployment/argocd-repo-server
  $K -n argocd rollout status statefulset/argocd-application-controller --timeout=600s
  $K -n argocd rollout status deployment/argocd-repo-server --timeout=300s
  echo "ready: kube context kind-$MGMT, KWOI_DATA_DIR=$DIR/data, argocd controllers: $n"
}

setup_flux() {
  kind_config
  KIND_CLUSTER=$MGMT KIND_CONFIG=$DIR/kind.yaml KWOI_E2E_DIR=$DIR KWOI_E2E_PORT=$PORT KWOI_E2E_ARGOCD=0 scripts/e2e.sh setup
  KIND_CLUSTER=$MGMT KWOI_E2E_DIR=$DIR KWOI_E2E_PORT=$PORT scripts/e2e.sh flux
  # Remove the upstream limits (1 CPU, 1Gi) of the controllers that do the work, as in TestGitOpsStack.
  for d in helm-controller source-controller; do
    $K -n flux-system patch deployment "$d" --type strategic \
      -p '{"spec":{"template":{"spec":{"containers":[{"name":"manager","resources":{"limits":null}}]}}}}'
  done
  local n=${GM_SHARDS:-1}
  if [ "$n" -gt 1 ]; then
    # Flux sharding: the default helm-controller ignores labelled objects, shard i reconciles
    # HelmReleases labelled sharding.fluxcd.io/key=shard-i (source-controller stays unsharded).
    $K -n flux-system patch deployment helm-controller --type json \
      -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--watch-label-selector=!sharding.fluxcd.io/key"}]'
    for i in $(seq 1 $((n - 1))); do
      $K -n flux-system get deployment helm-controller -o json | python3 -c '
import json, sys
i = sys.argv[1]
d = json.load(sys.stdin)
name = "helm-controller-shard-" + i
for k in ("resourceVersion", "uid", "creationTimestamp", "generation", "managedFields", "annotations"):
    d["metadata"].pop(k, None)
d.pop("status", None)
d["metadata"]["name"] = name
d["spec"]["selector"]["matchLabels"]["app"] = name
d["spec"]["template"]["metadata"]["labels"]["app"] = name
c = d["spec"]["template"]["spec"]["containers"][0]
c["args"] = [a for a in c["args"] if not a.startswith("--watch-label-selector")]
c["args"].append("--watch-label-selector=sharding.fluxcd.io/key in (shard-%s)" % i)
json.dump(d, sys.stdout)' "$i" | $K apply -f -
    done
  fi
  for d in $($K -n flux-system get deploy -o name); do $K -n flux-system rollout status "$d" --timeout=300s; done
  echo "ready: kube context kind-$MGMT, KWOI_DATA_DIR=$DIR/data, helm-controller instances: $n"
}

stage() {
  local tool=$1; shift
  local test
  case "$tool" in argocd) test=TestArgoCDMax ;; flux) test=TestFluxMax ;; sveltos) test=TestSveltosGitOpsMax ;; *) echo "tool: argocd|flux|sveltos"; exit 2 ;; esac
  mkdir -p "$DIR/logs"
  for n in "$@"; do
    echo "=== $tool stage: $n clusters"
    if ! KWOI_E2E=1 KWOI_DATA_DIR="$DIR/data" KWOI_E2E_CONTEXT="kind-$MGMT" GM_TOTAL="$n" GM_SHARDS="${GM_SHARDS:-1}" \
      SVM_GROUP_SIZE="${SVM_GROUP_SIZE:-100}" SVM_AGENT="${SVM_AGENT:-0}" KWOI_E2E_PORT="$PORT" \
      go test -count=1 -timeout 300m -v -run "^$test\$" ./tests/e2e/ >"$DIR/logs/$tool-stage-$n.log" 2>&1; then
      tail -20 "$DIR/logs/$tool-stage-$n.log"
      echo "stage $n failed; larger stages skipped"
      return 1
    fi
    grep -E "^\s+gitops_max_test.go:[0-9]+: (registered|podinfo|drift|result)" "$DIR/logs/$tool-stage-$n.log" | tail -5
  done
}

# reset_argocd starts the next measurement from an empty fleet and a fresh controller cache.
reset_argocd() {
  local apps
  apps=$($K -n argocd get applications -l kwoi.dev/gitops-max=true -o name)
  # Simulated clusters are deleted below: drop the resources finalizer instead of waiting for it.
  [ -z "$apps" ] || echo "$apps" | xargs -n 500 $K -n argocd patch --type merge -p '{"metadata":{"finalizers":null}}' >/dev/null
  $K -n argocd delete applicationset podinfo-max --ignore-not-found
  $K -n argocd delete applications -l kwoi.dev/gitops-max=true --ignore-not-found >/dev/null
  $K -n argocd delete secrets -l kwoi.dev/gitops-max=true --ignore-not-found >/dev/null
  KWOI_DATA_DIR="$DIR/data" bin/kwoi delete clusters --prefix acm-
  $K -n argocd rollout restart statefulset/argocd-application-controller deployment/argocd-redis
  $K -n argocd rollout status statefulset/argocd-application-controller --timeout=600s
  $K -n argocd rollout status deployment/argocd-redis --timeout=300s
}

down() {
  [ -f "$DIR/port-forward.pid" ] && kill "$(cat "$DIR/port-forward.pid")" 2>/dev/null || true
  kind delete cluster --name "$MGMT" || true
}

case "${1:-}/${2:-}" in
  argocd/setup) setup_argocd ;;
  flux/setup) setup_flux ;;
  sveltos/setup) SVM_GROUP_SIZE=${SVM_GROUP_SIZE:-100} SVM_AGENT=${SVM_AGENT:-0} scripts/sveltos-max.sh setup ;;
  argocd/reset) reset_argocd ;;
  argocd/stage | flux/stage | sveltos/stage) t=$1; shift 2; stage "$t" "$@" ;;
  down/*) down ;;
  *) echo "usage: $0 argocd|flux|sveltos setup | argocd|flux|sveltos stage N... | down"; exit 2 ;;
esac
