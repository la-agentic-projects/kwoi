#!/usr/bin/env bash
# kubara (github.com/kubara-io/kubara) with simulated spoke clusters (docs/integrations.md).
#
# The hub is real: `kubara bootstrap --local` creates a kind cluster with Argo CD, OpenBao,
# External Secrets, Traefik and kubara's cluster-credential-rotator. The spokes are KWOI clusters,
# onboarded with kubara's own spoke flow (`kubara cluster add`, `generate`, `bootstrap <spoke>
# --initial-kubeconfig`). KWOI and a Git server run as containers on the kind Docker network, so
# kubara (on the host) and Argo CD (in the hub) reach them at the same address.
#
#   scripts/kubara-e2e.sh setup          # kubara, KWOI + Git containers, hub bootstrap (~15 min)
#   scripts/kubara-e2e.sh spokes 3       # onboard spokes up to spoke-3 (idempotent)
#   scripts/kubara-e2e.sh test           # go test ./tests/kubara (extra args go to go test)
#   scripts/kubara-e2e.sh down           # delete the hub, the containers and .e2e-kubara/
#
# Needs: docker with container IPs routable from the host (Linux, OrbStack), kind, kubectl, helm,
# yq (mikefarah), cloud-provider-kind (kubara checks for it; it runs here without sudo and
# without LB port mapping, the hub's LoadBalancer IP is a container IP).
# Env: KUBARA_VERSION (v0.19.0), KUBARA_HUB (kind cluster, kubara-hub), KUBARA_PARALLEL (spoke
#      bootstraps at a time, 8), KUBARA_CONTROLLER_MEMORY / KUBARA_REPO_SERVER_MEMORY /
#      KUBARA_REDIS_MEMORY (Argo CD application controller, repo-server and redis; default
#      2Gi / 1Gi / 256Mi for a few spokes; 25 spokes measured with 16Gi / 4Gi, redis OOMKilled
#      at kubara's 128Mi, see docs/integrations.md).
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD
VER=${KUBARA_VERSION:-v0.19.0}
HUB=${KUBARA_HUB:-kubara-hub}
DIR="$ROOT/.e2e-kubara"
REPO="$DIR/repo"
TOOLS="$ROOT/.e2e-tools/kubara-$VER"
KUBARA="$TOOLS/kubara"
HUBCFG="$REPO/.local/kind.kubeconfig"
export KUBARA_UPDATE_CHECK=0

log() { printf '\033[1m==> %s\033[0m\n' "$*"; }
quiet() { sed 's/\x1b\[[0-9;]*m//g' | grep -E 'ERR|FTL|successfully|onboarded' || true; }

# Addresses on the kind network: <first three octets of the IPv4 subnet>.200/.201.
net_prefix() {
  docker network inspect kind -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}' |
    tr ' ' '\n' | grep -E '^[0-9]+\.' | head -1 | cut -d. -f1-3
}

fetch_kubara() {
  [ -x "$KUBARA" ] && return
  local os arch asset base
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  arch=$(uname -m); [ "$arch" = x86_64 ] && arch=amd64; [ "$arch" = aarch64 ] && arch=arm64
  asset="kubara_${VER#v}_${os}_${arch}.tar.gz"
  base="https://github.com/kubara-io/kubara/releases/download/$VER"
  rm -rf "$TOOLS"; mkdir -p "$TOOLS"
  curl -fsSL -o "$TOOLS/$asset" "$base/$asset"
  curl -fsSL -o "$TOOLS/checksums.txt" "$base/kubara_${VER#v}_checksums.txt"
  (cd "$TOOLS" && grep " $asset\$" checksums.txt | shasum -a 256 -c - >/dev/null)
  tar -xzf "$TOOLS/$asset" -C "$TOOLS" kubara
  rm "$TOOLS/$asset"
}

commit_push() {
  git -C "$REPO" add -A
  git -C "$REPO" -c user.name=kwoi-e2e -c user.email=e2e@kwoi.invalid commit -qm "$1" || true
  git -C "$REPO" push -q origin main
}

setup() {
  for b in docker kind kubectl helm yq cloud-provider-kind; do
    command -v "$b" >/dev/null || { echo "missing: $b" >&2; exit 1; }
  done
  fetch_kubara
  mkdir -p "$DIR"; chmod 700 "$DIR"
  docker network inspect kind >/dev/null 2>&1 || docker network create kind >/dev/null
  local p; p=$(net_prefix)
  local kwoi_ip="$p.200" git_ip="$p.201"

  log "KWOI and Git server containers ($kwoi_ip, $git_ip)"
  docker build -q --build-arg VERSION="$(git describe --tags --always --dirty)" -t kwoi:dev . >/dev/null
  docker build -q -t kwoi-git-server:dev -f examples/argocd/git-server.Dockerfile examples/argocd >/dev/null
  docker rm -f kubara-kwoi kubara-git >/dev/null 2>&1 || true
  rm -rf "$DIR/data"; mkdir -p "$DIR/data"
  docker run -d --name kubara-kwoi --network kind --ip "$kwoi_ip" -v "$DIR/data:/var/lib/kwoi" \
    kwoi:dev serve --listen=:6443 --data-dir=/var/lib/kwoi --workers=16 \
    --external-url="https://$kwoi_ip:6443" --host="$kwoi_ip" >/dev/null
  docker run -d --name kubara-git --network kind --ip "$git_ip" kwoi-git-server:dev sh -c \
    'git init -q --bare -b main /git/platform.git && touch /git/platform.git/git-daemon-export-ok &&
     exec git daemon --reuseaddr --base-path=/git --export-all --enable=receive-pack /git' >/dev/null
  for _ in $(seq 1 50); do [ -f "$DIR/data/admin.json" ] && break; sleep 0.2; done
  curl -sfk -o /dev/null "https://$kwoi_ip:6443/healthz" ||
    { echo "KWOI at $kwoi_ip is not reachable from the host (container IPs must be routable)" >&2; exit 1; }

  # cloud-provider-kind assigns the hub's Traefik LoadBalancer IP (kubara waits for it).
  if ! pgrep -f '^cloud-provider-kind' >/dev/null; then
    nohup cloud-provider-kind --enable-lb-port-mapping=false > "$DIR/cloud-provider-kind.log" 2>&1 &
    echo $! > "$DIR/cloud-provider-kind.pid"
  fi

  log "kubara init + bootstrap --local $HUB"
  rm -rf "$REPO"; mkdir -p "$REPO"
  git -C "$REPO" init -q -b main
  git -C "$REPO" remote add origin "git://$git_ip/platform.git"
  [ -f "$DIR/argocd-password" ] || (umask 077; openssl rand -hex 12 > "$DIR/argocd-password")
  (cd "$REPO" && "$KUBARA" init --local 2>&1 | quiet)
  # One hub per kind cluster name: the config names the hub after the cluster.
  yq -i ".spec.hub.name = \"$HUB\" | .spec.hub.dnsName = \"$HUB-local.traefik.me\"" "$REPO/config.yaml"
  (cd "$REPO" && ARGOCD_PASSWORD=$(cat "$DIR/argocd-password") \
    "$KUBARA" bootstrap --local "$HUB" > "$DIR/bootstrap.log" 2>&1) ||
    { tail -20 "$DIR/bootstrap.log"; exit 1; }
  # kubara's local profile gives the controller 1000Mi, the repo-server 512Mi and redis 128Mi,
  # too little for platform services on several spokes (docs: scale_and_ha).
  local mem=${KUBARA_CONTROLLER_MEMORY:-2Gi} repo=${KUBARA_REPO_SERVER_MEMORY:-1Gi} redis=${KUBARA_REDIS_MEMORY:-256Mi}
  yq -i ".argo-cd.controller.resources = {\"requests\": {\"memory\": \"$mem\"}, \"limits\": {\"memory\": \"$mem\"}} |
    .argo-cd.repoServer.resources = {\"requests\": {\"memory\": \"$repo\"}, \"limits\": {\"memory\": \"$repo\"}} |
    .argo-cd.redis.resources = {\"requests\": {\"memory\": \"$redis\"}, \"limits\": {\"memory\": \"$redis\"}}" \
    "$REPO/platform-configs/$HUB/helm/argo-cd/values-additional.yaml"
  commit_push "kubara local hub"
  # Argo CD manages itself from Git; apply the sizes now instead of after its first self-sync.
  resources() { echo "[{\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/resources\",\"value\":{\"requests\":{\"memory\":\"$1\",\"cpu\":\"250m\"},\"limits\":{\"memory\":\"$1\"}}}]"; }
  kubectl --kubeconfig "$HUBCFG" -n argocd patch statefulset argocd-application-controller --type json -p "$(resources "$mem")" >/dev/null
  kubectl --kubeconfig "$HUBCFG" -n argocd patch deployment argocd-repo-server --type json -p "$(resources "$repo")" >/dev/null
  kubectl --kubeconfig "$HUBCFG" -n argocd patch deployment argocd-redis --type json -p "$(resources "$redis")" >/dev/null
  kubectl --kubeconfig "$HUBCFG" -n argocd rollout status statefulset/argocd-application-controller --timeout=300s
  kubectl --kubeconfig "$HUBCFG" -n argocd rollout status deployment/argocd-repo-server --timeout=300s
  kubectl --kubeconfig "$HUBCFG" -n argocd rollout status deployment/argocd-redis --timeout=300s
  log "hub ready: kubeconfig $HUBCFG, Argo CD user wizard, password in $DIR/argocd-password"
}

# spokes N: KWOI clusters spoke-1..spoke-N, added to config.yaml, generated, pushed and
# bootstrapped (kubara waits until its rotator projected the Argo CD cluster secret).
spokes() {
  local n=${1:?usage: spokes N} par=${KUBARA_PARALLEL:-8} added=0 todo=()
  export KWOI_DATA_DIR="$DIR/data"
  go build -o bin/kwoi ./cmd/kwoi
  mkdir -p "$DIR/spokes"
  for i in $(seq 1 "$n"); do
    local s="spoke-$i"
    bin/kwoi get clusters 2>/dev/null | awk '{print $1}' | grep -qx "$s" || bin/kwoi create cluster "$s" >/dev/null
    (umask 077; bin/kwoi kubeconfig "$s" > "$DIR/spokes/$s.kubeconfig")
    if ! yq -e ".spec.spokes[] | select(.name == \"$s\")" "$REPO/config.yaml" >/dev/null 2>&1; then
      (cd "$REPO" && "$KUBARA" cluster add "$s" 2>&1 | quiet) || true
      added=1
    fi
    # `cluster add` leaves Terraform placeholders that fail validation; existing clusters
    # need no Terraform. External DNS needs a provider webhook image, which is not configured.
    yq -i '(.spec.spokes[] | select(.dnsName == "<dns-name>")) |= (
        .dnsName = .name + ".local.traefik.me" | .ssoOrg = "kwoi" | .ssoTeam = "kwoi" |
        .stage = "dev" | del(.terraform) | .services."external-dns".status = "disabled")' "$REPO/config.yaml"
    kubectl --kubeconfig "$HUBCFG" -n argocd get secret "$s-cluster-secret" >/dev/null 2>&1 || todo+=("$s")
  done
  if [ "$added" = 1 ]; then
    (cd "$REPO" && "$KUBARA" generate 2>&1 | quiet)
    commit_push "spokes up to spoke-$n"
  fi
  [ ${#todo[@]} -eq 0 ] && { log "all $n spokes onboarded"; return; }
  # The hub must have the spoke's config map (synced by Argo CD from Git) before bootstrap.
  log "waiting for Argo CD to sync the spoke configs to the hub"
  for s in "${todo[@]}"; do
    until kubectl --kubeconfig "$HUBCFG" -n kubara-system get configmap "$s-config" >/dev/null 2>&1; do sleep 5; done
  done
  log "bootstrapping ${#todo[@]} spokes, $par at a time"
  local start=$SECONDS
  printf '%s\n' "${todo[@]}" | xargs -P "$par" -I{} sh -c \
    'cd "$1" && "$2" bootstrap "$3" --kubeconfig "$4" --initial-kubeconfig "$5/spokes/$3.kubeconfig" > "$5/spokes/$3.log" 2>&1 \
       && echo "  $3 onboarded" || { echo "  $3 FAILED (see $5/spokes/$3.log)"; exit 255; }' \
    _ "$REPO" "$KUBARA" {} "$HUBCFG" "$DIR"
  log "${#todo[@]} spokes onboarded in $((SECONDS - start)) s"
}

run_tests() {
  KUBARA=1 KWOI_DATA_DIR="$DIR/data" KUBARA_HUB_KUBECONFIG="$HUBCFG" KUBARA_HUB="$HUB" \
    KUBARA_ARGOCD_PASSWORD_FILE="$DIR/argocd-password" \
    go test ./tests/kubara -count=1 -v -timeout 90m "$@"
}

down() {
  kind delete cluster --name "$HUB" 2>/dev/null || true
  docker rm -f kubara-kwoi kubara-git >/dev/null 2>&1 || true
  if [ -f "$DIR/cloud-provider-kind.pid" ]; then kill "$(cat "$DIR/cloud-provider-kind.pid")" 2>/dev/null || true; fi
  rm -rf "$DIR"
}

cmd=${1:-}; shift || true
case "$cmd" in
  setup) setup ;;
  spokes) spokes "$@" ;;
  test) run_tests "$@" ;;
  down) down ;;
  *) sed -n '2,23p' "$0"; exit 1 ;;
esac
