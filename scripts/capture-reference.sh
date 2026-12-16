#!/usr/bin/env bash
# Captures discovery and OpenAPI documents from a real Kubernetes cluster (kind) into
# internal/resources/reference/. See docs/adr/0005-discovery-openapi-reference-data.md.
# Usage: KUBECONTEXT=kind-kwoi-ref scripts/capture-reference.sh
set -euo pipefail
CTX="${KUBECONTEXT:-kind-kwoi-ref}"
OUT="$(cd "$(dirname "$0")/.." && pwd)/internal/resources/reference"
mkdir -p "$OUT/openapi-v3"
k() { kubectl --context "$CTX" get --raw "$1"; }
kubectl --context "$CTX" version -o json > "$OUT/version.json"
# Legacy discovery is enough: it contains verbs, shortNames, categories, storageVersionHash.
k /api/v1 > "$OUT/api-v1.json"
k /apis > "$OUT/apis.json"
for gv in $(jq -r '.groups[].versions[].groupVersion' "$OUT/apis.json"); do
  f="$OUT/apis-$(echo "$gv" | tr '/' '_').json"
  k "/apis/$gv" > "$f"
done
k /openapi/v2 | gzip -9 > "$OUT/openapi-v2.json.gz"
for p in api/v1 $(jq -r '.groups[].versions[].groupVersion | "apis/" + .' "$OUT/apis.json"); do
  k "/openapi/v3/$p" | gzip -9 > "$OUT/openapi-v3/$(echo "$p" | tr '/' '_').json.gz"
done
echo "captured from $(jq -r .serverVersion.gitVersion "$OUT/version.json") into $OUT"
