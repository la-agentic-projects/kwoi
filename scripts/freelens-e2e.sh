#!/usr/bin/env bash
# Freelens (github.com/freelensapp/freelens) against a simulated cluster (docs/integrations.md):
# runs Freelens' own Playwright integration tests (integration/__tests__/cluster-pages.tests.ts,
# unmodified) against a KWOI cluster instead of a kind cluster.
#
#   scripts/freelens-e2e.sh                          # cluster-pages against one KWOI cluster
#   FREELENS_CONTEXTS=1000 scripts/freelens-e2e.sh   # same, with 999 more contexts in the catalog
#
# What the harness adapts, and why:
# - Freelens is built from source (pinned tag) with Node and pnpm downloaded into .e2e-tools/
#   (checksum verified). First build: ~10 min.
# - The tests read the kubeconfig directory from the OS user database (os.userInfo().homedir), so
#   they would use your real ~/.kube/config. The local build gets a one-line patch: the env var
#   FREELENS_KUBE_DIR overrides that directory. The tests then use .e2e-freelens/home/.kube.
# - The tests gate on `kind get kubeconfig --name <n>` and open the context kind-<n>: a `kind`
#   shim on PATH prints that context, which points at KWOI.
#
# Env: FREELENS_VERSION (v2.2.0), NODE_VERSION (v24.24.0), FREELENS_PORT (16491, KWOI's port),
#      FREELENS_CONTEXTS (contexts in the kubeconfig, default 1).
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD
VER=${FREELENS_VERSION:-v2.2.0}
NODE_VER=${NODE_VERSION:-v24.24.0}
PORT=${FREELENS_PORT:-16491}
CONTEXTS=${FREELENS_CONTEXTS:-1}
TOOLS="$ROOT/.e2e-tools"
SRC="$TOOLS/freelens-$VER"
DIR="$ROOT/.e2e-freelens"
NODE="$TOOLS/node-$NODE_VER"
export COREPACK_HOME="$TOOLS/corepack" COREPACK_ENABLE_DOWNLOAD_PROMPT=0

os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m); [ "$arch" = x86_64 ] && arch=x64; [ "$arch" = aarch64 ] && arch=arm64
if [ ! -x "$NODE/bin/node" ]; then
  rm -rf "$NODE"; mkdir -p "$NODE"
  asset="node-$NODE_VER-$os-$arch.tar.gz"
  curl -fsSL -o "$NODE/$asset" "https://nodejs.org/dist/$NODE_VER/$asset"
  curl -fsSL -o "$NODE/SHASUMS256.txt" "https://nodejs.org/dist/$NODE_VER/SHASUMS256.txt"
  (cd "$NODE" && grep " $asset\$" SHASUMS256.txt | shasum -a 256 -c - >/dev/null)
  tar -xzf "$NODE/$asset" -C "$NODE" --strip-components=1
  rm "$NODE/$asset"
  PATH="$NODE/bin:$PATH" corepack enable --install-directory "$NODE/bin" pnpm
fi
export PATH="$NODE/bin:$PATH"

case "$os-$arch" in
  darwin-arm64) app=dist/mac-arm64 ;;
  darwin-x64) app=dist/mac ;;
  linux-arm64) app=dist/linux-arm64-unpacked ;;
  *) app=dist/linux-unpacked ;;
esac
if [ ! -d "$SRC/freelens/$app" ]; then
  rm -rf "$SRC"
  git clone -q --depth 1 --branch "$VER" https://github.com/freelensapp/freelens.git "$SRC"
  f="$SRC/packages/core/src/main/user-directory-paths/setup-user-directory-paths.injectable.ts"
  sed -i.bak 's#        kube: joinPaths(homedir, ".kube"),#        kube: process.env.FREELENS_KUBE_DIR || joinPaths(homedir, ".kube"),#' "$f"
  grep -q FREELENS_KUBE_DIR "$f" || { echo "kube directory patch did not apply to $VER" >&2; exit 1; }
  rm "$f.bak"
  (cd "$SRC" && pnpm install --frozen-lockfile && pnpm build && pnpm build:app:dir) > "$TOOLS/freelens-$VER-build.log" 2>&1 ||
    { tail -30 "$TOOLS/freelens-$VER-build.log"; exit 1; }
fi

go build -o bin/kwoi ./cmd/kwoi
rm -rf "$DIR"; mkdir -p "$DIR/data" "$DIR/home/.kube" "$DIR/bin"
KWOI_DATA_DIR="$DIR/data" bin/kwoi serve --listen "127.0.0.1:$PORT" > "$DIR/kwoi.log" 2>&1 &
kwoi_pid=$!
trap 'kill $kwoi_pid 2>/dev/null || true' EXIT
for _ in $(seq 1 50); do [ -f "$DIR/data/admin.json" ] && break; sleep 0.2; done
export KWOI_DATA_DIR="$DIR/data"

# One kubeconfig: context kind-freelens is the test cluster, FREELENS_CONTEXTS-1 more fill the
# catalog (one file with many contexts, as for Radar and Headlamp). The catalog table is
# virtualized and the tests click the row of kind-freelens, so the others sort after it (z-).
bin/kwoi create cluster freelens >/dev/null
[ "$CONTEXTS" -gt 1 ] && bin/kwoi create clusters --prefix fleet --replicas $((CONTEXTS - 1)) >/dev/null
(umask 077
 bin/kwoi kubeconfig freelens | sed -E 's/(name|cluster|user|current-context): freelens$/\1: kind-freelens/' > "$DIR/home/.kube/config"
 if [ "$CONTEXTS" -gt 1 ]; then
   bin/kwoi kubeconfig --prefix fleet- --context-prefix z- --merge --file "$DIR/home/.kube/config" >/dev/null
 fi)
cat > "$DIR/bin/kind" <<'EOF'
#!/bin/sh
# Freelens' cluster tests gate on `kind get kubeconfig --name <n>`; context kind-<n> points at KWOI.
if [ "$1 $2 $3" = "get kubeconfig --name" ]; then exec kubectl config view --raw --minify --context "kind-$4"; fi
echo "kind shim: only 'get kubeconfig --name <n>' is supported" >&2; exit 1
EOF
chmod +x "$DIR/bin/kind"

start=$SECONDS
set +e
(cd "$SRC/freelens" && HOME="$DIR/home" FREELENS_KUBE_DIR="$DIR/home/.kube" PATH="$DIR/bin:$PATH" \
  TEST_KIND_CLUSTER_NAME=freelens pnpm exec vitest run --config vitest.integration.config.ts \
  integration/__tests__/cluster-pages "$@") > "$DIR/cluster-pages.log" 2>&1
status=$?
set -e
grep -aE '✓|×|↓|Test Files|Tests |retry' "$DIR/cluster-pages.log" || true
echo "contexts: $CONTEXTS, duration: $((SECONDS - start)) s, KWOI RSS: $(ps -o rss= -p $kwoi_pid | awk '{printf "%.0f MiB", $1/1024}')"
exit "$status"
