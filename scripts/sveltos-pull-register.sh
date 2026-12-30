#!/usr/bin/env bash
# Registers many simulated clusters with Sveltos in pull mode (hybrid, docs/sveltos.md "Pull mode"),
# for TestSveltosGitOpsMax with SVM_PULL=1. Per cluster (names on stdin): sveltosctl register
# --pullmode (unmodified), scripts/sveltos-pullmode.py splits the output, the registration objects
# go into the simulated cluster and a real sveltos-applier into namespace kwoi-pull of the
# management cluster (requests lowered to cpu 5m / memory 16Mi, as for the 1:1 agents).
# Env: KWOI_E2E_CONTEXT, KWOI_DATA_DIR, KWOI_E2E_PORT (set by scripts/gitops-max.sh stage),
#      SGM_NS (sveltos-gm), SGM_LABELS (kwoi.dev/gitops-max=true), PULL_PARALLEL (16),
#      SVELTOSCTL_VERSION (v1.19.0)
set -euo pipefail
cd "$(dirname "$0")/.."
export CTX=${KWOI_E2E_CONTEXT:?} PORT=${KWOI_E2E_PORT:?} KWOI_DATA_DIR=${KWOI_DATA_DIR:?}
export NS=${SGM_NS:-sveltos-gm} LABELS=${SGM_LABELS:-kwoi.dev/gitops-max=true}
DIR=$(dirname "$KWOI_DATA_DIR")
ver=${SVELTOSCTL_VERSION:-v1.19.0}
export BIN="$DIR/bin/sveltosctl-$ver" WORK="$DIR/pullmode"
if [ ! -x "$BIN" ]; then
  mkdir -p "$DIR/bin"
  os=$(uname -s | tr '[:upper:]' '[:lower:]'); arch=$(uname -m)
  case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
  curl -fsSL -o "$BIN" "https://github.com/projectsveltos/sveltosctl/releases/download/$ver/sveltosctl-$os-$arch"
  chmod +x "$BIN"
fi
mkdir -p "$WORK"
kubectl config view --minify --flatten --context "$CTX" > "$WORK/mgmt.kubeconfig"
for n in kwoi-pull "$NS"; do
  kubectl --context "$CTX" create namespace "$n" --dry-run=client -o yaml | kubectl --context "$CTX" apply -f - >/dev/null
done

one() {
  local c=$1 d="$WORK/$1"
  mkdir -p "$d"
  bin/kwoi kubeconfig "$c" > "$d/kubeconfig"
  # sveltosctl reads the ServiceAccount token Secret right after creating it; under parallel load
  # the token controller has not filled it yet ("secret data is nil", no output): retry.
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    KUBECONFIG="$WORK/mgmt.kubeconfig" "$BIN" register cluster --namespace="$NS" --cluster="$c" --pullmode --labels="$LABELS" > "$d/registration.yaml" 2>"$d/register.err" || true
    grep -q '^kind: Deployment' "$d/registration.yaml" && break
    sleep 2
  done
  python3 scripts/sveltos-pullmode.py "$d/registration.yaml" "$c" "$d"
  kubectl --kubeconfig "$d/kubeconfig" --server "https://127.0.0.1:$PORT/clusters/$c" apply -f "$d/sim.yaml" >/dev/null
  kubectl --context "$CTX" -n kwoi-pull create secret generic "$c-sim-kubeconfig" --from-file=kubeconfig="$d/kubeconfig" \
    --dry-run=client -o yaml | kubectl --context "$CTX" apply -f - >/dev/null
  kubectl set resources --local -f "$d/applier.yaml" --requests=cpu=5m,memory=16Mi -o yaml | kubectl --context "$CTX" apply -f - >/dev/null
}
export -f one
xargs -P "${PULL_PARALLEL:-16}" -I{} bash -c 'one "$1" || { echo "pull registration of $1 failed" >&2; exit 255; }' _ {}
