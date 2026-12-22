#!/bin/sh
# Failure scenarios walkthrough (task 16). Needs a running "kwoi serve" and kubectl.
# Usage: examples/scenarios.sh   (KWOI=path/to/kwoi to use another binary)
set -eu
KWOI=${KWOI:-kwoi}
kc=$(mktemp)
trap 'rm -f "$kc"' EXIT

"$KWOI" create clusters --replicas 10 --prefix demo
"$KWOI" kubeconfig demo-00001 >"$kc"

echo "== 503 on 3 of 10 clusters (seed 7) for 20s"
"$KWOI" simulate failure --type http-503 --prefix demo- --clusters 3 --seed 7 --duration 20s
"$KWOI" simulate list

echo "== demo-00001 unreachable until stopped"
id=$("$KWOI" simulate failure --type api-unreachable --clusters demo-00001 | sed -n 's/^scenario \([^ ]*\) started.*/\1/p')
kubectl --kubeconfig "$kc" get ns || true
"$KWOI" simulate stop "$id"
kubectl --kubeconfig "$kc" get ns

echo "== demo-00001 removed, recovered after 5s with the same credentials"
"$KWOI" simulate failure --type cluster-removal --clusters demo-00001 --duration 5s --recover
sleep 6
kubectl --kubeconfig "$kc" get ns

"$KWOI" simulate stop --all
"$KWOI" delete clusters --prefix demo-
