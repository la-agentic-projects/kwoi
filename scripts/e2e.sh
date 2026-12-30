#!/usr/bin/env bash
# End-to-end environment for the GitOps integrations (Argo CD, Flux, Sveltos): a kind management
# cluster with KWOI inside (deploy/kwoi.yaml), managing KWOI-simulated clusters. `setup` builds the
# shared base (plus Argo CD and a git server unless KWOI_E2E_ARGOCD=0); `flux`, `sveltos` and
# `sveltos-pull` install the other tools on top. Formerly scripts/e2e-argocd.sh (kept as alias).
#
#   scripts/e2e.sh setup     # kind cluster, KWOI, Argo CD, git server, port-forward
#   scripts/e2e.sh test [go test args]   # runs tests/e2e (KWOI_E2E_STAGE selects scale)
#   scripts/e2e.sh           # setup + test
#   scripts/e2e.sh sveltos   # install Sveltos Addon Controller (then: test -run TestSveltos)
#   scripts/e2e.sh sveltos-pull  # 2 simulated clusters in Sveltos pull mode (then: test -run TestSveltosPullMode)
#   scripts/e2e.sh flux      # install Flux CD (then: test -run TestFlux)
#   scripts/e2e.sh kratix    # cert-manager, Kratix and an S3 state store; needs flux (then: test -run TestKratix)
#   scripts/e2e.sh crossplane  # Crossplane with provider-kubernetes and provider-helm (then: test -run TestCrossplane)
#   scripts/e2e.sh karmada   # Karmada control plane (Helm chart), port-forward (then: test -run TestKarmada)
#   scripts/e2e.sh ocm       # OCM hub + klusterlet operator, hosted mode (then: test -run TestOCMHosted)
#
# Env: KIND_CLUSTER (kwoi-mgmt), ARGOCD_VERSION (v3.6.4), KWOI_E2E_DIR (.e2e), KWOI_E2E_PORT (16444),
#      KIND_CONFIG (kind config file for a new cluster), KWOI_E2E_ARGOCD (1; 0 skips Argo CD and the git server)
set -euo pipefail
cd "$(dirname "$0")/.."
KIND_CLUSTER=${KIND_CLUSTER:-kwoi-mgmt}
ARGOCD_VERSION=${ARGOCD_VERSION:-v3.6.4}
DIR=${KWOI_E2E_DIR:-$PWD/.e2e}
PORT=${KWOI_E2E_PORT:-16444}
CTX="kind-$KIND_CLUSTER"
K="kubectl --context $CTX"

setup() {
  mkdir -p "$DIR/data"
  kind get clusters | grep -qx "$KIND_CLUSTER" || kind create cluster --name "$KIND_CLUSTER" ${KIND_CONFIG:+--config "$KIND_CONFIG"} --wait 120s
  make build docker-build
  docker build -q -t kwoi-git-server:dev -f examples/argocd/git-server.Dockerfile examples/argocd >/dev/null
  kind load docker-image kwoi:dev kwoi-git-server:dev --name "$KIND_CLUSTER"

  # KWOI with a CA and admin token known to the test harness.
  [ -f "$DIR/ca/ca.crt" ] || bin/kwoi init-ca --data-dir "$DIR/ca"
  [ -f "$DIR/admin-token" ] || openssl rand -hex 24 > "$DIR/admin-token"
  $K apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata: {name: kwoi-system}
EOF
  $K -n kwoi-system create secret generic kwoi-ca --from-file=ca.crt="$DIR/ca/ca.crt" --from-file=ca.key="$DIR/ca/ca.key" --dry-run=client -o yaml | $K apply -f -
  $K -n kwoi-system create secret generic kwoi-admin --from-literal=token="$(cat "$DIR/admin-token")" --dry-run=client -o yaml | $K apply -f -
  # Hostname routing (task 21): <cluster>.kwoi.test resolves to the KWOI service.
  corefile=$($K -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')
  if ! grep -q 'kwoi\\.test' <<<"$corefile"; then
    corefile=$(awk '/^ *kubernetes cluster.local/ && !done {print "    rewrite name regex (.+)\\.kwoi\\.test kwoi.kwoi-system.svc.cluster.local answer auto"; done=1} {print}' <<<"$corefile")
    $K -n kube-system create configmap coredns --from-literal=Corefile="$corefile" --dry-run=client -o yaml | $K apply -f -
    $K -n kube-system rollout restart deployment/coredns
    $K -n kube-system rollout status deployment/coredns --timeout=120s
  fi
  $K apply -f deploy/kwoi.yaml
  $K -n kwoi-system rollout restart deployment/kwoi
  $K -n kwoi-system rollout status deployment/kwoi --timeout=180s

  if [ "${KWOI_E2E_ARGOCD:-1}" = 1 ]; then argocd_and_git; fi
  port_forward
}

argocd_and_git() {
  # Argo CD (unmodified upstream manifests).
  $K create namespace argocd --dry-run=client -o yaml | $K apply -f -
  $K apply -n argocd --server-side --force-conflicts -f "https://raw.githubusercontent.com/argoproj/argo-cd/${ARGOCD_VERSION}/manifests/install.yaml" >/dev/null
  # Faster Git polling for tests (default 120s+jitter).
  # (also removes resource.inclusions left by `tune`, so CRDs and custom resources are watched)
  $K -n argocd patch configmap argocd-cm --type merge -p '{"data":{"timeout.reconciliation":"30s","timeout.reconciliation.jitter":"5s","resource.inclusions":null}}'
  $K -n argocd rollout restart statefulset/argocd-application-controller
  for d in argocd-repo-server argocd-server argocd-redis argocd-applicationset-controller; do
    $K -n argocd rollout status "deployment/$d" --timeout=300s
  done
  $K -n argocd rollout status statefulset/argocd-application-controller --timeout=300s

  # Git server with the example repository.
  $K apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata: {name: kwoi-e2e}
EOF
  args=()
  while IFS= read -r f; do
    rel=${f#examples/argocd/repo/}
    args+=("--from-file=${rel//\//__}=$f")
  done < <(find examples/argocd/repo -type f | sort)
  $K -n kwoi-e2e create configmap repo-files "${args[@]}" --dry-run=client -o yaml | $K apply -f -
  $K apply -f examples/argocd/git-server.yaml
  $K -n kwoi-e2e rollout restart deployment/git-server
  $K -n kwoi-e2e rollout status deployment/git-server --timeout=180s
}

port_forward() {
  # Admin API access for the harness through a port-forward.
  pkill -f "port-forward.*svc/kwoi $PORT:6443" 2>/dev/null || true
  nohup $K -n kwoi-system port-forward svc/kwoi "$PORT:6443" >"$DIR/port-forward.log" 2>&1 &
  echo $! > "$DIR/port-forward.pid"
  python3 - "$DIR" "$PORT" <<'PY'
import base64, json, sys
d, port = sys.argv[1], sys.argv[2]
ca = open(d + "/ca/ca.crt", "rb").read()
tok = open(d + "/admin-token").read().strip()
json.dump({"server": "https://127.0.0.1:" + port, "caData": base64.b64encode(ca).decode(), "token": tok},
          open(d + "/data/admin.json", "w"))
PY
  for _ in $(seq 1 50); do KWOI_DATA_DIR="$DIR/data" bin/kwoi get stats >/dev/null 2>&1 && break; sleep 0.2; done
  KWOI_DATA_DIR="$DIR/data" bin/kwoi get stats >/dev/null
  echo "e2e environment ready: KWOI_DATA_DIR=$DIR/data, kube context $CTX"
}

run_tests() {
  KWOI_E2E=1 KWOI_DATA_DIR="$DIR/data" KWOI_E2E_CONTEXT="$CTX" KARMADA_KUBECONFIG="$DIR/karmada.kubeconfig" \
    OCM_BOOTSTRAP_KUBECONFIG="$DIR/ocm-bootstrap.kubeconfig" \
    go test -count=1 -timeout 120m -v ./tests/e2e/ "$@"
}

tune() {
  # Scale tuning for stages >= 4 (examples/argocd/scale-tuning.yaml), then restart Argo CD.
  $K apply --server-side --force-conflicts --field-manager=kwoi-e2e-tuning -f examples/argocd/scale-tuning.yaml
  $K -n argocd rollout restart deployment/argocd-repo-server statefulset/argocd-application-controller
  $K -n argocd rollout status statefulset/argocd-application-controller --timeout=300s
  $K -n argocd rollout status deployment/argocd-repo-server --timeout=300s
}

sveltos() {
  # Sveltos Addon Controller in centralized agent mode (agents run in the management cluster and watch
  # the simulated clusters' APIs; simulated clusters cannot run agent containers).
  #   SVELTOS_PROFILE=centralized (default): all features, one sveltos-agent per cluster.
  #   SVELTOS_PROFILE=addon-only: agent.enabled=false, no per-cluster agent (scale stages);
  #     Classifier, HealthCheck, EventTrigger and reloader are disabled by Sveltos.
  local extra=()
  case "${SVELTOS_PROFILE:-centralized}" in
    centralized) ;;
    addon-only) extra+=(--set agent.enabled=false) ;;
    *) echo "unknown SVELTOS_PROFILE ${SVELTOS_PROFILE}"; exit 2 ;;
  esac
  helm repo add projectsveltos https://projectsveltos.github.io/helm-charts >/dev/null 2>&1 || true
  helm repo update projectsveltos >/dev/null
  helm --kube-context "$CTX" upgrade --install projectsveltos projectsveltos/projectsveltos \
    --version "${SVELTOS_CHART_VERSION:-1.19.0}" -n projectsveltos --create-namespace \
    --set agent.managementCluster=true --set telemetry.disabled=true ${extra[@]+"${extra[@]}"} --wait --timeout 8m
}

flux() {
  # Flux CD (unmodified upstream install.yaml) in the management cluster. Flux manages simulated
  # clusters remotely: Kustomizations/HelmReleases with spec.kubeConfig.secretRef (task 19).
  # FLUX_CONCURRENT sets --concurrent of kustomize- and helm-controller (default upstream: 4).
  local ver=${FLUX_VERSION:-v2.10.2}
  $K apply --server-side --force-conflicts -f "https://github.com/fluxcd/flux2/releases/download/${ver}/install.yaml" >/dev/null
  if [ -n "${FLUX_CONCURRENT:-}" ]; then
    for d in kustomize-controller helm-controller; do
      $K -n flux-system patch deployment "$d" --type json \
        -p "[{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/args/-\",\"value\":\"--concurrent=${FLUX_CONCURRENT}\"}]"
    done
  fi
  for d in source-controller kustomize-controller helm-controller notification-controller; do
    $K -n flux-system rollout status "deployment/$d" --timeout=300s
  done
}

kratix() {
  # Kratix (docs/integrations.md): cert-manager for its webhook, the Kratix platform (upstream
  # release manifest), an S3 bucket (SeaweedFS) as BucketStateStore and a Flux Bucket source
  # (examples/kratix/state-store.yaml). Destinations are simulated clusters; Flux (scripts/e2e.sh
  # flux) applies each Destination's paths to its simulated cluster. KRATIX_MANIFEST pins the
  # manifest (default: the rolling "latest" release; docs/integrations.md records the tested digest).
  local cm=${CERT_MANAGER_VERSION:-v1.22.0}
  local manifest=${KRATIX_MANIFEST:-https://github.com/syntasso/kratix/releases/download/latest/kratix.yaml}
  $K apply -f "https://github.com/cert-manager/cert-manager/releases/download/${cm}/cert-manager.yaml" >/dev/null
  for d in cert-manager cert-manager-webhook cert-manager-cainjector; do
    $K -n cert-manager rollout status "deployment/$d" --timeout=300s
  done
  $K apply --server-side --force-conflicts -f "$manifest" >/dev/null
  $K -n kratix-platform-system rollout status deployment/kratix-platform-controller-manager --timeout=300s
  for _ in $(seq 1 30); do $K apply -f examples/kratix/state-store.yaml >/dev/null 2>&1 && break; sleep 5; done   # webhook may need a moment
  $K apply -f examples/kratix/state-store.yaml >/dev/null
  $K -n kratix-e2e rollout status deployment/kratix-s3 --timeout=300s
}

crossplane() {
  # Crossplane with provider-kubernetes and provider-helm (docs/integrations.md). Each simulated
  # cluster gets its own ProviderConfig with a kubeconfig Secret; the test creates them.
  local ver=${CROSSPLANE_VERSION:-2.5.0}
  helm repo add crossplane-stable https://charts.crossplane.io/stable >/dev/null 2>&1 || true
  helm repo update crossplane-stable >/dev/null
  helm --kube-context "$CTX" upgrade --install crossplane crossplane-stable/crossplane --version "$ver" \
    -n crossplane-system --create-namespace --wait --timeout 8m
  $K apply -f - <<YAML
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata: {name: provider-kubernetes}
spec: {package: "xpkg.crossplane.io/crossplane-contrib/provider-kubernetes:${PROVIDER_KUBERNETES_VERSION:-v1.5.0}"}
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata: {name: provider-helm}
spec: {package: "xpkg.crossplane.io/crossplane-contrib/provider-helm:${PROVIDER_HELM_VERSION:-v1.6.0}"}
YAML
  $K wait --for=condition=Healthy providers.pkg.crossplane.io/provider-kubernetes providers.pkg.crossplane.io/provider-helm --timeout=600s
}

karmada() {
  # Karmada (docs/integrations.md): one control plane (its own kube-apiserver and etcd) from the
  # release's Helm chart in namespace karmada-system. Simulated clusters join in Push mode: the
  # test creates their Cluster objects; karmada-controller-manager talks to them directly.
  # The harness reaches the Karmada API server through a port-forward ($DIR/karmada.kubeconfig).
  local ver=${KARMADA_VERSION:-v1.19.2} kport=${KARMADA_PORT:-16445}
  local chart="$DIR/bin/karmada-chart-$ver.tgz"
  if [ ! -f "$chart" ]; then
    mkdir -p "$DIR/bin"
    curl -fsSL -o "$chart" "https://github.com/karmada-io/karmada/releases/download/$ver/karmada-chart-$ver.tgz"
    curl -fsSL "https://github.com/karmada-io/karmada/releases/download/$ver/karmada-chart-$ver.tgz.sha256" |
      awk -v f="$chart" '{print $1"  "f}' | shasum -a 256 -c - >/dev/null
  fi
  # No --wait: the chart's karmada-static-resource Job deletes itself 10 s after it finished
  # (ttlSecondsAfterFinished) and Helm 4 then waits for it forever.
  helm --kube-context "$CTX" upgrade --install karmada "$chart" -n karmada-system --create-namespace --timeout 15m
  $K -n karmada-system rollout status deploy --timeout=15m
  $K -n karmada-system get secret karmada-kubeconfig -o jsonpath='{.data.kubeconfig}' | base64 -d |
    sed -E "s#server: https://[^ ]+#server: https://127.0.0.1:$kport#" > "$DIR/karmada.kubeconfig"
  pkill -f "port-forward.*svc/karmada-apiserver $kport:5443" 2>/dev/null || true
  nohup $K -n karmada-system port-forward svc/karmada-apiserver "$kport:5443" >"$DIR/karmada-port-forward.log" 2>&1 &
  for _ in $(seq 1 30); do
    kubectl --kubeconfig "$DIR/karmada.kubeconfig" get --raw /readyz >/dev/null 2>&1 && break
    sleep 1
  done
  kubectl --kubeconfig "$DIR/karmada.kubeconfig" get --raw /readyz >/dev/null
  # The static-resource Job installs Karmada's CRDs into the Karmada API server; the Cluster API
  # comes from karmada-aggregated-apiserver (an APIService, not a CRD).
  for _ in $(seq 1 60); do
    kubectl --kubeconfig "$DIR/karmada.kubeconfig" get crd propagationpolicies.policy.karmada.io >/dev/null 2>&1 &&
      kubectl --kubeconfig "$DIR/karmada.kubeconfig" get clusters.cluster.karmada.io >/dev/null 2>&1 && break
    sleep 5
  done
  kubectl --kubeconfig "$DIR/karmada.kubeconfig" get clusters.cluster.karmada.io >/dev/null
}

ocm() {
  # Open Cluster Management in hosted mode (docs/integrations.md): clusteradm installs the hub
  # (cluster manager); the klusterlet operator (Helm chart, without a Klusterlet) runs in the same
  # cluster, which is therefore also the hosting cluster. The test creates one SingletonHosted
  # Klusterlet per simulated cluster. clusteradm join is not used: with hub and hosting cluster in
  # one cluster it waits for a klusterlet operator it does not install. The hub bootstrap
  # kubeconfig (internal API address, bootstrap token) goes to $DIR/ocm-bootstrap.kubeconfig.
  local ver=${OCM_VERSION:-v1.4.0} bin os arch token ca
  bin="$DIR/bin/clusteradm-$ver"
  if [ ! -x "$bin" ]; then
    mkdir -p "$DIR/bin"
    os=$(uname -s | tr '[:upper:]' '[:lower:]'); arch=$(uname -m)
    case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
    # The release publishes no checksums.
    curl -fsSL "https://github.com/open-cluster-management-io/clusteradm/releases/download/$ver/clusteradm_${os}_${arch}.tar.gz" |
      tar -xzO clusteradm > "$bin"
    chmod +x "$bin"
  fi
  $K get clustermanager cluster-manager >/dev/null 2>&1 ||
    "$bin" init --wait --context "$CTX" --use-bootstrap-token --bundle-version "${ver#v}" >/dev/null
  $K wait --for=condition=HubRegistrationDegraded=false clustermanager cluster-manager --timeout=300s
  helm repo add ocm https://open-cluster-management.io/helm-charts >/dev/null 2>&1 || true
  helm repo update ocm >/dev/null
  helm --kube-context "$CTX" upgrade --install klusterlet-operator ocm/klusterlet --version "${ver#v}" \
    -n open-cluster-management --set klusterlet.create=false --wait --timeout 5m
  token=$("$bin" get token --use-bootstrap-token --context "$CTX" | grep -oE 'hub-token [^ ]+' | awk '{print $2}')
  ca=$(kubectl config view --raw -o jsonpath="{.clusters[?(@.name==\"$CTX\")].cluster.certificate-authority-data}")
  (umask 077; cat > "$DIR/ocm-bootstrap.kubeconfig" <<YAML
apiVersion: v1
kind: Config
clusters:
- name: hub
  cluster: {server: "https://$KIND_CLUSTER-control-plane:6443", certificate-authority-data: "$ca"}
users:
- name: bootstrap
  user: {token: "$token"}
contexts:
- name: bootstrap
  context: {cluster: hub, user: bootstrap}
current-context: bootstrap
YAML
  )
}

sveltos_pull() {
  # Sveltos pull mode, hybrid (task 13): sveltosctl registers SVELTOS_PULL_CLUSTERS (2, the free
  # tier limit) simulated clusters in pull mode; the registration objects go into the simulated
  # clusters, the real sveltos-applier runs in namespace kwoi-pull of the management cluster with
  # --kubeconfig pointing at its simulated cluster (scripts/sveltos-pullmode.py).
  local n=${SVELTOS_PULL_CLUSTERS:-2} ver=${SVELTOSCTL_VERSION:-v1.19.0}
  local bin="$DIR/bin/sveltosctl-$ver" os arch work c
  if [ ! -x "$bin" ]; then
    mkdir -p "$DIR/bin"
    os=$(uname -s | tr '[:upper:]' '[:lower:]'); arch=$(uname -m)
    case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
    curl -fsSL -o "$bin" "https://github.com/projectsveltos/sveltosctl/releases/download/$ver/sveltosctl-$os-$arch"
    chmod +x "$bin"
  fi
  work="$DIR/pullmode"; mkdir -p "$work"
  kubectl config view --minify --flatten --context "$CTX" > "$work/mgmt.kubeconfig"
  export KWOI_DATA_DIR="$DIR/data"
  $K create namespace kwoi-pull --dry-run=client -o yaml | $K apply -f - >/dev/null
  for i in $(seq 0 $((n - 1))); do
    c=$(printf 'srp-%05d' "$i")
    bin/kwoi describe cluster "$c" >/dev/null 2>&1 || bin/kwoi create cluster "$c"
    bin/kwoi kubeconfig "$c" > "$work/$c.kubeconfig"
    KUBECONFIG="$work/mgmt.kubeconfig" "$bin" register cluster --namespace=sveltos-pull --cluster="$c" \
      --pullmode --labels=kwoi.dev/pull=srp > "$work/$c-registration.yaml"
    mkdir -p "$work/$c"
    python3 scripts/sveltos-pullmode.py "$work/$c-registration.yaml" "$c" "$work/$c"
    kubectl --kubeconfig "$work/$c.kubeconfig" --server "https://127.0.0.1:$PORT/clusters/$c" apply -f "$work/$c/sim.yaml"
    $K -n kwoi-pull create secret generic "$c-sim-kubeconfig" --from-file=kubeconfig="$work/$c.kubeconfig" \
      --dry-run=client -o yaml | $K apply -f -
    $K apply -f "$work/$c/applier.yaml"
  done
  $K -n kwoi-pull wait --for=condition=Available deployment --all --timeout=180s
}

case "${1:-all}" in
  sveltos) sveltos ;;
  sveltos-pull) sveltos_pull ;;
  flux) flux ;;
  kratix) kratix ;;
  karmada) karmada ;;
  ocm) ocm ;;
  crossplane) crossplane ;;
  setup) setup ;;
  tune) tune ;;
  test) shift; run_tests "$@" ;;
  all) setup; shift || true; run_tests "$@" ;;
  *) echo "usage: $0 [setup|test|all|tune|sveltos|sveltos-pull|flux|kratix|crossplane|karmada|ocm]"; exit 2 ;;
esac
